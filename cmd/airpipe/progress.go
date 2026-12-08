package main

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// progressInterval is the shortest time between two redraws of the bar.
const progressInterval = 100 * time.Millisecond

const progressBarCells = 24

// progressLine draws one transfer bar on a terminal: at most ten redraws a
// second, with the rate and the time remaining, and the line is cleared when
// the file is done. When the stream is not a terminal it writes nothing; the
// command prints one line per finished file instead.
type progressLine struct {
	w       io.Writer
	p       palette
	enabled bool
	now     func() time.Time
	// cols, when set, gives the width of the terminal, so the line never
	// wraps: a wrapped line cannot be redrawn in place.
	cols func() int

	label    string    // the file being drawn
	started  bool      // a file is in progress
	begun    time.Time // when the current file started
	lastDraw time.Time
	lastDone int64
	rate     float64 // bytes per second, smoothed
	width    int     // cells of the line on screen, for clearing
}

func newProgressLine(w io.Writer, p palette, enabled bool) *progressLine {
	return &progressLine{w: w, p: p, enabled: enabled, now: time.Now}
}

// update reports that done of total bytes of the file called label have
// moved. A new label, or a count that starts over, begins a new file; the
// label is printed once, above the bar, when heading is true.
func (l *progressLine) update(label string, heading bool, done, total int64) {
	if !l.enabled {
		return
	}
	now := l.now()
	if !l.started || label != l.label || done < l.lastDone {
		l.clear()
		l.label, l.started, l.begun = label, true, now
		l.lastDraw, l.lastDone, l.rate = time.Time{}, 0, 0
		if heading && label != "" {
			fmt.Fprintf(l.w, "  %s%s%s\n", l.p.dim, label, l.p.reset)
		}
	}
	if done >= total {
		// Finished: the bar goes, the command prints the result line.
		l.clear()
		l.started = false
		l.lastDone = done
		return
	}
	if !l.lastDraw.IsZero() && now.Sub(l.lastDraw) < progressInterval {
		return
	}
	since := l.begun
	if !l.lastDraw.IsZero() {
		since = l.lastDraw
	}
	if dt := now.Sub(since).Seconds(); dt > 0 {
		inst := float64(done-l.lastDone) / dt
		if l.rate == 0 {
			l.rate = inst
		} else {
			l.rate = 0.7*l.rate + 0.3*inst
		}
	}
	l.lastDraw, l.lastDone = now, done
	l.draw(done, total)
}

func (l *progressLine) draw(done, total int64) {
	frac := 0.0
	if total > 0 {
		frac = float64(done) / float64(total)
	}
	percent := fmt.Sprintf("%3.0f%%", frac*100)
	text := percent + fmt.Sprintf("  %s/%s", fmtBytes(done), fmtBytes(total))
	short := text
	if l.rate > 0 {
		text += fmt.Sprintf("  %s/s  %s left", fmtBytes(int64(l.rate)), fmtClock(time.Duration(float64(total-done)/l.rate*float64(time.Second))))
	}
	// "  [" + cells + "] " + text. In a narrow window the bar shrinks and
	// then goes, then the rate, then the sizes.
	cells := progressBarCells
	if l.cols != nil {
		width := l.cols() - 1
		if 2+len(text) > width {
			text = short
		}
		if 2+len(text) > width {
			text = percent
		}
		if room := width - 5 - len(text); room < cells {
			cells = room
		}
	}
	bar, plain := "", 2+len(text)
	if cells >= 5 {
		filled := int(frac * float64(cells))
		if filled > cells {
			filled = cells
		}
		bar = "[" + l.p.brand + strings.Repeat("█", filled) + l.p.reset + strings.Repeat("░", cells-filled) + "] "
		plain += cells + 3
	}
	pad := ""
	if l.width > plain {
		pad = strings.Repeat(" ", l.width-plain)
	}
	l.width = plain
	fmt.Fprintf(l.w, "\r  %s%s%s%s%s", bar, l.p.dim, text, l.p.reset, pad)
}

// clear removes the bar from the screen. It overwrites with spaces, which
// every terminal does the same way.
func (l *progressLine) clear() {
	if l.width == 0 {
		return
	}
	fmt.Fprintf(l.w, "\r%s\r", strings.Repeat(" ", l.width))
	l.width = 0
}

// fmtClock prints a remaining time as m:ss or h:mm:ss.
func fmtClock(d time.Duration) string {
	secs := int(d.Round(time.Second) / time.Second)
	if secs < 0 {
		secs = 0
	}
	if secs >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", secs/3600, secs%3600/60, secs%60)
	}
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}
