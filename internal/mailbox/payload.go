// Package mailbox defines the ciphertext-before-encryption payloads for relay mailbox mode.
package mailbox

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	magicAMB2       = "AMB2"
	MaxFilesPerSend = 256
	MaxFilenameLen  = 4095
	MaxFilePayload  = 500 << 20 // must stay within relay max upload after encryption overhead
)

// Entry is one file inside an AMB2 mailbox blob (plaintext before Encrypt).
type Entry struct {
	Name    string
	Content []byte
}

var ErrInvalidPayload = errors.New("mailbox: invalid decrypted payload")

// File names one file and its size before its content is read.
type File struct {
	Name string
	Size int64
}

// PlainSize is the length of the plaintext Pack produces for files: the
// legacy single-file layout, or an AMB2 bundle when bundle is set. It fails
// for the same inputs the encoders reject, so a caller can check sizes before
// reading anything.
func PlainSize(files []File, bundle bool) (int64, error) {
	if len(files) == 0 {
		return 0, fmt.Errorf("mailbox: no entries")
	}
	if !bundle && len(files) != 1 {
		return 0, fmt.Errorf("mailbox: the single-file layout holds one file, got %d", len(files))
	}
	if len(files) > MaxFilesPerSend {
		return 0, fmt.Errorf("mailbox: at most %d files", MaxFilesPerSend)
	}
	var total, content int64
	if bundle {
		total = int64(len(magicAMB2)) + 4
	}
	for _, f := range files {
		if len(f.Name) < 1 || len(f.Name) > MaxFilenameLen {
			return 0, fmt.Errorf("mailbox: invalid filename %q", f.Name)
		}
		if f.Size < 0 || f.Size > MaxFilePayload {
			return 0, fmt.Errorf("mailbox: file too large: %s", f.Name)
		}
		content += f.Size
		if content > MaxFilePayload {
			return 0, fmt.Errorf("mailbox: combined size too large")
		}
		total += 4 + int64(len(f.Name)) + f.Size
		if bundle {
			total += 8
		}
	}
	return total, nil
}

// Pack builds the plaintext in one buffer of its final size. fill is called
// once per file, in order, with the part of the buffer that file's content
// occupies, so content can be read from disk straight into place.
func Pack(files []File, bundle bool, fill func(i int, dst []byte) error) ([]byte, error) {
	total, err := PlainSize(files, bundle)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, total)
	off := 0
	if bundle {
		off += copy(buf, magicAMB2)
		binary.BigEndian.PutUint32(buf[off:], uint32(len(files)))
		off += 4
	}
	for i, f := range files {
		binary.BigEndian.PutUint32(buf[off:], uint32(len(f.Name)))
		off += 4
		off += copy(buf[off:], f.Name)
		if bundle {
			binary.BigEndian.PutUint64(buf[off:], uint64(f.Size))
			off += 8
		}
		end := off + int(f.Size)
		if err := fill(i, buf[off:end:end]); err != nil {
			return nil, err
		}
		off = end
	}
	return buf, nil
}

// EncodeV1 is the legacy mailbox layout: fnLen BE32 | UTF-8 name | raw contents.
func EncodeV1(filename string, content []byte) ([]byte, error) {
	return Pack([]File{{Name: filename, Size: int64(len(content))}}, false, func(_ int, dst []byte) error {
		copy(dst, content)
		return nil
	})
}

// EncodeAMB2 bundles multiple entries as one plaintext before Encrypt.
func EncodeAMB2(entries []Entry) ([]byte, error) {
	files := make([]File, len(entries))
	for i, e := range entries {
		files[i] = File{Name: e.Name, Size: int64(len(e.Content))}
	}
	return Pack(files, true, func(i int, dst []byte) error {
		copy(dst, entries[i].Content)
		return nil
	})
}

// Decode returns one entry for legacy payloads or all entries for AMB2. The
// contents are copies.
func Decode(decryptedPlaintext []byte) ([]Entry, error) {
	entries, err := DecodeView(decryptedPlaintext)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].Content = append([]byte(nil), entries[i].Content...)
	}
	return entries, nil
}

// DecodeView is Decode without the copies: each Content is a slice of
// decryptedPlaintext, which the caller must leave alone while it is in use.
func DecodeView(decryptedPlaintext []byte) ([]Entry, error) {
	if len(decryptedPlaintext) < 4 {
		return nil, ErrInvalidPayload
	}
	if string(decryptedPlaintext[:4]) == magicAMB2 {
		return decodeAMB2(decryptedPlaintext[4:])
	}
	return decodeLegacyV1(decryptedPlaintext)
}

func decodeAMB2(rest []byte) ([]Entry, error) {
	if len(rest) < 4 {
		return nil, ErrInvalidPayload
	}
	n := binary.BigEndian.Uint32(rest[:4])
	rest = rest[4:]
	if n == 0 || n > MaxFilesPerSend {
		return nil, ErrInvalidPayload
	}
	out := make([]Entry, 0, n)
	for i := uint32(0); i < n; i++ {
		if len(rest) < 4 {
			return nil, ErrInvalidPayload
		}
		fnLen := int(binary.BigEndian.Uint32(rest[:4]))
		rest = rest[4:]
		if fnLen < 1 || fnLen > MaxFilenameLen || len(rest) < fnLen+8 {
			return nil, ErrInvalidPayload
		}
		name := string(rest[:fnLen])
		rest = rest[fnLen:]
		payloadLen := int(binary.BigEndian.Uint64(rest[:8]))
		rest = rest[8:]
		if payloadLen < 0 || len(rest) < payloadLen {
			return nil, ErrInvalidPayload
		}
		content := rest[:payloadLen:payloadLen]
		rest = rest[payloadLen:]
		out = append(out, Entry{Name: name, Content: content})
	}
	if len(rest) != 0 {
		return nil, ErrInvalidPayload
	}
	return out, nil
}

func decodeLegacyV1(plaintext []byte) ([]Entry, error) {
	if len(plaintext) < 4 {
		return nil, ErrInvalidPayload
	}
	fnLen := int(binary.BigEndian.Uint32(plaintext[:4]))
	if fnLen <= 0 || fnLen > MaxFilenameLen || len(plaintext) < 4+fnLen {
		return nil, ErrInvalidPayload
	}
	name := string(plaintext[4 : 4+fnLen])
	content := plaintext[4+fnLen:]
	return []Entry{{Name: name, Content: content}}, nil
}
