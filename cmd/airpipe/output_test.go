package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var downloadLine = regexp.MustCompile(`(?m)^airpipe download ([A-Z]+ [A-Z]+ [A-Z]+ [A-Z]+ [0-9]{2})$`)

// randomFile writes size random bytes under a new temporary directory.
func randomFile(t *testing.T, name string, size int) (path string, content []byte) {
	t.Helper()
	content = make([]byte, size)
	if _, err := rand.Read(content); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, content
}

// background is one CLI running in the test process while the test goes on.
type background struct {
	out, errw lockedBuffer
	done      chan int
}

func startBackground(t *testing.T, env map[string]string, stdin string, args ...string) *background {
	t.Helper()
	b := &background{done: make(chan int, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { b.done <- run(ctx, args, strings.NewReader(stdin), &b.out, &b.errw, envFrom(env)) }()
	return b
}

// phrase waits for the line a sender prints for its receiver.
func (b *background) phrase(t *testing.T) []string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if m := downloadLine.FindStringSubmatch(b.out.String()); m != nil {
			return strings.Fields(m[1])
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no passphrase line on stdout:\n%s\nstderr:\n%s", b.out.String(), b.errw.String())
	return nil
}

func (b *background) wait(t *testing.T) int {
	t.Helper()
	select {
	case code := <-b.done:
		return code
	case <-time.After(60 * time.Second):
		t.Fatalf("still running after 60 s\nstdout:\n%s\nstderr:\n%s", b.out.String(), b.errw.String())
		return -1
	}
}

func lines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// plainOnly fails when text holds what only a terminal should get.
func plainOnly(t *testing.T, what, text string) {
	t.Helper()
	if strings.ContainsAny(text, "\x1b\r") {
		t.Errorf("%s has escape codes or carriage returns: %q", what, text)
	}
	if strings.ContainsAny(text, "█░╔║") {
		t.Errorf("%s has a bar, a box or a QR code: %q", what, text)
	}
}

// Output that is not a terminal: a mailbox send prints the command and the
// link on stdout, a few plain lines on stderr, and the download prints the
// saved path.
func TestPlainOutputMailbox(t *testing.T) {
	srv := startRelay(t)
	file, content := randomFile(t, "report.bin", 3<<20)

	send := runCLI(t, nil, "", "--relay", srv.URL, "send", file)
	if send.code != exitOK {
		t.Fatalf("send: exit %d\n%s", send.code, send.stderr)
	}
	plainOnly(t, "send stdout", send.stdout)
	plainOnly(t, "send stderr", send.stderr)
	out := lines(send.stdout)
	if len(out) != 2 || !downloadLine.MatchString(out[0]) || !strings.HasPrefix(out[1], srv.URL+"/d/") {
		t.Fatalf("send stdout:\n%s", send.stdout)
	}
	if got := lines(send.stderr); len(got) != 2 || !strings.HasPrefix(got[0], "Uploaded report.bin (") || !strings.Contains(got[1], "keeps it for 10 minutes") {
		t.Fatalf("send stderr:\n%s", send.stderr)
	}

	dest := t.TempDir()
	phrase := strings.Fields(downloadLine.FindStringSubmatch(send.stdout)[1])
	get := runCLI(t, nil, "", append([]string{"--relay", srv.URL, "download"}, append(phrase, dest)...)...)
	if get.code != exitOK {
		t.Fatalf("download: exit %d\n%s", get.code, get.stderr)
	}
	plainOnly(t, "download stdout", get.stdout)
	plainOnly(t, "download stderr", get.stderr)
	want := filepath.Join(dest, "report.bin")
	if get.stdout != want+"\n" {
		t.Fatalf("download stdout %q, want the saved path %q", get.stdout, want)
	}
	if got, _ := os.ReadFile(want); !bytes.Equal(got, content) {
		t.Fatal("the downloaded file differs")
	}

	// --quiet leaves stderr empty and stdout as it was.
	quiet := runCLI(t, nil, "", "--relay", srv.URL, "send", "--quiet", file)
	if quiet.code != exitOK || quiet.stderr != "" || len(lines(quiet.stdout)) != 2 {
		t.Fatalf("--quiet: exit %d, stdout %q, stderr %q", quiet.code, quiet.stdout, quiet.stderr)
	}
}

// A two-file direct send writes one line per step and per file on stderr.
func TestPlainOutputDirect(t *testing.T) {
	for _, tc := range []struct {
		name      string
		flags     []string
		transport []string
	}{
		{"direct", nil, []string{"Trying a direct connection...", "Direct connection"}},
		{"relay", []string{"--no-p2p"}, []string{"through the relay (still end-to-end encrypted)"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startRelay(t)
			env := map[string]string{"AIRPIPE_STUN": "none"}
			a, contentA := randomFile(t, "a.bin", 300<<10)
			b, contentB := randomFile(t, "b.bin", 2<<20)

			args := append([]string{"--relay", srv.URL, "send", "-d"}, tc.flags...)
			sender := startBackground(t, env, "", append(args, a, b)...)
			phrase := sender.phrase(t)
			dest := t.TempDir()
			get := runCLI(t, env, "", append([]string{"--relay", srv.URL, "download"}, append(phrase, dest)...)...)
			if get.code != exitOK {
				t.Fatalf("download: exit %d\n%s", get.code, get.stderr)
			}
			if code := sender.wait(t); code != exitOK {
				t.Fatalf("send: exit %d\n%s", code, sender.errw.String())
			}

			sent := sender.errw.String()
			plainOnly(t, "send stderr", sent)
			got := lines(sent)
			if len(got) > 6 {
				t.Errorf("send wrote %d lines to stderr, want at most 6:\n%s", len(got), sent)
			}
			wantLines := append([]string{"Waiting for the receiver (up to 30 minutes)...", "Receiver joined"}, tc.transport...)
			wantLines = append(wantLines, "Sent a.bin (300.0 KB)", "Sent b.bin (2.0 MB)")
			for _, w := range wantLines {
				if !strings.Contains(sent, w) {
					t.Errorf("send stderr has no %q:\n%s", w, sent)
				}
			}
			for _, w := range tc.transport {
				if !strings.Contains(get.stderr, strings.TrimPrefix(w, "Sending ")) && !strings.Contains(get.stderr, "eceiving through the relay") {
					t.Errorf("download stderr has no %q:\n%s", w, get.stderr)
				}
			}
			plainOnly(t, "download stderr", get.stderr)
			if want := filepath.Join(dest, "a.bin") + "\n" + filepath.Join(dest, "b.bin") + "\n"; get.stdout != want {
				t.Errorf("download stdout %q, want %q", get.stdout, want)
			}
			for name, content := range map[string][]byte{"a.bin": contentA, "b.bin": contentB} {
				if got, _ := os.ReadFile(filepath.Join(dest, name)); !bytes.Equal(got, content) {
					t.Errorf("%s differs", name)
				}
			}
		})
	}
}

func TestColourRules(t *testing.T) {
	env := func(m map[string]string) func(string) string { return envFrom(m) }
	for _, tc := range []struct {
		terminal bool
		env      map[string]string
		want     bool
	}{
		{true, nil, true},
		{false, nil, false},
		{true, map[string]string{"NO_COLOR": "1"}, false},
		{true, map[string]string{"TERM": "dumb"}, false},
		{true, map[string]string{"TERM": "xterm-256color"}, true},
	} {
		if got := wantsColour(tc.terminal, env(tc.env)); got != tc.want {
			t.Errorf("terminal=%v env=%v: colour %v, want %v", tc.terminal, tc.env, got, tc.want)
		}
	}
	// A buffer is not a terminal: no colours, no banner, no bar.
	var out, errw lockedBuffer
	c := newCLI(strings.NewReader(""), &out, &errw, nil)
	c.banner("send")
	c.busy("Working...")
	c.progress("a.bin", true, 10, 100)
	if c.o != (palette{}) || c.e != (palette{}) || errw.String() != "" {
		t.Errorf("decoration on a stream that is not a terminal: %q", errw.String())
	}
}

// fakeClock is a clock a test moves by hand.
type fakeClock struct{ t time.Time }

func (f *fakeClock) now() time.Time          { return f.t }
func (f *fakeClock) advance(d time.Duration) { f.t = f.t.Add(d) }

func TestProgressLine(t *testing.T) {
	var buf bytes.Buffer
	clock := &fakeClock{t: time.Unix(1700000000, 0)}
	bar := newProgressLine(&buf, palette{}, true)
	bar.now = clock.now

	// 100 MiB in 64 KiB steps over two seconds: at most ten redraws a second.
	const total = 100 << 20
	const step = 64 << 10
	steps := total / step
	for i := 1; i < steps; i++ {
		clock.advance(2 * time.Second / time.Duration(steps))
		bar.update("[1/2] a.bin", true, int64(i)*step, total)
	}
	drawn := buf.String()
	if redraws := strings.Count(drawn, "\r  ["); redraws < 15 || redraws > 21 {
		t.Errorf("%d redraws in two seconds, want about 20", redraws)
	}
	if got := strings.Count(drawn, "[1/2] a.bin\n"); got != 1 {
		t.Errorf("the label was printed %d times, want once", got)
	}
	last := drawn[strings.LastIndex(drawn, "\r")+1:]
	for _, want := range []string{"MB/s", "0:00 left", "%", "/100.0 MB"} {
		if !strings.Contains(last, want) {
			t.Errorf("the bar %q has no %q", last, want)
		}
	}
	if width := len([]rune(strings.TrimRight(last, " "))); width > 78 {
		t.Errorf("the bar is %d columns wide", width)
	}

	// The last byte clears the line and leaves the cursor in column one.
	before := buf.Len()
	bar.update("[1/2] a.bin", true, total, total)
	cleared := buf.String()[before:]
	if !strings.HasPrefix(cleared, "\r ") || !strings.HasSuffix(cleared, "\r") || strings.ContainsAny(cleared, "[█░") {
		t.Errorf("the finished bar was not cleared: %q", cleared)
	}
	if bar.width != 0 {
		t.Errorf("width after clear: %d", bar.width)
	}

	// The next file gets its own label and starts its rate again.
	before = buf.Len()
	clock.advance(time.Second)
	bar.update("[2/2] b.bin", true, step, total)
	second := buf.String()[before:]
	if !strings.HasPrefix(second, "  [2/2] b.bin\n") || !strings.Contains(second, "  0%") {
		t.Errorf("second file: %q", second)
	}

	// A file that needs one call draws nothing but its label.
	buf.Reset()
	bar = newProgressLine(&buf, palette{}, true)
	bar.update("tiny.txt", true, 10, 10)
	if buf.String() != "  tiny.txt\n" {
		t.Errorf("tiny file: %q", buf.String())
	}

	// Not a terminal: nothing at all.
	buf.Reset()
	off := newProgressLine(&buf, palette{}, false)
	off.update("a.bin", true, 1, 2)
	off.update("a.bin", true, 2, 2)
	off.clear()
	if buf.Len() != 0 {
		t.Errorf("a disabled bar wrote %q", buf.String())
	}

	for d, want := range map[time.Duration]string{
		0: "0:00", 59 * time.Second: "0:59", 61 * time.Second: "1:01", 3725 * time.Second: "1:02:05", -time.Second: "0:00",
	} {
		if got := fmtClock(d); got != want {
			t.Errorf("fmtClock(%s) = %q, want %q", d, got, want)
		}
	}
}
