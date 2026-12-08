package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/relay"
)

// startRelay runs the real relay inside the test process.
func startRelay(t *testing.T) *httptest.Server {
	t.Helper()
	return startRelayWith(t, func(*relay.Config) {})
}

func startRelayWith(t *testing.T, change func(*relay.Config)) *httptest.Server {
	t.Helper()
	cfg := relay.Config{
		AllowAnyOrigin: true, RateLimitPerMin: 10000, MaxUploadBytes: 500 << 20, MaxStoreBytes: 2048 << 20, FileExpiry: 10 * time.Minute,
	}
	change(&cfg)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	s, err := relay.New(context.Background(), cfg, log, "test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(func() { srv.Close(); s.Shutdown() })
	return srv
}

// lockedBuffer collects output while the test reads it.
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

func envFrom(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

// testCLI is a cli that reads nothing and discards what it prints.
func testCLI(env map[string]string) *cli {
	return newCLI(strings.NewReader(""), io.Discard, io.Discard, envFrom(env))
}

// result is what one in-process run of the CLI produced.
type result struct {
	code   int
	stdout string
	stderr string
}

// runCLI runs one command line inside the test process.
func runCLI(t *testing.T, env map[string]string, stdin string, args ...string) result {
	t.Helper()
	var out, errw lockedBuffer
	code := run(context.Background(), args, strings.NewReader(stdin), &out, &errw, envFrom(env))
	return result{code, out.String(), errw.String()}
}

// ansi matches the colour codes; phraseLine finds the passphrase on a ready
// screen.
var (
	ansi       = regexp.MustCompile(`\x1b\[[0-9;]*m`)
	phraseLine = regexp.MustCompile(`airpipe download ([A-Z]+ [A-Z]+ [A-Z]+ [A-Z]+ [0-9]{2})`)
)
