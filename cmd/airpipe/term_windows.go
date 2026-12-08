//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// enableEscapeCodes switches on virtual terminal processing for the console
// behind f, so it interprets ANSI escape codes. It reports false when the
// console cannot (consoles before Windows 10); colours are then left off.
func enableEscapeCodes(f *os.File) bool {
	h := windows.Handle(f.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(h, &mode); err != nil {
		return false
	}
	if mode&windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING != 0 {
		return true
	}
	return windows.SetConsoleMode(h, mode|windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING) == nil
}
