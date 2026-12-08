package p2p

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestParseSTUN(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
		ok   bool
	}{
		{"", nil, true},
		{"  ", nil, true},
		{"none", []string{}, true},
		{"NONE", []string{}, true},
		{"stun.example:3478", []string{"stun:stun.example:3478"}, true},
		{"stun:a.example:1, b.example:2 ,", []string{"stun:a.example:1", "stun:b.example:2"}, true},
		{"stuns:tls.example:5349", []string{"stuns:tls.example:5349"}, true},
		{"turn:relay.example:3478", nil, false},
		{"https://example.com", nil, false},
		{",,", nil, false},
	} {
		got, err := ParseSTUN(c.in)
		if (err == nil) != c.ok {
			t.Errorf("ParseSTUN(%q) error = %v, want ok=%v", c.in, err, c.ok)
			continue
		}
		if c.ok && !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseSTUN(%q) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

func TestICEServers(t *testing.T) {
	if got := iceServers(nil); len(got) != len(DefaultSTUN) {
		t.Fatalf("nil list gave %d servers, want the built-in %d", len(got), len(DefaultSTUN))
	}
	if got := iceServers([]string{}); len(got) != 0 {
		t.Fatalf("empty list gave %d servers, want none", len(got))
	}
	if got := iceServers([]string{"stun:x.example:1"}); len(got) != 1 || got[0].URLs[0] != "stun:x.example:1" {
		t.Fatalf("custom list = %#v", got)
	}
}

func TestDiscardMarksClosedAtOnce(t *testing.T) {
	p, err := NewPeerWithSTUN(RoleOfferer, []string{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.CreateOffer(context.Background()); err != nil {
		t.Fatal(err)
	}
	p.Discard()
	select {
	case <-p.Closed():
	default:
		t.Fatal("Closed() is still open after Discard returned")
	}
	// Close after Discard is safe and waits for nothing new.
	done := make(chan struct{})
	go func() {
		p.Close()
		p.Discard()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close after Discard did not return")
	}
	if p.IsOpen() {
		t.Fatal("a discarded peer reports an open data channel")
	}
}

func TestStallWatch(t *testing.T) {
	start := time.Unix(1000, 0)
	limit := 3 * time.Second

	// A buffer that keeps shrinking, however slowly, never stalls.
	var shrinking stallWatch
	for i := 0; i < 600; i++ {
		if shrinking.stalled(uint64(1_000_000-i), limit, start.Add(time.Duration(i)*time.Second)) {
			t.Fatalf("shrinking buffer reported as stalled at step %d", i)
		}
	}

	// One that stays the same, or grows, stalls once the limit has passed.
	var stuck stallWatch
	if stuck.stalled(500, limit, start) {
		t.Fatal("stalled on the first sample")
	}
	if stuck.stalled(500, limit, start.Add(2900*time.Millisecond)) {
		t.Fatal("stalled before the limit")
	}
	if !stuck.stalled(700, limit, start.Add(3*time.Second)) {
		t.Fatal("not stalled at the limit")
	}
	// Progress starts the wait again.
	if stuck.stalled(499, limit, start.Add(4*time.Second)) || stuck.stalled(499, limit, start.Add(6*time.Second)) {
		t.Fatal("stalled within the limit after progress")
	}
	if !stuck.stalled(499, limit, start.Add(7*time.Second)) {
		t.Fatal("not stalled 3 s after the last progress")
	}
	// No limit: never stalled.
	var unlimited stallWatch
	unlimited.stalled(10, 0, start)
	if unlimited.stalled(10, 0, start.Add(time.Hour)) {
		t.Fatal("stalled without a limit")
	}
}
