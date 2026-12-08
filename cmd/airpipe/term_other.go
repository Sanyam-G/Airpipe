//go:build !windows

package main

import "os"

// enableEscapeCodes reports whether the terminal behind f interprets ANSI
// escape codes. Outside Windows every terminal does.
func enableEscapeCodes(*os.File) bool { return true }
