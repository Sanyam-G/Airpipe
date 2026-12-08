package main

import (
	"fmt"
	"strings"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/qr"
)

// palette holds the escape codes for one stream. The zero value prints
// plain text.
type palette struct {
	brand, green, red, dim, bold, reset string
}

var ansiPalette = palette{
	brand: "\033[38;2;255;79;0m",
	green: "\033[32m",
	red:   "\033[31m",
	dim:   "\033[2m",
	bold:  "\033[1m",
	reset: "\033[0m",
}

func (c *cli) banner(mode string) {
	p := c.e
	fmt.Fprintf(c.errw, "\n  %s%s    _   _     %s___  _          %s\n", p.bold, p.brand, p.reset, p.reset)
	fmt.Fprintf(c.errw, "  %s%s   /_\\ (_)_ _|%s _ \\(_)_ __  ___  %s\n", p.bold, p.brand, p.reset, p.reset)
	fmt.Fprintf(c.errw, "  %s%s  / _ \\| | '_|%s  _/| | '_ \\/ -_) %s\n", p.bold, p.brand, p.reset, p.reset)
	fmt.Fprintf(c.errw, "  %s%s /_/ \\_\\_|_| |%s_|  |_| .__/\\___| %s\n", p.bold, p.brand, p.reset, p.reset)
	fmt.Fprintf(c.errw, "  %s%s             %s      |_|    %s%s%s\n\n", p.bold, p.brand, p.reset, p.dim, mode, p.reset)
}

func (c *cli) passphraseBox(phrase string) {
	p := c.o
	fmt.Fprintf(c.out, "  %s%s╔══════════════════════════════════════════╗%s\n", p.bold, p.brand, p.reset)
	fmt.Fprintf(c.out, "  %s%s║  %-40s║%s\n", p.bold, p.brand, phrase, p.reset)
	fmt.Fprintf(c.out, "  %s%s╚══════════════════════════════════════════╝%s\n\n", p.bold, p.brand, p.reset)
}

func (c *cli) displayPassphrase(phrase, httpRelay, token string, key []byte) {
	p := c.o
	c.passphraseBox(phrase)
	fmt.Fprintf(c.out, "  Tell them: %s%s%s\n", p.bold, httpRelay, p.reset)
	fmt.Fprintf(c.out, "  Or run:    %sairpipe download %s%s\n\n", p.bold, phrase, p.reset)

	url := fmt.Sprintf("%s/d/%s#%s", httpRelay, token, crypto.KeyToBase64(key))
	qr.GenerateTerminal(c.out, url)
	fmt.Fprintf(c.out, "\n  %sDirect link:%s %s\n\n", p.dim, p.reset, url)
}

func fmtBytes(b int64) string {
	switch {
	case b < 1024:
		return fmt.Sprintf("%d B", b)
	case b < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(b)/1024)
	case b < 1024*1024*1024:
		return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
	default:
		return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
	}
}

func (c *cli) progress(sent, total int64) {
	p := c.e
	pct := float64(sent) / float64(total) * 100
	filled := int(pct / 2.5)
	if filled > 40 {
		filled = 40
	}
	bar := p.brand + strings.Repeat("█", filled) + p.reset + strings.Repeat("░", 40-filled)
	fmt.Fprintf(c.errw, "\r  [%s] %3.0f%% %s%s/%s%s", bar, pct, p.dim, fmtBytes(sent), fmtBytes(total), p.reset)
}
