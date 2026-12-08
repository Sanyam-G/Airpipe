package qr

import (
	"fmt"
	"io"

	"github.com/skip2/go-qrcode"
)

// GenerateTerminal writes content as a QR code made of half-block characters.
func GenerateTerminal(w io.Writer, content string) error {
	qr, err := qrcode.New(content, qrcode.Medium)
	if err != nil {
		return err
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, qr.ToSmallString(false))
	return nil
}
