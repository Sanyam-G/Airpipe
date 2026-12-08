package transfer_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/gorilla/websocket"
)

// roomThatCloses is a relay stand-in: it accepts the websocket and, when
// reason is set, closes it with that reason after a moment.
func roomThatCloses(t *testing.T, reason string) string {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		if reason != "" {
			time.Sleep(50 * time.Millisecond)
			conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, reason), time.Now().Add(time.Second))
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func TestWaitForPeerReportsNobodyJoined(t *testing.T) {
	key := make([]byte, 32)
	cases := []struct {
		name, reason string
		wait         time.Duration
		want         bool
	}{
		{"own limit", "", 150 * time.Millisecond, true},
		{"relay wait limit", "wait limit reached", 5 * time.Second, true},
		{"another close reason", "peer disconnected", 5 * time.Second, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := transfer.NewSender(roomThatCloses(t, c.reason), "00112233445566778899aabbccddeeff", key)
			if err := s.ConnectLive(); err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			start := time.Now()
			err := s.WaitForPeer(c.wait)
			if errors.Is(err, transfer.ErrNobodyJoined) != c.want || err == nil {
				t.Fatalf("WaitForPeer: %v", err)
			}
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("returned after %s", d)
			}
		})
	}
}

func TestReceiverConnectReportsNobodyJoined(t *testing.T) {
	key := make([]byte, 32)
	for _, reason := range []string{"", "wait limit reached"} {
		r := transfer.NewReceiver(roomThatCloses(t, reason), "00112233445566778899aabbccddeeff", key)
		r.WaitTimeout = 150 * time.Millisecond
		if reason != "" {
			r.WaitTimeout = 5 * time.Second
		}
		start := time.Now()
		err := r.Connect()
		r.Close()
		if !errors.Is(err, transfer.ErrNobodyJoined) {
			t.Fatalf("reason %q: Connect: %v", reason, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Fatalf("reason %q: returned after %s", reason, d)
		}
	}
	// Another close is not a wait limit.
	r := transfer.NewReceiver(roomThatCloses(t, "room full"), "00112233445566778899aabbccddeeff", key)
	if err := r.Connect(); err == nil || errors.Is(err, transfer.ErrNobodyJoined) {
		t.Fatalf("room full: %v", err)
	}
	r.Close()
}
