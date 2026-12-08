package relay

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/Sanyam-G/Airpipe/v5/web"
)

var pagePaths = []string{"/", "/development", "/send", "/live", "/d/" + testToken, "/u/" + testToken}

func getPage(t *testing.T, s *Server, path string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "relay.example.com"
	for i := 0; i+1 < len(header); i += 2 {
		if header[i] == "Host" {
			req.Host = header[i+1]
			continue
		}
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	return rec
}

func TestPagesCarrySecurityHeaders(t *testing.T) {
	s := newTestServer(t)
	for _, path := range pagePaths {
		rec := getPage(t, s, path)
		h := rec.Header()
		if rec.Code != http.StatusOK || !strings.HasPrefix(h.Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %s", path, rec.Code, h.Get("Content-Type"))
		}
		for name, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"Referrer-Policy":        "no-referrer",
			"X-Frame-Options":        "DENY",
		} {
			if got := h.Get(name); got != want {
				t.Errorf("%s: %s = %q, want %q", path, name, got, want)
			}
		}
		if got := h.Get("Strict-Transport-Security"); got != "" {
			t.Errorf("%s: HSTS %q on a request that did not arrive over TLS", path, got)
		}
		csp := h.Get("Content-Security-Policy")
		for _, part := range []string{
			"default-src 'none'", "script-src 'self'", "style-src 'self'", "font-src 'self'", "img-src 'self' data: blob:",
			"connect-src 'self' ws://relay.example.com wss://relay.example.com",
			"frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'",
		} {
			if !strings.Contains(csp, part) {
				t.Errorf("%s: the policy has no %q:\n%s", path, part, csp)
			}
		}
		for _, never := range []string{"unsafe-inline", "unsafe-eval", "*", "http:"} {
			if strings.Contains(csp, never) {
				t.Errorf("%s: the policy contains %q:\n%s", path, never, csp)
			}
		}
		site := path == "/" || path == "/development"
		if strings.Contains(csp, "https://api.github.com") != site {
			t.Errorf("%s: api.github.com in connect-src: %v, want %v", path, !site, site)
		}
	}

	// Every other response says not to guess a content type.
	for _, path := range []string{"/health", "/static/style.css", "/raw/" + testToken, "/room/" + testToken, "/no-such-page"} {
		if got := getPage(t, s, path).Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", path, got)
		}
	}
}

func TestHSTSOnlyOverTLS(t *testing.T) {
	s := newTestServer(t)
	if got := getPage(t, s, "/send", "X-Forwarded-Proto", "https").Header().Get("Strict-Transport-Security"); got != "max-age=15552000" {
		t.Errorf("behind a TLS proxy: %q", got)
	}
	if got := getPage(t, s, "/send", "X-Forwarded-Proto", "http").Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("over plain HTTP: %q", got)
	}
}

func TestCSPModes(t *testing.T) {
	for mode, want := range map[string][2]bool{CSPEnforce: {true, false}, "": {true, false}, CSPReportOnly: {false, true}, CSPOff: {false, false}} {
		cfg := testConfig()
		cfg.CSP = mode
		h := getPage(t, newTestServerWithConfig(t, cfg), "/send").Header()
		if got := [2]bool{h.Get("Content-Security-Policy") != "", h.Get("Content-Security-Policy-Report-Only") != ""}; got != want {
			t.Errorf("mode %q: enforced %v, report-only %v", mode, got[0], got[1])
		}
	}
	for in, want := range map[string]string{"": CSPEnforce, "enforce": CSPEnforce, "Report-Only": CSPReportOnly, "off": CSPOff, "nonsense": CSPEnforce} {
		if got := cspMode(in); got != want {
			t.Errorf("cspMode(%q) = %q, want %q", in, got, want)
		}
	}
}

// A Host header is copied into the policy only when it is a plain host name.
func TestCSPIgnoresAStrangeHost(t *testing.T) {
	s := newTestServer(t)
	for _, host := range []string{"evil.example; script-src *", "a b", "x'y", ""} {
		csp := getPage(t, s, "/send", "Host", host).Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "connect-src 'self';") {
			t.Errorf("host %q reached the policy:\n%s", host, csp)
		}
	}
	for _, host := range []string{"127.0.0.1:8080", "[::1]:8080", "relay.example.com"} {
		csp := getPage(t, s, "/send", "Host", host).Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "connect-src 'self' ws://"+host+" wss://"+host) {
			t.Errorf("host %q is not in the policy:\n%s", host, csp)
		}
	}
}

// Behind a proxy that rewrites the Host header, the public address is named
// as well, so the page's websocket to its own origin is allowed.
func TestCSPNamesThePublicAddress(t *testing.T) {
	cfg := testConfig()
	cfg.PublicURL = "https://relay.example.org"
	csp := getPage(t, newTestServerWithConfig(t, cfg), "/send", "Host", "relay-internal:8080").Header().Get("Content-Security-Policy")
	want := "connect-src 'self' ws://relay-internal:8080 wss://relay-internal:8080 ws://relay.example.org wss://relay.example.org;"
	if !strings.Contains(csp, want) {
		t.Errorf("policy:\n%s\nwant it to contain:\n%s", csp, want)
	}
}

var (
	scriptTag   = regexp.MustCompile(`<script[^>]*>`)
	styleAttr   = regexp.MustCompile(`\sstyle\s*=`)
	handlerAttr = regexp.MustCompile(`\son[a-z]+\s*=\s*["']`)
	styleTag    = regexp.MustCompile(`<style[\s>]`)
	otherOrigin = regexp.MustCompile(`<(?:script|link|img|source|iframe)[^>]*(?:src|href|srcset)="https?://[^"]*"[^>]*>`)
)

// The policy has no 'unsafe-inline', so every inline script must be in the
// hash list, and nothing in a page may need what the policy refuses: style
// attributes, style elements, inline event handlers, or a script, style
// sheet, font or image from another origin.
func TestPolicyCoversWhatThePagesContain(t *testing.T) {
	all := loadPages()
	if len(all) != 6 {
		t.Fatalf("%d pages loaded, want 6", len(all))
	}
	for key, p := range all {
		html := string(p.content)
		inline := 0
		for _, tag := range scriptTag.FindAllString(html, -1) {
			if !strings.Contains(tag, " src=") {
				inline++
				if tag != "<script>" {
					t.Errorf("%s: inline script %q has attributes, so its hash is not computed", key, tag)
				}
			}
		}
		if inline != len(p.scriptHashes) {
			t.Errorf("%s: %d inline scripts, %d hashes", key, inline, len(p.scriptHashes))
		}
		for _, m := range inlineScript.FindAllStringSubmatch(html, -1) {
			sum := sha256.Sum256([]byte(m[1]))
			want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
			if !strings.Contains(contentSecurityPolicy(p, "relay.example.com"), want) {
				t.Errorf("%s: an inline script is not in the policy", key)
			}
		}
		for what, re := range map[string]*regexp.Regexp{"a style attribute": styleAttr, "a style element": styleTag, "an inline event handler": handlerAttr} {
			if loc := re.FindStringIndex(html); loc != nil {
				t.Errorf("%s has %s near %q", key, what, html[loc[0]:min(len(html), loc[0]+60)])
			}
		}
		for _, tag := range otherOrigin.FindAllString(html, -1) {
			// Links a person follows are fine; resources the page loads are not.
			if strings.HasPrefix(tag, "<link") && (strings.Contains(tag, `rel="canonical"`) || strings.Contains(tag, `rel="alternate"`)) {
				continue
			}
			t.Errorf("%s loads from another origin: %s", key, tag)
		}
	}
}

func TestNoThirdPartyFontRequests(t *testing.T) {
	for name, fsys := range map[string]fs.FS{"static": StaticFS(), "site": web.FS()} {
		fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasSuffix(path, ".woff2") || strings.HasSuffix(path, ".png") || strings.HasSuffix(path, ".ico") {
				return err
			}
			content, _ := fs.ReadFile(fsys, path)
			for _, host := range []string{"fonts.googleapis.com", "fonts.gstatic.com"} {
				if strings.Contains(string(content), host) {
					t.Errorf("%s/%s refers to %s", name, path, host)
				}
			}
			return nil
		})
	}
	s := newTestServer(t)
	for _, font := range []string{"inter-latin.woff2", "inter-latin-ext.woff2", "jetbrains-mono-latin.woff2", "jetbrains-mono-latin-ext.woff2"} {
		rec := getPage(t, s, "/static/fonts/"+font)
		if rec.Code != http.StatusOK || rec.Body.Len() < 5000 || !strings.HasPrefix(rec.Body.String(), "wOF2") {
			t.Errorf("%s: %d, %d bytes", font, rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Type"); got != "font/woff2" {
			t.Errorf("%s: Content-Type %q", font, got)
		}
	}
	for _, licence := range []string{"Inter-LICENSE.txt", "JetBrainsMono-LICENSE.txt"} {
		if rec := getPage(t, s, "/static/fonts/"+licence); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SIL Open Font License") {
			t.Errorf("%s: %d", licence, rec.Code)
		}
	}
}

// The scripts taken from other projects are the files VENDORED.json says
// they are: a changed byte, or a new file without a record, fails here.
func TestVendoredScriptsMatchTheirRecord(t *testing.T) {
	raw, err := os.ReadFile("static/VENDORED.json")
	if err != nil {
		t.Fatal(err)
	}
	var record struct {
		Files []struct {
			File, Project, Version, Source, License, SHA256 string
		}
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	recorded := map[string]bool{}
	for _, f := range record.Files {
		recorded[f.File] = true
		content, err := os.ReadFile("static/" + f.File)
		if err != nil {
			t.Errorf("%s: %v", f.File, err)
			continue
		}
		sum := sha256.Sum256(content)
		if got := hex.EncodeToString(sum[:]); got != f.SHA256 {
			t.Errorf("%s has sha256 %s, VENDORED.json records %s", f.File, got, f.SHA256)
		}
		if f.Project == "" || f.License == "" || f.Source == "" {
			t.Errorf("%s: project, source and license must be recorded", f.File)
		}
	}
	for _, pattern := range []string{"static/*.min.js", "static/fonts/*.woff2"} {
		files, _ := fs.Glob(os.DirFS("."), pattern)
		for _, f := range files {
			if !recorded[strings.TrimPrefix(f, "static/")] {
				t.Errorf("%s is not in VENDORED.json", f)
			}
		}
	}
}
