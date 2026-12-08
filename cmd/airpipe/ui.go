package main

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/term"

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

// errPrintf writes to stderr without a line end, for a prompt.
func (c *cli) errPrintf(format string, a ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fmt.Fprintf(c.errw, format, a...)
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

// ready is what the screen shows while a transfer waits for the other side.
type ready struct {
	phrase string
	// link is the address the QR code holds.
	link string
	// hint says what to do with the code and the passphrase.
	hint string
	// notes are further lines above the passphrase.
	notes []string
	// command, when set, is printed last: what the other side runs.
	command string
}

// boxWidth is the width of the passphrase box with its indent.
const boxWidth = 46

// readyLines lays the ready screen out for a terminal of cols by rows. The
// QR code comes first, then the passphrase box, then the command, so what a
// person reads out or types is the last thing printed and never scrolls
// away. When the window cannot hold the code together with the passphrase,
// the code is left out and the link is printed in its place. below is the
// number of rows the caller prints under the screen.
func (c *cli) readyLines(r ready, cols, rows, below int) []string {
	p := c.o
	box := []string{
		fmt.Sprintf("  %s%s╔══════════════════════════════════════════╗%s", p.bold, p.brand, p.reset),
		fmt.Sprintf("  %s%s║  %-40s║%s", p.bold, p.brand, r.phrase, p.reset),
		fmt.Sprintf("  %s%s╚══════════════════════════════════════════╝%s", p.bold, p.brand, p.reset),
	}
	var text []string
	if r.hint != "" {
		text = append(text, "  "+r.hint)
	}
	for _, n := range r.notes {
		text = append(text, "  "+p.dim+n+p.reset)
	}
	link := fmt.Sprintf("  %sLink:%s %s", p.dim, p.reset, r.link)
	if c.showLink {
		text = append(text, link)
	}
	var last []string
	if r.command != "" {
		last = []string{fmt.Sprintf("  On a computer: %s%s%s", p.bold, r.command, p.reset)}
	}
	join := func(parts ...[]string) []string {
		var out []string
		for _, part := range parts {
			out = append(out, part...)
		}
		return out
	}

	if c.noQR {
		return join([]string{""}, text, box, last)
	}
	code, err := qr.Lines(r.link)
	if err != nil {
		return join([]string{""}, text, []string{link}, box, last)
	}
	for i := range code {
		code[i] = "  " + code[i]
	}
	wide := cols >= len([]rune(code[0])) && cols >= boxWidth
	// One row stays free for the cursor.
	fixed := len(box) + len(last) + below + 1
	switch {
	case wide && rows >= 1+len(code)+len(text)+fixed:
		return join([]string{""}, code, text, box, last)
	case wide && rows >= len(code)+fixed:
		// A tight fit: the code, the passphrase and the command only.
		return join(code, box, last)
	}
	small := fmt.Sprintf("  %sThis window is too small for the QR code (it needs %d columns and %d rows).%s",
		p.dim, len([]rune(code[0])), len(code)+fixed, p.reset)
	if c.showLink {
		return join([]string{""}, []string{small}, text, box, last)
	}
	return join([]string{""}, []string{small, link}, text, box, last)
}

// showReady prints the ready screen on a terminal, or the lines a script
// reads when stdout is not one.
func (c *cli) showReady(r ready, scriptLines []string, below int) {
	c.clearStatus()
	if !c.screen() {
		for _, l := range scriptLines {
			fmt.Fprintln(c.out, l)
		}
		return
	}
	cols, rows := c.termSize()
	for _, l := range c.readyLines(r, cols, rows, below) {
		fmt.Fprintln(c.out, l)
	}
}

// termSize is the size of the terminal behind stdout, or 80 by 24 when it
// cannot be read.
func (c *cli) termSize() (cols, rows int) {
	if c.size != nil {
		return c.size()
	}
	if f, ok := c.out.(*os.File); ok {
		if w, h, err := term.GetSize(int(f.Fd())); err == nil && w > 0 && h > 0 {
			return w, h
		}
	}
	return 80, 24
}

// displayPassphrase prints how the receiver gets a transfer. The line
// "airpipe download <PHRASE>" is always on stdout: scripts read it. below
// is the number of status rows that follow.
func (c *cli) displayPassphrase(phrase, httpRelay, token string, key []byte, notes []string, below int) {
	url := fmt.Sprintf("%s/d/%s#%s", httpRelay, token, crypto.KeyToBase64(key))
	command := "airpipe download " + phrase
	c.showReady(ready{
		phrase:  phrase,
		link:    url,
		hint:    "Scan the code, or type the passphrase at " + httpRelay,
		notes:   notes,
		command: command,
	}, []string{command, url}, below)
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
