package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// sources reads the non-test Go files of the given directories (relative to
// the repository root) as one string.
func sources(t *testing.T, dirs ...string) string {
	t.Helper()
	var all strings.Builder
	for _, dir := range dirs {
		files, err := filepath.Glob(filepath.Join("..", "..", dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no Go files in %s (%v)", dir, err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			all.Write(b)
		}
	}
	return all.String()
}

var (
	flagDef  = regexp.MustCompile(`fs\.(?:Bool|String|Int|Duration)(?:Var)?\((?:&[\w.]+, )?"([a-z][a-z0-9-]*)"`)
	envRead  = regexp.MustCompile(`(?:env|envBool|Getenv|getenv\w*)\("([A-Z][A-Z0-9_]*)"`)
	longFlag = regexp.MustCompile("--[a-z][a-z0-9-]+")
	envName  = regexp.MustCompile(`\bAIRPIPE_[A-Z0-9_]+\b`)
	mdLink   = regexp.MustCompile(`\]\(([^)\s]+)\)|(?:src|srcset)="([^"]+)"`)
)

// TestReadmeFlags compares the README with the code in both directions:
// every flag the CLI registers and every environment variable the CLI or the
// relay reads is in the README, and every flag and AIRPIPE_ variable the
// README names exists in the code.
func TestReadmeFlags(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(raw)
	cli := sources(t, "cmd/airpipe")
	code := cli + sources(t, "cmd/relay", "internal/relay", "internal/transfer", "internal/p2p")
	install, err := os.ReadFile(filepath.Join("..", "..", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}

	// Code to README.
	var flags []string
	for _, m := range flagDef.FindAllStringSubmatch(cli, -1) {
		flags = append(flags, dashes(m[1]))
	}
	if len(flags) < 15 {
		t.Fatalf("only %d flags found in cmd/airpipe; the pattern no longer matches how flags are registered", len(flags))
	}
	for _, f := range flags {
		if !regexp.MustCompile("`" + regexp.QuoteMeta(f) + `[\x60 ]`).MatchString(readme) {
			t.Errorf("the README does not document the flag %s", f)
		}
	}
	var vars []string
	for _, m := range envRead.FindAllStringSubmatch(code, -1) {
		name := m[1]
		// Variables every program reads, and the hook the tests use.
		if slices.Contains([]string{"PATH", "TMPDIR", "TERM", "HOME", "AIRPIPE_TEST_RUN_MAIN"}, name) {
			continue
		}
		vars = append(vars, name)
	}
	if len(vars) < 20 {
		t.Fatalf("only %d environment variables found in the code; the pattern no longer matches how they are read", len(vars))
	}
	for _, v := range vars {
		if !regexp.MustCompile("`" + v + "[`=]").MatchString(readme) {
			t.Errorf("the README does not document the variable %s", v)
		}
	}

	// README to code.
	known := append([]string{"--help"}, flags...)
	for _, f := range longFlag.FindAllString(readme, -1) {
		if !slices.Contains(known, f) {
			t.Errorf("the README names %s, which airpipe does not register", f)
		}
	}
	for _, v := range envName.FindAllString(readme, -1) {
		if !slices.Contains(vars, v) && !strings.Contains(string(install), v) {
			t.Errorf("the README names %s, which nothing reads", v)
		}
	}

	// Every exit status in the README is one the code returns.
	for _, status := range []int{exitOK, exitError, exitUsage, exitNotFound, exitRelay, exitTooLarge, exitPeerGone, exitInterrupted} {
		if !regexp.MustCompile(`(?m)^\| ` + regexp.QuoteMeta(itoa(status)) + ` \|`).MatchString(readme) {
			t.Errorf("the README's exit status table has no row for %d", status)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}

// Links and images in the top-level documents that point into the
// repository point at files that exist.
func TestDocumentLinksResolve(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, doc := range []string{"README.md", "SECURITY.md", "CONTRIBUTING.md", "docs/release-process.md"} {
		raw, err := os.ReadFile(filepath.Join(root, doc))
		if err != nil {
			t.Fatal(err)
		}
		checked := 0
		for _, m := range mdLink.FindAllStringSubmatch(string(raw), -1) {
			target := m[1] + m[2]
			if strings.Contains(target, "://") || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "mailto:") {
				continue
			}
			target, _, _ = strings.Cut(target, "#")
			if _, err := os.Stat(filepath.Join(root, filepath.Dir(doc), filepath.FromSlash(target))); err != nil {
				t.Errorf("%s links to %s, which is not in the tree", doc, target)
			}
			checked++
		}
		if doc == "README.md" && checked < 5 {
			t.Errorf("only %d local links found in the README", checked)
		}
	}
}
