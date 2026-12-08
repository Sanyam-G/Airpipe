//go:build !windows

package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

var relayOnly = regexp.MustCompile(`(?s)# relay-only:begin\n.*?# relay-only:end\n`)

// install.sh at the root of the repository is the script the relay serves
// without the parts marked relay-only. Edit internal/relay/static/install.sh
// and remove the marked parts to get the other.
func TestInstallScriptsShareOneSource(t *testing.T) {
	served, err := os.ReadFile("static/install.sh")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(relayOnly.FindAll(served, -1)); n != 2 {
		t.Fatalf("%d relay-only parts in static/install.sh, want 2", n)
	}
	if want := relayOnly.ReplaceAll(served, nil); string(root) != string(want) {
		t.Errorf("install.sh differs from static/install.sh without its relay-only parts")
	}
	if strings.Contains(string(root), "__RELAY_URL__") {
		t.Error("install.sh still has the relay placeholder")
	}
}

// release serves a release folder: a binary under the name the script asks
// for on this machine, and SHA256SUMS when sums is not empty.
func release(t *testing.T, binary []byte, sums string) *httptest.Server {
	t.Helper()
	arch := map[string]string{"amd64": "amd64", "arm64": "arm64"}[runtime.GOARCH]
	if arch == "" || (runtime.GOOS != "linux" && runtime.GOOS != "darwin") {
		t.Skipf("the script has no release for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	name := "airpipe-" + runtime.GOOS + "-" + arch
	sums = strings.ReplaceAll(sums, "NAME", name)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/"+name:
			w.Write(binary)
		case r.URL.Path == "/SHA256SUMS" && sums != "":
			w.Write([]byte(sums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// runInstall runs a script against a release and returns its output, whether
// it succeeded, and the path the binary would be installed at.
func runInstall(t *testing.T, script, releaseURL string, args ...string) (out string, ok bool, installed string) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}
	dir := filepath.Join(t.TempDir(), "bin") // does not exist yet
	home := t.TempDir()
	if len(args) == 0 {
		args = []string{"-p", dir}
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + t.TempDir(), "AIRPIPE_RELEASE_URL=" + releaseURL}
	b, err := cmd.CombinedOutput()
	return string(b), err == nil, filepath.Join(dir, "airpipe")
}

// A stand-in for the airpipe binary: a script that answers "version".
var fakeBinary = []byte("#!/bin/sh\necho \"airpipe v9.9.9 (test/test)\"\n")

func sumOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestInstallScript(t *testing.T) {
	for which, script := range map[string]string{"served": "static/install.sh", "root": "../../install.sh"} {
		t.Run(which+" verified", func(t *testing.T) {
			srv := release(t, fakeBinary, sumOf([]byte("other"))+"  airpipe-other-arch\n"+sumOf(fakeBinary)+"  NAME\n")
			out, ok, installed := runInstall(t, script, srv.URL)
			if !ok || !strings.Contains(out, "Checksum verified.") || !strings.Contains(out, "Installed airpipe v9.9.9 (test/test) to "+installed) {
				t.Fatalf("ok=%v\n%s", ok, out)
			}
			info, err := os.Stat(installed)
			if err != nil || info.Mode().Perm() != 0o755 {
				t.Fatalf("installed file: %v %v", info, err)
			}
			if !strings.Contains(out, "is not on your PATH") {
				t.Errorf("no PATH line for a directory that is not on PATH:\n%s", out)
			}
		})
		t.Run(which+" changed byte", func(t *testing.T) {
			changed := append([]byte{}, fakeBinary...)
			changed[len(changed)-2] ^= 1
			srv := release(t, changed, sumOf(fakeBinary)+"  NAME\n")
			out, ok, installed := runInstall(t, script, srv.URL)
			if ok || !strings.Contains(out, "does not match SHA256SUMS") {
				t.Fatalf("ok=%v\n%s", ok, out)
			}
			if _, err := os.Stat(installed); err == nil {
				t.Error("a binary that failed its checksum was installed")
			}
		})
		t.Run(which+" no checksum file", func(t *testing.T) {
			srv := release(t, fakeBinary, "")
			out, ok, installed := runInstall(t, script, srv.URL)
			if !ok || strings.Count(out, "Notice:") != 1 || !strings.Contains(out, "no SHA256SUMS file") {
				t.Fatalf("ok=%v\n%s", ok, out)
			}
			if _, err := os.Stat(installed); err != nil {
				t.Error(err)
			}
		})
		t.Run(which+" checksum file without this binary", func(t *testing.T) {
			srv := release(t, fakeBinary, sumOf(fakeBinary)+"  airpipe-other-arch\n")
			out, ok, installed := runInstall(t, script, srv.URL)
			if ok || !strings.Contains(out, "SHA256SUMS has no line for") {
				t.Fatalf("ok=%v\n%s", ok, out)
			}
			if _, err := os.Stat(installed); err == nil {
				t.Error("installed without a checksum line")
			}
		})
	}
}

func TestInstallScriptRejectsWhatItCannotUse(t *testing.T) {
	srv := release(t, fakeBinary, "")
	for _, args := range [][]string{{"-p"}, {"--nonsense"}} {
		out, ok, _ := runInstall(t, "static/install.sh", srv.URL, args...)
		if ok || !strings.Contains(out, "install.sh:") {
			t.Errorf("%v: ok=%v\n%s", args, ok, out)
		}
	}
	// A release address that does not answer installs nothing.
	out, ok, installed := runInstall(t, "static/install.sh", "http://127.0.0.1:1/none")
	if ok || !strings.Contains(out, "could not download") {
		t.Errorf("ok=%v\n%s", ok, out)
	}
	if _, err := os.Stat(installed); err == nil {
		t.Error("installed from an address that does not answer")
	}
}
