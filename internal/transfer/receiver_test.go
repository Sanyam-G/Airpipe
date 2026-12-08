package transfer

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

// movedName moves a fresh part file onto want and returns the name it got.
func movedName(t *testing.T, dir, want string) string {
	t.Helper()
	from := filepath.Join(dir, "incoming.part")
	if err := os.WriteFile(from, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := moveNoReplace(from, filepath.Join(dir, want))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(from); !os.IsNotExist(err) {
		t.Fatalf("part file still there after the move: %v", err)
	}
	return filepath.Base(got)
}

func TestMoveNoReplaceNoConflict(t *testing.T) {
	if got := movedName(t, t.TempDir(), "report.pdf"); got != "report.pdf" {
		t.Fatalf("got %s", got)
	}
}

func TestMoveNoReplaceSingleConflict(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "report.pdf"), []byte("existing"), 0644)
	if got := movedName(t, dir, "report.pdf"); got != "report(1).pdf" {
		t.Fatalf("got %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "report.pdf")); string(b) != "existing" {
		t.Fatalf("existing file was replaced: %q", b)
	}
}

func TestMoveNoReplaceMultipleConflicts(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "data.csv"), []byte("v1"), 0644)
	os.WriteFile(filepath.Join(dir, "data(1).csv"), []byte("v2"), 0644)
	os.WriteFile(filepath.Join(dir, "data(2).csv"), []byte("v3"), 0644)
	if got := movedName(t, dir, "data.csv"); got != "data(3).csv" {
		t.Fatalf("got %s", got)
	}
}

func TestMoveNoReplaceNoExtension(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Makefile"), []byte("existing"), 0644)
	if got := movedName(t, dir, "Makefile"); got != "Makefile(1)" {
		t.Fatalf("got %s", got)
	}
}

func TestReceiveFileBadDir(t *testing.T) {
	r := &Receiver{}
	_, err := r.ReceiveFile("/nonexistent/path/that/doesnt/exist", nil)
	if err == nil {
		t.Fatal("expected error for nonexistent directory")
	}
}

func TestReceiveFileNotADir(t *testing.T) {
	dir := t.TempDir()
	filePath := filepath.Join(dir, "afile.txt")
	os.WriteFile(filePath, []byte("hi"), 0644)

	r := &Receiver{}
	_, err := r.ReceiveFile(filePath, nil)
	if err == nil {
		t.Fatal("expected error when dest is a file, not a directory")
	}
}

func TestSafeFilename(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"plain", "report.pdf", "report.pdf", false},
		{"with spaces", "my file.txt", "my file.txt", false},
		{"unicode", "café.md", "café.md", false},
		{"relative traversal", "../etc/passwd", "", true},
		{"deeper traversal", "../../../../etc/shadow", "", true},
		{"absolute", "/etc/passwd", "", true},
		{"windows absolute", "C:\\Windows\\System32", "", true},
		{"null byte", "good\x00.txt", "", true},
		{"dot", ".", "", true},
		{"double dot", "..", "", true},
		{"empty", "", "", true},
		{"slash only", "/", "", true},
		{"nested", "sub/dir/file.txt", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := SafeFilename(c.in)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got %q", c.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", c.in, err)
			}
			if got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestInterruptedReceiveRemovesPartialFile(t *testing.T) {
	dir := t.TempDir()
	meta, err := NewMetadataMessage("half.bin", 10, 2)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []Message{meta, NewChunkMessage([]byte("hello"))}
	read := func() (Message, error) {
		if len(msgs) == 0 {
			return Message{}, io.ErrUnexpectedEOF
		}
		m := msgs[0]
		msgs = msgs[1:]
		return m, nil
	}
	if _, err := (&Receiver{}).recvFile(read, dir, nil, nil); err == nil {
		t.Fatal("interrupted transfer should fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "half.bin")); !os.IsNotExist(err) {
		t.Fatalf("partial file left behind: %v", err)
	}
}
