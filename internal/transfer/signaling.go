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
	// OnEvent, when set, is called as the path of a transfer is chosen. It
	// is called from the goroutine that sends or receives.
	OnEvent func(Event)
}

// EventKind says what happened on the way to a transfer's path.
type EventKind int

const (
	// EventTryingDirect: negotiation of the direct connection started.
	EventTryingDirect EventKind = iota + 1
	// EventDirect: the transfer uses the direct connection.
	EventDirect
	// EventRelayFallback: the direct connection could not be made and the
	// transfer passes through the relay. Detail holds the reason.
	EventRelayFallback
	// EventRelayChosen: the direct connection was not tried, or was
	// declined: it is switched off on one side, or the sender offers none.
	EventRelayChosen
	// EventSenderRestarted: the sender started over in the middle of a
	// file. Detail holds the name of the partial file that was discarded.
	EventSenderRestarted
)

// Event is one step reported through P2POptions.OnEvent.
type Event struct {
	Kind   EventKind
	Detail string
}

func (o P2POptions) emit(kind EventKind, detail string) {
	if o.OnEvent != nil {
		o.OnEvent(Event{Kind: kind, Detail: detail})
	}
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

// negotiateSender returns the open peer and the channel the signalling reader
// keeps delivering on: after a successful negotiation that reader stays, so
// the relay's report that the receiver left reaches the caller.
func negotiateSender(ctx context.Context, conn *websocket.Conn, key []byte, opts P2POptions) (_ *p2p.Peer, _ <-chan wsRead, err error) {
	timeout := opts.negotiateTimeout()
	negCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	peer, err := p2p.NewPeerWithSTUN(p2p.RoleOfferer, opts.STUN)
	if err != nil {
		return nil, nil, err
	}

	offer, err := peer.CreateOffer(negCtx)
	if err != nil {
		peer.Discard()
		return nil, nil, err
	}
	if err := writeSignalMsg(conn, key, NewSDPOfferMessage(offer)); err != nil {
		peer.Discard()
		return nil, nil, err
	}

	// On failure the reader is stopped (it ends after its next frame);
	// on success it keeps reading for the life of the direct connection.
	stopCh := make(chan struct{})
	defer func() {
		if err != nil {
			close(stopCh)
		}
	}()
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
				return nil, nil, fmt.Errorf("datachannel did not open within %s", timeout)
			}
			cancel()
			<-trickleDone
			return peer, reads, nil
		case r, ok := <-reads:
			if !ok {
				peer.Discard()
				return nil, nil, fmt.Errorf("signaling channel closed")
			}
			if r.err != nil {
				peer.Discard()
				return nil, nil, fmt.Errorf("read signal: %w", r.err)
			}
			switch r.msg.Type {
			case MsgTypeSDPAnswer:
				if err := peer.SetRemoteAnswer(negCtx, string(r.msg.Payload)); err != nil {
					peer.Discard()
					return nil, nil, fmt.Errorf("set remote answer: %w", err)
				}
			case MsgTypeICECandidate:
				_ = peer.AddICECandidate(r.msg.Payload)
			case MsgTypeP2PFail:
				peer.Discard()
				return nil, nil, fmt.Errorf("peer reported p2p failure: %s", Printable(string(r.msg.Payload)))
			}
		case <-negCtx.Done():
			peer.Discard()
			return nil, nil, negCtx.Err()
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
	// leftEarly: the relay reported the sender gone after the sender said it
	// was ready on the direct connection. As during a transfer that is only
	// a hint (a sender with little to send is done before the data channel on
	// this side is open), so the wait for the channel goes on, for
	// the grace at most.
	var leftEarly error
	var leftGrace <-chan time.Time
	for {
		if dcOpen && p2pReady {
			cancel()
			<-trickleDone
			if leftEarly != nil {
				// The reader has ended; its final error goes to the caller.
				hint := leftEarly
				return peer, func() (Message, error) { return Message{}, hint }, stopReader, nil
			}
			// The reader stays: its channel is returned so the relay's
			// report that the sender left reaches the caller.
			return peer, tailReader(reads), stopReader, nil
		}
		select {
		case <-openCh:
			dcOpen = true
		case <-leftGrace:
			peer.Discard()
			stopReader()
			return nil, nil, nil, ErrSenderLeft
		case r, ok := <-reads:
			if !ok {
				peer.Discard()
				return nil, nil, nil, fmt.Errorf("signaling channel closed")
			}
			if r.err != nil {
				if p2pReady && isPeerDisconnected(r.err) {
					leftEarly = r.err
					leftGrace = time.After(peerLeftGrace)
					reads = nil // the reader ended with this error
					continue
				}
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
			if leftEarly != nil {
				peer.Discard()
				stopReader()
				return nil, nil, nil, ErrSenderLeft
			}
			// our timer fired before the sender's P2P_FAIL arrived, fall back to ws anyway
			peer.Discard()
			return nil, tailReader(reads), stopReader, ErrPeerP2PFail
		}
	}
}

// drainIdle is how long the sender waits, after its last write on the direct
// connection, for a send buffer that is not getting smaller. A variable so
// tests can shorten it.
var drainIdle = 10 * time.Second

// peerLeftGrace is how long a side keeps waiting, after the relay reported
// that the other left, for data that is still on its way over the direct
// connection.
// A variable so tests can shorten it.
var peerLeftGrace = 3 * time.Second

// ErrSenderLeft and ErrReceiverLeft say that the relay reported the other side
// gone and the direct connection then went quiet.
var (
	ErrSenderLeft   = errors.New("the sender disconnected before the transfer finished")
	ErrReceiverLeft = errors.New("the receiver disconnected before the transfer finished")
)

// isPeerDisconnected reports whether err is the relay's close of a room
// whose other client left.
func isPeerDisconnected(err error) bool {
	var closeErr *websocket.CloseError
	return errors.As(err, &closeErr) && closeErr.Code == websocket.CloseNormalClosure && closeErr.Text == "peer disconnected"
}

// watchPeerLeft drains the signalling reader while the direct connection
// carries the transfer, and calls onLeft once if the relay reports that the
// other client left the room. That is a hint, not proof: a v5.1.0 sender
// closes its websocket while data is still buffered on the way. Any other
// end of the socket (the relay went away) is ignored, so a transfer on the
// direct connection survives a relay restart.
func watchPeerLeft(read msgReader, onLeft func()) {
	go func() {
		for {
			if _, err := read(); err != nil {
				if isPeerDisconnected(err) {
					onLeft()
				}
				return
			}
		}
	}()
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
