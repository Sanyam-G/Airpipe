package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/mailbox"
)

const mib = int64(1 << 20)

var relay500 = relayInfo{MaxUploadBytes: 500 * mib, ExpirySeconds: 600}

func TestCheckRelayReturnsLimits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"vX","protocol_version":4,"max_upload_bytes":1048576,"expiry_seconds":3600,"added_later":true}`)
	}))
	defer srv.Close()
	info, err := testCLI(nil).checkRelay(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if info.uploadLimit() != mib || info.expiryText() != "1 hour" {
		t.Fatalf("limits: %d %q", info.uploadLimit(), info.expiryText())
	}
	// A relay that reports no limits gets the format's own.
	var silent relayInfo
	if silent.mailboxLimit() != mailbox.MaxFilePayload || silent.expiryText() != "10 minutes" {
		t.Fatalf("defaults: %d %q", silent.mailboxLimit(), silent.expiryText())
	}
	for secs, want := range map[int]string{60: "1 minute", 90: "90 seconds", 7200: "2 hours", 600: "10 minutes"} {
		if got := (relayInfo{ExpirySeconds: secs}).expiryText(); got != want {
			t.Errorf("expiryText(%d) = %q, want %q", secs, got, want)
		}
	}
}

func TestCheckMailboxFits(t *testing.T) {
	one := func(name string, size int64) []mailbox.File { return []mailbox.File{{Name: name, Size: size}} }

	if err := checkMailboxFits("f499m.bin", one("f499m.bin", 499*mib), false, 499*mib, relay500); err != nil {
		t.Fatalf("499 MiB under a 500 MiB cap: %v", err)
	}
	err := checkMailboxFits("f500m.bin", one("f500m.bin", 500*mib), false, 500*mib, relay500)
	const want = "f500m.bin is 500.0 MB, which with encryption added is more than the 500 MB this relay stores per transfer. Use direct mode (-d), which has no size limit."
	if err == nil || err.Error() != want {
		t.Fatalf("500 MiB under a 500 MiB cap:\n got %v\nwant %s", err, want)
	}
	// The last byte that fits: cap minus the envelope reserve, the seal
	// overhead, the length prefix and the name.
	edge := 500*mib - envelopeReserve - 40 - 4 - int64(len("edge.bin"))
	if err := checkMailboxFits("edge.bin", one("edge.bin", edge), false, edge, relay500); err != nil {
		t.Fatalf("largest file that fits: %v", err)
	}
	if err := checkMailboxFits("edge.bin", one("edge.bin", edge+1), false, edge+1, relay500); err == nil {
		t.Fatal("one byte over the cap was accepted")
	}
	// A relay with a small cap, several files.
	small := relayInfo{MaxUploadBytes: 60 * mib}
	three := []mailbox.File{{Name: "a", Size: 30 * mib}, {Name: "b", Size: 30 * mib}, {Name: "c", Size: 1}}
	err = checkMailboxFits("these 3 files", three, true, 60*mib+1, small)
	if err == nil || !strings.Contains(err.Error(), "these 3 files are 60.0 MB; this relay stores up to 60 MB per transfer") {
		t.Fatalf("bundle over a 60 MiB cap: %v", err)
	}
	// Files that fit only without the framing say so.
	err = checkMailboxFits("these 2 files", three[:2], true, 60*mib, small)
	if err == nil || !strings.Contains(err.Error(), "these 2 files are 60.0 MB, which with encryption added is more than the 60 MB") {
		t.Fatalf("bundle over a 60 MiB cap: %v", err)
	}
	// A relay with a larger cap: the mailbox format still ends at 500 MiB.
	big := relayInfo{MaxUploadBytes: 4096 * mib}
	err = checkMailboxFits("huge.bin", one("huge.bin", 1024*mib), false, 1024*mib, big)
	if err == nil || !strings.Contains(err.Error(), "huge.bin is 1.00 GB; this relay stores up to 500 MB per transfer") {
		t.Fatalf("1 GiB on a relay with a 4 GiB cap: %v", err)
	}
}

func TestUploadRefusalSentences(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{413, "upload failed: http: request body too large", "stores up to 500 MB per transfer"},
		{400, "upload failed: http: request body too large", "stores up to 500 MB per transfer"}, // v5.1.0 relay
		{507, "relay storage is full, try again in a few minutes", "storage is full"},
		{429, "rate limit exceeded", "rate limiting"},
		{408, "upload too slow", "too slow"},
		{409, "token conflict", "already holds a transfer"},
		{502, "", "could not store the upload (HTTP 502: Bad Gateway)"},
		{500, "storage failed", "could not store the upload (HTTP 500: storage failed)"},
		{418, "", "refused the upload (HTTP 418: I'm a teapot)"},
		{400, "bad\x1b[31m thing", "refused the upload (HTTP 400: bad"},
	}
	for _, c := range cases {
		got := uploadRefusal(c.status, c.body, relay500).Error()
		if !strings.Contains(got, c.want) {
			t.Errorf("%d %q: %q does not contain %q", c.status, c.body, got, c.want)
		}
		if strings.ContainsAny(got, "\x1b\n") || strings.Contains(got, "closed pipe") {
			t.Errorf("%d: unprintable or pipe text in %q", c.status, got)
		}
	}
}

func TestUploadEncryptedSendsTheFormTheRelayReads(t *testing.T) {
	ciphertext := bytes.Repeat([]byte{0xA5, 0x00, '\r', '\n', '-'}, 80000)
	const token = "00112233445566778899aabbccddeeff"
	var gotLength int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLength = r.ContentLength
		mr, err := r.MultipartReader()
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		first, _ := mr.NextPart()
		tok, _ := io.ReadAll(first)
		second, _ := mr.NextPart()
		blob, _ := io.ReadAll(second)
		_, end := mr.NextPart()
		if first.FormName() != "token" || string(tok) != token || second.FormName() != "file" ||
			second.FileName() != "encrypted.bin" || !bytes.Equal(blob, ciphertext) || end != io.EOF {
			http.Error(w, "form differs", 400)
			return
		}
		fmt.Fprintf(w, `{"token":%q,"filename":"encrypted.bin"}`, token)
	}))
	defer srv.Close()
	got, err := testCLI(nil).uploadEncrypted(context.Background(), srv.URL, ciphertext, token, relay500)
	if err != nil || got != token {
		t.Fatalf("upload: %q %v", got, err)
	}
	if gotLength <= int64(len(ciphertext)) {
		t.Fatalf("Content-Length %d: the request was not sent with a known length", gotLength)
	}
}

func TestUploadEncryptedReportsTheRelaysAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Refuse without reading the body, as the relay does at its cap.
		http.Error(w, "relay storage is full, try again in a few minutes", http.StatusInsufficientStorage)
	}))
	defer srv.Close()
	_, err := testCLI(nil).uploadEncrypted(context.Background(), srv.URL, make([]byte, 8<<20), "", relay500)
	if err == nil || !strings.Contains(err.Error(), "storage is full") {
		t.Fatalf("got %v", err)
	}
}

func TestUploadEncryptedWhenTheRelayGoesAway(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer srv.Close()
	_, err := testCLI(nil).uploadEncrypted(context.Background(), srv.URL, make([]byte, 8<<20), "", relay500)
	if err == nil || !strings.Contains(err.Error(), "The relay closed the upload") || strings.Contains(err.Error(), "closed pipe") {
		t.Fatalf("got %v", err)
	}
}

// shortStall makes the watchdog fire after 150 ms for one test.
func shortStall(t *testing.T) {
	t.Helper()
	old := stallTimeout
	stallTimeout = 150 * time.Millisecond
	t.Cleanup(func() { stallTimeout = old })
}

func TestUploadStalledRelayIsReported(t *testing.T) {
	shortStall(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release // accepts the request and reads nothing
	}))
	defer srv.Close()
	defer close(release)
	start := time.Now()
	_, err := testCLI(nil).uploadEncrypted(context.Background(), srv.URL, make([]byte, 64<<20), "", relay500)
	if !errors.Is(err, errRelayStalled) {
		t.Fatalf("got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("reported after %s", d)
	}
}

func TestFetchMailbox(t *testing.T) {
	blob := bytes.Repeat([]byte("sealed"), 50000)
	mode := "ok"
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "ok":
			w.Header().Set("Content-Length", fmt.Sprint(len(blob)))
			w.Write(blob)
		case "chunked":
			w.(http.Flusher).Flush() // no Content-Length
			w.Write(blob)
		case "declared-too-large":
			w.Header().Set("Content-Length", fmt.Sprint(2*mib))
			w.Write(make([]byte, 2*mib))
		case "endless":
			w.(http.Flusher).Flush()
			block := make([]byte, 64<<10)
			for {
				if _, err := w.Write(block); err != nil {
					return
				}
			}
		case "stall":
			w.Header().Set("Content-Length", fmt.Sprint(len(blob)))
			w.Write(blob[:1000])
			w.(http.Flusher).Flush()
			select {
			case <-release:
			case <-r.Context().Done():
			}
		case "gone":
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer close(release)
	small := relayInfo{MaxUploadBytes: mib}

	for _, m := range []string{"ok", "chunked"} {
		mode = m
		got, err := testCLI(nil).fetchMailbox(context.Background(), srv.URL, "t", small)
		if err != nil || !bytes.Equal(got, blob) {
			t.Fatalf("%s: %d bytes, %v", m, len(got), err)
		}
	}
	for _, m := range []string{"declared-too-large", "endless"} {
		mode = m
		got, err := testCLI(nil).fetchMailbox(context.Background(), srv.URL, "t", small)
		if err == nil || got != nil || !strings.Contains(err.Error(), "more than its own limit of 1 MB") {
			t.Fatalf("%s: %d bytes, %v", m, len(got), err)
		}
	}
	mode = "gone"
	if _, err := testCLI(nil).fetchMailbox(context.Background(), srv.URL, "t", small); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("gone: %v", err)
	}
	shortStall(t)
	mode = "stall"
	start := time.Now()
	_, err := testCLI(nil).fetchMailbox(context.Background(), srv.URL, "t", small)
	if !errors.Is(err, errRelayStalled) || !strings.Contains(err.Error(), "the relay stopped responding") {
		t.Fatalf("stall: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("stall reported after %s", d)
	}
	// Nothing spooled is left in the temp folder.
	left, _ := filepath.Glob(filepath.Join(os.TempDir(), "airpipe-download-*"))
	if len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestReadExactly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.bin")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := make([]byte, 10)
	if err := readExactly(path, dst); err != nil || string(dst) != "0123456789" {
		t.Fatalf("exact: %q %v", dst, err)
	}
	// The file shrank or grew after its size was taken.
	for _, n := range []int{9, 11} {
		if err := readExactly(path, make([]byte, n)); err == nil || !strings.Contains(err.Error(), "changed while it was being read") {
			t.Fatalf("size %d: %v", n, err)
		}
	}
}

// sendMailbox and the download path hold the layout the fixtures pin: what
// one writes the other reads.
func TestSendMailboxUploadsWhatDownloadReads(t *testing.T) {
	dir := t.TempDir()
	names := []string{"a.txt", "b.bin"}
	contents := [][]byte{[]byte("alpha"), bytes.Repeat([]byte{7}, 100000)}
	var paths []string
	var items []mailbox.File
	for i, n := range names {
		p := filepath.Join(dir, n)
		os.WriteFile(p, contents[i], 0o600)
		paths = append(paths, p)
		items = append(items, mailbox.File{Name: n, Size: int64(len(contents[i]))})
	}
	key := bytes.Repeat([]byte{9}, 32)
	const token = "ffeeddccbbaa99887766554433221100"
	var stored []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			f, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			stored, _ = io.ReadAll(f)
			fmt.Fprintf(w, `{"token":%q}`, r.FormValue("token"))
			return
		}
		w.Write(stored)
	}))
	defer srv.Close()

	if err := testCLI(nil).sendMailbox(context.Background(), srv.URL, paths, items, true, "DUSK PINE ECHO GUST 42", token, key, relay500); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := testCLI(nil).fetchMailbox(context.Background(), srv.URL, token, relay500)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := crypto.Decrypt(ciphertext, key)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := mailbox.DecodeView(plain)
	if err != nil || len(entries) != 2 {
		t.Fatalf("decode: %d entries, %v", len(entries), err)
	}
	for i, e := range entries {
		if e.Name != names[i] || !bytes.Equal(e.Content, contents[i]) {
			t.Fatalf("entry %d differs", i)
		}
	}
}

func TestWaitLimitText(t *testing.T) {
	if got := (relayInfo{MaxWaitSeconds: 1800}).maxWait(); got != 30*time.Minute {
		t.Fatalf("maxWait = %s", got)
	}
	// A relay that reports no limit closes a quiet room after ten minutes.
	if got := (relayInfo{}).maxWait(); got != 10*time.Minute {
		t.Fatalf("default maxWait = %s", got)
	}
	for d, want := range map[time.Duration]string{
		30 * time.Minute: "30 minutes", time.Hour: "1 hour", 90 * time.Second: "90 seconds", time.Minute: "1 minute",
	} {
		if got := durationText(d); got != want {
			t.Errorf("durationText(%s) = %q, want %q", d, got, want)
		}
	}
	if got := nobodyJoined(30 * time.Minute).Error(); got != "Nobody joined within 30 minutes." {
		t.Fatalf("message = %q", got)
	}
}
