package transfer

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSafeFilenameControls(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"escape sequence", "x\x1b]0;title\x07\x1b[2K\rinvoice.pdf", "x_]0;title__[2K_invoice.pdf", false},
		{"newline and tab", "a\nb\tc.txt", "a_b_c.txt", false},
		{"del", "a\x7fb", "a_b", false},
		{"c1 csi", "a\u009b31mb", "a_31mb", false},
		{"right-to-left override", "invoice\u202egpj.exe", "invoice_gpj.exe", false},
		{"isolates and marks", "a\u2066b\u2069c\u200ed\u200fe", "a_b_c_d_e", false},
		{"byte order mark", "\ufeffname.txt", "_name.txt", false},
		{"line separator", "a\u2028b\u2029c", "a_b_c", false},
		{"zero width joiner kept", "family\u200demoji", "family\u200demoji", false},
		{"leading dot kept", ".env", ".env", false},
		{"invalid utf-8", "bad\xff.txt", "", true},
		{"truncated utf-8", "bad\xe2\x82", "", true},
		{"control that hides a dot name", ".\x01", "._", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := safeFilenameFor("linux", c.in)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", c.in, got)
				}
				if msg := err.Error(); msg != EscapeControls(msg) {
					t.Fatalf("error text carries control bytes: %q", msg)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestSafeFilenameWindows(t *testing.T) {
	for _, c := range []struct {
		in, want string
		wantErr  bool
	}{
		{"report.pdf", "report.pdf", false},
		{"notes.txt:hidden", "", true},
		{"C:", "", true},
		{"CON", "_CON", false},
		{"con.txt", "_con.txt", false},
		{"NUL.tar.gz", "_NUL.tar.gz", false},
		{"COM1", "_COM1", false},
		{"lpt9.log", "_lpt9.log", false},
		{"COM0", "COM0", false},
		{"CONSOLE.txt", "CONSOLE.txt", false},
		{"AUX .txt", "_AUX .txt", false},
	} {
		got, err := safeFilenameFor("windows", c.in)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("windows %q: got %q, %v; want %q, err=%v", c.in, got, err, c.want, c.wantErr)
		}
	}
	// The same names are ordinary files elsewhere.
	if got, err := safeFilenameFor("linux", "CON"); err != nil || got != "CON" {
		t.Errorf("linux CON: %q %v", got, err)
	}
	if got, err := safeFilenameFor("darwin", "a:b"); err != nil || got != "a:b" {
		t.Errorf("darwin a:b: %q %v", got, err)
	}
}

func TestEscapeControlsAndPrintable(t *testing.T) {
	for in, want := range map[string]string{
		"plain text, café ✓":  "plain text, café ✓",
		"a\x1b[31mred\x07":    `a\x1b[31mred\x07`,
		"line\r\nbreak":       `line\x0d\x0abreak`,
		"rtl\u202eoverride":   `rtl\u202eoverride`,
		"bad\xffbyte":         `bad\xffbyte`,
		"c1\u009bcsi":         `c1\x9bcsi`,
		"replacement \ufffd.": "replacement \ufffd.",
	} {
		if got := EscapeControls(in); got != want {
			t.Errorf("EscapeControls(%q) = %q, want %q", in, got, want)
		}
	}
	long := Printable(strings.Repeat("\x1b", 5000))
	if n := utf8.RuneCountInString(long); n > maxPrintable+3 {
		t.Fatalf("Printable returned %d characters", n)
	}
	if strings.ContainsRune(long, 0x1b) {
		t.Fatal("Printable left an escape byte in")
	}
	if got := Printable("short"); got != "short" {
		t.Fatalf("Printable(short) = %q", got)
	}
	if got := Printable(strings.Repeat("é", 300)); utf8.RuneCountInString(got) != maxPrintable+3 || !strings.HasSuffix(got, "...") {
		t.Fatalf("Printable(long) has %d characters", utf8.RuneCountInString(got))
	}
}

func FuzzSafeFilename(f *testing.F) {
	for _, seed := range []string{
		"report.pdf", "", ".", "..", "../etc/passwd", "a/b", `a\b`, "x\x1b]0;t\x07", "a\u202eb", "bad\xff", ".env",
		" ..", ". ", "CON", "a:b", "\ufeff", "a\x00b", strings.Repeat("n", 300),
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		for _, goos := range []string{"linux", "windows"} {
			name, err := safeFilenameFor(goos, raw)
			if err != nil {
				if msg := err.Error(); msg != EscapeControls(msg) {
					t.Fatalf("error text carries control bytes: %q", msg)
				}
				continue
			}
			if name == "" || name == "." || name == ".." {
				t.Fatalf("%q gave %q", raw, name)
			}
			if !utf8.ValidString(name) {
				t.Fatalf("%q gave invalid UTF-8 %q", raw, name)
			}
			if strings.ContainsAny(name, `/\`) {
				t.Fatalf("%q gave a separator in %q", raw, name)
			}
			for _, r := range name {
				if isControlRune(r) {
					t.Fatalf("%q gave control character %U in %q", raw, r, name)
				}
			}
			if filepath.Clean(name) != name {
				t.Fatalf("%q gave %q, which Clean rewrites", raw, name)
			}
			if filepath.Base(filepath.Join("dest", name)) != name {
				t.Fatalf("%q gave %q, which does not stay inside the destination", raw, name)
			}
			if goos == "windows" && (strings.ContainsRune(name, ':') || isWindowsDeviceName(name)) {
				t.Fatalf("%q gave %q on windows", raw, name)
			}
		}
	})
}
