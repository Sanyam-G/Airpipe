package passphrase

import (
	"strings"
	"testing"
)

func TestIsWord(t *testing.T) {
	for _, w := range strings.Fields(Generate())[:4] {
		if !IsWord(w) || !IsWord(strings.ToLower(w)) {
			t.Errorf("generated word %q is not in the list", w)
		}
	}
	for _, w := range []string{"", "ZZZZZ", "42", "ACID ", "ACIDS"} {
		if IsWord(w) {
			t.Errorf("%q counted as a list word", w)
		}
	}
	if len(wordSet) != len(wordlist) {
		t.Errorf("the list has a repeated word: %d distinct of %d", len(wordSet), len(wordlist))
	}
}

func TestClosest(t *testing.T) {
	for in, want := range map[string]string{
		"ANCOR": "ANCHOR", "anchr": "ANCHOR", "ALLEYS": "ALLEY", "BAMBO": "BAMBOO", "ACID": "ACID",
	} {
		if got := Closest(in); got != want {
			t.Errorf("Closest(%q) = %q, want %q", in, got, want)
		}
	}
	for a, tc := range map[string]struct {
		b string
		d int
	}{"": {"ABC", 3}, "KITTEN": {"SITTING", 3}, "SAME": {"SAME", 0}, "AB": {"BA", 2}} {
		if got := editDistance(a, tc.b); got != tc.d {
			t.Errorf("editDistance(%q, %q) = %d, want %d", a, tc.b, got, tc.d)
		}
	}
}
