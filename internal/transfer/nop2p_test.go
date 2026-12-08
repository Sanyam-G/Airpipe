package transfer_test

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

// runLivePair sends 200 KiB from a live Sender to a live Receiver through the
// test relay and returns the transport the sender ended up on.
func runLivePair(t *testing.T, token string, senderOpts, receiverOpts transfer.P2POptions) string {
	t.Helper()
	relay := startTestRelay(t)
	defer relay.Close()
	relayURL := "ws" + relay.URL[4:]

	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	content := make([]byte, 200<<10)
	if _, err := rand.Read(content); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "payload.bin")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	destDir := t.TempDir()

	sender := transfer.NewSender(relayURL, token, key)
	sender.P2POptions = senderOpts
	if err := sender.ConnectLive(); err != nil {
		t.Fatal(err)
	}
	defer sender.Close()

	var wg sync.WaitGroup
	var recvPath string
	var recvErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := transfer.NewReceiver(relayURL, token, key)
		r.P2POptions = receiverOpts
		if err := r.ConnectLive(); err != nil {
			recvErr = err
			return
		}
		defer r.Close()
		recvPath, recvErr = r.ReceiveFile(destDir, nil)
	}()

	if err := sender.WaitForPeer(10 * time.Second); err != nil {
		sender.Close()
		wg.Wait()
		t.Fatalf("wait for peer: %v (receiver: %q, %v)", err, recvPath, recvErr)
	}
	// SendBatch keeps the transport state readable; SendFiles resets it.
	if err := sender.SendBatch([]string{src}, nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	transport := sender.Transport()
	sender.Close()
	wg.Wait()
	if recvErr != nil {
		t.Fatalf("receive: %v", recvErr)
	}
	got, err := os.ReadFile(recvPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("content mismatch: got %d bytes, want %d", len(got), len(content))
	}
	return transport
}

func TestNoP2P_SenderUsesRelayPathAtOnce(t *testing.T) {
	start := time.Now()
	transport := runLivePair(t, "nop2p-sender-0001", transfer.P2POptions{NoP2P: true}, transfer.P2POptions{})
	if transport != "ws" {
		t.Fatalf("transport = %q, want ws", transport)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s; the relay path must not wait for a negotiation timeout", d)
	}
}

func TestNoP2P_ReceiverDeclinesOffer(t *testing.T) {
	start := time.Now()
	transport := runLivePair(t, "nop2p-recv-00001", transfer.P2POptions{}, transfer.P2POptions{NoP2P: true})
	if transport != "ws" {
		t.Fatalf("transport = %q, want ws", transport)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s; the sender must switch as soon as P2PFail arrives", d)
	}
}

func TestNoP2P_BothSides(t *testing.T) {
	if transport := runLivePair(t, "nop2p-both-00001", transfer.P2POptions{NoP2P: true}, transfer.P2POptions{NoP2P: true}); transport != "ws" {
		t.Fatalf("transport = %q, want ws", transport)
	}
}

// Without any STUN server two peers on one host still pair over host candidates.
func TestP2P_NoSTUNServers(t *testing.T) {
	none := transfer.P2POptions{STUN: []string{}}
	if transport := runLivePair(t, "nostun-p2p-00001", none, none); transport != "p2p" {
		t.Fatalf("transport = %q, want p2p", transport)
	}
}

// A sender whose negotiation timer fires while ICE candidates are still being
// written must not write to the websocket from two goroutines.
func TestSenderTimeoutThenRelayPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		// With the relay running on Windows the receiver's connection sometimes
		// ends in an abnormal close (1006). v5.1.0's own TestWebToCLI fails
		// the same way on Windows (2 of 3 runs, CI run 48109482092); the relay
		// runs on Linux in production. Not yet understood.
		t.Skip("intermittent abnormal close with the relay on Windows")
	}
	for i := 0; i < 5; i++ {
		transport := runLivePair(t, "sender-timeout-01", transfer.P2POptions{NegotiateTimeout: 15 * time.Millisecond}, transfer.P2POptions{})
		if transport != "ws" && transport != "p2p" {
			t.Fatalf("transport = %q", transport)
		}
	}
}

// The receiver gets the item's name, not the name of the file it is read
// from: a zipped folder is read from a temporary file.
func TestSendItemsUsesTheItemName(t *testing.T) {
	relay := startTestRelay(t)
	relayURL := "ws" + relay.URL[4:]
	key, _ := crypto.GenerateKey()
	src := filepath.Join(t.TempDir(), "airpipe-123456.zip")
	if err := os.WriteFile(src, []byte("zip bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	destDir := t.TempDir()

	sender := transfer.NewSender(relayURL, "itemname-token", key)
	sender.P2POptions = transfer.P2POptions{NoP2P: true}
	if err := sender.ConnectLive(); err != nil {
		t.Fatal(err)
	}
	defer sender.Close()

	got := make(chan string, 1)
	go func() {
		r := transfer.NewReceiver(relayURL, "itemname-token", key)
		if err := r.ConnectLive(); err != nil {
			got <- "connect: " + err.Error()
			return
		}
		defer r.Close()
		path, err := r.ReceiveFile(destDir, nil)
		if err != nil {
			got <- "receive: " + err.Error()
			return
		}
		got <- filepath.Base(path)
	}()

	if err := sender.WaitForPeer(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := sender.SendItems([]transfer.Item{{Path: src, Name: "photos.zip"}}, nil); err != nil {
		t.Fatalf("send: %v", err)
	}
	select {
	case name := <-got:
		if name != "photos.zip" {
			t.Fatalf("received as %q, want photos.zip", name)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("receiver did not finish")
	}
}
