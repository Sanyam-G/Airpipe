package relay

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const testToken = "00112233445566778899aabbccddeeff"

// multipartBody builds an upload body with the fields in the given order.
func multipartBody(t *testing.T, order []string, token string, blob []byte) (*bytes.Buffer, string) {
	t.Helper()
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	for _, field := range order {
		switch field {
		case "token":
			if err := mw.WriteField("token", token); err != nil {
				t.Fatal(err)
			}
		case "file":
			part, err := mw.CreateFormFile("file", "encrypted.bin")
			if err != nil {
				t.Fatal(err)
			}
			part.Write(blob)
		default:
			mw.WriteField(field, "ignored")
		}
	}
	mw.Close()
	return body, mw.FormDataContentType()
}

func postUpload(t *testing.T, url string, body io.Reader, contentType string) (int, string) {
	t.Helper()
	resp, err := http.Post(url+"/upload", contentType, body)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text)
}

// storeIsClean fails the test when the store still holds a reservation or a
// temp file that belongs to no stored blob.
func storeIsClean(t *testing.T, s *Server, wantFiles int, wantBytes int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		entries, err := os.ReadDir(s.fileStore.dir)
		if err != nil {
			t.Fatal(err)
		}
		used := s.fileStore.used.Load()
		if len(entries) == wantFiles && used == wantBytes {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("store dir holds %d files and %d reserved bytes, want %d and %d", len(entries), used, wantFiles, wantBytes)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUploadTokenFirstAndFileFirst(t *testing.T) {
	for _, order := range [][]string{{"token", "file"}, {"file", "token"}, {"note", "file", "token", "extra"}} {
		t.Run(strings.Join(order, "-"), func(t *testing.T) {
			s := newTestServer(t)
			srv := httptest.NewServer(s.Routes())
			defer srv.Close()
			blob := bytes.Repeat([]byte("ciphertext "), 30000) // 330 KB, several read buffers
			body, ct := multipartBody(t, order, testToken, blob)
			status, text := postUpload(t, srv.URL, body, ct)
			if status != http.StatusOK {
				t.Fatalf("upload: %d %s", status, text)
			}
			var res struct{ Token, Filename string }
			if err := json.Unmarshal([]byte(text), &res); err != nil || res.Token != testToken || res.Filename != "encrypted.bin" {
				t.Fatalf("response %q (%v)", text, err)
			}
			resp, err := http.Get(srv.URL + "/raw/" + testToken)
			if err != nil {
				t.Fatal(err)
			}
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if !bytes.Equal(got, blob) {
				t.Fatalf("stored blob differs: %d bytes, want %d", len(got), len(blob))
			}
			storeIsClean(t, s, 1, int64(len(blob)))
		})
	}
}

func TestUploadOverCapIs413WithTheOldText(t *testing.T) {
	cfg := testConfig()
	cfg.MaxUploadBytes = 4096
	s := newTestServerWithConfig(t, cfg)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()
	body, ct := multipartBody(t, []string{"token", "file"}, testToken, make([]byte, 100<<10))
	status, text := postUpload(t, srv.URL, body, ct)
	if status != http.StatusRequestEntityTooLarge || !strings.Contains(text, "upload failed: http: request body too large") {
		t.Fatalf("over cap: %d %q", status, text)
	}
	storeIsClean(t, s, 0, 0)
	if _, ok := s.fileStore.Get(testToken); ok {
		t.Fatal("an over-cap upload was stored")
	}
}

func TestUploadBadRequestsLeaveNothingBehind(t *testing.T) {
	s := newTestServer(t)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	// no file part
	body, ct := multipartBody(t, []string{"token"}, testToken, nil)
	if status, text := postUpload(t, srv.URL, body, ct); status != http.StatusBadRequest || !strings.Contains(text, "upload failed: http: no such file") {
		t.Fatalf("no file: %d %q", status, text)
	}
	// not multipart
	if status, text := postUpload(t, srv.URL, strings.NewReader("x=1"), "application/x-www-form-urlencoded"); status != http.StatusBadRequest || !strings.Contains(text, "isn't multipart/form-data") {
		t.Fatalf("not multipart: %d %q", status, text)
	}
	// malformed token, sent first and sent last
	for _, order := range [][]string{{"token", "file"}, {"file", "token"}} {
		body, ct = multipartBody(t, order, "not-a-token", []byte("x"))
		if status, text := postUpload(t, srv.URL, body, ct); status != http.StatusBadRequest || !strings.Contains(text, "invalid token format") {
			t.Fatalf("bad token %v: %d %q", order, status, text)
		}
	}
	// legacy token after the file
	body, ct = multipartBody(t, []string{"file", "token"}, "0011223344556677", []byte("x"))
	if status, _ := postUpload(t, srv.URL, body, ct); status != http.StatusUpgradeRequired {
		t.Fatalf("legacy token after file: %d", status)
	}
	storeIsClean(t, s, 0, 0)

	// same token twice
	body, ct = multipartBody(t, []string{"token", "file"}, testToken, []byte("first"))
	if status, text := postUpload(t, srv.URL, body, ct); status != http.StatusOK {
		t.Fatalf("first: %d %q", status, text)
	}
	for _, order := range [][]string{{"token", "file"}, {"file", "token"}} {
		body, ct = multipartBody(t, order, testToken, []byte("second"))
		if status, text := postUpload(t, srv.URL, body, ct); status != http.StatusConflict || !strings.Contains(text, "token conflict") {
			t.Fatalf("conflict %v: %d %q", order, status, text)
		}
	}
	storeIsClean(t, s, 1, 5)
}

// rawUpload opens a TCP connection, sends the request head and the start of a
// file part, and returns the connection so the test controls the pace.
func rawUpload(t *testing.T, srvURL string, declared int) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(srvURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	head := "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n"
	fmt.Fprintf(conn, "POST /upload HTTP/1.1\r\nHost: relay.test\r\nContent-Type: multipart/form-data; boundary=B\r\nContent-Length: %d\r\n\r\n%s", declared, head)
	return conn
}

func readStatus(t *testing.T, conn net.Conn, within time.Duration) (int, string) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(within))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("no response within %s: %v", within, err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(text)
}

func TestUploadStalledIsCut(t *testing.T) {
	cfg := testConfig()
	cfg.UploadMinBytes = 10 << 10
	cfg.UploadWindow = 300 * time.Millisecond
	s := newTestServerWithConfig(t, cfg)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	conn := rawUpload(t, srv.URL, 1<<20)
	defer conn.Close()
	// One byte every 50 ms: never idle, far below the minimum per window.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				if _, err := conn.Write([]byte("x")); err != nil {
					return
				}
			}
		}
	}()
	start := time.Now()
	status, text := readStatus(t, conn, 5*time.Second)
	if status != http.StatusRequestTimeout || !strings.Contains(text, "too slow") {
		t.Fatalf("stalled upload: %d %q", status, text)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("cut after %s, want about one 300 ms window", d)
	}
	storeIsClean(t, s, 0, 0)
	if got := s.refusedByReason[refusedStalled]; got != 1 {
		t.Fatalf("stalled counter = %d", got)
	}
}

func TestUploadIdleIsCut(t *testing.T) {
	cfg := testConfig()
	cfg.UploadMinBytes = 1
	cfg.UploadWindow = time.Minute
	cfg.UploadIdleTimeout = 200 * time.Millisecond
	s := newTestServerWithConfig(t, cfg)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	conn := rawUpload(t, srv.URL, 1<<20)
	defer conn.Close()
	conn.Write(bytes.Repeat([]byte("x"), 100))
	status, text := readStatus(t, conn, 5*time.Second)
	if status != http.StatusRequestTimeout || !strings.Contains(text, "nothing arrived") {
		t.Fatalf("idle upload: %d %q", status, text)
	}
	storeIsClean(t, s, 0, 0)
}

func TestUploadPastMaxDurationIsCut(t *testing.T) {
	cfg := testConfig()
	cfg.UploadMinBytes = 1
	cfg.UploadWindow = 50 * time.Millisecond
	cfg.UploadMaxDuration = 400 * time.Millisecond
	s := newTestServerWithConfig(t, cfg)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	conn := rawUpload(t, srv.URL, 64<<20)
	defer conn.Close()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		block := bytes.Repeat([]byte("x"), 1024)
		for {
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
				if _, err := conn.Write(block); err != nil {
					return
				}
			}
		}
	}()
	status, text := readStatus(t, conn, 5*time.Second)
	if status != http.StatusRequestTimeout || !strings.Contains(text, "took too long") {
		t.Fatalf("long upload: %d %q", status, text)
	}
	storeIsClean(t, s, 0, 0)
}

// A steady upload that needs several windows is not cut.
func TestUploadSteadyAcrossWindowsSucceeds(t *testing.T) {
	cfg := testConfig()
	cfg.UploadMinBytes = 1 << 10
	cfg.UploadWindow = 100 * time.Millisecond
	s := newTestServerWithConfig(t, cfg)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()

	block := bytes.Repeat([]byte("y"), 4<<10)
	const blocks = 30
	tail := "\r\n--B--\r\n"
	head := "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"x\"\r\n\r\n"
	conn := rawUpload(t, srv.URL, len(head)+blocks*len(block)+len(tail))
	defer conn.Close()
	for i := 0; i < blocks; i++ {
		if _, err := conn.Write(block); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond) // 600 ms in total: six windows
	}
	conn.Write([]byte(tail))
	status, text := readStatus(t, conn, 5*time.Second)
	if status != http.StatusOK {
		t.Fatalf("steady upload: %d %q", status, text)
	}
	storeIsClean(t, s, 1, int64(blocks*len(block)))
}

func TestRefusedUploadsAreCounted(t *testing.T) {
	cfg := testConfig()
	cfg.PublicStats = true
	cfg.MaxUploadBytes = 2048
	s := newTestServerWithConfig(t, cfg)
	srv := httptest.NewServer(s.Routes())
	defer srv.Close()
	body, ct := multipartBody(t, []string{"token", "file"}, testToken, make([]byte, 64<<10))
	postUpload(t, srv.URL, body, ct)
	body, ct = multipartBody(t, []string{"token", "file"}, "nope", []byte("x"))
	postUpload(t, srv.URL, body, ct)

	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	for _, want := range []string{
		`airpipe_uploads_refused_total{reason="too_large"} 1`,
		`airpipe_uploads_refused_total{reason="bad_token"} 1`,
		`airpipe_uploads_refused_total{reason="stalled"} 0`,
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("metrics are missing %q", want)
		}
	}
}

func TestUploadLimitDefaults(t *testing.T) {
	minBytes, window, idle, maxDuration := Config{}.uploadLimits()
	if minBytes != 240<<10 || window != 30*time.Second || idle != time.Minute || maxDuration != 2*time.Hour {
		t.Fatalf("defaults: %d %s %s %s", minBytes, window, idle, maxDuration)
	}
	t.Setenv("AIRPIPE_UPLOAD_MAX_DURATION", "45m")
	t.Setenv("AIRPIPE_UPLOAD_WINDOW", "5s")
	if cfg := LoadConfig(); cfg.UploadMaxDuration != 45*time.Minute || cfg.UploadWindow != 5*time.Second {
		t.Fatalf("env: %s %s", cfg.UploadMaxDuration, cfg.UploadWindow)
	}
}
