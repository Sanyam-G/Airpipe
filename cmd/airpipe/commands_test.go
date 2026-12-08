package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/passphrase"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

var localOnly = map[string]string{"AIRPIPE_STUN": "none"}

func sameFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from what was sent (%d bytes, want %d)", path, len(got), len(want))
	}
}

// Several loose files in mailbox mode arrive as the same files, without a zip.
func TestMailboxSeveralFiles(t *testing.T) {
	srv := startRelay(t)
	a, contentA := randomFile(t, "a.txt", 5000)
	b, contentB := randomFile(t, "b.bin", 200<<10)
	c, contentC := randomFile(t, "empty.dat", 0)

	send := runCLI(t, nil, "", "--relay", srv.URL, "send", "-m", a, b, c)
	if send.code != exitOK {
		t.Fatalf("send: exit %d\n%s", send.code, send.stderr)
	}
	if !strings.Contains(send.stderr, "Uploaded 3 files (") {
		t.Errorf("send stderr:\n%s", send.stderr)
	}
	dest := t.TempDir()
	phrase := downloadLine.FindStringSubmatch(send.stdout)[1]
	get := runCLI(t, nil, "", "--relay", srv.URL, "download", phrase, dest)
	if get.code != exitOK {
		t.Fatalf("download: exit %d\n%s", get.code, get.stderr)
	}
	if got := lines(get.stdout); len(got) != 3 {
		t.Errorf("download stdout:\n%s", get.stdout)
	}
	sameFile(t, filepath.Join(dest, "a.txt"), contentA)
	sameFile(t, filepath.Join(dest, "b.bin"), contentB)
	sameFile(t, filepath.Join(dest, "empty.dat"), contentC)

	// A second download of the same passphrase does not overwrite: the files
	// get numbered names.
	again := runCLI(t, nil, "", "--relay", srv.URL, "download", phrase, dest)
	if again.code != exitOK || !strings.Contains(again.stdout, "a(1).txt") {
		t.Errorf("second download: exit %d\n%s", again.code, again.stdout)
	}
}

// A folder in mailbox mode is stored as one zip named after the folder.
func TestMailboxFolder(t *testing.T) {
	srv := startRelay(t)
	folder := filepath.Join(t.TempDir(), "trip photos")
	want := map[string][]byte{"one.txt": []byte("first\n"), "day 2/two.txt": bytes.Repeat([]byte("second\n"), 4000)}
	for name, content := range want {
		path := filepath.Join(folder, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, content, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	send := runCLI(t, nil, "", "--relay", srv.URL, "send", folder)
	if send.code != exitOK || !strings.Contains(send.stderr, "Zipped 1 item into trip photos.zip") {
		t.Fatalf("send: exit %d\n%s", send.code, send.stderr)
	}
	dest := t.TempDir()
	get := runCLI(t, nil, "", "--relay", srv.URL, "download", downloadLine.FindStringSubmatch(send.stdout)[1], dest)
	if get.code != exitOK {
		t.Fatalf("download: exit %d\n%s", get.code, get.stderr)
	}
	zr, err := zip.OpenReader(filepath.Join(dest, "trip photos.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	found := 0
	for _, f := range zr.File {
		content, ok := want[strings.TrimPrefix(f.Name, "trip photos/")]
		if !ok {
			continue
		}
		rc, _ := f.Open()
		got, _ := io.ReadAll(rc)
		rc.Close()
		if !bytes.Equal(got, content) {
			t.Errorf("%s differs", f.Name)
		}
		found++
	}
	if found != len(want) {
		t.Errorf("%d of %d files in the zip", found, len(want))
	}
	// The temporary zip is gone.
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "airpipe-*.zip")); len(left) != 0 && os.Getenv("TMPDIR") != "" {
		t.Logf("zip files in the temporary directory: %q", left)
	}
}

// receive shows a passphrase and saves what a sender sends to its room, the
// way the relay's upload page does.
func TestReceiveFromAGoSender(t *testing.T) {
	for _, tc := range []struct {
		name  string
		flags []string
	}{{"direct", nil}, {"relay", []string{"--no-p2p"}}} {
		t.Run(tc.name, func(t *testing.T) {
			srv := startRelay(t)
			dest := t.TempDir()
			file, content := randomFile(t, "from phone.jpg", 900<<10)
			recv := startBackground(t, localOnly, "", append([]string{"--relay", srv.URL, "receive", "-o", dest}, tc.flags...)...)

			// stdout, not a terminal: the passphrase, then the link.
			var out []string
			for deadline := time.Now().Add(20 * time.Second); len(out) < 2; out = lines(recv.out.String()) {
				if time.Now().After(deadline) {
					t.Fatalf("receive printed no passphrase:\n%s\n%s", recv.out.String(), recv.errw.String())
				}
				time.Sleep(5 * time.Millisecond)
			}
			secrets := passphrase.Derive(out[0])
			if !generatedShape(out[0]) || !strings.HasPrefix(out[1], srv.URL+"/u/"+secrets.ReceiveToken+"#") {
				t.Fatalf("receive stdout:\n%s", recv.out.String())
			}

			sender := transfer.NewSender(toWS(srv.URL), secrets.ReceiveToken, secrets.Key[:])
			sender.STUN = []string{}
			if err := sender.Connect(); err != nil {
				t.Fatal(err)
			}
			defer sender.Close()
			if err := sender.WaitForReceiver(20 * time.Second); err != nil {
				t.Fatal(err)
			}
			if err := sender.SendFiles([]string{file}, nil); err != nil {
				t.Fatal(err)
			}
			if code := recv.wait(t); code != exitOK {
				t.Fatalf("receive: exit %d\n%s", code, recv.errw.String())
			}
			saved := filepath.Join(dest, "from phone.jpg")
			if got := lines(recv.out.String()); len(got) != 3 || got[2] != saved {
				t.Errorf("receive stdout:\n%s", recv.out.String())
			}
			sameFile(t, saved, content)
			for _, want := range []string{"Waiting for the sender (up to 30 minutes)...", "Sender joined"} {
				if !strings.Contains(recv.errw.String(), want) {
					t.Errorf("receive stderr has no %q:\n%s", want, recv.errw.String())
				}
			}
		})
	}
}

// With --stay-open on both sides a second batch typed at the sender's prompt
// travels over the same session; the end of input finishes both sides.
func TestStayOpenSendsASecondBatch(t *testing.T) {
	srv := startRelay(t)
	first, contentFirst := randomFile(t, "first.bin", 400<<10)
	second, contentSecond := randomFile(t, "second file.bin", 150<<10)
	third, contentThird := randomFile(t, "third.bin", 10)

	// The prompt gets a line with a missing file (asked again), then one
	// batch of two files, one of them quoted, then the end of input.
	stdin := "no-such-file.bin\n" + `"` + second + `" ` + third + "\n"
	sender := startBackground(t, localOnly, stdin, "--relay", srv.URL, "send", "-d", "--stay-open", first)
	dest := t.TempDir()
	recv := startBackground(t, localOnly, "", append([]string{"--relay", srv.URL, "download", "--stay-open", "-o", dest}, sender.phrase(t)...)...)

	if code := sender.wait(t); code != exitOK {
		t.Fatalf("send: exit %d\n%s", code, sender.errw.String())
	}
	if code := recv.wait(t); code != exitOK {
		t.Fatalf("download: exit %d\n%s", code, recv.errw.String())
	}
	sameFile(t, filepath.Join(dest, "first.bin"), contentFirst)
	sameFile(t, filepath.Join(dest, "second file.bin"), contentSecond)
	sameFile(t, filepath.Join(dest, "third.bin"), contentThird)
	sent := sender.errw.String()
	for _, want := range []string{"Sent first.bin", "No such file: no-such-file.bin", "Sent second file.bin", "Sent third.bin (10 B)"} {
		if !strings.Contains(sent, want) {
			t.Errorf("send stderr has no %q:\n%s", want, sent)
		}
	}
	if got := strings.Count(sent, "Trying a direct connection..."); got != 1 {
		t.Errorf("the direct connection was negotiated %d times, want once", got)
	}
}

// On a terminal the same transfers draw the banner, colours, the QR code
// and a progress bar, and clear the bar when a file is done.
func TestScreenOutput(t *testing.T) {
	srv := startRelay(t)
	file, content := randomFile(t, "big.bin", 6<<20)

	var sendOut lockedBuffer
	send := screenCLI(&sendOut, 100, 40)
	send.o, send.e = ansiPalette, ansiPalette
	send.bar = newProgressLine(&sendOut, ansiPalette, true)
	send.bar.now = func() time.Time { return time.Unix(0, 0).Add(time.Duration(sendOut.b.Len()) * time.Second) } // every call is "later"
	if code := send.run(context.Background(), []string{"--relay", srv.URL, "send", "-m", file}); code != exitOK {
		t.Fatalf("send: exit %d\n%s", code, sendOut.String())
	}
	screen := sendOut.String()
	for _, want := range []string{"\033[38;2;255;79;0m", "|_|    \033[2msend", "big.bin", "\r  [", "✓", "Uploaded big.bin", "▄▄▄▄▄", "║  ", "airpipe download "} {
		if !strings.Contains(screen, want) {
			t.Errorf("the send screen has no %q", want)
		}
	}
	all := lines(ansi.ReplaceAllString(screen, ""))
	if last := all[len(all)-1]; !strings.Contains(last, "airpipe download ") {
		t.Errorf("last line of the send screen: %q", last)
	}

	dest := t.TempDir()
	var getOut lockedBuffer
	get := screenCLI(&getOut, 100, 40)
	get.o, get.e = ansiPalette, ansiPalette
	phrase := phraseLine.FindStringSubmatch(ansi.ReplaceAllString(screen, ""))[1]
	if code := get.run(context.Background(), []string{"--relay", srv.URL, "download", phrase, dest}); code != exitOK {
		t.Fatalf("download: exit %d\n%s", code, getOut.String())
	}
	for _, want := range []string{"download", "Passphrase:  " + phrase, "Destination: " + dest, "Saved: " + filepath.Join(dest, "big.bin")} {
		if !strings.Contains(getOut.String(), want) {
			t.Errorf("the download screen has no %q:\n%s", want, getOut.String())
		}
	}
	sameFile(t, filepath.Join(dest, "big.bin"), content)

	// An error on a terminal is marked and set apart; --verbose adds the cause.
	var errOut lockedBuffer
	failing := screenCLI(&errOut, 100, 40)
	failing.e = ansiPalette
	if code := failing.run(context.Background(), []string{"--relay", "http://127.0.0.1:1", "--verbose", "send", "-m", file}); code != exitRelay {
		t.Fatalf("exit %d", code)
	}
	if got := errOut.String(); !strings.Contains(got, "\033[31m✗ Could not reach the relay at http://127.0.0.1:1.") || !strings.Contains(got, "cause: ") {
		t.Errorf("error on a terminal:\n%q", got)
	}
}

// releaseServer serves a release description and its one asset.
func releaseServer(t *testing.T, tag string, binary []byte, digest string) string {
	t.Helper()
	asset := fmt.Sprintf("airpipe-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		asset += ".exe"
	}
	if digest == "" {
		sum := sha256.Sum256(binary)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/asset" {
			w.Write(binary)
			return
		}
		fmt.Fprintf(w, `{"tag_name":%q,"html_url":"https://example.invalid/releases/%s","assets":[{"name":%q,"browser_download_url":"%s/asset","digest":%q}]}`,
			tag, tag, asset, srv.URL, digest)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// updateCLI is a cli whose update reads from api and replaces the file at
// installed.
func updateCLI(t *testing.T, api, installed string) (*cli, *lockedBuffer) {
	t.Helper()
	var out lockedBuffer
	c := newCLI(strings.NewReader(""), &out, &out, nil)
	c.releaseAPI = api
	c.execPath = func() (string, error) { return installed, nil }
	return c, &out
}

func installedBinary(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "airpipe")
	if err := os.WriteFile(path, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestUpdateInstallsTheLatestRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("replaces a file the way Unix systems allow")
	}
	installed := installedBinary(t)
	c, out := updateCLI(t, releaseServer(t, "v99.0.0", []byte("new binary"), ""), installed)
	if code := c.run(context.Background(), []string{"update"}); code != exitOK {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	sameFile(t, installed, []byte("new binary"))
	if info, _ := os.Stat(installed); info.Mode().Perm()&0o111 == 0 {
		t.Errorf("the new binary is not executable: %v", info.Mode())
	}
	if resolved, _ := filepath.EvalSymlinks(installed); !strings.Contains(out.String(), "Updated "+resolved) {
		t.Errorf("output:\n%s", out.String())
	}
}

func TestUpdateRejectsAWrongChecksum(t *testing.T) {
	installed := installedBinary(t)
	wrong := "sha256:" + strings.Repeat("0", 64)
	c, out := updateCLI(t, releaseServer(t, "v99.0.0", []byte("new binary"), wrong), installed)
	if code := c.run(context.Background(), []string{"update"}); code == exitOK {
		t.Fatalf("a binary with the wrong checksum was installed\n%s", out.String())
	}
	sameFile(t, installed, []byte("old binary"))
}
