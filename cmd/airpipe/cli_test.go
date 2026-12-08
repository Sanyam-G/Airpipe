package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

func TestArchiveName(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		paths []string
		want  string
	}{
		{[]string{"photos"}, "photos.zip"},
		{[]string{"photos/"}, "photos.zip"},
		{[]string{"/Users/x/docs"}, "docs.zip"},
		{[]string{"."}, filepath.Base(cwd) + ".zip"},
		{[]string{".."}, filepath.Base(filepath.Dir(cwd)) + ".zip"},
		{[]string{"a.txt", "b.txt"}, "airpipe-2-items.zip"},
		{[]string{"photos", "docs", "a.txt"}, "airpipe-3-items.zip"},
	}
	for _, c := range cases {
		if got := archiveName(c.paths); got != c.want {
			t.Errorf("archiveName(%v) = %q, want %q", c.paths, got, c.want)
		}
	}
}

func TestFmtBytes(t *testing.T) {
	cases := []struct {
		in   int64
		want string
	}{
		{512, "512 B"},
		{2048, "2.0 KB"},
		{5 << 20, "5.0 MB"},
		{3 << 30, "3.00 GB"},
	}
	for _, c := range cases {
		if got := fmtBytes(c.in); got != c.want {
			t.Errorf("fmtBytes(%d) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFlagsAnywhere(t *testing.T) {
	c := testCLI(nil)
	flags, parse := c.receiveFlagSet("download")
	rest, err := parse([]string{"--stay-open", "RIVER", "--relay", "http://r.example", "FALCON", "--no-p2p", "--", "--odd-name"})
	if err != nil {
		t.Fatal(err)
	}
	if !flags.stayOpen || !flags.noP2P || c.relay != "http://r.example" {
		t.Fatalf("flags: %+v relay %q", flags, c.relay)
	}
	if want := []string{"RIVER", "FALCON", "--odd-name"}; !slices.Equal(rest, want) {
		t.Fatalf("plain arguments: %q, want %q", rest, want)
	}
}

func TestP2POptionsFromEnv(t *testing.T) {
	opts, err := testCLI(nil).p2pOptions(false)
	if err != nil || opts.NoP2P || opts.STUN != nil {
		t.Fatalf("defaults: %+v, %v", opts, err)
	}
	if opts, _ := testCLI(nil).p2pOptions(true); !opts.NoP2P {
		t.Fatal("--no-p2p was not applied")
	}
	opts, err = testCLI(map[string]string{"AIRPIPE_NO_P2P": "1", "AIRPIPE_STUN": "none"}).p2pOptions(false)
	if err != nil || !opts.NoP2P || opts.STUN == nil || len(opts.STUN) != 0 {
		t.Fatalf("env: %+v, %v", opts, err)
	}
	if _, err := testCLI(map[string]string{"AIRPIPE_STUN": "turn:relay.example:3478"}).p2pOptions(false); err == nil {
		t.Fatal("a TURN entry was accepted as STUN")
	}
}

func TestRelayURLConversion(t *testing.T) {
	if got := toWS("https://airpipe.example.com"); got != "wss://airpipe.example.com" {
		t.Fatal(got)
	}
	if got := toHTTP("wss://airpipe.example.com"); got != "https://airpipe.example.com" {
		t.Fatal(got)
	}
}

func TestCheckRelay(t *testing.T) {
	for _, c := range []struct {
		proto int
		ok    bool
	}{{int(transfer.ProtocolVersion), true}, {3, false}, {int(transfer.ProtocolVersion) + 1, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"version":"vX","protocol_version":%d}`, c.proto)
		}))
		_, err := testCLI(nil).checkRelay(context.Background(), srv.URL)
		srv.Close()
		if (err == nil) != c.ok {
			t.Errorf("protocol %d: err = %v, want ok=%v", c.proto, err, c.ok)
		}
	}
}

func TestDownloadReleaseVerifiesChecksum(t *testing.T) {
	const sumOfHello = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	var digest string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bin" {
			fmt.Fprint(w, "hello")
			return
		}
		fmt.Fprintf(w, `{"tag_name":"v1.1.0","assets":[{"name":"airpipe-test","browser_download_url":"%s/bin","digest":"%s"}]}`, srv.URL, digest)
	}))
	defer srv.Close()

	digest = "sha256:" + sumOfHello
	if got, err := downloadRelease(context.Background(), srv.URL, "airpipe-test", "v1.0.0"); err != nil || string(got) != "hello" {
		t.Fatalf("matching checksum: %q, %v", got, err)
	}
	for _, bad := range []string{"sha256:" + sumOfHello[:63] + "0", ""} {
		digest = bad
		if _, err := downloadRelease(context.Background(), srv.URL, "airpipe-test", "v1.0.0"); err == nil {
			t.Fatalf("digest %q should be rejected", bad)
		}
	}
	if _, err := downloadRelease(context.Background(), srv.URL, "airpipe-other", "v1.0.0"); err == nil {
		t.Fatal("missing asset should be an error")
	}
	if _, err := downloadRelease(context.Background(), srv.URL, "airpipe-test", "v1.1.0"); !errors.Is(err, errUpToDate) {
		t.Fatalf("same version: %v, want errUpToDate", err)
	}
}
