package main

import (
	"io"
	"os"

	"golang.org/x/term"
)

// isTerminal reports whether a stream is a terminal.
func isTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// colourFor returns the colours for a stream: none when it is not a
// terminal, when NO_COLOR is set (https://no-color.org), when TERM is
// "dumb", or when the console cannot interpret escape codes.
func colourFor(stream io.Writer, env func(string) string) palette {
	if !wantsColour(isTerminal(stream), env) || !enableEscapeCodes(stream.(*os.File)) {
		return palette{}
	}
	return ansiPalette
}

func wantsColour(terminal bool, env func(string) string) bool {
	return terminal && env("NO_COLOR") == "" && env("TERM") != "dumb"
}
