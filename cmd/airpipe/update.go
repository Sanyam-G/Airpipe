package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

// maxReleaseBytes is the largest release binary update reads. Releases are
// about 12 MB; anything far beyond that is not one.
const maxReleaseBytes = 100 << 20

func (c *cli) cmdUpdate(ctx context.Context, args []string) error {
	fs := c.flagSet("update")
	check := fs.Bool("check", false, "")
	force := fs.Bool("force", false, "")
	rest, err := c.parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef("update", "update takes no arguments, got %q", rest[0])
	}
	c.banner("update")

	// Find the file this process runs from, behind any symlink.
	execPath, err := c.execPath()
	if err != nil {
		return fmt.Errorf("could not find the running binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(execPath); err == nil {
		execPath = resolved
	}
	// A Homebrew install is a file inside the Cellar that brew tracks:
	// replacing it would leave brew with a version it did not install.
	homebrew := strings.Contains(filepath.ToSlash(execPath), "/Cellar/")
	if homebrew && !*check {
		c.say("This airpipe (%s) was installed with Homebrew, which keeps track of it.", c.version)
		c.say("Update it with: brew upgrade airpipe")
		return nil
	}

	goos := runtime.GOOS
	goarch := runtime.GOARCH
	ext := ""
	if goos == "windows" {
		ext = ".exe"
	}
	asset := fmt.Sprintf("airpipe-%s-%s%s", goos, goarch, ext)

	c.busy("Asking for the latest release...")
	rel, err := latestRelease(ctx, c.releaseAPI)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failf(exitRelay, err, "Could not read the latest release (%v). Check your connection and try again.", err)
	}

	order, comparable := compareVersions(c.version, rel.Tag)
	switch {
	case comparable && order == 0:
		c.ok("Already on the latest release (%s)", rel.Tag)
		return nil
	case comparable && order > 0 && !*force:
		c.say("This airpipe is %s, which is newer than the latest release (%s). Nothing was changed.", c.version, rel.Tag)
		c.say("Run airpipe update --force to install %s anyway.", rel.Tag)
		return nil
	}
	c.say("%s -> %s", c.version, rel.Tag)
	if rel.Notes != "" {
		c.say("Release notes: %s", rel.Notes)
	}
	if *check {
		if homebrew {
			c.say("Installed with Homebrew: update it with brew upgrade airpipe")
		} else {
			c.say("Run airpipe update to install it.")
		}
		return nil
	}

	c.busy("Downloading %s for %s/%s...", rel.Tag, goos, goarch)
	binary, err := rel.download(ctx, asset)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failf(exitRelay, err, "Could not download %s (%v). Nothing was changed.", rel.Tag, err)
	}

	if err := c.replaceBinary(execPath, binary, ext); err != nil {
		return failf(exitError, err, "Could not replace %s (%v). The old binary is still in place.", execPath, err)
	}
	c.ok("Updated %s to %s (%s)", execPath, rel.Tag, fmtBytes(int64(len(binary))))
	if goos == "windows" {
		c.say("Delete %s once no airpipe is running.", execPath+".old")
	}
	return nil
}

// replaceBinary puts binary at path in one step: it is written to a new
// file in the same directory and renamed over the old one, so a failure at
// any point leaves the old binary where it was. When the directory does not
// take new files from this user, the rename is done through sudo.
func (c *cli) replaceBinary(path string, binary []byte, ext string) error {
	dir := filepath.Dir(path)
	// Unpredictable name, created exclusively: another local user cannot
	// pre-place a file or symlink at the path.
	tmp, err := os.CreateTemp(dir, ".airpipe-update-*"+ext)
	needSudo := false
	if err != nil {
		// The directory is not writable for this user: stage the file in the
		// temp directory and let sudo move it.
		needSudo = true
		if tmp, err = os.CreateTemp("", "airpipe-update-*"+ext); err != nil {
			return err
		}
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // gone already after a rename
	_, err = tmp.Write(binary)
	if err == nil {
		err = tmp.Chmod(0o755)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}

	if needSudo {
		if runtime.GOOS == "windows" {
			return fmt.Errorf("%s is not writable; run the update from a shell with the rights to change it", dir)
		}
		c.say("Need sudo to update %s", path)
		// Copy next to the target first, then rename: the rename is the one
		// step that changes what "airpipe" runs.
		if err := c.sudo(`cp "$2" "$1.new" && chmod 755 "$1.new" && mv -f "$1.new" "$1"`, path, tmpPath); err != nil {
			return fmt.Errorf("sudo: %w", err)
		}
		return nil
	}

	if runtime.GOOS == "windows" {
		// Windows cannot rename over a running exe but can rename it away.
		old := path + ".old"
		os.Remove(old)
		if err := os.Rename(path, old); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, path); err != nil {
			os.Rename(old, path)
			return err
		}
		return nil
	}
	return os.Rename(tmpPath, path)
}

// runSudo runs a shell script as root with the given positional arguments.
func (c *cli) runSudo(script string, args ...string) error {
	cmd := exec.Command("sudo", append([]string{"sh", "-c", script, "sh"}, args...)...)
	cmd.Stdin = c.stdin
	cmd.Stdout = c.out
	cmd.Stderr = c.errw
	return cmd.Run()
}

// A release is what the releases API says about the latest release.
type release struct {
	Tag    string `json:"tag_name"`
	Notes  string `json:"html_url"`
	Assets []struct {
		Name   string `json:"name"`
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	} `json:"assets"`
}

func latestRelease(ctx context.Context, apiURL string) (*release, error) {
	meta, err := httpGet(ctx, apiURL, 20*time.Second, 1<<20)
	if err != nil {
		return nil, err
	}
	var rel release
	if err := json.Unmarshal(meta, &rel); err != nil {
		return nil, fmt.Errorf("release info: %w", err)
	}
	if rel.Tag == "" {
		return nil, errors.New("the release has no tag name")
	}
	// The tag and the link are printed: show control bytes escaped and keep
	// only a link to a web page.
	rel.Tag = transfer.Printable(rel.Tag)
	if !strings.HasPrefix(rel.Notes, "https://") {
		rel.Notes = ""
	}
	rel.Notes = transfer.Printable(rel.Notes)
	return &rel, nil
}

// download fetches the named asset and checks it against the SHA-256 digest
// GitHub records for it.
func (r *release) download(ctx context.Context, asset string) ([]byte, error) {
	for _, a := range r.Assets {
		if a.Name != asset {
			continue
		}
		want, ok := strings.CutPrefix(a.Digest, "sha256:")
		if !ok {
			return nil, fmt.Errorf("the release has no checksum for %s", asset)
		}
		binary, err := httpGet(ctx, a.URL, 5*time.Minute, maxReleaseBytes)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(binary)
		if got := hex.EncodeToString(sum[:]); got != want {
			return nil, fmt.Errorf("checksum mismatch for %s: got %s, want %s", asset, got, want)
		}
		return binary, nil
	}
	return nil, fmt.Errorf("the release has no %s", asset)
}

// httpGet reads at most limit bytes of the answer and fails on a longer one.
func httpGet(ctx context.Context, url string, timeout time.Duration, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("the answer from %s is larger than %s", url, fmtBytes(limit))
	}
	return body, nil
}

// installedVersion is the version this binary reports: the one set at build
// time by the release workflow or Homebrew, otherwise the module version
// that go install recorded, otherwise "dev".
func installedVersion() string {
	if buildVersion != "dev" && buildVersion != "" {
		return buildVersion
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}

// compareVersions orders two versions of the form v1.2.3 with an optional
// -suffix (a pre-release, which sorts before the plain version). It returns
// -1 when a is older than b, 0 when they are the same, 1 when a is newer;
// ok is false when either is not such a version (a "dev" build).
func compareVersions(a, b string) (order int, ok bool) {
	an, apre, aok := splitVersion(a)
	bn, bpre, bok := splitVersion(b)
	if !aok || !bok {
		return 0, false
	}
	for i := range an {
		if an[i] != bn[i] {
			if an[i] < bn[i] {
				return -1, true
			}
			return 1, true
		}
	}
	switch {
	case apre == bpre:
		return 0, true
	case apre == "":
		return 1, true
	case bpre == "":
		return -1, true
	case apre < bpre:
		return -1, true
	}
	return 1, true
}

func splitVersion(v string) (nums [3]int, pre string, ok bool) {
	v, found := strings.CutPrefix(v, "v")
	if !found {
		return nums, "", false
	}
	// Build metadata (+dirty) does not take part in the order.
	v, _, _ = strings.Cut(v, "+")
	v, pre, _ = strings.Cut(v, "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nums, "", false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nums, "", false
		}
		nums[i] = n
	}
	return nums, pre, true
}
