package transfer_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/p2p"
	"github.com/Sanyam-G/Airpipe/v5/internal/relay"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/gorilla/websocket"
)

// The tests here need the real relay: it is the relay's "peer disconnected"
// close that tells one side the other left.
func startRealRelay(t *testing.T) (wsURL string, srv *httptest.Server) {
	t.Helper()
	s, err := relay.New(context.Background(), relay.Config{
		AllowAnyOrigin: true, RateLimitPerMin: 10000, MaxUploadBytes: 500 << 20, MaxStoreBytes: 2048 << 20, FileExpiry: 10 * time.Minute,
	}, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	if err != nil {
		t.Fatal(err)
	}
	srv = httptest.NewServer(s.Routes())
	t.Cleanup(func() { srv.Close(); s.Shutdown() })
	return "ws" + strings.TrimPrefix(srv.URL, "http"), srv
}

const leftToken = "0123456789abcdef0123456789abcdef"

// waitInRoom returns once the relay has the first client in the room. A dial
// returns when the relay answered the upgrade, which is before the relay
// placed the client: a peer that joins in between sends its join message to
// an empty room, and the first client waits for a message that was dropped.
func waitInRoom(t *testing.T, wsURL string) {
	t.Helper()
	status := "http" + strings.TrimPrefix(wsURL, "ws") + "/room/" + leftToken
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get(status)
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if strings.Contains(string(body), `"waiting":true`) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the relay did not report a client waiting in the room within 10 s (last error: %v)", err)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// handSender plays the sending side by hand: it joins the room, waits for the
// receiver, opens the direct connection and returns it with the socket.
type handSender struct {
	t    *testing.T
	conn *websocket.Conn
	peer *p2p.Peer
	key  []byte
	// result, when set, is where the receiver under test reports.
	result <-chan receiveResult
}

func dialHandSender(t *testing.T, wsURL string, key []byte) *handSender {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(wsURL+"/ws/"+leftToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	waitInRoom(t, wsURL)
	return &handSender{t: t, conn: conn, key: key}
}

func (h *handSender) negotiate() {
	h.t.Helper()
	for {
		msg, err := transfer.ReadSignalMsgForTest(h.conn, h.key)
		if err != nil {
			h.t.Fatalf("waiting for the receiver: %v", err)
		}
		if msg.Type == transfer.MsgTypePeerJoin {
			break
		}
	}
	peer, _, err := transfer.NegotiateSenderForTest(context.Background(), h.conn, h.key, transfer.P2POptions{STUN: []string{}})
	if err != nil {
		h.t.Fatalf("negotiate: %v", err)
	}
	h.t.Cleanup(func() { peer.Close() })
	if err := transfer.WriteSignalMsgForTest(h.conn, h.key, transfer.NewP2PReadyMessage()); err != nil {
		h.t.Fatal(err)
	}
	h.peer = peer
}

func (h *handSender) send(m transfer.Message) {
	h.t.Helper()
	sealed, err := crypto.Encrypt(transfer.EncodeMessage(m), h.key)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := h.peer.Send(sealed); err != nil {
		// The receiving side closed the connection: report what it returned.
		why := "receiver still running"
		if h.result != nil {
			select {
			case res := <-h.result:
				why = fmt.Sprintf("receiver returned %q, %v after %s", res.path, res.err, res.took)
			case <-time.After(3 * time.Second):
			}
		}
		h.t.Fatalf("send over the direct connection: %v (%s)", err, why)
	}
}

type receiveResult struct {
	path string
	err  error
	took time.Duration
}

func startReceiver(t *testing.T, wsURL string, key []byte, destDir string) <-chan receiveResult {
	t.Helper()
	out := make(chan receiveResult, 1)
	go func() {
		start := time.Now()
		r := transfer.NewReceiver(wsURL, leftToken, key)
		r.P2POptions = transfer.P2POptions{STUN: []string{}}
		if err := r.ConnectLive(); err != nil {
			out <- receiveResult{err: err}
			return
		}
		defer r.Close()
		path, err := r.ReceiveFile(destDir, nil)
		out <- receiveResult{path, err, time.Since(start)}
	}()
	return out
}

// The sender vanished: the relay reports it and no more data arrives. The
// receiver reports it after the grace instead of waiting for the direct
// connection to time out, and leaves nothing behind.
func TestReceiverReportsASenderThatLeft(t *testing.T) {
	defer transfer.SetPeerLeftGraceForTest(400 * time.Millisecond)()
	wsURL, _ := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	dest := t.TempDir()

	h := dialHandSender(t, wsURL, key)
	result := startReceiver(t, wsURL, key, dest)
	h.result = result
	h.negotiate()
	meta, _ := transfer.NewMetadataMessage("big.bin", 10<<20, 160)
	h.send(meta)
	h.send(transfer.NewChunkMessage(make([]byte, transfer.ChunkSize)))
	time.Sleep(100 * time.Millisecond)

	// Only the websocket goes; the direct connection stays up and silent,
	// as it does for about 30 s after a process is killed.
	left := time.Now()
	h.conn.Close()

	select {
	case res := <-result:
		if !errors.Is(res.err, transfer.ErrSenderLeft) {
			t.Fatalf("receive error = %v, want ErrSenderLeft", res.err)
		}
		// Not before the grace, and far below the 30 s the connection
		// itself takes to report it; wide because the machine may be busy.
		if d := time.Since(left); d < 300*time.Millisecond || d > 12*time.Second {
			t.Fatalf("reported %s after the sender left, want the 400 ms grace or a little more", d)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("receiver still waiting 10 s after the sender left")
	}
	if entries, _ := os.ReadDir(dest); len(entries) != 0 {
		t.Fatalf("left in the destination: %v", entries[0].Name())
	}
}

// A v5.1.0 sender closes its websocket while data is still on its way. The
// relay's close is then only a hint: the receiver keeps reading and the
// transfer completes.
func TestReceiverKeepsReadingAfterTheSenderLeftHint(t *testing.T) {
	// A long grace: this test is about data that keeps moving after the
	// hint, and a busy machine must not turn a pause into a timeout.
	defer transfer.SetPeerLeftGraceForTest(5 * time.Second)()
	wsURL, _ := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	dest := t.TempDir()
	content := make([]byte, 5*transfer.ChunkSize+123)
	rand.Read(content)

	h := dialHandSender(t, wsURL, key)
	result := startReceiver(t, wsURL, key, dest)
	h.result = result
	h.negotiate()
	meta, _ := transfer.NewMetadataMessage("doc.bin", int64(len(content)), 6)
	h.send(meta)
	h.send(transfer.NewChunkMessage(content[:transfer.ChunkSize]))

	h.conn.Close() // the hint arrives in the middle of the file
	time.Sleep(150 * time.Millisecond)
	for off := transfer.ChunkSize; off < len(content); off += transfer.ChunkSize {
		end := min(off+transfer.ChunkSize, len(content))
		h.send(transfer.NewChunkMessage(content[off:end]))
		time.Sleep(60 * time.Millisecond) // slower than loopback, well inside the grace
	}
	h.send(transfer.NewCompleteMessage())
	h.send(transfer.NewSessionEndMessage())

	select {
	case res := <-result:
		if res.err != nil {
			t.Fatalf("receive: %v", res.err)
		}
		got, _ := os.ReadFile(res.path)
		if !bytes.Equal(got, content) {
			t.Fatalf("content differs: %d bytes, want %d", len(got), len(content))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("receiver did not finish")
	}
}

// handReceiver plays the receiving side by hand.
type handReceiver struct {
	conn *websocket.Conn
	peer *p2p.Peer
}

func dialHandReceiver(t *testing.T, wsURL string, key []byte) *handReceiver {
	t.Helper()
	waitInRoom(t, wsURL) // the sender
	conn, _, err := websocket.DefaultDialer.Dial(wsURL+"/ws/"+leftToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := transfer.WriteSignalMsgForTest(conn, key, transfer.NewPeerJoinMessage()); err != nil {
		t.Fatal(err)
	}
	var offer transfer.Message
	// A sender that never answers fails this test here, not the whole
	// package at its time limit.
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for {
		msg, err := transfer.ReadSignalMsgForTest(conn, key)
		if err != nil {
			t.Fatalf("waiting for the offer: %v", err)
		}
		if msg.Type == transfer.MsgTypeSDPOffer {
			offer = msg
			break
		}
	}
	conn.SetReadDeadline(time.Time{})
	peer, _, _, err := transfer.NegotiateReceiverForTest(context.Background(), conn, key, string(offer.Payload), transfer.P2POptions{STUN: []string{}})
	if err != nil {
		t.Fatalf("negotiate: %v", err)
	}
	t.Cleanup(func() { peer.Close() })
	return &handReceiver{conn: conn, peer: peer}
}

type sendResult struct {
	err  error
	took time.Duration
}

func startSender(t *testing.T, wsURL string, key []byte, path string) (*transfer.Sender, <-chan sendResult) {
	t.Helper()
	s := transfer.NewSender(wsURL, leftToken, key)
	s.P2POptions = transfer.P2POptions{STUN: []string{}}
	if err := s.ConnectLive(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	out := make(chan sendResult, 1)
	go func() {
		if err := s.WaitForPeer(10 * time.Second); err != nil {
			out <- sendResult{err: err}
			return
		}
		start := time.Now()
		err := s.SendBatch([]string{path}, nil)
		out <- sendResult{err, time.Since(start)}
	}()
	return s, out
}

func randomFile(t *testing.T, size int) (string, []byte) {
	t.Helper()
	content := make([]byte, size)
	rand.Read(content)
	path := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return path, content
}

// The receiver vanished: the relay reports it and the direct connection takes
// no more data. The sender reports it after the grace instead of filling its
// buffer until the connection times out.
func TestSenderReportsAReceiverThatLeft(t *testing.T) {
	defer transfer.SetPeerLeftGraceForTest(400 * time.Millisecond)()
	wsURL, _ := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	path, _ := randomFile(t, 20<<20) // more than the send buffer holds

	_, result := startSender(t, wsURL, key, path)
	h := dialHandReceiver(t, wsURL, key)
	// Take a little, then stop reading and drop the websocket: what a killed
	// receiver looks like from the sending side.
	for i := 0; i < 4; i++ {
		<-h.peer.Messages()
	}
	left := time.Now()
	h.conn.Close()

	select {
	case res := <-result:
		if !errors.Is(res.err, transfer.ErrReceiverLeft) {
			t.Fatalf("send error = %v, want ErrReceiverLeft", res.err)
		}
		// Far below the 30 s the connection itself takes to report it; the
		// bound is wide because the machine may be busy.
		if d := time.Since(left); d > 12*time.Second {
			t.Fatalf("reported %s after the receiver left", d)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("sender still sending 20 s after the receiver left")
	}
}

// The receiver's websocket drops but the receiver is alive and reading: the
// relay's close is only a hint and the transfer completes.
func TestSenderKeepsSendingAfterTheReceiverLeftHint(t *testing.T) {
	// A long grace: this test is about data that keeps moving after the
	// hint, and a busy machine must not turn a pause into a timeout.
	defer transfer.SetPeerLeftGraceForTest(5 * time.Second)()
	wsURL, _ := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	path, content := randomFile(t, 24<<20)

	_, result := startSender(t, wsURL, key, path)
	h := dialHandReceiver(t, wsURL, key)
	h.conn.Close()

	var got bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		for data := range h.peer.Messages() {
			plain, err := crypto.Decrypt(data, key)
			if err != nil {
				return
			}
			msg, err := transfer.DecodeMessage(plain)
			if err != nil {
				return
			}
			switch msg.Type {
			case transfer.MsgTypeChunk:
				got.Write(msg.Payload)
			case transfer.MsgTypeSessionEnd:
				return
			}
		}
	}()
	select {
	case res := <-result:
		if res.err != nil {
			t.Fatalf("send: %v", res.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("sender did not finish")
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the end of the session did not reach the receiving side")
	}
	if !bytes.Equal(got.Bytes(), content) {
		t.Fatalf("content differs: %d bytes, want %d", got.Len(), len(content))
	}
}

// The relay goes away in the middle of a direct transfer. That is not the
// other side leaving: both ends finish.
func TestDirectTransferSurvivesTheRelayGoingAway(t *testing.T) {
	defer transfer.SetPeerLeftGraceForTest(200 * time.Millisecond)()
	wsURL, srv := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	dest := t.TempDir()
	content := make([]byte, 6*transfer.ChunkSize)
	rand.Read(content)

	h := dialHandSender(t, wsURL, key)
	result := startReceiver(t, wsURL, key, dest)
	h.result = result
	h.negotiate()
	meta, _ := transfer.NewMetadataMessage("doc.bin", int64(len(content)), 6)
	h.send(meta)
	h.send(transfer.NewChunkMessage(content[:transfer.ChunkSize]))

	srv.CloseClientConnections()       // no close frame: an abnormal end of both sockets
	time.Sleep(300 * time.Millisecond) // longer than the grace
	for off := transfer.ChunkSize; off < len(content); off += transfer.ChunkSize {
		h.send(transfer.NewChunkMessage(content[off : off+transfer.ChunkSize]))
		time.Sleep(50 * time.Millisecond)
	}
	h.send(transfer.NewCompleteMessage())
	h.send(transfer.NewSessionEndMessage())

	select {
	case res := <-result:
		if res.err != nil {
			t.Fatalf("receive: %v", res.err)
		}
		got, _ := os.ReadFile(res.path)
		if !bytes.Equal(got, content) {
			t.Fatal("content differs")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("receiver did not finish")
	}
}

// A receiver that has everything closes its connections at once, so the relay
// reports it as gone while the sender may still hold bytes that were never
// acknowledged. After SessionEnd was written that is a finished transfer, not
// a receiver that left.
func TestSenderReportsSuccessWhenTheReceiverFinishesAndCloses(t *testing.T) {
	wsURL, _ := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	for _, size := range []int{2000, 300_000, 1 << 20, 1 << 20, 1 << 20, 3 << 20} {
		path, content := randomFile(t, size)
		dest := t.TempDir()

		s := transfer.NewSender(wsURL, leftToken, key)
		s.P2POptions = transfer.P2POptions{STUN: []string{}}
		if err := s.ConnectLive(); err != nil {
			t.Fatal(err)
		}
		waitInRoom(t, wsURL)
		result := startReceiver(t, wsURL, key, dest)
		if err := s.WaitForPeer(10 * time.Second); err != nil {
			t.Fatal(err)
		}
		sendErr := s.SendFiles([]string{path}, nil)
		transportWasDirect := sendErr == nil || !strings.Contains(sendErr.Error(), "relay")
		s.Close()
		res := <-result
		if res.err != nil {
			t.Fatalf("%d bytes: receive: %v", size, res.err)
		}
		if got, _ := os.ReadFile(res.path); !bytes.Equal(got, content) {
			t.Fatalf("%d bytes: content differs", size)
		}
		if sendErr != nil {
			t.Fatalf("%d bytes: the receiver has the whole file, the sender reported: %v (direct: %v)", size, sendErr, transportWasDirect)
		}
	}
}

// The receiver closes the direct connection in the middle of a file (it could
// not write, or it was interrupted) before the relay has reported anything.
// The sender names the receiver instead of printing the transport's error.
func TestSenderNamesTheReceiverWhenTheDirectConnectionCloses(t *testing.T) {
	wsURL, _ := startRealRelay(t)
	key, _ := crypto.GenerateKey()
	path, _ := randomFile(t, 20<<20)

	_, result := startSender(t, wsURL, key, path)
	h := dialHandReceiver(t, wsURL, key)
	for i := 0; i < 4; i++ {
		<-h.peer.Messages()
	}
	h.peer.Close() // the websocket stays open

	select {
	case res := <-result:
		if !errors.Is(res.err, transfer.ErrReceiverLeft) {
			t.Fatalf("send error = %v, want ErrReceiverLeft", res.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("sender still sending 20 s after the receiver closed the connection")
	}
}
