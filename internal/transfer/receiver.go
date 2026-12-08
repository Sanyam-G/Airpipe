package transfer

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/p2p"
	"github.com/gorilla/websocket"
)

type msgReader func() (Message, error)

// A reloaded sender re-announces its version mid-session; the receive session must re-open from negotiation.
var errSenderRestarted = errors.New("sender restarted")

// ErrNoSender is returned when a receiver joined a room and nothing arrived
// in firstMessageWait: no sender is there, or it never started.
var ErrNoSender = errors.New("no sender answered")

// DefaultFirstMessageWait is how long a receiver that joined a room waits for
// the sender's first frame.
const DefaultFirstMessageWait = 30 * time.Second

// ErrNobodyJoined is returned when the wait for the other side ran out: the
// caller's own limit passed, or the relay closed the room at its limit.
var ErrNobodyJoined = errors.New("nobody joined in time")

// DefaultReceiveWait is how long Connect waits for a sender when
// Receiver.WaitTimeout is not set.
const DefaultReceiveWait = 5 * time.Minute

// relayWaitLimitReason is the close reason a relay sends with a room it ends
// because nobody joined.
const relayWaitLimitReason = "wait limit reached"

// waitEnded reports whether err from a read on the relay socket means the
// wait for the other side is over without anyone joining.
func waitEnded(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var closeErr *websocket.CloseError
	return errors.As(err, &closeErr) && closeErr.Text == relayWaitLimitReason
}

type Receiver struct {
	P2POptions
	session

	// WaitTimeout is how long Connect waits for the sender; zero means
	// DefaultReceiveWait.
	WaitTimeout time.Duration
	// FirstMessageWait is how long a session waits for the sender's first
	// frame; zero means DefaultFirstMessageWait.
	FirstMessageWait time.Duration

	relayURL string
	token    string
	key      []byte
	conn     *websocket.Conn
}

func NewReceiver(relayURL, token string, key []byte) *Receiver {
	return &Receiver{relayURL: relayURL, token: token, key: key}
}

// open the room and ping that we're here
func (r *Receiver) ConnectLive() error {
	url := fmt.Sprintf("%s/ws/%s", r.relayURL, r.token)
	conn, _, err := relayDialer.DialContext(r.context(), url, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to relay: %w", err)
	}
	r.conn = conn
	r.closeWith(func() { conn.Close() })
	if err := writeSignalMsg(r.conn, r.key, NewPeerJoinMessage()); err != nil {
		return fmt.Errorf("failed to announce peer-join: %w", err)
	}
	return nil
}

func (r *Receiver) Connect() error {
	url := fmt.Sprintf("%s/ws/%s", r.relayURL, r.token)
	conn, _, err := relayDialer.DialContext(r.context(), url, nil)
	if err != nil {
		return fmt.Errorf("failed to connect to relay: %w", err)
	}
	r.conn = conn
	r.closeWith(func() { conn.Close() })

	wait := r.WaitTimeout
	if wait <= 0 {
		wait = DefaultReceiveWait
	}
	r.conn.SetReadDeadline(time.Now().Add(wait))
	_, versionData, err := r.conn.ReadMessage()
	if err != nil {
		if waitEnded(err) {
			return ErrNobodyJoined
		}
		return fmt.Errorf("failed to read version message: %w", err)
	}
	decryptedVersion, err := crypto.Decrypt(versionData, r.key)
	if err != nil {
		return fmt.Errorf("failed to decrypt version message: %w", err)
	}
	versionMsg, err := DecodeMessage(decryptedVersion)
	if err != nil {
		return fmt.Errorf("failed to decode version message: %w", err)
	}
	if versionMsg.Type != MsgTypeVersion || len(versionMsg.Payload) == 0 || versionMsg.Payload[0] != ProtocolVersion {
		got := byte(0)
		if len(versionMsg.Payload) > 0 {
			got = versionMsg.Payload[0]
		}
		return fmt.Errorf("protocol version mismatch: got %d, expected %d (run `airpipe update`)", got, ProtocolVersion)
	}
	r.conn.SetReadDeadline(time.Time{})

	readyMsg := NewReadyMessage()
	encryptedReady, err := crypto.Encrypt(EncodeMessage(readyMsg), r.key)
	if err != nil {
		return fmt.Errorf("failed to encrypt ready message: %w", err)
	}
	if err := r.conn.WriteMessage(websocket.BinaryMessage, encryptedReady); err != nil {
		return fmt.Errorf("failed to send ready message: %w", err)
	}
	return nil
}

func (r *Receiver) ReceiveFile(destDir string, progressFn func(received, total int64)) (string, error) {
	paths, err := r.ReceiveFiles(destDir, func(_ int, received, total int64) {
		if progressFn != nil {
			progressFn(received, total)
		}
	})
	if err != nil {
		return "", err
	}
	if len(paths) != 1 {
		return "", fmt.Errorf("expected a single file, got %d", len(paths))
	}
	return paths[0], nil
}

// ReceiveFiles reads one transport negotiation, then one batch until MsgTypeSessionEnd (or clean disconnect), then tears down the negotiated transport.
// receiveSessionCleanup runs after all files have been drained; negotiationStop must run before PeerClose when both are set (tear down the WS signalling reader before closing the RTC peer).
type receiveSessionCleanup struct {
	NegotiationStop func()
	PeerClose       func()
}

func (c receiveSessionCleanup) run() {
	if c.NegotiationStop != nil {
		c.NegotiationStop()
	}
	if c.PeerClose != nil {
		c.PeerClose()
	}
}

// receiveBatch reads files until MsgTypeSessionEnd or until the sender disconnects cleanly.
// If sessionStillOpen is true, the sender sent SessionEnd and may send another batch on the same transport.
// When allowIdleBetweenBatches is true, a clean read error or SessionEnd before the first Metadata of this batch ends the batch with zero paths (used after the opening batch in ReceiveBatches).
func (r *Receiver) receiveBatch(read msgReader, destDir string, progressFn func(fileIndex int, received, total int64), primed *Message, allowIdleBetweenBatches bool) (paths []string, sessionStillOpen bool, err error) {
	nextPrimed := primed

	if nextPrimed == nil && allowIdleBetweenBatches {
		first, err := read()
		if isSessionEndReadErr(err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, fmt.Errorf("read message: %w", err)
		}
		switch first.Type {
		case MsgTypeMetadata:
			nextPrimed = &first
		case MsgTypeSessionEnd:
			return nil, false, nil
		case MsgTypeVersion:
			if verr := r.reHandshake(first); verr != nil {
				return nil, false, verr
			}
			return nil, false, errSenderRestarted
		default:
			return nil, false, fmt.Errorf("unexpected message while waiting for next batch (%#x)", first.Type)
		}
	}

	var fileIdx int
	for {
		wrapProgress := func(received, total int64) {
			if progressFn != nil {
				progressFn(fileIdx, received, total)
			}
		}
		path, rerr := r.recvFile(read, destDir, wrapProgress, nextPrimed)
		nextPrimed = nil
		if rerr != nil {
			return paths, false, rerr
		}
		paths = append(paths, path)
		fileIdx++

		msg, peekErr := read()
		if peekErr != nil {
			if len(paths) > 0 && isSessionEndReadErr(peekErr) {
				return paths, false, nil
			}
			if len(paths) == 0 && isSessionEndReadErr(peekErr) {
				return nil, false, fmt.Errorf("connection closed before any file was received")
			}
			return paths, false, fmt.Errorf("read message: %w", peekErr)
		}
		switch msg.Type {
		case MsgTypeSessionEnd:
			return paths, true, nil
		case MsgTypeMetadata:
			nextPrimed = &msg
		case MsgTypeVersion:
			if verr := r.reHandshake(msg); verr != nil {
				return paths, false, verr
			}
			return paths, false, errSenderRestarted
		default:
			return paths, false, fmt.Errorf("unexpected message after file (%#x)", msg.Type)
		}
	}
}

func (r *Receiver) ReceiveFiles(destDir string, progressFn func(fileIndex int, received, total int64)) ([]string, error) {
	info, err := os.Stat(destDir)
	if err != nil {
		return nil, fmt.Errorf("destination directory %q does not exist: %w", destDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("destination path %q is not a directory", destDir)
	}

	read, sessCleanup, primed, err := r.openReceiveSession()
	defer func() { sessCleanup.run() }()
	if err != nil {
		return nil, err
	}

	for {
		paths, _, rerr := r.receiveBatch(read, destDir, progressFn, primed, false)
		if !errors.Is(rerr, errSenderRestarted) {
			return paths, rerr
		}
		sessCleanup.run()
		read, sessCleanup, primed, err = r.openReceiveSession()
		if err != nil {
			return nil, err
		}
	}
}

// ReceiveBatches negotiates once, then receives zero or more batches until the sender closes the connection.
// The progressFn fileIndex restarts at 0 for each batch. onBatch is invoked after each MsgTypeSessionEnd (or after a clean disconnect that ended a batch).
func (r *Receiver) ReceiveBatches(destDir string, onBatch func(batchIndex int, paths []string) error, progressFn func(fileIndex int, received, total int64)) error {
	info, err := os.Stat(destDir)
	if err != nil {
		return fmt.Errorf("destination directory %q does not exist: %w", destDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("destination path %q is not a directory", destDir)
	}

	read, sessCleanup, primed, err := r.openReceiveSession()
	defer func() { sessCleanup.run() }()
	if err != nil {
		return err
	}

	batchIdx := 0
	nextPrimed := primed
	for {
		paths, sessionOpen, rerr := r.receiveBatch(read, destDir, progressFn, nextPrimed, batchIdx > 0)
		nextPrimed = nil
		if errors.Is(rerr, errSenderRestarted) {
			if len(paths) > 0 {
				if err := onBatch(batchIdx, paths); err != nil {
					return err
				}
				batchIdx++
			}
			sessCleanup.run()
			read, sessCleanup, nextPrimed, err = r.openReceiveSession()
			if err != nil {
				return err
			}
			continue
		}
		if rerr != nil {
			return rerr
		}
		if len(paths) == 0 {
			return nil
		}
		if err := onBatch(batchIdx, paths); err != nil {
			return err
		}
		batchIdx++
		if !sessionOpen {
			return nil
		}
	}
}

// reHandshake validates a mid-session version announce and re-sends Ready.
func (r *Receiver) reHandshake(msg Message) error {
	if len(msg.Payload) == 0 || msg.Payload[0] != ProtocolVersion {
		got := byte(0)
		if len(msg.Payload) > 0 {
			got = msg.Payload[0]
		}
		return fmt.Errorf("protocol version mismatch: got %d, expected %d (run `airpipe update`)", got, ProtocolVersion)
	}
	return writeSignalMsg(r.conn, r.key, NewReadyMessage())
}

func isSessionEndReadErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, ErrSenderLeft) {
		return true
	}
	if websocket.IsUnexpectedCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
		return true
	}
	if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseNoStatusReceived, websocket.CloseAbnormalClosure) {
		return true
	}
	if errors.Is(err, net.ErrClosed) {
		return true
	}
	return false
}

func (r *Receiver) openReceiveSession() (read msgReader, cleanup receiveSessionCleanup, primed *Message, err error) {
	firstWait := r.FirstMessageWait
	if firstWait <= 0 {
		firstWait = DefaultFirstMessageWait
	}
	r.conn.SetReadDeadline(time.Now().Add(firstWait))
	first, err := readSignalMsg(r.conn, r.key)
	for err == nil && first.Type == MsgTypeVersion {
		if verr := r.reHandshake(first); verr != nil {
			return nil, cleanup, nil, verr
		}
		first, err = readSignalMsg(r.conn, r.key)
	}
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return nil, cleanup, nil, ErrNoSender
		}
		return nil, cleanup, nil, fmt.Errorf("read first message: %w", err)
	}
	r.conn.SetReadDeadline(time.Time{})

	switch first.Type {
	case MsgTypeSDPOffer:
		if r.NoP2P {
			// The sender handles P2PFail during negotiation and switches to
			// the relay path; a sender that ignores it runs into its own
			// timeout and switches then.
			if err := writeSignalMsg(r.conn, r.key, NewP2PFailMessage(noP2PReason)); err != nil {
				return nil, cleanup, nil, fmt.Errorf("signal relay path: %w", err)
			}
			r.emit(EventRelayChosen, noP2PReason)
			return skipSignalling(r.wsReader()), cleanup, nil, nil
		}
		r.emit(EventTryingDirect, "")
		peer, tail, stop, nerr := negotiateReceiver(r.context(), r.conn, r.key, string(first.Payload), r.P2POptions)
		if nerr != nil {
			if errors.Is(nerr, ErrPeerP2PFail) {
				cleanup.NegotiationStop = stop
				r.emit(EventRelayFallback, nerr.Error())
				return tail, cleanup, nil, nil
			}
			return nil, cleanup, nil, fmt.Errorf("p2p negotiation: %w", nerr)
		}
		r.emit(EventDirect, "")
		stopWatch := r.closeWith(peer.Discard)
		cleanup.PeerClose = func() {
			stopWatch()
			peer.Close()
		}
		senderLeft := make(chan struct{})
		watchPeerLeft(tail, func() { close(senderLeft) })
		return r.peerReader(peer, senderLeft), cleanup, nil, nil

	case MsgTypeP2PFail:
		r.emit(EventRelayChosen, Printable(string(first.Payload)))
		return r.wsReader(), cleanup, nil, nil

	case MsgTypeMetadata, MsgTypeChunk, MsgTypeComplete, MsgTypeError:
		r.emit(EventRelayChosen, "")
		return r.wsReader(), cleanup, &first, nil

	default:
		return nil, cleanup, nil, fmt.Errorf("unexpected first message type: %#x", first.Type)
	}
}

func (r *Receiver) wsReader() msgReader {
	return func() (Message, error) {
		r.conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		_, encrypted, err := r.conn.ReadMessage()
		if err != nil {
			return Message{}, err
		}
		plaintext, err := crypto.Decrypt(encrypted, r.key)
		if err != nil {
			return Message{}, err
		}
		return DecodeMessage(plaintext)
	}
}

// skipSignalling drops the negotiation frames a sender still emits after the
// receiver declined the direct connection.
func skipSignalling(read msgReader) msgReader {
	return func() (Message, error) {
		for {
			msg, err := read()
			if err != nil {
				return msg, err
			}
			switch msg.Type {
			case MsgTypeICECandidate, MsgTypeP2PFail, MsgTypeP2PReady, MsgTypeSDPOffer, MsgTypeSDPAnswer:
				continue
			}
			return msg, nil
		}
	}
}

// peerReader reads the direct connection. senderLeft is closed when the relay
// reported that the sender left the room; from then on a read waits only
// peerLeftGrace for the next message, since whatever was still on its way
// arrives quickly or not at all.
func (r *Receiver) peerReader(peer *p2p.Peer, senderLeft <-chan struct{}) msgReader {
	return func() (Message, error) {
		var data []byte
		var ok bool
		select {
		case data, ok = <-peer.Messages():
		case <-r.context().Done():
			return Message{}, r.context().Err()
		case <-senderLeft:
			select {
			case data, ok = <-peer.Messages():
			case <-r.context().Done():
				return Message{}, r.context().Err()
			case <-time.After(peerLeftGrace):
				peer.Discard()
				return Message{}, ErrSenderLeft
			}
		case <-time.After(5 * time.Minute):
			return Message{}, fmt.Errorf("p2p read timeout")
		}
		if !ok {
			return Message{}, io.EOF
		}
		plaintext, err := crypto.Decrypt(data, r.key)
		if err != nil {
			return Message{}, err
		}
		return DecodeMessage(plaintext)
	}
}

// recvFile reads one file: Metadata, chunks that add up to exactly the
// declared size, then Complete. Anything else is an error and leaves nothing
// in destDir. The relay forwards frames it cannot read, so a frame that was
// dropped, repeated or cut off in transit shows up here as a size mismatch.
func (r *Receiver) recvFile(read msgReader, destDir string, progressFn func(received, total int64), primed *Message) (string, error) {
	var metadata Metadata
	var part *partFile
	var bytesReceived int64

	// A transfer that stops part way must not leave a file that looks whole.
	defer func() {
		if part != nil {
			part.Abort()
		}
	}()

	handle := func(msg Message) (string, bool, error) {
		switch msg.Type {
		case MsgTypeMetadata:
			if part != nil {
				return "", false, fmt.Errorf("sender started a second file before %s finished", part.name)
			}
			meta, err := ParseMetadata(msg.Payload)
			if err != nil {
				return "", false, fmt.Errorf("parse metadata: %w", err)
			}
			if meta.Size < 0 {
				return "", false, fmt.Errorf("sender declared a negative size (%d)", meta.Size)
			}
			safeName, err := SafeFilename(meta.Filename)
			if err != nil {
				return "", false, fmt.Errorf("unsafe filename from sender: %w", err)
			}
			p, err := newPartFile(destDir, safeName)
			if err != nil {
				return "", false, fmt.Errorf("create file: %w", err)
			}
			metadata = meta
			part = p
		case MsgTypeChunk:
			if part == nil {
				return "", false, fmt.Errorf("received chunk before metadata")
			}
			if bytesReceived+int64(len(msg.Payload)) > metadata.Size {
				return "", false, fmt.Errorf("sender sent more than the %d bytes it declared", metadata.Size)
			}
			n, err := part.Write(msg.Payload)
			if err != nil {
				return "", false, fmt.Errorf("write chunk: %w", err)
			}
			bytesReceived += int64(n)
			if progressFn != nil {
				progressFn(bytesReceived, metadata.Size)
			}
		case MsgTypeComplete:
			if part == nil {
				return "", false, fmt.Errorf("received complete before metadata")
			}
			if bytesReceived != metadata.Size {
				return "", false, fmt.Errorf("transfer incomplete: received %d of %d bytes", bytesReceived, metadata.Size)
			}
			destPath, err := part.Commit()
			part = nil
			if err != nil {
				return "", false, fmt.Errorf("save file: %w", err)
			}
			return destPath, true, nil
		case MsgTypeError:
			return "", false, fmt.Errorf("sender error: %s", Printable(string(msg.Payload)))
		case MsgTypeSessionEnd:
			return "", false, fmt.Errorf("session end before file finished")
		case MsgTypeVersion:
			if part != nil {
				discarded := part.name
				part.Abort()
				part = nil
				r.emit(EventSenderRestarted, discarded)
			}
			if err := r.reHandshake(msg); err != nil {
				return "", false, err
			}
			return "", false, errSenderRestarted
		}
		return "", false, nil
	}

	if primed != nil {
		if path, done, err := handle(*primed); err != nil {
			return "", err
		} else if done {
			return path, nil
		}
	}

	for {
		msg, err := read()
		if err != nil {
			if errors.Is(err, ErrSenderLeft) {
				return "", err
			}
			return "", fmt.Errorf("read message: %w", err)
		}
		path, done, err := handle(msg)
		if err != nil {
			return "", err
		}
		if done {
			return path, nil
		}
	}
}

func (r *Receiver) Close() error {
	if r.conn != nil {
		return r.conn.Close()
	}
	return nil
}
