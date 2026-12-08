package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeClock is a clock tests move by hand.
type fakeClock struct {
	base   time.Time
	offset atomic.Int64
}

func newFakeClock() *fakeClock { return &fakeClock{base: time.Now()} }

func (c *fakeClock) Now() time.Time          { return c.base.Add(time.Duration(c.offset.Load())) }
func (c *fakeClock) Advance(d time.Duration) { c.offset.Add(int64(d)) }

func dialRoom(t *testing.T, srvURL, token string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srvURL, "http")+"/ws/"+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// readUntilClosed reads conn (which also answers pings) and returns the
// error that ended the connection.
func readUntilClosed(conn *websocket.Conn) <-chan error {
	done := make(chan error, 1)
	go func() {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				done <- err
				return
			}
		}
	}()
	return done
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func roomActivity(s *Server, token string) (time.Time, bool) {
	s.roomManager.mu.RLock()
	room, ok := s.roomManager.rooms[token]
	s.roomManager.mu.RUnlock()
	if !ok {
		return time.Time{}, false
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	return room.lastActivity, true
}

// A waiting client that answers pings keeps its room past the idle limit and
// loses it at the wait limit, with a close reason that says why.
func TestWaitingClientIsKeptUntilTheWaitLimit(t *testing.T) {
	clock := newFakeClock()
	s := newTestServer(t)
	s.pingInterval = 20 * time.Millisecond
	s.roomManager.now = clock.Now
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	const live, silent = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	liveConn := dialRoom(t, srv.URL, live)
	closed := readUntilClosed(liveConn)
	dialRoom(t, srv.URL, silent) // never read, so it never answers a ping
	waitFor(t, "both rooms", func() bool { return s.roomManager.ActiveRooms() == 2 })

	// Past the old 10-minute idle limit.
	clock.Advance(11 * time.Minute)
	waitFor(t, "a pong to refresh the live room", func() bool {
		at, ok := roomActivity(s, live)
		return ok && !at.Before(clock.Now())
	})
	s.roomManager.sweep()
	if _, ok := roomActivity(s, live); !ok {
		t.Fatal("the room of a client that answers pings was closed at the idle limit")
	}
	if _, ok := roomActivity(s, silent); ok {
		t.Fatal("the room of a client that answers no ping is still open after 11 minutes")
	}
	select {
	case err := <-closed:
		t.Fatalf("live client was disconnected: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if got := s.roomManager.idleTotal.Load(); got != 1 {
		t.Fatalf("idle closes = %d, want 1", got)
	}

	// One second short of the wait limit: still open.
	clock.Advance(19*time.Minute - time.Second)
	waitFor(t, "a pong to refresh the live room", func() bool {
		at, ok := roomActivity(s, live)
		return ok && !at.Before(clock.Now())
	})
	s.roomManager.sweep()
	if _, ok := roomActivity(s, live); !ok {
		t.Fatal("room closed before the wait limit")
	}
	clock.Advance(time.Second)
	s.roomManager.sweep()
	select {
	case err := <-closed:
		ce, ok := err.(*websocket.CloseError)
		if !ok || ce.Code != websocket.CloseNormalClosure || ce.Text != "wait limit reached" {
			t.Fatalf("close error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("room still open at the wait limit")
	}
	waitFor(t, "room removal", func() bool { return s.roomManager.ActiveRooms() == 0 })
	if got := s.roomManager.waitLimitTotal.Load(); got != 1 {
		t.Fatalf("wait limit closes = %d, want 1", got)
	}
}

// A room that had two clients is not subject to the wait limit.
func TestPairedRoomIsNotClosedAtTheWaitLimit(t *testing.T) {
	clock := newFakeClock()
	s := newTestServer(t)
	s.pingInterval = 20 * time.Millisecond
	s.roomManager.now = clock.Now
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	const token = "cccccccccccccccccccccccccccccccc"
	a, b := dialRoom(t, srv.URL, token), dialRoom(t, srv.URL, token)
	aClosed, bClosed := readUntilClosed(a), readUntilClosed(b)
	clock.Advance(45 * time.Minute)
	waitFor(t, "a pong", func() bool {
		at, ok := roomActivity(s, token)
		return ok && !at.Before(clock.Now())
	})
	s.roomManager.sweep()
	select {
	case err := <-aClosed:
		t.Fatalf("paired client closed: %v", err)
	case err := <-bClosed:
		t.Fatalf("paired client closed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	// Frames are relayed and counted.
	if err := a.WriteMessage(websocket.BinaryMessage, []byte("12345")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "relay counters", func() bool { return s.relayedBytesTotal.Load() == 5 && s.relayedMessagesTotal.Load() == 1 })

	// When one side leaves, the other gets a close with the reason and the room is counted.
	a.Close()
	select {
	case err := <-bClosed:
		if ce, ok := err.(*websocket.CloseError); !ok || ce.Text != "peer disconnected" {
			t.Fatalf("close error = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("peer was not told")
	}
	waitFor(t, "room removal", func() bool { return s.roomManager.ActiveRooms() == 0 })
	if got := s.roomManager.closedTotal.Load(); got != 1 {
		t.Fatalf("rooms closed = %d, want 1", got)
	}
	if got := time.Duration(s.roomManager.lifetimeNanos.Load()); got != 45*time.Minute {
		t.Fatalf("room lifetime = %s, want 45m", got)
	}
}

// Leaving an old room does not delete a newer room that reuses its token.
func TestLeaveKeepsANewerRoomWithTheSameToken(t *testing.T) {
	rm := NewRoomManager(t.Context(), newTestLogger(), 0)
	oldConn, newConn := &websocket.Conn{}, &websocket.Conn{}
	oldRoom, ok := rm.Join("tok", oldConn)
	if !ok {
		t.Fatal("join failed")
	}
	rm.DeleteRoom("tok") // as a sweep would
	newRoom, ok := rm.Join("tok", newConn)
	if !ok || newRoom == oldRoom {
		t.Fatal("expected a fresh room")
	}
	rm.Leave(oldRoom, oldConn)
	if !rm.Waiting("tok") {
		t.Fatal("leaving the old room removed the newer one")
	}
	rm.Leave(newRoom, newConn)
	if rm.ActiveRooms() != 0 {
		t.Fatal("empty room was kept")
	}
	// A third client cannot join a full room.
	r, _ := rm.Join("full", &websocket.Conn{})
	rm.Join("full", &websocket.Conn{})
	if _, ok := rm.Join("full", &websocket.Conn{}); ok || !r.paired {
		t.Fatal("third client joined")
	}
}

// An expired blob is gone at its expiry, not at the next sweep.
func TestExpiredBlobIs404BeforeAnySweep(t *testing.T) {
	clock := newFakeClock()
	cfg := testConfig()
	cfg.FileExpiry = 4 * time.Second
	s := newTestServerWithConfig(t, cfg)
	s.fileStore.now = clock.Now
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	upload := func(content string) int {
		body, ct := multipartBody(t, []string{"token", "file"}, testToken, []byte(content))
		status, _ := postUpload(t, srv.URL, body, ct)
		return status
	}
	get := func(path string) (int, string) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if status := upload("first"); status != http.StatusOK {
		t.Fatalf("upload: %d", status)
	}
	sf, _ := s.fileStore.Get(testToken)
	path := sf.Path

	clock.Advance(4*time.Second - time.Millisecond)
	if status, body := get("/raw/" + testToken); status != http.StatusOK || body != "first" {
		t.Fatalf("just before expiry: %d %q", status, body)
	}
	if status := upload("second"); status != http.StatusConflict {
		t.Fatalf("same token before expiry: %d, want 409", status)
	}
	clock.Advance(time.Millisecond)
	if status, _ := get("/raw/" + testToken); status != http.StatusNotFound {
		t.Fatalf("at expiry: %d, want 404", status)
	}
	if status, _ := get("/d/" + testToken); status == http.StatusOK {
		// the download page for an expired token must not offer the blob
		if st, _ := get("/raw/" + testToken); st != http.StatusNotFound {
			t.Fatalf("raw after page: %d", st)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired blob still on disk: %v", err)
	}
	if got := s.fileStore.ExpiredTotal(); got != 1 {
		t.Fatalf("expired total = %d, want 1", got)
	}
	storeIsClean(t, s, 0, 0)
	// The token is free again.
	if status := upload("third"); status != http.StatusOK {
		t.Fatalf("same token after expiry: %d", status)
	}
	clock.Advance(5 * time.Second)
	s.fileStore.sweep()
	storeIsClean(t, s, 0, 0)
	if got := s.fileStore.ExpiredTotal(); got != 2 {
		t.Fatalf("expired total after sweep = %d, want 2", got)
	}
}

func TestSweepInterval(t *testing.T) {
	for expiry, want := range map[time.Duration]time.Duration{
		10 * time.Minute:      time.Minute,
		time.Hour:             time.Minute,
		2 * time.Minute:       30 * time.Second,
		4 * time.Second:       time.Second,
		10 * time.Millisecond: 100 * time.Millisecond,
	} {
		if got := sweepInterval(expiry); got != want {
			t.Errorf("sweepInterval(%s) = %s, want %s", expiry, got, want)
		}
	}
}

func TestHealthReportsTheWaitLimit(t *testing.T) {
	health := func(cfg Config) map[string]any {
		s := newTestServerWithConfig(t, cfg)
		rec := httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/health", nil))
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	if got := health(testConfig())["max_wait_seconds"]; got != float64(1800) {
		t.Fatalf("default max_wait_seconds = %v, want 1800", got)
	}
	t.Setenv("AIRPIPE_MAX_WAIT", "45m")
	cfg := LoadConfig()
	if cfg.MaxWait != 45*time.Minute {
		t.Fatalf("AIRPIPE_MAX_WAIT: %s", cfg.MaxWait)
	}
	if got := health(cfg)["max_wait_seconds"]; got != float64(2700) {
		t.Fatalf("max_wait_seconds = %v, want 2700", got)
	}
}

func TestHTTPServerLimits(t *testing.T) {
	s := newTestServer(t)
	hs := NewHTTPServer(s.Routes())
	if hs.IdleTimeout != 120*time.Second || hs.MaxHeaderBytes != 16<<10 || hs.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("limits: idle %s, header bytes %d, header timeout %s", hs.IdleTimeout, hs.MaxHeaderBytes, hs.ReadHeaderTimeout)
	}
	if hs.ReadTimeout != 0 || hs.WriteTimeout != 0 {
		t.Fatal("a read or write timeout would cut uploads, downloads and websockets")
	}

	// An idle keep-alive connection is closed (shortened here to 100 ms).
	hs.IdleTimeout = 100 * time.Millisecond
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go hs.Serve(ln)
	defer hs.Close()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write([]byte("GET /health HTTP/1.1\r\nHost: x\r\n\r\n"))
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 4096)
	if n, _ := conn.Read(buf); !bytes.HasPrefix(buf[:n], []byte("HTTP/1.1 200")) {
		t.Fatalf("first request: %q", buf[:n])
	}
	start := time.Now()
	for {
		if _, err := conn.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("idle connection still open after 3 s")
			}
			break
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("idle connection closed after %s", d)
	}

	// Headers past the cap are refused.
	conn2, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	conn2.Write([]byte("GET /health HTTP/1.1\r\nHost: x\r\nX-Pad: " + strings.Repeat("a", 32<<10) + "\r\n\r\n"))
	conn2.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, _ := conn2.Read(buf)
	if !bytes.HasPrefix(buf[:n], []byte("HTTP/1.1 431")) {
		t.Fatalf("oversized headers: %q", buf[:n])
	}
}

func TestMetricsCountRelayedBytesAndRooms(t *testing.T) {
	cfg := testConfig()
	cfg.PublicStats = true
	s := newTestServerWithConfig(t, cfg)
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{
		"airpipe_relayed_bytes_total 0", "airpipe_relayed_messages_total 0", "airpipe_rooms_closed_total 0",
		"airpipe_room_seconds_total 0.000", "airpipe_rooms_wait_limit_total 0", "airpipe_rooms_idle_total 0",
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("metrics are missing %q", want)
		}
	}
}
