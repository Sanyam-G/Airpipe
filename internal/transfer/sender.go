package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/p2p"
	"github.com/gorilla/websocket"
)

const ChunkSize = 64 * 1024

type senderTransport int

const (
	senderTransportIdle senderTransport = iota
	senderTransportP2P
	senderTransportWS
)

type Sender struct {
	P2POptions
	session

	relayURL  string
	token     string
	key       []byte
	conn      *websocket.Conn
	peer      *p2p.Peer
	transport senderTransport
	// stopPeerWatch withdraws the close-on-cancel of the current peer.
	stopPeerWatch func() bool
	// receiverLeft is set when the relay reported that the receiver left
	// the room during a direct-connection session.
	receiverLeft atomic.Bool
	// drainGaveUp: the wait for the send buffer at the end of the last batch
	// ended without the buffer emptying.
	drainGaveUp bool
}

// wireError marks a failure to send, as opposed to a failure to read the
// local file.
type wireError struct{ error }

func (e wireError) Unwrap() error { return e.error }

// IsConnectionError reports whether err came from writing to the other side
// (the relay socket or the direct connection), as opposed to reading the
// file being sent.
func IsConnectionError(err error) bool {
	var wire wireError
	return errors.As(err, &wire)
}

func isClosed(peer *p2p.Peer) bool {
	select {
	case <-peer.Closed():
		return true
	default:
		return false
	}
}

func NewSender(relayURL, token string, key []byte) *Sender {
	return &Sender{relayURL: relayURL, token: token, key: key}
}

// Transport reports the path the current session uses: "p2p", "ws" (through
// the relay) or "" before the first batch.
func (s *Sender) Transport() string {
	switch s.transport {
	case senderTransportP2P:
		return "p2p"
	case senderTransportWS:
		return "ws"
	}
	return ""
}

func (s *Sender) Connect() error {
	url := fmt.Sprintf("%s/ws/%s", s.relayURL, s.token)
	conn, _, err := relayDialer.DialContext(s.context(), url, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to relay: %w", err)
	}
	s.conn = conn
	s.closeWith(func() { conn.Close() })

	encryptedVersion, err := crypto.Encrypt(EncodeMessage(NewVersionMessage()), s.key)
	if err != nil {
		return fmt.Errorf("failed to encrypt version message: %w", err)
	}
	if err := s.conn.WriteMessage(websocket.BinaryMessage, encryptedVersion); err != nil {
		return fmt.Errorf("failed to send version message: %w", err)
	}
	return nil
}

// open the room and sit quiet, receiver shows up later
func (s *Sender) ConnectLive() error {
	url := fmt.Sprintf("%s/ws/%s", s.relayURL, s.token)
	conn, _, err := relayDialer.DialContext(s.context(), url, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to relay: %w", err)
	}
	s.conn = conn
	s.closeWith(func() { conn.Close() })
	return nil
}

// block until the receiver pings us
func (s *Sender) WaitForPeer(timeout time.Duration) error {
	s.conn.SetReadDeadline(time.Now().Add(timeout))
	defer s.conn.SetReadDeadline(time.Time{})
	for {
		msg, err := readSignalMsg(s.conn, s.key)
		if err != nil {
			if waitEnded(err) {
				return ErrNobodyJoined
			}
			return fmt.Errorf("waiting for peer: %w", err)
		}
		if msg.Type == MsgTypePeerJoin {
			return nil
		}
	}
}

func (s *Sender) WaitForReceiver(timeout time.Duration) error {
	s.conn.SetReadDeadline(time.Now().Add(timeout))
	_, message, err := s.conn.ReadMessage()
	if err != nil {
		return fmt.Errorf("timeout waiting for receiver: %w", err)
	}

	decrypted, err := crypto.Decrypt(message, s.key)
	if err != nil {
		return fmt.Errorf("failed to decrypt ready message: %w", err)
	}

	msg, err := DecodeMessage(decrypted)
	if err != nil {
		return err
	}
	if msg.Type != MsgTypeReady {
		return fmt.Errorf("unexpected message type: %d", msg.Type)
	}
	s.conn.SetReadDeadline(time.Time{})
	return nil
}

func (s *Sender) SendFile(filePath string, progressFn func(sent, total int64)) error {
	return s.SendFiles([]string{filePath}, func(_ int, sent, total int64) {
		if progressFn != nil {
			progressFn(sent, total)
		}
	})
}

// SendFiles sends one batch and tears down negotiated P2P (legacy one-shot callers).
func (s *Sender) SendFiles(paths []string, progressFn func(fileIndex int, sent, total int64)) error {
	return s.SendItems(ItemsFromPaths(paths), progressFn)
}

func (s *Sender) wsSendWire() func([]byte) error {
	return func(data []byte) error {
		return s.conn.WriteMessage(websocket.BinaryMessage, data)
	}
}

func (s *Sender) negotiateOrReuse(ctx context.Context) (sendWire func([]byte) error, err error) {
	switch s.transport {
	case senderTransportP2P:
		if s.peer == nil || !s.peer.IsOpen() || isClosed(s.peer) {
			if s.receiverLeft.Load() {
				return nil, ErrReceiverLeft
			}
			return nil, fmt.Errorf("p2p transport closed")
		}
		return s.peer.Send, nil
	case senderTransportWS:
		return s.wsSendWire(), nil
	case senderTransportIdle:
		if s.NoP2P {
			// Same message a failed negotiation sends, without the wait.
			if err := writeSignalMsg(s.conn, s.key, NewP2PFailMessage(noP2PReason)); err != nil {
				return nil, fmt.Errorf("signal relay path: %w", err)
			}
			s.emit(EventRelayChosen, noP2PReason)
			s.transport = senderTransportWS
			return s.wsSendWire(), nil
		}
		s.emit(EventTryingDirect, "")
		peer, reads, nerr := negotiateSender(ctx, s.conn, s.key, s.P2POptions)
		if nerr == nil {
			s.emit(EventDirect, "")
			// From here a receiver that left is only doubted: sending goes
			// on while the direct connection still takes data.
			watchPeerLeft(tailReader(reads), func() {
				s.receiverLeft.Store(true)
				peer.SetStallLimit(peerLeftGrace)
			})
			if sigErr := writeSignalMsg(s.conn, s.key, NewP2PReadyMessage()); sigErr != nil {
				peer.Close()
				s.peer = nil
				s.transport = senderTransportIdle
				return nil, fmt.Errorf("signal p2p ready: %w", sigErr)
			}
			s.peer = peer
			s.stopPeerWatch = s.closeWith(peer.Discard)
			s.transport = senderTransportP2P
			return s.peer.Send, nil
		}
		if strings.Contains(nerr.Error(), noP2PReason) {
			// The receiver switched the direct connection off.
			s.emit(EventRelayChosen, noP2PReason)
		} else {
			s.emit(EventRelayFallback, nerr.Error())
		}
		_ = writeSignalMsg(s.conn, s.key, NewP2PFailMessage(nerr.Error()))
		s.transport = senderTransportWS
		return s.wsSendWire(), nil
	default:
		return nil, fmt.Errorf("sender: invalid transport state")
	}
}

// Item is one file to send: where it is on disk and the name the receiver is
// told. An empty Name means the last element of Path.
type Item struct {
	Path string
	Name string
}

// DisplayName is the name sent to the receiver.
func (it Item) DisplayName() string {
	if it.Name != "" {
		return it.Name
	}
	return filepath.Base(it.Path)
}

// ItemsFromPaths makes one item per path, each named after its file.
func ItemsFromPaths(paths []string) []Item {
	items := make([]Item, len(paths))
	for i, p := range paths {
		items[i] = Item{Path: p}
	}
	return items
}

// SendBatch streams each path over the negotiated transport for this WebSocket session, then sends SessionEnd without closing peer or WebSocket (use for persistent sessions).
func (s *Sender) SendBatch(paths []string, progressFn func(fileIndex int, sent, total int64)) error {
	return s.SendItemBatch(ItemsFromPaths(paths), progressFn)
}

// SendItems is SendFiles for items that carry their own name.
func (s *Sender) SendItems(items []Item, progressFn func(fileIndex int, sent, total int64)) error {
	if err := s.SendItemBatch(items, progressFn); err != nil {
		return err
	}
	s.CloseTransport()
	return nil
}

// SendItemBatch is SendBatch for items that carry their own name.
func (s *Sender) SendItemBatch(items []Item, progressFn func(fileIndex int, sent, total int64)) error {
	if len(items) == 0 {
		return fmt.Errorf("no files to send")
	}
	ctx := s.context()
	// A receiver reported gone before this batch began cannot have asked
	// for it; one reported gone at the end may simply have finished.
	goneBefore := s.receiverLeft.Load()
	s.drainGaveUp = false

	sendWire, err := s.negotiateOrReuse(ctx)
	if err != nil {
		return err
	}

	for i, item := range items {
		idx := i
		wrap := func(sent, total int64) {
			if progressFn != nil {
				progressFn(idx, sent, total)
			}
		}
		if streamErr := s.streamFile(sendWire, item, wrap); streamErr != nil {
			if s.transport == senderTransportP2P && s.peer != nil {
				var wire wireError
				if s.receiverLeft.Load() || errors.As(streamErr, &wire) {
					// The direct connection stopped taking data in the
					// middle of a file: the receiver closed it or is gone.
					// Nobody is there to drain to.
					s.peer.Discard()
					streamErr = ErrReceiverLeft
				} else {
					s.peer.WaitDrain(drainIdle)
					s.peer.Close()
				}
				s.peer = nil
				s.transport = senderTransportIdle
			}
			return streamErr
		}
	}

	if s.transport == senderTransportP2P && s.peer != nil {
		if sigErr := s.writeEncrypted(sendWire, NewSessionEndMessage()); sigErr != nil {
			s.peer.WaitDrain(drainIdle)
			s.peer.Close()
			s.peer = nil
			s.transport = senderTransportIdle
			return fmt.Errorf("send session end: %w", sigErr)
		}
		// Everything is written. A receiver that has the last byte closes at
		// once, and the relay then reports it as gone while this side may
		// still hold bytes that were never acknowledged: that is a finished
		// transfer. Only a receiver that was already gone when the batch
		// began is an error here.
		drained := s.peer.WaitDrain(drainIdle)
		s.drainGaveUp = !drained
		if !drained && goneBefore {
			s.peer.Discard()
			s.peer = nil
			s.transport = senderTransportIdle
			return ErrReceiverLeft
		}
		return nil
	}

	if err := s.writeEncrypted(sendWire, NewSessionEndMessage()); err != nil {
		return fmt.Errorf("send session end: %w", err)
	}
	return nil
}

// CloseTransport shuts down negotiated P2P for this Sender; WS relay mode stays on the socket until Close().
func (s *Sender) CloseTransport() {
	if s.stopPeerWatch != nil {
		s.stopPeerWatch()
		s.stopPeerWatch = nil
	}
	if s.peer != nil {
		// A buffer the batch already gave up on is not waited for again.
		if !s.drainGaveUp {
			s.peer.WaitDrain(drainIdle)
		}
		s.peer.Close()
		s.peer = nil
	}
	if s.transport == senderTransportP2P {
		s.transport = senderTransportIdle
	}
}

func (s *Sender) streamFile(sendWire func([]byte) error, item Item, progressFn func(sent, total int64)) error {
	file, err := os.Open(item.Path)
	if err != nil {
		return fmt.Errorf("failed to open file: %w", err)
	}
	defer file.Close()

	stat, err := file.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat file: %w", err)
	}

	filename := item.DisplayName()
	fileSize := stat.Size()
	totalChunks := int((fileSize + ChunkSize - 1) / ChunkSize)

	metaMsg, err := NewMetadataMessage(filename, fileSize, totalChunks)
	if err != nil {
		return err
	}
	if err := s.writeEncrypted(sendWire, metaMsg); err != nil {
		return wireError{fmt.Errorf("send metadata: %w", err)}
	}

	// Exactly the declared size goes out: a receiver refuses a file that
	// does not match it. A file that grows while it is sent is sent as it
	// was when it was opened; one that shrinks is an error below.
	src := io.LimitReader(file, fileSize)
	buf := make([]byte, ChunkSize)
	var bytesSent int64
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if err := s.writeEncrypted(sendWire, NewChunkMessage(buf[:n])); err != nil {
				return wireError{fmt.Errorf("send chunk: %w", err)}
			}
			bytesSent += int64(n)
			if progressFn != nil {
				progressFn(bytesSent, fileSize)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return fmt.Errorf("read file: %w", readErr)
		}
	}
	if bytesSent != fileSize {
		return fmt.Errorf("%s changed while it was being sent: it had %d bytes when sending began and only %d could be read", filename, fileSize, bytesSent)
	}

	if err := s.writeEncrypted(sendWire, NewCompleteMessage()); err != nil {
		return wireError{fmt.Errorf("send complete: %w", err)}
	}
	return nil
}

func (s *Sender) writeEncrypted(sendWire func([]byte) error, msg Message) error {
	enc, err := crypto.Encrypt(EncodeMessage(msg), s.key)
	if err != nil {
		return err
	}
	return sendWire(enc)
}

func (s *Sender) Close() error {
	s.CloseTransport()
	s.transport = senderTransportIdle
	if s.conn != nil {
		return s.conn.Close()
	}
	return nil
}
