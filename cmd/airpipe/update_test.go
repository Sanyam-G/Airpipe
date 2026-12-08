package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// runUpdate runs "airpipe update" as a binary of version current installed
// at installed, against the release API at api.
func runUpdate(t *testing.T, api, installed, current string, args ...string) (code int, out string) {
	t.Helper()
	c, buf := updateCLI(t, api, installed)
	c.version = current
	c.sudo = func(string, ...string) error { return errors.New("sudo is not run in tests") }
	code = c.run(context.Background(), append([]string{"update"}, args...))
	return code, buf.String()
}

func TestUpdateInstallsANewerRelease(t *testing.T) {
	installed := installedBinary(t)
	code, out := runUpdate(t, releaseServer(t, "v5.2.0", []byte("new binary"), ""), installed, "v5.1.0")
	if code != exitOK {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("new binary"))
	// Windows has no executable bit.
	if info, _ := os.Stat(installed); runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Errorf("the new binary is not executable: %v", info.Mode())
	}
	resolved, _ := filepath.EvalSymlinks(installed)
	for _, want := range []string{"v5.1.0 -> v5.2.0", "Release notes: https://example.invalid/releases/v5.2.0", "Updated " + resolved + " to v5.2.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("output has no %q:\n%s", want, out)
		}
	}
	// Nothing else is left in the directory: the new file was renamed over
	// the old one.
	if entries, _ := os.ReadDir(filepath.Dir(installed)); len(entries) != 1 && runtime.GOOS != "windows" {
		t.Errorf("files next to the binary after the update: %v", entries)
	}
}

func TestUpdateOnTheLatestReleaseChangesNothing(t *testing.T) {
	installed := installedBinary(t)
	code, out := runUpdate(t, releaseServer(t, "v5.2.0", []byte("new binary"), ""), installed, "v5.2.0")
	if code != exitOK || !strings.Contains(out, "Already on the latest release (v5.2.0)") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))
}

func TestUpdateDoesNotGoBackToAnOlderRelease(t *testing.T) {
	installed := installedBinary(t)
	api := releaseServer(t, "v5.1.0", []byte("older binary"), "")
	code, out := runUpdate(t, api, installed, "v5.2.0")
	if code != exitOK || !strings.Contains(out, "newer than the latest release (v5.1.0)") || !strings.Contains(out, "--force") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))

	code, out = runUpdate(t, api, installed, "v5.2.0", "--force")
	if code != exitOK || !strings.Contains(out, "v5.2.0 -> v5.1.0") {
		t.Fatalf("--force: exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("older binary"))
}

func TestUpdateCheckChangesNothing(t *testing.T) {
	installed := installedBinary(t)
	var assetRequests atomic.Int32
	api := countingReleaseServer(t, "v5.2.0", []byte("new binary"), &assetRequests)
	code, out := runUpdate(t, api, installed, "v5.1.0", "--check")
	if code != exitOK || !strings.Contains(out, "v5.1.0 -> v5.2.0") || !strings.Contains(out, "Run airpipe update to install it.") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))
	if n := assetRequests.Load(); n != 0 {
		t.Errorf("--check downloaded the binary %d times", n)
	}
	// On the latest release it says so.
	if _, out := runUpdate(t, api, installed, "v5.2.0", "--check"); !strings.Contains(out, "Already on the latest release") {
		t.Errorf("output:\n%s", out)
	}
}

func TestUpdateLeavesAHomebrewInstallAlone(t *testing.T) {
	cellar := filepath.Join(t.TempDir(), "Cellar", "airpipe", "5.1.0", "bin")
	if err := os.MkdirAll(cellar, 0o755); err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(cellar, "airpipe")
	if err := os.WriteFile(installed, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The command is reached through a symlink outside the Cellar, as
	// Homebrew links it.
	link := filepath.Join(t.TempDir(), "airpipe")
	if err := os.Symlink(installed, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer srv.Close()
	code, out := runUpdate(t, srv.URL, link, "v5.1.0")
	if code != exitOK || !strings.Contains(out, "brew upgrade airpipe") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))
	if requests.Load() != 0 {
		t.Error("a Homebrew install asked the release API")
	}
	// --check still answers, and names brew.
	code, out = runUpdate(t, releaseServer(t, "v5.2.0", []byte("new"), ""), link, "v5.1.0", "--check")
	if code != exitOK || !strings.Contains(out, "v5.1.0 -> v5.2.0") || !strings.Contains(out, "brew upgrade airpipe") {
		t.Fatalf("--check: exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))
}

func TestUpdateThatCannotWriteLeavesTheOldBinary(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this user cannot write to")
	}
	installed := installedBinary(t)
	dir := filepath.Dir(installed)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	code, out := runUpdate(t, releaseServer(t, "v5.2.0", []byte("new binary"), ""), installed, "v5.1.0")
	if code == exitOK || !strings.Contains(out, "The old binary is still in place") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("files next to the binary after the failed update: %v", entries)
	}
}

func TestUpdateRejectsAWrongChecksum(t *testing.T) {
	installed := installedBinary(t)
	wrong := "sha256:" + strings.Repeat("0", 64)
	code, out := runUpdate(t, releaseServer(t, "v5.2.0", []byte("new binary"), wrong), installed, "v5.1.0")
	if code != exitRelay || !strings.Contains(out, "Nothing was changed") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("old binary"))
}

func TestUpdateFromADevBuildInstallsTheRelease(t *testing.T) {
	installed := installedBinary(t)
	code, out := runUpdate(t, releaseServer(t, "v5.2.0", []byte("new binary"), ""), installed, "dev")
	if code != exitOK || !strings.Contains(out, "dev -> v5.2.0") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	sameFile(t, installed, []byte("new binary"))
}

func TestUpdateRejectsUnknownArguments(t *testing.T) {
	installed := installedBinary(t)
	for _, args := range [][]string{{"now"}, {"--nonsense"}} {
		if code, out := runUpdate(t, "http://127.0.0.1:1", installed, "v5.1.0", args...); code != exitUsage {
			t.Errorf("%v: exit %d\n%s", args, code, out)
		}
	}
}

func TestUpdateDownloadIsCapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 2000))
	}))
	defer srv.Close()
	if _, err := httpGet(context.Background(), srv.URL, 10*time.Second, 1000); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Errorf("2000 bytes with a limit of 1000: %v", err)
	}
	if body, err := httpGet(context.Background(), srv.URL, 10*time.Second, 2000); err != nil || len(body) != 2000 {
		t.Errorf("2000 bytes with a limit of 2000: %d, %v", len(body), err)
	}
	if maxReleaseBytes != 100<<20 {
		t.Errorf("the cap is %d bytes, want 100 MB", maxReleaseBytes)
	}
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b  string
		order int
		ok    bool
	}{
		{"v5.1.0", "v5.2.0", -1, true},
		{"v5.2.0", "v5.1.0", 1, true},
		{"v5.2.0", "v5.2.0", 0, true},
		{"v5.9.0", "v5.10.0", -1, true},
		{"v5.10.1", "v5.10.0", 1, true},
		{"v4.99.99", "v5.0.0", -1, true},
		// a pre-release sorts before its release; go install pseudo-versions
		// have this form
		{"v5.2.0-rc1", "v5.2.0", -1, true},
		{"v5.1.1-0.20261201000000-abcdef123456", "v5.1.0", 1, true},
		{"v5.1.1-0.20261201000000-abcdef123456", "v5.1.1", -1, true},
		{"v5.2.0+dirty", "v5.2.0", 0, true},
		{"dev", "v5.2.0", 0, false},
		{"v5.2", "v5.2.0", 0, false},
		{"5.2.0", "v5.2.0", 0, false},
		{"v5.2.x", "v5.2.0", 0, false},
	}
	for _, c := range cases {
		if order, ok := compareVersions(c.a, c.b); order != c.order || ok != c.ok {
			t.Errorf("compareVersions(%q, %q) = %d, %v; want %d, %v", c.a, c.b, order, ok, c.order, c.ok)
		}
	}
}

// A test binary has no version from the linker or from go install.
func TestInstalledVersionFallsBackToDev(t *testing.T) {
	if got := installedVersion(); got != "dev" {
		t.Errorf("installedVersion() = %q in a test binary", got)
	}
}

// countingReleaseServer is releaseServer that counts requests for the binary.
func countingReleaseServer(t *testing.T, tag string, binary []byte, assetRequests *atomic.Int32) string {
	t.Helper()
	inner := releaseServer(t, tag, binary, "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp, err := http.Get(inner + r.URL.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, 1<<16)
		n, _ := resp.Body.Read(buf)
		body := strings.ReplaceAll(string(buf[:n]), inner, "http://"+r.Host)
		if r.URL.Path == "/asset" {
			assetRequests.Add(1)
		}
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
