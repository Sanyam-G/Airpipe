package p2p

import (
	"context"
	"encoding/json"
	"reflect"
	"sync/atomic"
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

// The end-of-transfer wait lasts for as long as the buffer is getting
// smaller, and gives up once it has not shrunk for the idle time.
func TestWaitDrainFollowsProgressNotTheClock(t *testing.T) {
	idle := 60 * time.Millisecond
	var noLimit atomic.Int64
	open := make(chan struct{})

	// Shrinks by one step every 20 ms for 400 ms: far longer than idle.
	var left atomic.Int64
	left.Store(20)
	stop := make(chan struct{})
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for left.Load() > 0 {
			select {
			case <-tick.C:
				left.Add(-1)
			case <-stop:
				return
			}
		}
	}()
	start := time.Now()
	drained := waitDrain(func() uint64 { return uint64(left.Load()) }, idle, &noLimit, open, time.Millisecond)
	close(stop)
	if !drained {
		t.Fatalf("gave up after %s on a buffer that was still shrinking (%d left)", time.Since(start), left.Load())
	}
	if took := time.Since(start); took < 5*idle {
		t.Fatalf("drained in %s; the test meant to outlast the idle time several times", took)
	}

	// Stuck: gives up after about the idle time.
	start = time.Now()
	if waitDrain(func() uint64 { return 4096 }, idle, &noLimit, open, time.Millisecond) {
		t.Fatal("reported a stuck buffer as drained")
	}
	if took := time.Since(start); took < idle || took > 10*idle {
		t.Fatalf("gave up on a stuck buffer after %s, want about %s", took, idle)
	}

	// A shorter stall limit wins over the idle time.
	var limit atomic.Int64
	limit.Store(int64(20 * time.Millisecond))
	start = time.Now()
	if waitDrain(func() uint64 { return 4096 }, time.Hour, &limit, open, time.Millisecond) {
		t.Fatal("reported a stuck buffer as drained")
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("stall limit of 20 ms took %s", took)
	}

	// A closed peer ends the wait at once.
	closed := make(chan struct{})
	close(closed)
	if waitDrain(func() uint64 { return 4096 }, time.Hour, &noLimit, closed, time.Millisecond) {
		t.Fatal("reported a closed peer as drained")
	}
}

// connectedPair returns two peers with an open data channel between them,
// over loopback and without any STUN server.
func connectedPair(t *testing.T) (offerer, answerer *Peer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	offerer, err := NewPeerWithSTUN(RoleOfferer, []string{})
	if err != nil {
		t.Fatal(err)
	}
	answerer, err = NewPeerWithSTUN(RoleAnswerer, []string{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { offerer.Close(); answerer.Close() })

	forward := func(from, to *Peer) {
		for c := range from.LocalICECandidates() {
			raw, _ := json.Marshal(c)
			_ = to.AddICECandidate(raw)
		}
	}
	offer, err := offerer.CreateOffer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := answerer.SetRemoteOffer(ctx, offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := offerer.SetRemoteAnswer(ctx, answer); err != nil {
		t.Fatal(err)
	}
	go forward(offerer, answerer)
	go forward(answerer, offerer)
	if err := offerer.WaitOpen(ctx); err != nil {
		t.Fatalf("offerer: %v", err)
	}
	if err := answerer.WaitOpen(ctx); err != nil {
		t.Fatalf("answerer: %v", err)
	}
	return offerer, answerer
}

// Everything the other side sent before it closed reaches the reader, also
// when the reader starts late. The receiving side used to tear down as soon
// as the close arrived and dropped what it had not handed over yet: all but
// the first 32 or so messages here.
func TestMessagesSentBeforeTheOtherSideClosedAreAllDelivered(t *testing.T) {
	sender, receiver := connectedPair(t)

	const count, size = 56, 16 << 10 // 896 KiB: fits the receive window, so all of it is acknowledged
	for i := 0; i < count; i++ {
		msg := make([]byte, size)
		msg[0] = byte(i)
		if err := sender.Send(msg); err != nil {
			t.Fatal(err)
		}
	}
	if !sender.WaitDrain(5 * time.Second) {
		t.Fatal("the send buffer did not empty")
	}
	sender.Close()

	time.Sleep(300 * time.Millisecond) // the close has arrived; nothing has been read yet
	got := 0
	timeout := time.After(10 * time.Second)
	for {
		select {
		case msg, ok := <-receiver.Messages():
			if !ok {
				if got != count {
					t.Fatalf("the reader got %d of %d messages that were sent and acknowledged before the close", got, count)
				}
				return
			}
			if len(msg) != size || msg[0] != byte(got) {
				t.Fatalf("message %d: %d bytes, first byte %d", got, len(msg), msg[0])
			}
			got++
		case <-timeout:
			t.Fatalf("the channel did not end; %d of %d messages read", got, count)
		}
	}
}
