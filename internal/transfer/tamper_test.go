package transfer_test

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/gorilla/websocket"
)

// startTamperRelay pairs two clients like the real relay, but passes every
// full-size frame (a sealed 64 KiB chunk) through mutate, which returns the
// frames to forward in its place. The relay cannot read frames; it can only
// drop, repeat or reorder them.
func startTamperRelay(t *testing.T, mutate func(chunkIndex int, frame []byte) [][]byte) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	var clients []*websocket.Conn
	chunkIndex := 0
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		mu.Lock()
		clients = append(clients, conn)
		mu.Unlock()
		for {
			mt, frame, err := conn.ReadMessage()
			mu.Lock()
			var others []*websocket.Conn
			for _, c := range clients {
				if c != conn {
					others = append(others, c)
				}
			}
			if err != nil {
				mu.Unlock()
				for _, c := range others {
					c.Close()
				}
				return
			}
			out := [][]byte{frame}
			if len(frame) >= transfer.ChunkSize {
				out = mutate(chunkIndex, frame)
				chunkIndex++
			}
			for _, c := range others {
				for _, f := range out {
					c.WriteMessage(mt, f)
				}
			}
			mu.Unlock()
		}
	}))
}

// A relay on the relay path that drops, repeats or cuts off chunk frames must
// not get a file saved. Swapping two chunks of equal size is not detected yet:
// see docs/design/transfer-integrity.md.
func TestTamperingRelay(t *testing.T) {
	const chunks = 5
	content := make([]byte, chunks*transfer.ChunkSize)
	if _, err := rand.Read(content); err != nil {
		t.Fatal(err)
	}

	var held []byte
	cases := []struct {
		name      string
		mutate    func(i int, f []byte) [][]byte
		wantSaved bool
		wantEqual bool
	}{
		{"untouched", func(i int, f []byte) [][]byte { return [][]byte{f} }, true, true},
		{"drop", func(i int, f []byte) [][]byte {
			if i == 2 {
				return nil
			}
			return [][]byte{f}
		}, false, false},
		{"repeat", func(i int, f []byte) [][]byte {
			if i == 2 {
				return [][]byte{f, f}
			}
			return [][]byte{f}
		}, false, false},
		{"truncate", func(i int, f []byte) [][]byte {
			if i >= 1 {
				return nil
			}
			return [][]byte{f}
		}, false, false},
		// Known gap: same byte count, wrong order, still saved.
		{"swap", func(i int, f []byte) [][]byte {
			switch i {
			case 1:
				held = append([]byte(nil), f...)
				return nil
			case 2:
				return [][]byte{f, held}
			}
			return [][]byte{f}
		}, true, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			relay := startTamperRelay(t, c.mutate)
			defer relay.Close()
			relayURL := "ws" + strings.TrimPrefix(relay.URL, "http")
			key, err := crypto.GenerateKey()
			if err != nil {
				t.Fatal(err)
			}
			src := filepath.Join(t.TempDir(), "payload.bin")
			if err := os.WriteFile(src, content, 0o644); err != nil {
				t.Fatal(err)
			}
			destDir := t.TempDir()

			sender := transfer.NewSender(relayURL, "tamper-"+c.name, key)
			sender.NoP2P = true // frames must cross the relay
			if err := sender.ConnectLive(); err != nil {
				t.Fatal(err)
			}
			defer sender.Close()

			type result struct {
				path string
				err  error
			}
			done := make(chan result, 1)
			go func() {
				r := transfer.NewReceiver(relayURL, "tamper-"+c.name, key)
				if err := r.ConnectLive(); err != nil {
					done <- result{err: err}
					return
				}
				defer r.Close()
				path, err := r.ReceiveFile(destDir, nil)
				done <- result{path, err}
			}()

			if err := sender.WaitForPeer(10 * time.Second); err != nil {
				t.Fatal(err)
			}
			// The sender has no acknowledgement yet, so its result says nothing here.
			_ = sender.SendFiles([]string{src}, nil)

			var res result
			select {
			case res = <-done:
			case <-time.After(20 * time.Second):
				t.Fatal("receiver did not finish")
			}
			entries, _ := os.ReadDir(destDir)
			if !c.wantSaved {
				if res.err == nil {
					t.Fatalf("receiver reported success for a %s relay", c.name)
				}
				if len(entries) != 0 {
					t.Fatalf("destination holds %d entries after a failed transfer", len(entries))
				}
				return
			}
			if res.err != nil {
				t.Fatalf("receive: %v", res.err)
			}
			got, err := os.ReadFile(res.path)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(got, content) != c.wantEqual {
				t.Fatalf("content equal = %v, want %v", !c.wantEqual, c.wantEqual)
			}
			if !c.wantEqual {
				t.Logf("known gap: a %s relay still gets %d bytes saved under %s", c.name, len(got), filepath.Base(res.path))
			}
		})
	}
}
