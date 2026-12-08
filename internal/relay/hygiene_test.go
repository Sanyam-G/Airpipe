package relay

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func serveInstall(t *testing.T, s *Server, mutate func(*http.Request)) (string, http.Header) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/install.sh", nil)
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /install.sh = %d", rec.Code)
	}
	return rec.Body.String(), rec.Header()
}

func relayLine(t *testing.T, script string) string {
	t.Helper()
	for _, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(line, "RELAY=") {
			return line
		}
	}
	t.Fatalf("no RELAY= line in the script")
	return ""
}

// The scheme header and the Host header are chosen by whoever sends the
// request. Neither may put a byte into the script that people pipe into sh.
func TestInstallScriptIgnoresHostileRequestValues(t *testing.T) {
	s := newTestServer(t)
	cases := map[string]func(*http.Request){
		"scheme": func(r *http.Request) {
			r.Header.Set("X-Forwarded-Proto", `x"; echo INJECTED > "$HOME/pwn"; RELAY="https`)
		},
		"host":           func(r *http.Request) { r.Host = "a$(id).example" },
		"host backtick":  func(r *http.Request) { r.Host = "a`id`.example" },
		"host quote":     func(r *http.Request) { r.Host = "relay.example';id;'" },
		"host path":      func(r *http.Request) { r.Host = "relay.example/x" },
		"host user":      func(r *http.Request) { r.Host = "user@relay.example" },
		"scheme unknown": func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "javascript") },
		"host empty":     func(r *http.Request) { r.Host = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			script, _ := serveInstall(t, s, mutate)
			if got := relayLine(t, script); got != "RELAY=''" {
				t.Errorf("relay line = %q, want an empty value", got)
			}
			for _, bad := range []string{"INJECTED", "$(id)", "`id`", ";id;", "pwn", "javascript", "user@"} {
				if strings.Contains(script, bad) {
					t.Errorf("the script contains %q", bad)
				}
			}
		})
	}
}

func TestInstallScriptCarriesAValidRelayAddress(t *testing.T) {
	s := newTestServer(t)
	cases := []struct {
		host, proto, want string
	}{
		{"relay.example", "", "RELAY='http://relay.example'"},
		{"relay.example:8443", "https", "RELAY='https://relay.example:8443'"},
		{"192.0.2.7:8080", "", "RELAY='http://192.0.2.7:8080'"},
		{"[2001:db8::1]:8080", "https", "RELAY='https://[2001:db8::1]:8080'"},
	}
	for _, c := range cases {
		script, header := serveInstall(t, s, func(r *http.Request) {
			r.Host = c.host
			if c.proto != "" {
				r.Header.Set("X-Forwarded-Proto", c.proto)
			}
		})
		if got := relayLine(t, script); got != c.want {
			t.Errorf("host %q: relay line = %q, want %q", c.host, got, c.want)
		}
		if got := header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	}
}

func TestPublicURLWinsOverTheRequest(t *testing.T) {
	cfg := testConfig()
	cfg.PublicURL = "https://relay.example.org"
	s := newTestServerWithConfig(t, cfg)
	script, _ := serveInstall(t, s, func(r *http.Request) {
		r.Host = "evil.example"
		r.Header.Set("X-Forwarded-Proto", "http")
	})
	if got := relayLine(t, script); got != "RELAY='https://relay.example.org'" {
		t.Errorf("relay line = %q", got)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	req.Host = "evil.example"
	s.Routes().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), "Sitemap: https://relay.example.org/sitemap.xml") {
		t.Errorf("robots.txt = %q", rec.Body.String())
	}

	// A value that is not a plain address is never written, and the request
	// is not used in its place.
	cfg.PublicURL = `https://relay.example.org/$(id)`
	s = newTestServerWithConfig(t, cfg)
	script, _ = serveInstall(t, s, func(r *http.Request) { r.Host = "evil.example" })
	if got := relayLine(t, script); got != "RELAY=''" {
		t.Errorf("relay line with an unusable AIRPIPE_PUBLIC_URL = %q", got)
	}
}

func TestRobotsAndSitemapOmitAnUnusableAddress(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/robots.txt", "/sitemap.xml"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = `x"><script>alert(1)</script>`
		s.Routes().ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "script") || strings.Contains(body, "Sitemap:") || strings.Contains(body, "<loc>") {
			t.Errorf("%s = %d %q", path, rec.Code, body)
		}
	}
}

// The served script, with and without a relay address, is valid for sh and
// for dash.
func TestServedInstallScriptParses(t *testing.T) {
	s := newTestServer(t)
	variants := map[string]func(*http.Request){
		"with-relay":    func(r *http.Request) { r.Host = "relay.example:8080" },
		"without-relay": func(r *http.Request) { r.Host = "a$(id).example" },
	}
	for name, mutate := range variants {
		script, _ := serveInstall(t, s, mutate)
		path := filepath.Join(t.TempDir(), name+".sh")
		if err := os.WriteFile(path, []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		checked := 0
		for _, shell := range []string{"sh", "dash", "bash"} {
			bin, err := exec.LookPath(shell)
			if err != nil {
				continue
			}
			checked++
			if out, err := exec.Command(bin, "-n", path).CombinedOutput(); err != nil {
				t.Errorf("%s -n on the %s script: %v\n%s", shell, name, err, out)
			}
		}
		if checked == 0 {
			t.Skip("no shell found")
		}
	}
}

func TestClientIPKey(t *testing.T) {
	plain := newTestServer(t)
	trusting := func() *Server {
		cfg := testConfig()
		cfg.TrustProxyHeaders = true
		return newTestServerWithConfig(t, cfg)
	}()
	named := func() *Server {
		cfg := testConfig()
		cfg.ClientIPHeader = "X-Real-Ip"
		return newTestServerWithConfig(t, cfg)
	}()

	cases := []struct {
		name   string
		s      *Server
		remote string
		header map[string]string
		want   string
	}{
		{"remote v4", plain, "203.0.113.9:4000", nil, "203.0.113.9"},
		{"remote v6 is its /64", plain, "[2001:db8:1:2:aaaa:bbbb:cccc:dddd]:4000", nil, "2001:db8:1:2::"},
		{"v4 mapped in v6", plain, "[::ffff:203.0.113.9]:4000", nil, "203.0.113.9"},
		{"headers ignored unless trusted", plain, "203.0.113.9:4000", map[string]string{"Cf-Connecting-Ip": "198.51.100.1", "X-Forwarded-For": "198.51.100.2"}, "203.0.113.9"},
		{"trusted cf header", trusting, "10.0.0.1:4000", map[string]string{"Cf-Connecting-Ip": "198.51.100.1", "X-Forwarded-For": "198.51.100.2"}, "198.51.100.1"},
		{"trusted xff first element", trusting, "10.0.0.1:4000", map[string]string{"X-Forwarded-For": "198.51.100.2, 10.0.0.7"}, "198.51.100.2"},
		{"trusted v6 is its /64", trusting, "10.0.0.1:4000", map[string]string{"Cf-Connecting-Ip": "2001:db8:9:9:1:2:3:4"}, "2001:db8:9:9::"},
		{"not an address falls back", trusting, "10.0.0.1:4000", map[string]string{"Cf-Connecting-Ip": "anything-i-like"}, "10.0.0.1"},
		{"bad cf, good xff", trusting, "10.0.0.1:4000", map[string]string{"Cf-Connecting-Ip": "nope", "X-Forwarded-For": "198.51.100.2"}, "198.51.100.2"},
		{"named header", named, "10.0.0.1:4000", map[string]string{"X-Real-Ip": "198.51.100.5", "Cf-Connecting-Ip": "198.51.100.1"}, "198.51.100.5"},
		{"named header, last element", named, "10.0.0.1:4000", map[string]string{"X-Real-Ip": "1.2.3.4, 198.51.100.5"}, "198.51.100.5"},
		{"named header missing", named, "10.0.0.1:4000", map[string]string{"Cf-Connecting-Ip": "198.51.100.1"}, "10.0.0.1"},
		{"named header not an address", named, "10.0.0.1:4000", map[string]string{"X-Real-Ip": "<script>"}, "10.0.0.1"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		req.RemoteAddr = c.remote
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		if got := c.s.clientIP(req); got != c.want {
			t.Errorf("%s: clientIP = %q, want %q", c.name, got, c.want)
		}
	}
}

// 40 addresses inside one IPv6 /64 are one client to the rate limiter.
func TestRateLimitSharesOneBucketPerIPv6Slash64(t *testing.T) {
	cfg := testConfig()
	cfg.RateLimitPerMin = 5
	s := newTestServerWithConfig(t, cfg)
	handler := s.Routes()
	ok, limited := 0, 0
	for i := 0; i < 40; i++ {
		req := httptest.NewRequest(http.MethodGet, "/room/0123456789abcdef0123456789abcdef", nil)
		req.RemoteAddr = fmt.Sprintf("[2001:db8:77:1::%x]:5000", i+1)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		switch rec.Code {
		case http.StatusOK:
			ok++
		case http.StatusTooManyRequests:
			limited++
		default:
			t.Fatalf("status %d", rec.Code)
		}
	}
	if ok != 5 || limited != 35 {
		t.Fatalf("40 addresses in one /64 with a limit of 5: %d served, %d limited; want 5 and 35", ok, limited)
	}
	// A different /64 has its own bucket.
	req := httptest.NewRequest(http.MethodGet, "/room/0123456789abcdef0123456789abcdef", nil)
	req.RemoteAddr = "[2001:db8:77:2::1]:5000"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("another /64 got %d", rec.Code)
	}
}

func TestLimiterMapIsBounded(t *testing.T) {
	il := newIPLimiter(60)
	il.maxClients = 1000
	for i := 0; i < 5000; i++ {
		il.allow(fmt.Sprintf("198.51.%d.%d", i/250, i%250))
		if len(il.clients) > il.maxClients || len(il.order) != len(il.clients) {
			t.Fatalf("after %d clients: %d entries, %d in order; limit %d", i+1, len(il.clients), len(il.order), il.maxClients)
		}
	}
	// The newest entries are the ones kept.
	if _, kept := il.clients["198.51.19.249"]; !kept {
		t.Fatal("the newest client was dropped")
	}
	if _, kept := il.clients["198.51.0.0"]; kept {
		t.Fatal("the oldest client was kept")
	}
}
