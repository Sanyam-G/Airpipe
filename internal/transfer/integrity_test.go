package transfer

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// scripted feeds recvFile a fixed list of messages, then a read error.
func scripted(msgs ...Message) msgReader {
	return func() (Message, error) {
		if len(msgs) == 0 {
			return Message{}, io.ErrUnexpectedEOF
		}
		m := msgs[0]
		msgs = msgs[1:]
		return m, nil
	}
}

func metaMsg(t *testing.T, name string, size int64) Message {
	t.Helper()
	m, err := NewMetadataMessage(name, size, int((size+ChunkSize-1)/ChunkSize))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestRecvFileExactSizeIsSaved(t *testing.T) {
	dir := t.TempDir()
	path, err := (&Receiver{}).recvFile(scripted(
		metaMsg(t, "ok.bin", 10), NewChunkMessage([]byte("hello")), NewChunkMessage([]byte("world")), NewCompleteMessage(),
	), dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "helloworld" {
		t.Fatalf("content = %q", got)
	}
	if names := dirNames(t, dir); len(names) != 1 || names[0] != "ok.bin" {
		t.Fatalf("destination holds %v, want only ok.bin", names)
	}
}

func TestRecvFileEmptyFile(t *testing.T) {
	dir := t.TempDir()
	path, err := (&Receiver{}).recvFile(scripted(metaMsg(t, "empty.txt", 0), NewCompleteMessage()), dir, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatalf("empty file: %v %v", info, err)
	}
}

func TestRecvFileOversizeIsRejectedBeforeWriting(t *testing.T) {
	dir := t.TempDir()
	big := bytes.Repeat([]byte("x"), ChunkSize)
	msgs := []Message{metaMsg(t, "small.txt", 10)}
	for i := 0; i < 300; i++ {
		msgs = append(msgs, NewChunkMessage(big))
	}
	msgs = append(msgs, NewCompleteMessage())
	_, err := (&Receiver{}).recvFile(scripted(msgs...), dir, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "more than the 10 bytes") {
		t.Fatalf("err = %v, want a declared-size error", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("destination holds %v, want nothing", names)
	}
}

func TestRecvFileShortIsRejected(t *testing.T) {
	dir := t.TempDir()
	_, err := (&Receiver{}).recvFile(scripted(metaMsg(t, "short.bin", 10), NewChunkMessage([]byte("hello")), NewCompleteMessage()), dir, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "received 5 of 10 bytes") {
		t.Fatalf("err = %v, want an incomplete-transfer error", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("destination holds %v, want nothing", names)
	}
}

func TestRecvFileNegativeSize(t *testing.T) {
	dir := t.TempDir()
	if _, err := (&Receiver{}).recvFile(scripted(metaMsg(t, "neg.bin", -1), NewCompleteMessage()), dir, nil, nil); err == nil {
		t.Fatal("negative size was accepted")
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("destination holds %v, want nothing", names)
	}
}

func TestRecvFileRepeatedMetadata(t *testing.T) {
	dir := t.TempDir()
	var msgs []Message
	for i := 0; i < 400; i++ {
		msgs = append(msgs, metaMsg(t, "orphan.txt", 5))
	}
	msgs = append(msgs, NewChunkMessage([]byte("hello")), NewCompleteMessage())
	_, err := (&Receiver{}).recvFile(scripted(msgs...), dir, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "second file") {
		t.Fatalf("err = %v, want a repeated-metadata error", err)
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("destination holds %v, want nothing", names)
	}
}

func TestRecvFileCompleteBeforeMetadata(t *testing.T) {
	dir := t.TempDir()
	if _, err := (&Receiver{}).recvFile(scripted(NewCompleteMessage()), dir, nil, nil); err == nil {
		t.Fatal("complete before metadata was accepted")
	}
	if _, err := (&Receiver{}).recvFile(scripted(NewChunkMessage([]byte("x"))), dir, nil, nil); err == nil {
		t.Fatal("chunk before metadata was accepted")
	}
	if names := dirNames(t, dir); len(names) != 0 {
		t.Fatalf("destination holds %v, want nothing", names)
	}
}

func TestRecvFileDanglingSymlinkIsNotFollowed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := t.TempDir()
	dest := filepath.Join(root, "dest")
	outside := filepath.Join(root, "outside")
	for _, d := range []string{dest, outside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	victim := filepath.Join(outside, "victim.txt")
	for _, link := range []string{"notes.txt", "notes.txt.part"} {
		if err := os.Symlink(victim, filepath.Join(dest, link)); err != nil {
			t.Fatal(err)
		}
	}
	path, err := (&Receiver{}).recvFile(scripted(metaMsg(t, "notes.txt", 5), NewChunkMessage([]byte("hello")), NewCompleteMessage()), dest, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "notes(1).txt" {
		t.Fatalf("saved as %s, want notes(1).txt next to the link", filepath.Base(path))
	}
	if _, err := os.Lstat(victim); !os.IsNotExist(err) {
		t.Fatalf("the link target outside the destination was created: %v", err)
	}
	if target, err := os.Readlink(filepath.Join(dest, "notes.txt")); err != nil || target != victim {
		t.Fatalf("the existing link changed: %q %v", target, err)
	}
}

func TestSaveFileSymlinkAndNoReplace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := t.TempDir()
	victim := filepath.Join(root, "victim.txt")
	dest := filepath.Join(root, "dest")
	if err := os.Mkdir(dest, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dest, "a.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "b.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := SaveFile(dest, "a.txt", []byte("one"))
	if err != nil || filepath.Base(a) != "a(1).txt" {
		t.Fatalf("a: %s %v", a, err)
	}
	b, err := SaveFile(dest, "b.txt", []byte("two"))
	if err != nil || filepath.Base(b) != "b(1).txt" {
		t.Fatalf("b: %s %v", b, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dest, "b.txt")); string(got) != "mine" {
		t.Fatalf("existing file was replaced: %q", got)
	}
	if _, err := os.Lstat(victim); !os.IsNotExist(err) {
		t.Fatal("the link target was created")
	}
	for _, name := range dirNames(t, dest) {
		if strings.HasSuffix(name, partSuffix) {
			t.Fatalf("part file left behind: %s", name)
		}
	}
}

func TestSaveFileLongName(t *testing.T) {
	dir := t.TempDir()
	name := strings.Repeat("é", 120) + ".txt" // 244 bytes: fits, but not with ".part" added
	path, err := SaveFile(dir, name, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != name {
		t.Fatalf("saved as %q", filepath.Base(path))
	}
}
