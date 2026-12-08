package main

import (
	"fmt"
	"strings"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/qr"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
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

// Where output goes:
//
// stdout carries results. On a terminal that is the ready screen (passphrase
// box, QR code) and the saved files; anywhere else it is the lines a script
// reads: "airpipe download <PHRASE>" and the link for a send, one path per
// saved file for a download.
//
// stderr carries status: what the command is doing, the progress bar, and
// errors. On a terminal lines are indented and coloured and the bar redraws;
// anywhere else each step is one plain line and there is no bar. --quiet
// leaves only errors on stderr and the script form on stdout.

// screen reports whether stdout shows the form made for a person.
func (c *cli) screen() bool { return c.outTTY && !c.quiet }

// clearStatus removes a line on stderr that is still being drawn, so the
// next line starts in the first column.
func (c *cli) clearStatus() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearStatusLocked()
}

func (c *cli) clearStatusLocked() {
	c.bar.clear()
	if c.busyWidth > 0 {
		fmt.Fprintf(c.errw, "\r%s\r", strings.Repeat(" ", c.busyWidth))
		c.busyWidth = 0
	}
}

// say prints one status line on stderr.
func (c *cli) say(format string, a ...any) {
	if c.quiet {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearStatusLocked()
	text := fmt.Sprintf(format, a...)
	if c.errTTY {
		fmt.Fprintf(c.errw, "  %s%s%s\n", c.e.dim, text, c.e.reset)
		return
	}
	fmt.Fprintln(c.errw, text)
}

// ok prints one status line for a step that finished.
func (c *cli) ok(format string, a ...any) {
	if c.quiet {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearStatusLocked()
	text := fmt.Sprintf(format, a...)
	if c.errTTY {
		fmt.Fprintf(c.errw, "  %s✓%s %s\n", c.e.green, c.e.reset, text)
		return
	}
	fmt.Fprintln(c.errw, text)
}

// busy shows, on a terminal only, what is being done until the next status
// line replaces it.
func (c *cli) busy(format string, a ...any) {
	if c.quiet || !c.errTTY {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.clearStatusLocked()
	text := "  " + fmt.Sprintf(format, a...)
	fmt.Fprintf(c.errw, "%s%s%s", c.e.dim, text, c.e.reset)
	c.busyWidth = len([]rune(text))
}

// progress moves the bar for the file called label. heading prints the
// label once above the bar.
func (c *cli) progress(label string, heading bool, done, total int64) {
	if c.quiet {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.busyWidth > 0 {
		c.clearStatusLocked()
	}
	c.bar.update(label, heading, done, total)
}

// gap prints an empty line between blocks on a terminal.
func (c *cli) gap() {
	if c.errTTY && !c.quiet {
		c.clearStatus()
		fmt.Fprintln(c.errw)
	}
}

func (c *cli) banner(mode string) {
	// The banner is decoration: it is left out when stderr is not a terminal
	// and when colours are off.
	if !c.errTTY || c.quiet || c.e == (palette{}) {
		return
	}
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

// displayPassphrase prints how the receiver gets the transfer. The line
// "airpipe download <PHRASE>" is always on stdout: scripts read it.
func (c *cli) displayPassphrase(phrase, httpRelay, token string, key []byte) {
	c.clearStatus()
	url := fmt.Sprintf("%s/d/%s#%s", httpRelay, token, crypto.KeyToBase64(key))
	if !c.screen() {
		fmt.Fprintf(c.out, "airpipe download %s\n%s\n", phrase, url)
		return
	}
	p := c.o
	fmt.Fprintln(c.out)
	c.passphraseBox(phrase)
	fmt.Fprintf(c.out, "  Tell them: %s%s%s\n", p.bold, httpRelay, p.reset)
	fmt.Fprintf(c.out, "  Or run:    %sairpipe download %s%s\n", p.bold, phrase, p.reset)
	if !c.noQR {
		qr.GenerateTerminal(c.out, url)
	}
	fmt.Fprintf(c.out, "\n  %sDirect link:%s %s\n\n", p.dim, p.reset, url)
}

// saved prints one received file: its path alone for a script, a marked
// line for a person.
func (c *cli) saved(path string) {
	c.clearStatus()
	if !c.screen() {
		fmt.Fprintln(c.out, path)
		return
	}
	fmt.Fprintf(c.out, "  %s✓%s Saved: %s\n", c.o.green, c.o.reset, path)
}

// transportEvent prints the path a transfer takes. verb is "sending" or
// "receiving".
func (c *cli) transportEvent(verb string) func(transfer.Event) {
	return func(ev transfer.Event) {
		switch ev.Kind {
		case transfer.EventTryingDirect:
			c.say("Trying a direct connection...")
		case transfer.EventDirect:
			c.ok("Direct connection")
		case transfer.EventRelayFallback:
			c.say("Direct connection not possible, %s through the relay (still end-to-end encrypted)", verb)
		case transfer.EventRelayChosen:
			c.say("%s through the relay (still end-to-end encrypted)", sentence(verb))
		case transfer.EventSenderRestarted:
			c.say("The sender started over; the partial file %s was discarded", ev.Detail)
		}
	}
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
