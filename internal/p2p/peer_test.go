package p2p

import (
	"reflect"
	"testing"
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
