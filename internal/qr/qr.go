// Package qr draws QR codes in a terminal.
package qr

import (
	"strings"

	"github.com/skip2/go-qrcode"
)

// border is the quiet zone around the code, in modules. The standard asks
// for four; two is enough for phone cameras and saves four columns and two
// rows of the terminal.
const border = 2

// Lines returns content as a QR code drawn with half-block characters, one
// line of text for two rows of modules. Light modules are drawn and dark
// ones left empty, which reads correctly on a dark terminal. Error
// correction is the lowest level: the code is shown on a screen, not
// printed, and a lower level means a smaller code.
func Lines(content string) ([]string, error) {
	code, err := qrcode.New(content, qrcode.Low)
	if err != nil {
		return nil, err
	}
	code.DisableBorder = true
	return render(code.Bitmap()), nil
}

// render draws a bitmap (true is a dark module) with the quiet zone added.
func render(bitmap [][]bool) []string {
	size := len(bitmap) + 2*border
	dark := func(row, col int) bool {
		row, col = row-border, col-border
		if row < 0 || col < 0 || row >= len(bitmap) || col >= len(bitmap) {
			return false
		}
		return bitmap[row][col]
	}
	var lines []string
	for row := 0; row < size; row += 2 {
		var b strings.Builder
		for col := 0; col < size; col++ {
			top := !dark(row, col)
			// Below the last row there is only the terminal's own background.
			bottom := row+1 < size && !dark(row+1, col)
			switch {
			case top && bottom:
				b.WriteRune('█')
			case top:
				b.WriteRune('▀')
			case bottom:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		lines = append(lines, b.String())
	}
	return lines
}
