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
