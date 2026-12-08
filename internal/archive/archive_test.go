package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

func TestZipSingleFile(t *testing.T) {
	tmp := t.TempDir()
	f := filepath.Join(tmp, "test.txt")
	os.WriteFile(f, []byte("hello"), 0644)

	zipPath, err := ZipPaths([]string{f})
	if err != nil {
		t.Fatalf("ZipPaths failed: %v", err)
	}
	defer os.Remove(zipPath)

	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("failed to open zip: %v", err)
	}
	defer r.Close()

	if len(r.File) != 1 {
		t.Fatalf("expected 1 file in zip, got %d", len(r.File))
	}
	if r.File[0].Name != "test.txt" {
		t.Fatalf("expected test.txt, got %s", r.File[0].Name)
	}
}

func TestZipMultipleFiles(t *testing.T) {
	tmp := t.TempDir()
	os.WriteFile(filepath.Join(tmp, "a.txt"), []byte("aaa"), 0644)
	os.WriteFile(filepath.Join(tmp, "b.txt"), []byte("bbb"), 0644)

	zipPath, err := ZipPaths([]string{
		filepath.Join(tmp, "a.txt"),
		filepath.Join(tmp, "b.txt"),
	})
	if err != nil {
		t.Fatalf("ZipPaths failed: %v", err)
	}
	defer os.Remove(zipPath)

	r, _ := zip.OpenReader(zipPath)
	defer r.Close()

	if len(r.File) != 2 {
		t.Fatalf("expected 2 files in zip, got %d", len(r.File))
	}
}

func TestZipDirectory(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "mydir")
	os.MkdirAll(filepath.Join(dir, "sub"), 0755)
	os.WriteFile(filepath.Join(dir, "root.txt"), []byte("root"), 0644)
	os.WriteFile(filepath.Join(dir, "sub", "nested.txt"), []byte("nested"), 0644)

	zipPath, err := ZipPaths([]string{dir})
	if err != nil {
		t.Fatalf("ZipPaths failed: %v", err)
	}
	defer os.Remove(zipPath)

	r, _ := zip.OpenReader(zipPath)
	defer r.Close()

	if len(r.File) != 2 {
		t.Fatalf("expected 2 files in zip, got %d", len(r.File))
	}

	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
	}
	if !names["mydir/root.txt"] {
		t.Fatal("missing mydir/root.txt")
	}
	if !names["mydir/sub/nested.txt"] {
		t.Fatal("missing mydir/sub/nested.txt")
	}
}

func TestZipNonexistent(t *testing.T) {
	_, err := ZipPaths([]string{"/nonexistent/file.txt"})
	if err == nil {
		t.Fatal("expected error for nonexistent path")
	}
}

func TestZipRefusesSymlinkAtTopLevel(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "target.txt")
	os.WriteFile(target, []byte("secret"), 0644)
	link := filepath.Join(tmp, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	_, err := ZipPaths([]string{link})
	if err == nil {
		t.Fatal("expected ZipPaths to refuse a top-level symlink")
	}
}

func TestZipSkipsSymlinksInsideDirectory(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "bundle")
	os.MkdirAll(dir, 0755)
	os.WriteFile(filepath.Join(dir, "real.txt"), []byte("visible"), 0644)

	// symlink pointing outside the dir, should not be followed into the zip
	outside := filepath.Join(tmp, "sensitive.txt")
	os.WriteFile(outside, []byte("do-not-leak"), 0644)
	if err := os.Symlink(outside, filepath.Join(dir, "leak.txt")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	zipPath, err := ZipPaths([]string{dir})
	if err != nil {
		t.Fatalf("ZipPaths failed: %v", err)
	}
	defer os.Remove(zipPath)

	r, _ := zip.OpenReader(zipPath)
	defer r.Close()

	names := map[string]bool{}
	for _, f := range r.File {
		names[f.Name] = true
	}
	if !names["bundle/real.txt"] {
		t.Fatal("missing bundle/real.txt")
	}
	if names["bundle/leak.txt"] {
		t.Fatal("symlink leak.txt should have been skipped but was archived")
	}
}

func TestZipPathsContextStopsAndRemovesTheTempFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	src := filepath.Join(t.TempDir(), "folder")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "a.bin"), make([]byte, 1<<20), 0o644)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ZipPathsContext(ctx, []string{src}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled zip: %v", err)
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 0 {
		t.Fatalf("temp file left behind: %v", left[0].Name())
	}
	// Not cancelled: the zip is written.
	path, err := ZipPathsContext(context.Background(), []string{src})
	if err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
}

// zipEntries returns name -> entry for the archive made from paths.
func zipEntries(t *testing.T, paths ...string) (map[string]*zip.File, func()) {
	t.Helper()
	zipPath, err := ZipPaths(paths)
	if err != nil {
		t.Fatalf("ZipPaths: %v", err)
	}
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*zip.File{}
	for _, f := range r.File {
		if _, dup := out[f.Name]; dup {
			t.Errorf("entry name appears twice: %q", f.Name)
		}
		out[f.Name] = f
	}
	return out, func() { r.Close(); os.Remove(zipPath) }
}

func write(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readEntry(t *testing.T, f *zip.File) []byte {
	t.Helper()
	rc, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %s: %v", f.Name, err)
	}
	return b
}

func TestZipNestedFoldersUseForwardSlashes(t *testing.T) {
	tmp := t.TempDir()
	write(t, filepath.Join(tmp, "album", "a.txt"), []byte("a"))
	write(t, filepath.Join(tmp, "album", "2024", "june", "b.txt"), []byte("b"))
	write(t, filepath.Join(tmp, "album", "2024", "c.txt"), []byte("c"))

	entries, done := zipEntries(t, filepath.Join(tmp, "album"))
	defer done()
	for _, want := range []string{"album/a.txt", "album/2024/june/b.txt", "album/2024/c.txt"} {
		if entries[want] == nil {
			t.Errorf("missing entry %q; have %v", want, keys(entries))
		}
	}
	for name := range entries {
		if strings.Contains(name, `\`) || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
			t.Errorf("entry name %q is not a relative forward-slash path", name)
		}
	}
	if got := readEntry(t, entries["album/2024/june/b.txt"]); string(got) != "b" {
		t.Errorf("content = %q", got)
	}
}

func keys(m map[string]*zip.File) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestZipKeepsModificationTimeAndMode(t *testing.T) {
	tmp := t.TempDir()
	script := filepath.Join(tmp, "run.sh")
	write(t, script, []byte("#!/bin/sh\n"))
	when := time.Date(2023, 5, 17, 9, 30, 0, 0, time.UTC)
	if err := os.Chtimes(script, when, when); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}

	entries, done := zipEntries(t, script)
	defer done()
	e := entries["run.sh"]
	if e == nil {
		t.Fatalf("entries: %v", keys(entries))
	}
	if !e.Modified.Equal(when) {
		t.Errorf("modified = %s, want %s", e.Modified.UTC(), when)
	}
	if runtime.GOOS != "windows" && e.Mode().Perm() != 0o755 {
		t.Errorf("mode = %v, want -rwxr-xr-x", e.Mode())
	}
}

func TestZipDuplicateNamesGetANumber(t *testing.T) {
	tmp := t.TempDir()
	write(t, filepath.Join(tmp, "one", "notes.txt"), []byte("first"))
	write(t, filepath.Join(tmp, "two", "notes.txt"), []byte("second"))
	write(t, filepath.Join(tmp, "three", "notes.txt"), []byte("third"))
	write(t, filepath.Join(tmp, "x", "photos", "p.jpg"), []byte("x"))
	write(t, filepath.Join(tmp, "y", "photos", "p.jpg"), []byte("y"))
	write(t, filepath.Join(tmp, "one", "Makefile"), []byte("m1"))
	write(t, filepath.Join(tmp, "two", "Makefile"), []byte("m2"))

	entries, done := zipEntries(t,
		filepath.Join(tmp, "one", "notes.txt"), filepath.Join(tmp, "two", "notes.txt"), filepath.Join(tmp, "three", "notes.txt"),
		filepath.Join(tmp, "x", "photos"), filepath.Join(tmp, "y", "photos"),
		filepath.Join(tmp, "one", "Makefile"), filepath.Join(tmp, "two", "Makefile"),
	)
	defer done()
	want := map[string]string{
		"notes.txt": "first", "notes (1).txt": "second", "notes (2).txt": "third",
		"photos/p.jpg": "x", "photos (1)/p.jpg": "y",
		"Makefile": "m1", "Makefile (1)": "m2",
	}
	if len(entries) != len(want) {
		t.Fatalf("entries = %v", keys(entries))
	}
	for name, content := range want {
		if entries[name] == nil {
			t.Errorf("missing %q; have %v", name, keys(entries))
			continue
		}
		if got := readEntry(t, entries[name]); string(got) != content {
			t.Errorf("%s = %q, want %q", name, got, content)
		}
	}
}

func TestZipUnicodeNames(t *testing.T) {
	tmp := t.TempDir()
	names := []string{"résumé.pdf", "写真/東京.txt", "заметки.md"}
	for _, n := range names {
		write(t, filepath.Join(tmp, "docs", filepath.FromSlash(n)), []byte(n))
	}
	entries, done := zipEntries(t, filepath.Join(tmp, "docs"))
	defer done()
	for _, n := range names {
		e := entries["docs/"+n]
		if e == nil {
			t.Errorf("missing %q; have %v", "docs/"+n, keys(entries))
			continue
		}
		if e.NonUTF8 {
			t.Errorf("%q is not flagged as UTF-8", n)
		}
		if got := readEntry(t, e); string(got) != n {
			t.Errorf("content of %q = %q", n, got)
		}
	}
}

// Text still compresses; data that does not compress is stored, so the
// archive is no larger than its input plus the per-entry records.
func TestZipDeflatesTextAndStoresIncompressibleData(t *testing.T) {
	tmp := t.TempDir()
	text := bytes.Repeat([]byte("the quick brown fox jumps over the lazy dog\n"), 20000) // 880 KB
	noise := make([]byte, 3<<20)
	rand.Read(noise)
	write(t, filepath.Join(tmp, "mix", "log.txt"), text)
	write(t, filepath.Join(tmp, "mix", "video.bin"), noise)
	write(t, filepath.Join(tmp, "mix", "empty"), nil)

	entries, done := zipEntries(t, filepath.Join(tmp, "mix"))
	defer done()
	log, video, empty := entries["mix/log.txt"], entries["mix/video.bin"], entries["mix/empty"]
	if log == nil || video == nil || empty == nil {
		t.Fatalf("entries: %v", keys(entries))
	}
	if log.Method != zip.Deflate || log.CompressedSize64 > uint64(len(text))/10 {
		t.Errorf("text: method %d, %d bytes compressed of %d", log.Method, log.CompressedSize64, len(text))
	}
	if video.Method != zip.Store || video.CompressedSize64 != uint64(len(noise)) {
		t.Errorf("noise: method %d, %d bytes of %d", video.Method, video.CompressedSize64, len(noise))
	}
	if !bytes.Equal(readEntry(t, log), text) || !bytes.Equal(readEntry(t, video), noise) || len(readEntry(t, empty)) != 0 {
		t.Error("content differs after the round trip")
	}
}

func TestZipOfIncompressibleDataIsAtMostAKilobyteLarger(t *testing.T) {
	tmp := t.TempDir()
	noise := make([]byte, 8<<20)
	rand.Read(noise)
	src := filepath.Join(tmp, "big", "blob.bin")
	write(t, src, noise)
	zipPath, err := ZipPaths([]string{filepath.Join(tmp, "big")})
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(zipPath)
	st, _ := os.Stat(zipPath)
	if extra := st.Size() - int64(len(noise)); extra < 0 || extra > 1024 {
		t.Fatalf("archive is %d bytes larger than its %d-byte input", extra, len(noise))
	}
}

// ".", ".." and a trailing separator name the folder they point at. Before,
// ".." produced entries named "../file" and "dir/" lost its folder.
func TestZipDotPathsUseTheRealFolderName(t *testing.T) {
	tmp := t.TempDir()
	write(t, filepath.Join(tmp, "project", "a.txt"), []byte("a"))
	write(t, filepath.Join(tmp, "project", "sub", "b.txt"), []byte("b"))
	t.Chdir(filepath.Join(tmp, "project", "sub"))

	for _, arg := range []string{"..", filepath.Join("..", "..", "project") + string(filepath.Separator)} {
		entries, done := zipEntries(t, arg)
		if entries["project/a.txt"] == nil || entries["project/sub/b.txt"] == nil || len(entries) != 2 {
			t.Errorf("%q: entries = %v", arg, keys(entries))
		}
		done()
	}
	entries, done := zipEntries(t, ".")
	defer done()
	if entries["sub/b.txt"] == nil || len(entries) != 1 {
		t.Errorf(`".": entries = %v`, keys(entries))
	}
}
