package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/relay"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/gorilla/websocket"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files under testdata/")

// golden compares got with testdata/<name>.golden.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./cmd/airpipe -update to write it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s\n--- got ---\n%s\n--- want ---\n%s", name, path, got, want)
	}
}

func TestHelpGolden(t *testing.T) {
	for name, forms := range map[string][][]string{
		"help":          {{"--help"}, {"-h"}, {"help"}, {"--relay", "http://r.example", "--help"}},
		"help-send":     {{"help", "send"}, {"send", "--help"}, {"send", "-h"}, {"send", "x", "--help"}},
		"help-download": {{"help", "download"}, {"download", "--help"}},
		"help-receive":  {{"help", "receive"}, {"receive", "-h"}},
		"help-update":   {{"help", "update"}, {"update", "--help"}},
		"help-version":  {{"help", "version"}},
		"help-help":     {{"help", "help"}},
	} {
		for _, args := range forms {
			r := runCLI(t, nil, "", args...)
			if r.code != exitOK || r.stderr != "" {
				t.Errorf("airpipe %s: exit %d, stderr %q", strings.Join(args, " "), r.code, r.stderr)
			}
			golden(t, name, r.stdout)
		}
	}
}

func TestHelpHasNoStyleMarksOrLongLines(t *testing.T) {
	for topic, text := range helpTopics {
		plain := testCLI(nil).render(palette{}, text)
		if strings.Contains(plain, "{") {
			t.Errorf("help %q keeps a style mark", topic)
		}
		for _, line := range strings.Split(plain, "\n") {
			if len([]rune(line)) > 80 {
				t.Errorf("help %q has a line over 80 columns: %q", topic, line)
			}
		}
		styled := testCLI(nil).render(ansiPalette, text)
		if !strings.Contains(styled, "\033[1m") {
			t.Errorf("help %q has no bold text on a terminal", topic)
		}
	}
}

func TestUsageErrorsGolden(t *testing.T) {
	file := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  map[string]string
		args []string
	}{
		{"no-command", nil, nil},
		{"unknown-command", nil, []string{"sned", "x"}},
		{"unknown-flag", nil, []string{"--frob", "send", "x"}},
		{"help-unknown-topic", nil, []string{"help", "frob"}},
		{"send-no-files", nil, []string{"send"}},
		{"send-unknown-flag", nil, []string{"send", "--frob", file}},
		{"send-flag-without-value", nil, []string{"send", file, "--relay"}},
		{"send-bad-mode", nil, []string{"send", "--mode", "carrier", file}},
		{"send-two-modes", nil, []string{"send", "-d", "-m", file}},
		{"send-stay-open-mailbox", nil, []string{"send", "--stay-open", "-m", file}},
		{"send-missing-file", nil, []string{"send", "-m", "no-such-file.bin"}},
		{"send-bad-env-mode", map[string]string{"AIRPIPE_MODE": "pigeon"}, []string{"send", file}},
		{"send-bad-stun", map[string]string{"AIRPIPE_STUN": "turn:relay.example:3478"}, []string{"send", "-d", file}},
		{"bad-relay-address", nil, []string{"--relay", "relay.example", "send", "-d", file}},
		{"download-no-passphrase", nil, []string{"download"}},
		{"receive-two-dirs", nil, []string{"receive", "a", "b"}},
		{"update-argument", nil, []string{"update", "now"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runCLI(t, tc.env, "", tc.args...)
			if r.code != exitUsage {
				t.Errorf("exit %d, want %d", r.code, exitUsage)
			}
			if r.stdout != "" {
				t.Errorf("stdout: %q", r.stdout)
			}
			golden(t, "usage-"+tc.name, strings.ReplaceAll(r.stderr, file, "<file>"))
		})
	}
}

// fakeHealth answers /health like a relay with the given protocol version
// and upload limit.
func fakeHealth(t *testing.T, status, protocol int, maxUpload int64) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			http.Error(w, "nothing here", status)
			return
		}
		fmt.Fprintf(w, `{"version":"vX","protocol_version":%d,"max_upload_bytes":%d,"expiry_seconds":600}`, protocol, maxUpload)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestExitCodes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(file, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	current := int(transfer.ProtocolVersion)
	shortWait := startRelayWith(t, func(c *relay.Config) { c.MaxWait = time.Second })

	for _, tc := range []struct {
		name  string
		args  []string
		code  int
		wants string // part of the sentence on stderr
	}{
		{"version", []string{"version"}, exitOK, ""},
		{"usage", []string{"send"}, exitUsage, "name at least one file"},
		{"nobody-joined", []string{"--relay", shortWait.URL, "send", "-d", file}, exitNotFound, "Nobody joined within 1 second."},
		{"relay-unreachable", []string{"--relay", closedURL, "send", "-m", file}, exitRelay, "Could not reach the relay at " + closedURL},
		{"relay-not-a-relay", []string{"--relay", fakeHealth(t, 404, 0, 0), "send", "-m", file}, exitRelay, "not as an AirPipe relay"},
		{"relay-older", []string{"--relay", fakeHealth(t, 200, current-1, 1<<20), "download", "A", "B", "C", "D", "42"}, exitRelay, "runs an older AirPipe"},
		{"relay-newer", []string{"--relay", fakeHealth(t, 200, current+1, 1<<20), "receive"}, exitRelay, "airpipe update"},
		{"too-large", []string{"--relay", fakeHealth(t, 200, current, 2048), "send", "-m", file}, exitTooLarge, "this relay stores up to"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := runCLI(t, map[string]string{"AIRPIPE_STUN": "none"}, "", tc.args...)
			if r.code != tc.code {
				t.Errorf("exit %d, want %d\nstderr: %s", r.code, tc.code, r.stderr)
			}
			if !strings.Contains(r.stderr, tc.wants) {
				t.Errorf("stderr has no %q:\n%s", tc.wants, r.stderr)
			}
			if strings.Contains(r.stderr, "\033") {
				t.Errorf("escape codes on a stream that is not a terminal: %q", r.stderr)
			}
		})
	}
}

// Every failure has an exit status; the Go error behind it is printed only
// with --verbose.
func TestExitCodeForEachKindOfError(t *testing.T) {
	cause := errors.New("dial tcp 192.0.2.1:443: i/o timeout")
	for _, tc := range []struct {
		err  error
		code int
	}{
		{usagef("send", "x"), exitUsage},
		{nobodyJoined(time.Minute), exitNotFound},
		{notFound(relayInfo{}, nil), exitNotFound},
		{unreachable("https://relay.example", cause), exitRelay},
		{fmt.Errorf("upload: %w", errRelayStalled), exitRelay},
		{uploadRefusal(http.StatusRequestEntityTooLarge, "", relayInfo{}), exitTooLarge},
		{uploadRefusal(http.StatusInsufficientStorage, "", relayInfo{}), exitTooLarge},
		{uploadRefusal(http.StatusTooManyRequests, "", relayInfo{}), exitRelay},
		{uploadRefusal(http.StatusBadGateway, "", relayInfo{}), exitRelay},
		{transfer.ErrReceiverLeft, exitPeerGone},
		{fmt.Errorf("read message: %w", transfer.ErrSenderLeft), exitPeerGone},
		{fmt.Errorf("read message: %w", &websocket.CloseError{Code: websocket.CloseNormalClosure, Text: "peer disconnected"}), exitPeerGone},
		{context.Canceled, exitInterrupted},
		{errors.New("save failed: disk full"), exitError},
	} {
		if got := classify(tc.err).code; got != tc.code {
			t.Errorf("%v: exit %d, want %d", tc.err, got, tc.code)
		}
	}

	var out, errw lockedBuffer
	c := newCLI(strings.NewReader(""), &out, &errw, nil)
	if code := c.report(unreachable("https://relay.example", cause)); code != exitRelay {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(errw.String(), "i/o timeout") {
		t.Errorf("the Go error is shown without --verbose:\n%s", errw.String())
	}
	c.verbose = true
	c.report(unreachable("https://relay.example", cause))
	if !strings.Contains(errw.String(), "Cause: dial tcp 192.0.2.1:443: i/o timeout") {
		t.Errorf("--verbose does not show the cause:\n%s", errw.String())
	}
}

func TestUsageModePromptAsksAgain(t *testing.T) {
	var out lockedBuffer
	c := newCLI(strings.NewReader("7\nmailbox please\n2\n"), &out, &out, nil)
	c.stdinTTY = true
	mode, err := c.resolveMode(context.Background(), "", relayInfo{})
	if err != nil || mode != modeMailbox {
		t.Fatalf("mode %q, %v", mode, err)
	}
	if got := strings.Count(out.String(), "Type 1 for direct or 2 for mailbox."); got != 2 {
		t.Errorf("asked again %d times, want 2:\n%s", got, out.String())
	}
	// Without a terminal nothing is asked and the mode is mailbox.
	c = newCLI(strings.NewReader("1\n"), &out, &out, nil)
	if mode, _ := c.resolveMode(context.Background(), "", relayInfo{}); mode != modeMailbox {
		t.Errorf("mode without a terminal: %q", mode)
	}
	// Flags and AIRPIPE_MODE name the mode without a question.
	for _, tc := range []struct {
		env            map[string]string
		modeFlag       string
		direct, viaBox bool
		want           string
	}{
		{nil, "", true, false, modeP2P},
		{nil, "", false, true, modeMailbox},
		{nil, "p2p", false, false, modeP2P},
		{map[string]string{"AIRPIPE_MODE": "mailbox"}, "", false, false, modeMailbox},
		{map[string]string{"AIRPIPE_MODE": "mailbox"}, "", true, false, modeP2P},
		{nil, "", false, false, ""},
	} {
		got, err := testCLI(tc.env).chosenMode(tc.modeFlag, tc.direct, tc.viaBox)
		if err != nil || got != tc.want {
			t.Errorf("%+v: %q, %v", tc, got, err)
		}
	}
}

func TestUsageStayOpenPaths(t *testing.T) {
	dir := t.TempDir()
	spaced := filepath.Join(dir, "my notes.txt")
	plain := filepath.Join(dir, "a.bin")
	for _, p := range []string{spaced, plain} {
		os.WriteFile(p, []byte("x"), 0o600)
	}
	cases := map[string][]string{
		spaced:                      {spaced},
		`"` + spaced + `" ` + plain: {spaced, plain},
		`'` + spaced + `'`:          {spaced},
	}
	// A backslash before a space escapes it, which a Windows path, made of
	// backslashes, cannot be typed with.
	if runtime.GOOS != "windows" {
		cases[strings.ReplaceAll(spaced, " ", `\ `)+"  "+plain] = []string{spaced, plain}
	}
	for line, want := range cases {
		got, problem := nextSendPaths(line)
		if problem != "" || strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("%q: %q, %q", line, got, problem)
		}
	}
	for _, line := range []string{`"` + plain, filepath.Join(dir, "missing"), dir} {
		if _, problem := nextSendPaths(line); problem == "" {
			t.Errorf("%q was accepted", line)
		}
	}

	// A wrong line is asked again; the end of input finishes the session.
	var errw lockedBuffer
	c := newCLI(strings.NewReader("nope.bin\n"+plain+"\n"), &errw, &errw, nil)
	paths, err := c.readNextSendPaths(context.Background())
	if err != nil || len(paths) != 1 || paths[0] != plain {
		t.Fatalf("paths %q, %v\n%s", paths, err, errw.String())
	}
	if !strings.Contains(errw.String(), "No such file: nope.bin") {
		t.Errorf("no notice for the missing file:\n%s", errw.String())
	}
	if paths, err := c.readNextSendPaths(context.Background()); err != nil || paths != nil {
		t.Fatalf("end of input: %q, %v", paths, err)
	}
}
