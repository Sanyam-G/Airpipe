package transfer

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
)

// sentFrames runs streamFile for path and returns the decoded frames it
// wrote. change runs once, after the first chunk went out.
func sentFrames(t *testing.T, path string, change func()) ([]Message, error) {
	t.Helper()
	key := make([]byte, crypto.KeySize)
	rand.Read(key)
	s := NewSender("", "", key)
	var frames []Message
	capture := func(wire []byte) error {
		plain, err := crypto.Decrypt(wire, key)
		if err != nil {
			t.Fatal(err)
		}
		msg, err := DecodeMessage(plain)
		if err != nil {
			t.Fatal(err)
		}
		msg.Payload = append([]byte(nil), msg.Payload...)
		frames = append(frames, msg)
		return nil
	}
	changed := false
	err := s.streamFile(capture, Item{Path: path}, func(sent, total int64) {
		if !changed {
			changed = true
			change()
		}
	})
	return frames, err
}

func writeRandom(t *testing.T, size int) string {
	t.Helper()
	data := make([]byte, size)
	rand.Read(data)
	path := filepath.Join(t.TempDir(), "log.bin")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A file that grows while it is sent goes out as it was when it was opened:
// exactly the declared bytes, so a receiver that enforces the declared size
// saves it instead of refusing it.
func TestSendingAFileThatGrowsSendsTheDeclaredSize(t *testing.T) {
	path := writeRandom(t, 3*ChunkSize)
	original, _ := os.ReadFile(path)
	frames, err := sentFrames(t, path, func() {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write(bytes.Repeat([]byte("more\n"), 50000))
		f.Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := ParseMetadata(frames[0].Payload)
	if err != nil {
		t.Fatal(err)
	}
	var body []byte
	for _, f := range frames[1 : len(frames)-1] {
		if f.Type != MsgTypeChunk {
			t.Fatalf("frame type %#x in the middle", f.Type)
		}
		body = append(body, f.Payload...)
	}
	if last := frames[len(frames)-1]; last.Type != MsgTypeComplete {
		t.Fatalf("last frame %#x, want Complete", last.Type)
	}
	if int64(len(body)) != meta.Size || !bytes.Equal(body, original) {
		t.Fatalf("sent %d bytes for a declared %d", len(body), meta.Size)
	}
}

// A file that shrinks while it is sent cannot deliver what was declared: the
// sender stops with an error about the file, sends no Complete, and does not
// report a connection problem.
func TestSendingAFileThatShrinksFails(t *testing.T) {
	path := writeRandom(t, 3*ChunkSize)
	frames, err := sentFrames(t, path, func() {
		if err := os.Truncate(path, ChunkSize+10); err != nil {
			t.Fatal(err)
		}
	})
	if err == nil {
		t.Fatal("a file that shrank was reported as sent")
	}
	if IsConnectionError(err) {
		t.Fatalf("reported as a connection error: %v", err)
	}
	for _, f := range frames {
		if f.Type == MsgTypeComplete {
			t.Fatal("Complete was sent for a short file")
		}
	}
}
