//go:build e2e

package e2e

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/test/harness"
)

var cliBin, relayBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "airpipe-e2e-bin-*")
	if err != nil {
		panic(err)
	}
	code := func() int {
		defer os.RemoveAll(dir)
		t := &builder{}
		cliBin = harness.Build(t, dir, "airpipe")
		relayBin = harness.Build(t, dir, "relay")
		return m.Run()
	}()
	os.Exit(code)
}

// builder lets TestMain use the harness, which reports through testing.TB.
type builder struct{ testing.TB }

func (*builder) Helper() {}
func (*builder) Fatalf(format string, args ...any) {
	panic("build failed: " + strings.TrimSpace(format))
}
func (*builder) Fatal(args ...any) { panic(args) }

var localOnly = []string{"AIRPIPE_STUN=none"}

func TestVersionAndHelp(t *testing.T) {
	code, out, _ := harness.Run(t, cliBin, nil, "version")
	if code != 0 || !strings.HasPrefix(out, "airpipe ") {
		t.Fatalf("version: exit %d, %q", code, out)
	}
	code, out, errOut := harness.Run(t, cliBin, nil, "send", "--help")
	if code != 0 || errOut != "" || !strings.Contains(out, "airpipe send [flags]") {
		t.Fatalf("send --help: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if code, _, _ := harness.Run(t, cliBin, nil, "send"); code != 2 {
		t.Fatalf("send without files: exit %d, want 2", code)
	}
}

func TestTransfers(t *testing.T) {
	relay := harness.StartRelay(t, relayBin)
	if h := harness.Health(t, relay); h["status"] != "ok" {
		t.Fatalf("/health: %v", h)
	}
	src := t.TempDir()
	small := harness.RandomFile(t, src, "small.bin", 3000)
	big := harness.RandomFile(t, src, "big file.bin", 5<<20)

	for _, tc := range []struct {
		name string
		x    harness.Transfer
	}{
		{"mailbox, one file", harness.Transfer{Mode: "mailbox", Files: []string{big}}},
		{"mailbox, two files", harness.Transfer{Mode: "mailbox", Files: []string{small, big}}},
		{"direct", harness.Transfer{Mode: "p2p", Files: []string{small, big}, WantTransport: "p2p"}},
		{"through the relay, sender's choice", harness.Transfer{Mode: "p2p", Files: []string{big}, SenderFlags: []string{"--no-p2p"}, WantTransport: "ws"}},
		{"through the relay, receiver's choice", harness.Transfer{Mode: "p2p", Files: []string{big}, ReceiverFlags: []string{"--no-p2p"}, WantTransport: "ws"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.x.RelayURL, tc.x.SenderBin, tc.x.ReceiverBin, tc.x.Env = relay, cliBin, cliBin, localOnly
			dest := tc.x.Do(t)
			harness.SameFiles(t, dest, tc.x.Files...)
		})
	}

	t.Run("folder, both modes", func(t *testing.T) {
		folder := filepath.Join(src, "album")
		inner := harness.RandomFile(t, folder, "day 1/photo.raw", 300<<10)
		for _, mode := range []string{"mailbox", "p2p"} {
			dest := harness.Transfer{RelayURL: relay, SenderBin: cliBin, ReceiverBin: cliBin, Env: localOnly, Mode: mode, Files: []string{folder}}.Do(t)
			zr, err := zip.OpenReader(filepath.Join(dest, "album.zip"))
			if err != nil {
				t.Fatalf("%s: %v", mode, err)
			}
			unpacked := t.TempDir()
			for _, f := range zr.File {
				if f.FileInfo().IsDir() {
					continue
				}
				rc, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				out := filepath.Join(unpacked, filepath.Base(f.Name))
				w, _ := os.Create(out)
				w.ReadFrom(rc)
				w.Close()
				rc.Close()
			}
			zr.Close()
			harness.SameFiles(t, unpacked, inner)
		}
	})

	t.Run("no transfer for the passphrase", func(t *testing.T) {
		code, _, errOut := harness.Run(t, cliBin, localOnly, "--relay", relay, "download", "DUSK", "PINE", "ECHO", "GUST", "42")
		if code != 3 || !strings.Contains(errOut, "No transfer found for that passphrase.") {
			t.Fatalf("exit %d\n%s", code, errOut)
		}
	})

	t.Run("larger than the relay stores", func(t *testing.T) {
		tiny := harness.StartRelay(t, relayBin, "AIRPIPE_MAX_UPLOAD_MB=1")
		code, _, errOut := harness.Run(t, cliBin, localOnly, "--relay", tiny, "send", "-m", big)
		if code != 5 || !strings.Contains(errOut, "this relay stores up to 1 MB per transfer") {
			t.Fatalf("exit %d\n%s", code, errOut)
		}
	})
}
