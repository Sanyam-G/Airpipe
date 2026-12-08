package transfer

import (
	"bytes"
	"testing"
)

func TestEncodeDecodeRoundtrip(t *testing.T) {
	tests := []struct {
		name    string
		msgType MessageType
		payload []byte
	}{
		{"metadata", MsgTypeMetadata, []byte(`{"filename":"test.txt","size":100,"chunks":2}`)},
		{"chunk", MsgTypeChunk, []byte("file data here")},
		{"ready", MsgTypeReady, nil},
		{"complete", MsgTypeComplete, nil},
		{"error", MsgTypeError, []byte("something broke")},
		{"empty chunk", MsgTypeChunk, []byte{}},
		{"large payload", MsgTypeChunk, bytes.Repeat([]byte("x"), 64*1024)},
		{"session_end", MsgTypeSessionEnd, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msg := Message{Type: tt.msgType, Payload: tt.payload}
			encoded := EncodeMessage(msg)
			decoded, err := DecodeMessage(encoded)
			if err != nil {
				t.Fatalf("DecodeMessage failed: %v", err)
			}
			if decoded.Type != tt.msgType {
				t.Fatalf("type mismatch: got %d, want %d", decoded.Type, tt.msgType)
			}
			if !bytes.Equal(decoded.Payload, tt.payload) {
				t.Fatalf("payload mismatch")
			}
		})
	}
}

func TestDecodeMessageTooShort(t *testing.T) {
	_, err := DecodeMessage([]byte{0x01, 0x00})
	if err == nil {
		t.Fatal("expected error for short message")
	}
}

func TestDecodeMessageIncomplete(t *testing.T) {
	// Header says 100 bytes but only 5 bytes total
	data := []byte{0x01, 0x00, 0x00, 0x00, 0x64}
	_, err := DecodeMessage(data)
	if err == nil {
		t.Fatal("expected error for incomplete message")
	}
}

func TestNewMetadataMessage(t *testing.T) {
	msg, err := NewMetadataMessage("photo.jpg", 1024, 1)
	if err != nil {
		t.Fatalf("NewMetadataMessage failed: %v", err)
	}
	if msg.Type != MsgTypeMetadata {
		t.Fatalf("expected MsgTypeMetadata, got %d", msg.Type)
	}

	meta, err := ParseMetadata(msg.Payload)
	if err != nil {
		t.Fatalf("ParseMetadata failed: %v", err)
	}
	if meta.Filename != "photo.jpg" || meta.Size != 1024 || meta.Chunks != 1 {
		t.Fatalf("metadata mismatch: %+v", meta)
	}
}

func TestNewChunkMessage(t *testing.T) {
	data := []byte("chunk data")
	msg := NewChunkMessage(data)
	if msg.Type != MsgTypeChunk {
		t.Fatalf("expected MsgTypeChunk")
	}
	if !bytes.Equal(msg.Payload, data) {
		t.Fatal("payload mismatch")
	}
}

func TestNewReadyMessage(t *testing.T) {
	msg := NewReadyMessage()
	if msg.Type != MsgTypeReady {
		t.Fatalf("expected MsgTypeReady")
	}
}

func TestNewCompleteMessage(t *testing.T) {
	msg := NewCompleteMessage()
	if msg.Type != MsgTypeComplete {
		t.Fatalf("expected MsgTypeComplete")
	}
}

func TestNewErrorMessage(t *testing.T) {
	msg := NewErrorMessage("failed")
	if msg.Type != MsgTypeError {
		t.Fatalf("expected MsgTypeError")
	}
	if string(msg.Payload) != "failed" {
		t.Fatalf("expected 'failed', got %q", string(msg.Payload))
	}
}

func TestNewSessionEndMessage(t *testing.T) {
	msg := NewSessionEndMessage()
	if msg.Type != MsgTypeSessionEnd {
		t.Fatalf("expected MsgTypeSessionEnd")
	}
}

func TestParseMetadataInvalid(t *testing.T) {
	_, err := ParseMetadata([]byte("not json"))
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestNewVersionMessage(t *testing.T) {
	msg := NewVersionMessage()
	if msg.Type != MsgTypeVersion {
		t.Fatalf("expected MsgTypeVersion, got %d", msg.Type)
	}
	if len(msg.Payload) != 1 || msg.Payload[0] != ProtocolVersion {
		t.Fatalf("expected payload [%d], got %v", ProtocolVersion, msg.Payload)
	}

	// Roundtrip
	encoded := EncodeMessage(msg)
	decoded, err := DecodeMessage(encoded)
	if err != nil {
		t.Fatalf("roundtrip failed: %v", err)
	}
	if decoded.Type != MsgTypeVersion || decoded.Payload[0] != ProtocolVersion {
		t.Fatalf("roundtrip mismatch: %+v", decoded)
	}
}

func TestEncodeMessageHeaderFormat(t *testing.T) {
	payload := []byte("test")
	msg := Message{Type: MsgTypeChunk, Payload: payload}
	encoded := EncodeMessage(msg)

	if encoded[0] != byte(MsgTypeChunk) {
		t.Fatal("first byte should be message type")
	}
	// payload length in big-endian: 4 bytes
	if encoded[1] != 0 || encoded[2] != 0 || encoded[3] != 0 || encoded[4] != 4 {
		t.Fatalf("length encoding wrong: %v", encoded[1:5])
	}
}

// A declared length near 4 GiB used to wrap in uint32 and slice out of range.
func TestDecodeMessageHugeDeclaredLength(t *testing.T) {
	for _, n := range []uint32{0xFFFFFFFF, 0xFFFFFFFB, 0xFFFFFFFC, 0x80000000} {
		data := []byte{byte(MsgTypeChunk), byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n), 'x', 'y'}
		if _, err := DecodeMessage(data); err == nil {
			t.Fatalf("length %#x: expected an error", n)
		}
	}
}

func FuzzDecodeMessage(f *testing.F) {
	meta, _ := NewMetadataMessage("report.pdf", 1234, 1)
	for _, m := range []Message{meta, NewChunkMessage([]byte("data")), NewCompleteMessage(), NewVersionMessage(), NewP2PFailMessage("x"), NewSessionEndMessage()} {
		f.Add(EncodeMessage(m))
	}
	f.Add([]byte{})
	f.Add([]byte{0x10, 0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0x10, 0xff, 0xff, 0xff, 0xfb, 1, 2, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		msg, err := DecodeMessage(data)
		if err != nil {
			return
		}
		if len(msg.Payload) > len(data)-5 {
			t.Fatalf("payload of %d bytes from %d bytes of input", len(msg.Payload), len(data))
		}
		// Decoding ignores bytes after the declared payload; the rest must re-encode identically.
		again := EncodeMessage(msg)
		if !bytes.Equal(again, data[:len(again)]) {
			t.Fatalf("re-encoded message differs from its input")
		}
		if msg.Type == MsgTypeMetadata {
			ParseMetadata(msg.Payload)
		}
	})
}

func FuzzParseMetadata(f *testing.F) {
	meta, _ := NewMetadataMessage("report.pdf", 1234, 1)
	f.Add(meta.Payload)
	f.Add([]byte(`{"filename":"a","size":-1,"chunks":0}`))
	f.Add([]byte(`{"filename":"\u202e","size":9223372036854775807,"chunks":2147483647}`))
	f.Add([]byte(`{"filename":5}`))
	f.Add([]byte(`[]`))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, payload []byte) {
		meta, err := ParseMetadata(payload)
		if err != nil {
			return
		}
		// Whatever was accepted must survive the encoder and parse to the same value.
		msg, err := NewMetadataMessage(meta.Filename, meta.Size, meta.Chunks)
		if err != nil {
			t.Fatalf("re-encode: %v", err)
		}
		again, err := ParseMetadata(msg.Payload)
		if err != nil {
			t.Fatalf("re-parse: %v", err)
		}
		third, _ := NewMetadataMessage(again.Filename, again.Size, again.Chunks)
		if !bytes.Equal(third.Payload, msg.Payload) {
			t.Fatalf("metadata does not re-encode consistently: %s vs %s", third.Payload, msg.Payload)
		}
		// The name goes through the same filter a receiver applies; it must not panic.
		if name, err := SafeFilename(meta.Filename); err == nil && name == "" {
			t.Fatal("SafeFilename accepted an empty name")
		}
	})
}
