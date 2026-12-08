package relay

import (
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/Sanyam-G/Airpipe/v5/web"
)

// CSP modes, from AIRPIPE_CSP.
const (
	CSPEnforce    = "enforce"
	CSPReportOnly = "report-only"
	CSPOff        = "off"
)

// A page is an HTML file the relay serves, with the content security policy
// worked out from its bytes.
type page struct {
	content []byte
	// scriptHashes lists 'sha256-...' for each inline script, so that the
	// policy allows exactly the scripts the page ships with.
	scriptHashes []string
	// site is true for the landing pages, which read release data from
	// api.github.com.
	site bool
}

// inlineScript matches a script element without attributes: the pages write
// their inline scripts that way, and scripts with a src have attributes.
var inlineScript = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

func inlineScriptHashes(html []byte) []string {
	var hashes []string
	for _, m := range inlineScript.FindAllSubmatch(html, -1) {
		sum := sha256.Sum256(m[1])
		hashes = append(hashes, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	return hashes
}

var (
	pagesOnce sync.Once
	pages     map[string]*page
)

// loadPages reads every page once. The key is "static/<name>" for the
// transfer pages and "site/<name>" for the landing pages.
func loadPages() map[string]*page {
	pagesOnce.Do(func() {
		pages = map[string]*page{}
		for prefix, fsys := range map[string]fs.FS{"static/": StaticFS(), "site/": web.FS()} {
			names, _ := fs.Glob(fsys, "*.html")
			for _, name := range names {
				content, err := fs.ReadFile(fsys, name)
				if err != nil {
					continue
				}
				pages[prefix+name] = &page{content: content, scriptHashes: inlineScriptHashes(content), site: prefix == "site/"}
			}
		}
	})
	return pages
}

// A Host header is put into the policy only in this form.
var plainHost = regexp.MustCompile(`^[A-Za-z0-9.\-]+(:[0-9]{1,5})?$|^\[[0-9A-Fa-f:]+\](:[0-9]{1,5})?$`)

// contentSecurityPolicy allows what the page ships with and nothing else:
// scripts and styles from this relay, the page's own inline scripts by hash,
// connections to this relay (and to api.github.com from the landing pages).
//
// hosts are the names the relay is reached under: the request's Host header
// and, when configured, the host of AIRPIPE_PUBLIC_URL.
func contentSecurityPolicy(p *page, hosts ...string) string {
	connect := "'self'"
	seen := map[string]bool{}
	for _, host := range hosts {
		// 'self' covers the websocket of the same host only in newer
		// browsers; name it for the others.
		if plainHost.MatchString(host) && !seen[host] {
			seen[host] = true
			connect += " ws://" + host + " wss://" + host
		}
	}
	if p.site {
		connect += " https://api.github.com"
	}
	scripts := "'self'"
	if len(p.scriptHashes) > 0 {
		scripts += " " + strings.Join(p.scriptHashes, " ")
	}
	return strings.Join([]string{
		"default-src 'none'",
		"script-src " + scripts,
		"style-src 'self'",
		"img-src 'self' data: blob:",
		"font-src 'self'",
		"connect-src " + connect,
		"frame-ancestors 'none'",
		"base-uri 'none'",
		"form-action 'self'",
	}, "; ")
}

// arrivedOverTLS reports whether the browser reached the relay over HTTPS,
// directly or through a proxy that says so.
func arrivedOverTLS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// servePage writes one HTML page with its security headers.
func (s *Server) servePage(w http.ResponseWriter, r *http.Request, key string) {
	p, ok := loadPages()[key]
	if !ok {
		http.Error(w, "page not found", http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	// The token of a transfer is in the address; it is not handed to the
	// sites the page links to.
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	if arrivedOverTLS(r) {
		h.Set("Strict-Transport-Security", "max-age=15552000")
	}
	hosts := []string{r.Host}
	if u, err := url.Parse(s.cfg.PublicURL); err == nil && s.cfg.PublicURL != "" && validBaseURL(s.cfg.PublicURL) {
		hosts = append(hosts, u.Host)
	}
	switch s.cfg.CSP {
	case CSPOff:
	case CSPReportOnly:
		h.Set("Content-Security-Policy-Report-Only", contentSecurityPolicy(p, hosts...))
	default:
		h.Set("Content-Security-Policy", contentSecurityPolicy(p, hosts...))
	}
	w.Write(p.content)
}

// noSniff tells browsers to use the content type the relay sends, on every
// response.
func noSniff(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}
