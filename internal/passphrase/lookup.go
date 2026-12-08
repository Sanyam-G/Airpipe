package passphrase

import "strings"

var wordSet = func() map[string]struct{} {
	set := make(map[string]struct{}, len(wordlist))
	for _, w := range wordlist {
		set[w] = struct{}{}
	}
	return set
}()

// Words returns a copy of the list Generate draws from, in its order.
func Words() []string {
	return append([]string(nil), wordlist[:]...)
}

// IsWord reports whether w, in any case, is one of the words Generate uses.
func IsWord(w string) bool {
	_, ok := wordSet[strings.ToUpper(w)]
	return ok
}

// Closest returns the word of the list that takes the fewest single-letter
// edits to reach from w, for telling a person which word was probably meant.
// It has no part in deriving keys: a passphrase is used exactly as given.
func Closest(w string) string {
	w = strings.ToUpper(w)
	best, bestDist := "", -1
	for _, cand := range wordlist {
		if d := editDistance(w, cand); bestDist < 0 || d < bestDist {
			best, bestDist = cand, d
		}
	}
	return best
}

// editDistance is the Levenshtein distance between two ASCII strings.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}
