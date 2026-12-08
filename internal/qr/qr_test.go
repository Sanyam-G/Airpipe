package qr

import (
	"strings"
	"testing"

	"github.com/skip2/go-qrcode"
)

// A transfer link on the default relay: 32 hex characters of token and a
// 43-character key (fixed values with the mix of characters real ones have).
const link = "https://airpipe.sanyamgarg.com/d/b83ce7667933ba0d3e84f2dfd3ffb6fd#OqlqQVsai9by33lByXjpwJCg7kQyhZnObhAN6yM0GLU"

func TestLinesSizeForTheDefaultRelayLink(t *testing.T) {
	lines, err := Lines(link)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 23 {
		t.Errorf("%d lines, want 23", len(lines))
	}
	for i, l := range lines {
		if n := len([]rune(l)); n != 45 {
			t.Fatalf("line %d is %d columns wide, want 45", i, n)
		}
	}
}

// decode turns the drawn lines back into modules (true is dark).
func decode(lines []string) [][]bool {
	var rows [][]bool
	for _, l := range lines {
		var top, bottom []bool
		for _, r := range l {
			top = append(top, r == ' ' || r == '▄')
			bottom = append(bottom, r == ' ' || r == '▀')
		}
		rows = append(rows, top, bottom)
	}
	return rows
}

func TestLinesDrawEveryModule(t *testing.T) {
	for _, content := range []string{link, "http://127.0.0.1:8080/u/ffffffffffffffffffffffffffffffff#BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB", "x"} {
		code, err := qrcode.New(content, qrcode.Low)
		if err != nil {
			t.Fatal(err)
		}
		code.DisableBorder = true
		want := code.Bitmap()
		lines, err := Lines(content)
		if err != nil {
			t.Fatal(err)
		}
		got := decode(lines)
		size := len(want) + 2*border
		if len(got) < size || len(got) > size+1 {
			t.Fatalf("%d module rows drawn for a code of %d", len(got), size)
		}
		for row := 0; row < size; row++ {
			for col := 0; col < size; col++ {
				inside := row >= border && col >= border && row < size-border && col < size-border
				expect := inside && want[row-border][col-border]
				if got[row][col] != expect {
					t.Fatalf("%q: module (%d,%d) drawn dark=%v, want %v", content, row, col, got[row][col], expect)
				}
			}
		}
		// The quiet zone is light on every side.
		if strings.ContainsAny(lines[0], " ▄") || strings.ContainsAny(string([]rune(lines[1])[:border]), " ▄▀") {
			t.Errorf("%q: the quiet zone has dark modules", content)
		}
	}
}

func TestLinesRejectsWhatDoesNotFit(t *testing.T) {
	if _, err := Lines(strings.Repeat("x", 8000)); err == nil {
		t.Fatal("8000 bytes were accepted")
	}
}
