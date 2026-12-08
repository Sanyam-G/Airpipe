// Package harness runs the airpipe and relay binaries as processes for the
// tests under test/. Everything listens on 127.0.0.1 and every file is
// random data in the test's temporary directory.
package harness

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// ModuleRoot is the repository root, found from this file's location.
func ModuleRoot(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the harness source file")
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(file)))
}

// Build compiles ./cmd/<name> of the working tree into dir and returns the
// path of the binary.
func Build(t testing.TB, dir, name string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, "./cmd/"+name)
	cmd.Dir = ModuleRoot(t)
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/%s: %v\n%s", name, err, msg)
	}
	return out
}

// freePort returns a TCP port on 127.0.0.1 that was free a moment ago.
func freePort(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

// StartRelay runs a relay binary on a free port of 127.0.0.1 and returns its
// address once /health answers. Both ways of naming the address are set:
// AIRPIPE_LISTEN for relays that read it, PORT for the ones before it. The
// process is stopped when the test ends.
func StartRelay(t testing.TB, bin string, env ...string) string {
	t.Helper()
	port := freePort(t)
	var log safeBuffer
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("AIRPIPE_LISTEN=127.0.0.1:%d", port),
		fmt.Sprintf("PORT=%d", port),
		"AIRPIPE_LOG_FORMAT=text",
		"AIRPIPE_RATE_LIMIT_PER_MIN=6000",
		"TMPDIR="+t.TempDir(),
	)
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", bin, err)
	}
	exited := make(chan struct{})
	go func() { cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-exited
		}
	})

	url := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return url
			}
		}
		select {
		case <-exited:
			t.Fatalf("the relay %s exited:\n%s", bin, log.String())
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatalf("the relay %s did not answer /health:\n%s", bin, log.String())
	return ""
}

// Health returns what a relay reports on /health.
func Health(t testing.TB, relayURL string) map[string]any {
	t.Helper()
	resp, err := http.Get(relayURL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var h map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil {
		t.Fatal(err)
	}
	return h
}

// RandomFile writes size random bytes to dir/name and returns the path.
func RandomFile(t testing.TB, dir, name string, size int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := io.CopyN(f, rand.Reader, int64(size)); err != nil {
		t.Fatal(err)
	}
	return path
}

// SHA256 returns the hex digest of a file.
func SHA256(t testing.TB, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// Proc is one CLI process.
type Proc struct {
	Stdout, Stderr safeBuffer
	cmd            *exec.Cmd
	exited         chan struct{}
}

// Start runs bin with args. stdin is empty and not a terminal. The process
// is killed when the test ends, if it is still there.
func Start(t testing.TB, bin string, env []string, args ...string) *Proc {
	t.Helper()
	p := &Proc{exited: make(chan struct{})}
	p.cmd = exec.Command(bin, args...)
	p.cmd.Env = append(append(os.Environ(), "AIRPIPE_RELAY=", "TMPDIR="+t.TempDir()), env...)
	p.cmd.Stdout, p.cmd.Stderr = &p.Stdout, &p.Stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", bin, err)
	}
	go func() { p.cmd.Wait(); close(p.exited) }()
	t.Cleanup(func() {
		select {
		case <-p.exited:
		default:
			p.cmd.Process.Kill()
			<-p.exited
		}
	})
	return p
}

// Wait returns the exit status, or fails the test after timeout.
func (p *Proc) Wait(t testing.TB, timeout time.Duration) int {
	t.Helper()
	select {
	case <-p.exited:
		return p.cmd.ProcessState.ExitCode()
	case <-time.After(timeout):
		t.Fatalf("%s still running after %s\nstdout:\n%s\nstderr:\n%s", filepath.Base(p.cmd.Path), timeout, p.Stdout.String(), p.Stderr.String())
		return -1
	}
}

// Run starts a process and waits for it.
func Run(t testing.TB, bin string, env []string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	p := Start(t, bin, env, args...)
	code = p.Wait(t, 2*time.Minute)
	return code, p.Stdout.String(), p.Stderr.String()
}

var (
	phraseLine = regexp.MustCompile(`airpipe download ([A-Z]+ [A-Z]+ [A-Z]+ [A-Z]+ [0-9]{2})`)
	ansi       = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

// Phrase waits for the passphrase a sender prints, as separate words.
func (p *Proc) Phrase(t testing.TB) []string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if m := phraseLine.FindStringSubmatch(ansi.ReplaceAllString(p.Stdout.String(), "")); m != nil {
			return strings.Fields(m[1])
		}
		select {
		case <-p.exited:
			if m := phraseLine.FindStringSubmatch(ansi.ReplaceAllString(p.Stdout.String(), "")); m != nil {
				return strings.Fields(m[1])
			}
			t.Fatalf("the sender exited without a passphrase\nstdout:\n%s\nstderr:\n%s", p.Stdout.String(), p.Stderr.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatalf("no passphrase after 30 s\nstdout:\n%s\nstderr:\n%s", p.Stdout.String(), p.Stderr.String())
	return nil
}

// Transport reads from a sender's stderr which path a live transfer took:
// "p2p", "ws" (through the relay) or "" when it does not say. Both the
// sentences of current builds and the "transport:" lines of v5.1.0 are read.
func Transport(stderr string) string {
	sc := bufio.NewScanner(strings.NewReader(ansi.ReplaceAllString(stderr, "")))
	for sc.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(sc.Text()), "✓"))
		switch {
		case line == "Direct connection", strings.HasPrefix(line, "transport: p2p"):
			return "p2p"
		case strings.Contains(line, "through the relay"), strings.HasPrefix(line, "transport: ws"):
			return "ws"
		}
	}
	return ""
}

// Transfer is one file sent by one binary and fetched by another.
type Transfer struct {
	RelayURL    string
	SenderBin   string
	ReceiverBin string
	// Mode is "p2p" or "mailbox", given to the sender as --mode.
	Mode string
	// SenderFlags and ReceiverFlags go after the command name.
	SenderFlags   []string
	ReceiverFlags []string
	Env           []string
	// Files are sent in one command.
	Files []string
	// WantTransport, when set, is the path a live transfer must take.
	WantTransport string
}

// Do runs the transfer and returns the directory the receiver saved into.
// It fails the test when a side exits non-zero or the transport differs;
// comparing the files is left to the caller.
func (x Transfer) Do(t testing.TB) (destDir string) {
	t.Helper()
	destDir = t.TempDir()
	base := []string{"--relay", x.RelayURL}
	sendArgs := append(append(append(base, "send"), x.SenderFlags...), "--mode", x.Mode)
	sendArgs = append(sendArgs, x.Files...)
	sender := Start(t, x.SenderBin, x.Env, sendArgs...)
	phrase := sender.Phrase(t)
	if x.Mode == "mailbox" {
		if code := sender.Wait(t, 2*time.Minute); code != 0 {
			t.Fatalf("send exited %d\n%s", code, sender.Stderr.String())
		}
	} else {
		// A v5.1.0 sender prints the passphrase before it opens its room.
		waitForRoom(t, x.RelayURL, sender)
	}
	recvArgs := append(append(append(base, "download"), x.ReceiverFlags...), phrase...)
	recvArgs = append(recvArgs, destDir)
	code, _, recvErr := Run(t, x.ReceiverBin, x.Env, recvArgs...)
	if code != 0 {
		t.Fatalf("download exited %d\n%s\nsender stderr:\n%s", code, recvErr, sender.Stderr.String())
	}
	if x.Mode != "mailbox" {
		if code := sender.Wait(t, 2*time.Minute); code != 0 {
			t.Fatalf("send exited %d\n%s", code, sender.Stderr.String())
		}
		if got := Transport(sender.Stderr.String()); x.WantTransport != "" && got != x.WantTransport {
			t.Fatalf("the transfer went over %q, want %q\nsender stderr:\n%s", got, x.WantTransport, sender.Stderr.String())
		}
	}
	return destDir
}

// waitForRoom gives a live sender time to join its room: the passphrase is
// on screen slightly before the websocket is open.
func waitForRoom(t testing.TB, relayURL string, sender *Proc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		if strings.Contains(sender.Stdout.String()+sender.Stderr.String(), "Waiting for") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
}

// SameFiles fails the test unless every file in sent has a copy with the
// same name and sha256 in destDir.
func SameFiles(t testing.TB, destDir string, sent ...string) {
	t.Helper()
	for _, src := range sent {
		got := filepath.Join(destDir, filepath.Base(src))
		if _, err := os.Stat(got); err != nil {
			entries, _ := os.ReadDir(destDir)
			var names []string
			for _, e := range entries {
				names = append(names, e.Name())
			}
			t.Fatalf("%s did not arrive; the directory holds %q", filepath.Base(src), names)
		}
		if a, b := SHA256(t, src), SHA256(t, got); a != b {
			t.Fatalf("%s arrived with sha256 %s, sent %s", filepath.Base(src), b, a)
		}
	}
}
