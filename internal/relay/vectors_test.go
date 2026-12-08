package relay

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/internal/mailbox"
	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"golang.org/x/crypto/nacl/secretbox"
)

var updateVectors = flag.Bool("update", false, "rewrite static/test/testdata/vectors.json")

const vectorsFile = "static/test/testdata/vectors.json"

// The browser pages carry their own copies of key derivation, the mailbox
// layout, the frame layout and the word list. vectors.json holds what the Go
// code produces for fixed inputs; the node tests in static/test check the
// scripts against it. This test keeps the file equal to what the Go code
// produces now, so a change on the Go side shows up as a failing node test
// and not as a transfer that fails in a browser.
type vectors struct {
	Comment         string          `json:"comment"`
	ProtocolVersion int             `json:"protocol_version"`
	KDFIterations   int             `json:"kdf_iterations"`
	Words           []string        `json:"words"`
	Derive          []deriveVector  `json:"derive"`
	Mailbox         []mailboxVector `json:"mailbox"`
	Secretbox       []boxVector     `json:"secretbox"`
	Frames          []frameVector   `json:"frames"`
}

type deriveVector struct {
	Phrase       string `json:"phrase"`
	Key          string `json:"key"`
	Token        string `json:"token"`
	ReceiveToken string `json:"receive_token"`
}

type mailboxEntry struct {
	Name    string `json:"name"`
	Content string `json:"content"` // hex
}

type mailboxVector struct {
	Layout  string         `json:"layout"` // "v1" or "amb2"
	Entries []mailboxEntry `json:"entries"`
	Plain   string         `json:"plain"` // hex of the plaintext before encryption
}

type boxVector struct {
	Key    string `json:"key"`
	Plain  string `json:"plain"`
	Sealed string `json:"sealed"` // nonce | secretbox, hex
}

type frameVector struct {
	Type    int    `json:"type"`
	Payload string `json:"payload"`
	Frame   string `json:"frame"`
}

// pattern returns n bytes that are a function of seed alone.
func pattern(seed byte, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = seed + byte(i*7)
	}
	return b
}

func currentVectors(t *testing.T) vectors {
	t.Helper()
	v := vectors{
		Comment:         "Written by go test ./internal/relay -run TestBrowserVectors -update. Do not edit by hand.",
		ProtocolVersion: int(transfer.ProtocolVersion),
		KDFIterations:   passphrase.KDFIterations,
		Words:           passphrase.Words(),
	}
	for _, phrase := range []string{
		"RIVER FALCON MARBLE 42",
		"OCEAN TIGER STORM 77",
		"  dusk   pine echo\tgust 42 ",
		"STEAL ANNEX ALLEY PROUD 71",
		"my-own-secret",
	} {
		s := passphrase.Derive(phrase)
		v.Derive = append(v.Derive, deriveVector{phrase, hex.EncodeToString(s.Key[:]), s.Token, s.ReceiveToken})
	}

	bundles := [][]mailbox.Entry{
		{{Name: "a.txt", Content: []byte("hello\n")}},
		{{Name: "a.txt", Content: []byte("hello\n")}, {Name: "empty.dat", Content: nil}, {Name: "b.bin", Content: pattern(3, 300)}},
		{{Name: "Übung 写真 🙂.jpg", Content: pattern(200, 70)}, {Name: "dir/inner name.txt", Content: []byte("x")}},
	}
	for _, entries := range bundles {
		plain, err := mailbox.EncodeAMB2(entries)
		if err != nil {
			t.Fatal(err)
		}
		mv := mailboxVector{Layout: "amb2", Plain: hex.EncodeToString(plain)}
		for _, e := range entries {
			mv.Entries = append(mv.Entries, mailboxEntry{e.Name, hex.EncodeToString(e.Content)})
		}
		v.Mailbox = append(v.Mailbox, mv)
	}
	for _, e := range []mailbox.Entry{{Name: "note.txt", Content: []byte("one file\n")}, {Name: "写真.raw", Content: pattern(9, 40)}} {
		plain, err := mailbox.EncodeV1(e.Name, e.Content)
		if err != nil {
			t.Fatal(err)
		}
		v.Mailbox = append(v.Mailbox, mailboxVector{"v1", []mailboxEntry{{e.Name, hex.EncodeToString(e.Content)}}, hex.EncodeToString(plain)})
	}

	// crypto.Encrypt draws a random nonce; a fixed one gives the same layout
	// (nonce | secretbox) with bytes that stay the same between runs.
	for i, plain := range [][]byte{[]byte("airpipe"), nil, pattern(17, 1000)} {
		var key [32]byte
		var nonce [24]byte
		copy(key[:], pattern(byte(40+i), 32))
		copy(nonce[:], pattern(byte(90+i), 24))
		sealed := secretbox.Seal(nonce[:], plain, &nonce, &key)
		v.Secretbox = append(v.Secretbox, boxVector{hex.EncodeToString(key[:]), hex.EncodeToString(plain), hex.EncodeToString(sealed)})
	}

	meta, err := transfer.NewMetadataMessage("photo 1.jpg", 123456789, 942)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []transfer.Message{
		transfer.NewVersionMessage(), transfer.NewReadyMessage(), transfer.NewCompleteMessage(),
		transfer.NewChunkMessage(pattern(1, 20)), transfer.NewErrorMessage("stopped"), meta,
	} {
		v.Frames = append(v.Frames, frameVector{int(m.Type), hex.EncodeToString(m.Payload), hex.EncodeToString(transfer.EncodeMessage(m))})
	}
	return v
}

func TestBrowserVectors(t *testing.T) {
	want, err := json.MarshalIndent(currentVectors(t), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateVectors {
		if err := os.MkdirAll(filepath.Dir(vectorsFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vectorsFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(vectorsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s is not what the Go code produces now. If the change is intended (it changes what browsers and "+
			"released clients must agree on), run: go test ./internal/relay -run TestBrowserVectors -update, "+
			"then node --test internal/relay/static/test/", vectorsFile)
	}
}

// Every file in static/ is embedded, except static/test and the record of
// vendored files.
func TestStaticFilesEmbedded(t *testing.T) {
	var want []string
	err := filepath.WalkDir("static", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, "static"+string(filepath.Separator)))
		switch {
		case d.IsDir() && rel == "test":
			return filepath.SkipDir
		case d.IsDir(), strings.HasPrefix(d.Name(), "."), rel == "VENDORED.json":
			return nil
		}
		want = append(want, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = fs.WalkDir(StaticFS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			got = append(got, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("embedded files %q, files in static/ %q", got, want)
	}
}
