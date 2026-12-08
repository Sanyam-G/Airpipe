package mailbox_test

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/internal/mailbox"
)

// Canonical fixtures pinning the wire format. The JS side in
// internal/relay/static/airpipe-mailbox.js must produce byte-equal output.
const fixtureV1Hex = "0000000968656c6c6f2e747874776f726c64"

var fixtureV1Entry = mailbox.Entry{Name: "hello.txt", Content: []byte("world")}

const fixtureAMB2Hex = "414d42320000000300000005612e747874000000000000000568656c6c6f00000008646174612e62696e0000000000000004010203ff00000009636166c3a92e747874000000000000000bc3bc6ec4b163c3b664c3a9"

var fixtureAMB2Entries = []mailbox.Entry{
	{Name: "a.txt", Content: []byte("hello")},
	{Name: "data.bin", Content: []byte{0x01, 0x02, 0x03, 0xff}},
	{Name: "café.txt", Content: []byte("ünıcödé")},
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEncodeV1MatchesFixture(t *testing.T) {
	got, err := mailbox.EncodeV1(fixtureV1Entry.Name, fixtureV1Entry.Content)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(got) != fixtureV1Hex {
		t.Fatalf("encoded mismatch\nwant %s\ngot  %s", fixtureV1Hex, hex.EncodeToString(got))
	}
}

func TestDecodeV1MatchesFixture(t *testing.T) {
	entries, err := mailbox.Decode(mustHex(t, fixtureV1Hex))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries: %d", len(entries))
	}
	if entries[0].Name != fixtureV1Entry.Name {
		t.Fatalf("name: %q", entries[0].Name)
	}
	if !bytes.Equal(entries[0].Content, fixtureV1Entry.Content) {
		t.Fatalf("content: %q", entries[0].Content)
	}
}

func TestEncodeAMB2MatchesFixture(t *testing.T) {
	got, err := mailbox.EncodeAMB2(fixtureAMB2Entries)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(got) != fixtureAMB2Hex {
		t.Fatalf("encoded mismatch\nwant %s\ngot  %s", fixtureAMB2Hex, hex.EncodeToString(got))
	}
}

func TestDecodeAMB2MatchesFixture(t *testing.T) {
	entries, err := mailbox.Decode(mustHex(t, fixtureAMB2Hex))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(fixtureAMB2Entries) {
		t.Fatalf("entries: got %d want %d", len(entries), len(fixtureAMB2Entries))
	}
	for i, want := range fixtureAMB2Entries {
		if entries[i].Name != want.Name {
			t.Fatalf("entry %d name: got %q want %q", i, entries[i].Name, want.Name)
		}
		if !bytes.Equal(entries[i].Content, want.Content) {
			t.Fatalf("entry %d content: got %q want %q", i, entries[i].Content, want.Content)
		}
	}
}

func TestEncodeAMB2RejectsEmptyFilename(t *testing.T) {
	_, err := mailbox.EncodeAMB2([]mailbox.Entry{{Name: "", Content: []byte("x")}})
	if err == nil {
		t.Fatal("expected error for empty filename")
	}
	if !strings.Contains(err.Error(), "invalid filename") {
		t.Fatalf("error: %v", err)
	}
}

func TestEncodeV1RejectsEmptyFilename(t *testing.T) {
	_, err := mailbox.EncodeV1("", []byte("x"))
	if err == nil {
		t.Fatal("expected error for empty filename")
	}
}

func TestDecodeRejectsTruncatedAndOversizedLengths(t *testing.T) {
	for name, payload := range map[string][]byte{
		"empty":                {},
		"short":                {0, 0, 0},
		"amb2 no count":        []byte("AMB2"),
		"amb2 zero entries":    append([]byte("AMB2"), 0, 0, 0, 0),
		"amb2 too many":        append([]byte("AMB2"), 0, 0, 1, 1),
		"amb2 huge name":       append([]byte("AMB2"), 0, 0, 0, 1, 0xff, 0xff, 0xff, 0xff),
		"amb2 huge content":    append([]byte("AMB2"), 0, 0, 0, 1, 0, 0, 0, 1, 'a', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff),
		"amb2 trailing bytes":  append(mustHex(t, fixtureAMB2Hex), 0),
		"legacy name too long": {0, 0, 0, 9, 'a'},
		"legacy zero name":     {0, 0, 0, 0, 'a'},
	} {
		if _, err := mailbox.Decode(payload); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func FuzzDecode(f *testing.F) {
	for _, h := range []string{fixtureV1Hex, fixtureAMB2Hex} {
		b, err := hex.DecodeString(h)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Add([]byte("AMB2"))
	f.Add(append([]byte("AMB2"), 0, 0, 0, 1, 0, 0, 0, 1, 'a', 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff))
	f.Add([]byte{0, 0, 0, 1, 'a'})
	f.Fuzz(func(t *testing.T, payload []byte) {
		entries, err := mailbox.Decode(payload)
		if err != nil {
			return
		}
		if len(entries) == 0 {
			t.Fatal("decode succeeded with no entries")
		}
		// A payload that decodes must re-encode to the same bytes.
		var again []byte
		if bytes.HasPrefix(payload, []byte("AMB2")) {
			again, err = mailbox.EncodeAMB2(entries)
		} else {
			if len(entries) != 1 {
				t.Fatalf("legacy payload decoded to %d entries", len(entries))
			}
			again, err = mailbox.EncodeV1(entries[0].Name, entries[0].Content)
		}
		if err != nil {
			t.Fatalf("re-encode: %v", err)
		}
		if !bytes.Equal(again, payload) {
			t.Fatal("re-encoded payload differs from its input")
		}
	})
}

// Pack writes the same bytes as the fixtures when the content is filled in
// place, and PlainSize gives that length before anything is read.
func TestPackMatchesFixturesAndPlainSize(t *testing.T) {
	one := []mailbox.File{{Name: fixtureV1Entry.Name, Size: int64(len(fixtureV1Entry.Content))}}
	got, err := mailbox.Pack(one, false, func(_ int, dst []byte) error {
		copy(dst, fixtureV1Entry.Content)
		return nil
	})
	if err != nil || !bytes.Equal(got, mustHex(t, fixtureV1Hex)) {
		t.Fatalf("single layout: %x (%v)", got, err)
	}
	if n, err := mailbox.PlainSize(one, false); err != nil || n != int64(len(got)) {
		t.Fatalf("PlainSize single: %d (%v), want %d", n, err, len(got))
	}

	var files []mailbox.File
	for _, e := range fixtureAMB2Entries {
		files = append(files, mailbox.File{Name: e.Name, Size: int64(len(e.Content))})
	}
	got, err = mailbox.Pack(files, true, func(i int, dst []byte) error {
		if len(dst) != len(fixtureAMB2Entries[i].Content) || cap(dst) != len(dst) {
			t.Errorf("file %d: dst len %d cap %d", i, len(dst), cap(dst))
		}
		copy(dst, fixtureAMB2Entries[i].Content)
		return nil
	})
	if err != nil || !bytes.Equal(got, mustHex(t, fixtureAMB2Hex)) {
		t.Fatalf("bundle layout: %x (%v)", got, err)
	}
	if n, err := mailbox.PlainSize(files, true); err != nil || n != int64(len(got)) {
		t.Fatalf("PlainSize bundle: %d (%v), want %d", n, err, len(got))
	}
}

func TestPlainSizeRejectsWhatTheEncodersReject(t *testing.T) {
	ok := mailbox.File{Name: "a", Size: 1}
	many := make([]mailbox.File, mailbox.MaxFilesPerSend+1)
	for i := range many {
		many[i] = ok
	}
	cases := map[string]struct {
		files  []mailbox.File
		bundle bool
	}{
		"no files":                {nil, true},
		"two files, one layout":   {[]mailbox.File{ok, ok}, false},
		"too many files":          {many, true},
		"empty name":              {[]mailbox.File{{Name: "", Size: 1}}, false},
		"long name":               {[]mailbox.File{{Name: strings.Repeat("n", mailbox.MaxFilenameLen+1), Size: 1}}, false},
		"negative size":           {[]mailbox.File{{Name: "a", Size: -1}}, false},
		"file over the limit":     {[]mailbox.File{{Name: "a", Size: mailbox.MaxFilePayload + 1}}, false},
		"combined over the limit": {[]mailbox.File{{Name: "a", Size: mailbox.MaxFilePayload}, ok}, true},
	}
	for name, c := range cases {
		if _, err := mailbox.PlainSize(c.files, c.bundle); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := mailbox.PlainSize([]mailbox.File{{Name: "a", Size: mailbox.MaxFilePayload}}, false); err != nil {
		t.Errorf("a file of exactly the limit: %v", err)
	}
}

// DecodeView returns slices of its input; Decode returns copies.
func TestDecodeViewSharesTheInput(t *testing.T) {
	raw := mustHex(t, fixtureAMB2Hex)
	views, err := mailbox.DecodeView(raw)
	if err != nil {
		t.Fatal(err)
	}
	copies, err := mailbox.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		raw[i] = 'Z'
	}
	if string(views[0].Content) != "ZZZZZ" {
		t.Fatalf("view did not follow the input: %q", views[0].Content)
	}
	if string(copies[0].Content) != "hello" {
		t.Fatalf("copy followed the input: %q", copies[0].Content)
	}
	// A view cannot grow into the bytes of the next entry.
	if cap(views[0].Content) != len(views[0].Content) {
		t.Fatalf("view capacity %d exceeds its length %d", cap(views[0].Content), len(views[0].Content))
	}
}
