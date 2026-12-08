package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/p2p"
	"github.com/gorilla/websocket"
)

// DefaultNegotiateTimeout is how long either side waits for the direct
// connection before it uses the relay path.
const DefaultNegotiateTimeout = 15 * time.Second

// P2POptions are the direct-connection settings shared by Sender and Receiver.
type P2POptions struct {
	// NegotiateTimeout bounds the wait for the direct connection. Zero means
	// DefaultNegotiateTimeout.
	NegotiateTimeout time.Duration
	// NoP2P skips the direct connection and uses the relay path. The peer is
	// told with the existing P2PFail message, so released clients follow.
	NoP2P bool
	// STUN replaces the built-in STUN list when it is not nil. An empty list
	// means no STUN server.
	STUN []string
}

// noP2PReason is the P2PFail payload sent when the direct path is switched off.
const noP2PReason = "p2p disabled"

func (o P2POptions) negotiateTimeout() time.Duration {
	if o.NegotiateTimeout > 0 {
		return o.NegotiateTimeout
	}
	return DefaultNegotiateTimeout
}

var ErrPeerP2PFail = errors.New("peer p2p fail")

// session carries the context a Sender or Receiver ends with. When it is
// cancelled the relay socket and any direct connection are closed, so every
// read and write blocked on them returns and the deferred cleanup (partial
// files, temp files) runs.
type session struct {
	ctx context.Context
}

// SetContext sets the context that ends the session. Call it before Connect.
func (s *session) SetContext(ctx context.Context) { s.ctx = ctx }

func (s *session) context() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}

// closeWith runs closeFn when the session context is cancelled. The returned
// function withdraws that.
func (s *session) closeWith(closeFn func()) (stop func() bool) {
	return context.AfterFunc(s.context(), closeFn)
}

func writeSignalMsg(conn *websocket.Conn, key []byte, msg Message) error {
	encrypted, err := crypto.Encrypt(EncodeMessage(msg), key)
	if err != nil {
		return err
	}
	return conn.WriteMessage(websocket.BinaryMessage, encrypted)
}

func readSignalMsg(conn *websocket.Conn, key []byte) (Message, error) {
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return Message{}, err
	}
	decrypted, err := crypto.Decrypt(raw, key)
	if err != nil {
		return Message{}, fmt.Errorf("decrypt signal: %w", err)
	}
	return DecodeMessage(decrypted)
}

type wsRead struct {
	msg Message
	err error
}

// one goroutine reads conn; gorilla panics on multiple readers
func startWSReader(conn *websocket.Conn, key []byte, stopCh <-chan struct{}) <-chan wsRead {
	out := make(chan wsRead, 16)
	go func() {
		defer close(out)
		for {
			msg, err := readSignalMsg(conn, key)
			select {
			case out <- wsRead{msg: msg, err: err}:
			case <-stopCh:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return out
}

func negotiateSender(ctx context.Context, conn *websocket.Conn, key []byte, opts P2POptions) (*p2p.Peer, error) {
	timeout := opts.negotiateTimeout()
	negCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	peer, err := p2p.NewPeerWithSTUN(p2p.RoleOfferer, opts.STUN)
	if err != nil {
		return nil, err
	}

	offer, err := peer.CreateOffer(negCtx)
	if err != nil {
		peer.Discard()
		return nil, err
	}
	if err := writeSignalMsg(conn, key, NewSDPOfferMessage(offer)); err != nil {
		peer.Discard()
		return nil, err
	}

	stopCh := make(chan struct{})
	defer close(stopCh)
	reads := startWSReader(conn, key, stopCh)

	trickleDone := make(chan struct{})
	go func() {
		defer close(trickleDone)
		for {
			select {
			case c, ok := <-peer.LocalICECandidates():
				if !ok {
					return
				}
				raw, _ := json.Marshal(c)
				_ = writeSignalMsg(conn, key, NewICECandidateMessage(raw))
			case <-negCtx.Done():
				return
			case <-peer.Closed():
				return
			}
		}
	}()
	// gorilla allows one writer at a time: the candidate writer must be gone
	// before the caller writes to conn again, whichever way this returns.
	defer func() {
		cancel()
		<-trickleDone
	}()

	openCh := make(chan struct{})
	go func() {
		_ = peer.WaitOpen(negCtx)
		close(openCh)
	}()

	for {
		select {
		case <-openCh:
			if !peer.IsOpen() {
				peer.Discard()
				return nil, fmt.Errorf("datachannel did not open within %s", timeout)
			}
			cancel()
			<-trickleDone
			return peer, nil
		case r, ok := <-reads:
			if !ok {
				peer.Discard()
				return nil, fmt.Errorf("signaling channel closed")
			}
			if r.err != nil {
				peer.Discard()
				return nil, fmt.Errorf("read signal: %w", r.err)
			}
			switch r.msg.Type {
			case MsgTypeSDPAnswer:
				if err := peer.SetRemoteAnswer(negCtx, string(r.msg.Payload)); err != nil {
					peer.Discard()
					return nil, fmt.Errorf("set remote answer: %w", err)
				}
			case MsgTypeICECandidate:
				_ = peer.AddICECandidate(r.msg.Payload)
			case MsgTypeP2PFail:
				peer.Discard()
				return nil, fmt.Errorf("peer reported p2p failure: %s", Printable(string(r.msg.Payload)))
			}
		case <-negCtx.Done():
			peer.Discard()
			return nil, negCtx.Err()
		}
	}
}

func negotiateReceiver(ctx context.Context, conn *websocket.Conn, key []byte, offerSDP string, opts P2POptions) (*p2p.Peer, msgReader, func(), error) {
	negCtx, cancel := context.WithTimeout(ctx, opts.negotiateTimeout())
	defer cancel()

	peer, err := p2p.NewPeerWithSTUN(p2p.RoleAnswerer, opts.STUN)
	if err != nil {
		return nil, nil, nil, err
	}

	answer, err := peer.SetRemoteOffer(negCtx, offerSDP)
	if err != nil {
		peer.Discard()
		return nil, nil, nil, err
	}
	if err := writeSignalMsg(conn, key, NewSDPAnswerMessage(answer)); err != nil {
		peer.Discard()
		return nil, nil, nil, err
	}

	stopCh := make(chan struct{})
	stopOnce := false
	stopReader := func() {
		if !stopOnce {
			stopOnce = true
			close(stopCh)
		}
	}
	reads := startWSReader(conn, key, stopCh)

	trickleDone := make(chan struct{})
	go func() {
		defer close(trickleDone)
		for {
			select {
			case c, ok := <-peer.LocalICECandidates():
				if !ok {
					return
				}
				raw, _ := json.Marshal(c)
				_ = writeSignalMsg(conn, key, NewICECandidateMessage(raw))
			case <-negCtx.Done():
				return
			case <-peer.Closed():
				return
			}
		}
	}()
	// gorilla allows one writer at a time: the candidate writer must be gone
	// before the caller writes to conn again, whichever way this returns.
	defer func() {
		cancel()
		<-trickleDone
	}()

	openCh := make(chan struct{})
	go func() {
		_ = peer.WaitOpen(negCtx)
		close(openCh)
	}()

	// wait for DC open and P2PReady, returning early causes a gorilla two-reader panic
	dcOpen, p2pReady := false, false
	for {
		if dcOpen && p2pReady {
			cancel()
			<-trickleDone
			stopReader()
			return peer, nil, nil, nil
		}
		select {
		case <-openCh:
			dcOpen = true
		case r, ok := <-reads:
			if !ok {
				peer.Discard()
				return nil, nil, nil, fmt.Errorf("signaling channel closed")
			}
			if r.err != nil {
				peer.Discard()
				stopReader()
				return nil, nil, nil, fmt.Errorf("read signal: %w", r.err)
			}
			switch r.msg.Type {
			case MsgTypeICECandidate:
				_ = peer.AddICECandidate(r.msg.Payload)
			case MsgTypeP2PReady:
				p2pReady = true
			case MsgTypeP2PFail:
				peer.Discard()
				return nil, tailReader(reads), stopReader, ErrPeerP2PFail
			}
		case <-negCtx.Done():
			// our timer fired before the sender's P2P_FAIL arrived, fall back to ws anyway
			peer.Discard()
			return nil, tailReader(reads), stopReader, ErrPeerP2PFail
		}
	}
}

func tailReader(reads <-chan wsRead) msgReader {
	return func() (Message, error) {
		r, ok := <-reads
		if !ok {
			return Message{}, io.EOF
		}
		return r.msg, r.err
	}
}
