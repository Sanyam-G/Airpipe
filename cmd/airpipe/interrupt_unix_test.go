//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/relay"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/gorilla/websocket"
)

// With AIRPIPE_TEST_RUN_MAIN set the test binary is the CLI, so a test can
// start it as a real process and send it a signal.
func TestMain(m *testing.M) {
	if os.Getenv("AIRPIPE_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// lockedBuffer collects a child's output while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type cliProcess struct {
	cmd    *exec.Cmd
	out    *lockedBuffer
	tmpDir string
	exited chan error
}

func startCLI(t *testing.T, relayURL string, args ...string) *cliProcess {
	t.Helper()
	p := &cliProcess{out: &lockedBuffer{}, tmpDir: t.TempDir(), exited: make(chan error, 1)}
	p.cmd = exec.Command(os.Args[0], append([]string{"--relay", relayURL}, args...)...)
	p.cmd.Env = append(os.Environ(), "AIRPIPE_TEST_RUN_MAIN=1", "TMPDIR="+p.tmpDir, "AIRPIPE_RELAY=")
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.exited <- p.cmd.Wait() }()
	t.Cleanup(func() { p.cmd.Process.Kill() })
	return p
}

func (p *cliProcess) waitForOutput(t *testing.T, text string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !strings.Contains(p.out.String(), text) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the output:\n%s", text, p.out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// interruptAndWait sends SIGINT and returns the exit status and how long the
// process took to end.
func (p *cliProcess) interruptAndWait(t *testing.T) (int, time.Duration) {
	t.Helper()
	start := time.Now()
	if err := p.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(15 * time.Second):
		t.Fatalf("still running 15 s after SIGINT:\n%s", p.out.String())
	}
	return p.cmd.ProcessState.ExitCode(), time.Since(start)
}

func startRelay(t *testing.T) *httptest.Server {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := relay.New(context.Background(), relay.Config{
		AllowAnyOrigin: true, RateLimitPerMin: 10000, MaxUploadBytes: 500 << 20, MaxStoreBytes: 2048 << 20, FileExpiry: 10 * time.Minute,
	}, log, "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(func() { srv.Close(); s.Shutdown() })
	return srv
}

func filesIn(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// A sender that zipped a folder and is waiting for its receiver removes the
// temporary zip when it is interrupted.
func TestSIGINTRemovesTheTempZip(t *testing.T) {
	srv := startRelay(t)
	folder := filepath.Join(t.TempDir(), "photos")
	os.MkdirAll(folder, 0o755)
	for _, name := range []string{"a.bin", "b.bin"} {
		os.WriteFile(filepath.Join(folder, name), bytes.Repeat([]byte(name), 100000), 0o644)
	}
	p := startCLI(t, srv.URL, "send", "--mode", "p2p", folder)
	p.waitForOutput(t, "Waiting for receiver")
	if got := filesIn(t, p.tmpDir); len(got) != 1 || !strings.HasSuffix(got[0], ".zip") {
		t.Fatalf("temp folder while waiting: %v", got)
	}
	code, took := p.interruptAndWait(t)
	if code != exitInterrupted {
		t.Fatalf("exit status %d, want %d\n%s", code, exitInterrupted, p.out.String())
	}
	if took > 3*time.Second {
		t.Fatalf("took %s to stop", took)
	}
	if got := filesIn(t, p.tmpDir); len(got) != 0 {
		t.Fatalf("left in the temp folder: %v", got)
	}
	if out := p.out.String(); !strings.Contains(out, "Interrupted.") || strings.Contains(out, "Error:") {
		t.Fatalf("output:\n%s", out)
	}
}

// A receiver interrupted in the middle of a file leaves nothing in the
// destination, and the sender gets the relay's close within two seconds.
func TestSIGINTRemovesThePartialFile(t *testing.T) {
	srv := startRelay(t)
	const phrase = "DUSK PINE ECHO GUST 42"
	secrets := passphrase.Derive(phrase)
	key := secrets.Key[:]

	// The sending side, played by the test: it stops after three chunks.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/" + secrets.Token
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	write := func(m transfer.Message) {
		sealed, err := crypto.Encrypt(transfer.EncodeMessage(m), key)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteMessage(websocket.BinaryMessage, sealed); err != nil {
			t.Fatal(err)
		}
	}

	dest := t.TempDir()
	p := startCLI(t, srv.URL, append([]string{"download"}, append(strings.Fields(phrase), dest)...)...)

	// Wait for the receiver's PeerJoin, then decline the direct path and
	// start a 10 MiB file.
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	if _, _, err := conn.ReadMessage(); err != nil {
		t.Fatalf("no peer-join from the receiver: %v\n%s", err, p.out.String())
	}
	write(transfer.NewP2PFailMessage("test"))
	meta, err := transfer.NewMetadataMessage("big.bin", 10<<20, 160)
	if err != nil {
		t.Fatal(err)
	}
	write(meta)
	for i := 0; i < 3; i++ {
		write(transfer.NewChunkMessage(make([]byte, transfer.ChunkSize)))
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if info, err := os.Stat(filepath.Join(dest, "big.bin.part")); err == nil && info.Size() >= 3*transfer.ChunkSize {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no partial file; destination holds %v\n%s", filesIn(t, dest), p.out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	code, took := p.interruptAndWait(t)
	if code != exitInterrupted {
		t.Fatalf("exit status %d, want %d\n%s", code, exitInterrupted, p.out.String())
	}
	if took > 3*time.Second {
		t.Fatalf("took %s to stop", took)
	}
	if got := filesIn(t, dest); len(got) != 0 {
		t.Fatalf("left in the destination: %v", got)
	}
	// The relay tells the sending side.
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var closeErr *websocket.CloseError
		if !errors.As(err, &closeErr) || closeErr.Text != "peer disconnected" {
			t.Fatalf("sending side was not told within 2 s: %v", err)
		}
		break
	}
}

func TestRunInterruptible(t *testing.T) {
	// A command that finishes is not interrupted.
	if interrupted, err := runInterruptible(func(context.Context) error { return nil }); interrupted || err != nil {
		t.Fatalf("finished command: %v %v", interrupted, err)
	}
	wantErr := errors.New("failed")
	if interrupted, err := runInterruptible(func(context.Context) error { return wantErr }); interrupted || err != wantErr {
		t.Fatalf("failed command: %v %v", interrupted, err)
	}
	// SIGTERM cancels the context; the command's cleanup runs before the return.
	cleaned := false
	interrupted, _ := runInterruptible(func(ctx context.Context) error {
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		<-ctx.Done()
		cleaned = true
		return ctx.Err()
	})
	if !interrupted || !cleaned {
		t.Fatalf("interrupted=%v cleaned=%v", interrupted, cleaned)
	}
	// A prompt is abandoned when the context ends.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readLine(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("readLine after cancel: %v", err)
	}
}
