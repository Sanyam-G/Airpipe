package transfer

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

// isControlRune reports runes that change how a terminal or a file listing
// renders the text around them: C0 and C1 controls, DEL, and the Unicode
// direction and format controls that reorder or hide text.
func isControlRune(r rune) bool {
	switch {
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f:
		return true
	case r == 0x200e, r == 0x200f, r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0xfeff:
		return true
	case r == 0x2028, r == 0x2029: // line and paragraph separators
		return true
	}
	return false
}

// SafeFilename turns a name chosen by the other side into one that is safe to
// create inside the destination directory and to print. Control characters
// become "_"; names that could leave the directory are rejected.
func SafeFilename(raw string) (string, error) {
	return safeFilenameFor(runtime.GOOS, raw)
}

func safeFilenameFor(goos, raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("empty filename")
	}
	if !utf8.ValidString(raw) {
		return "", fmt.Errorf("filename is not valid UTF-8: %s", Printable(raw))
	}
	if strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("filename contains null byte")
	}
	if strings.ContainsAny(raw, `/\`) {
		return "", fmt.Errorf("filename contains path separator: %s", Printable(raw))
	}
	name := strings.Map(func(r rune) rune {
		if isControlRune(r) {
			return '_'
		}
		return r
	}, raw)
	if name == "." || name == ".." {
		return "", fmt.Errorf("invalid filename: %s", Printable(raw))
	}
	// filepath.Clean rewrites inputs like ". " or " .."
	if filepath.Clean(name) != name {
		return "", fmt.Errorf("invalid filename: %s", Printable(raw))
	}
	if goos == "windows" {
		// A colon names a drive or an alternate data stream.
		if strings.ContainsRune(name, ':') {
			return "", fmt.Errorf("filename contains a colon: %s", Printable(raw))
		}
		if isWindowsDeviceName(name) {
			name = "_" + name
		}
	}
	return name, nil
}

// isWindowsDeviceName reports names Windows resolves to a device whatever the
// extension: CON, PRN, AUX, NUL, COM1 to COM9, LPT1 to LPT9.
func isWindowsDeviceName(name string) bool {
	stem := name
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	stem = strings.ToUpper(strings.TrimRight(stem, " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) {
		return stem[3] >= '1' && stem[3] <= '9'
	}
	return false
}

// EscapeControls returns s with control characters and invalid UTF-8 shown as
// escapes (\x1b, \u202e), so text from the other side or from the relay
// cannot move the cursor, set the title or reorder what the terminal shows.
func EscapeControls(s string) string {
	clean := true
	for _, r := range s {
		if r == utf8.RuneError || isControlRune(r) {
			clean = false
			break
		}
	}
	if clean {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case isControlRune(r) && r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		case isControlRune(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

// maxPrintable caps peer-supplied text in messages.
const maxPrintable = 200

// Printable prepares a string supplied by the other side for display:
// control characters escaped, at most 200 characters.
func Printable(s string) string {
	cut := false
	// Bound the work before escaping; each byte grows to at most 6.
	if len(s) > maxPrintable*4 {
		s = s[:maxPrintable*4]
		cut = true
	}
	out := []rune(EscapeControls(s))
	if len(out) > maxPrintable {
		out = out[:maxPrintable]
		cut = true
	}
	if cut {
		return string(out) + "..."
	}
	return string(out)
}
