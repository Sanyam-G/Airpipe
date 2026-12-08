package relay

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// maxLimiterClients bounds the limiter's memory: past it the entries added
// first are dropped.
const maxLimiterClients = 100_000

type ipLimiter struct {
	mu         sync.Mutex
	clients    map[string]*rate.Limiter
	order      []string // keys in the order they were added
	maxClients int
	perMin     int
	cleanup    time.Time
	perIPTTL   time.Duration
}

func newIPLimiter(perMin int) *ipLimiter {
	return &ipLimiter{
		clients:    make(map[string]*rate.Limiter),
		maxClients: maxLimiterClients,
		perMin:     perMin,
		perIPTTL:   10 * time.Minute,
	}
}

func (il *ipLimiter) allow(ip string) bool {
	il.mu.Lock()
	defer il.mu.Unlock()
	if time.Since(il.cleanup) > il.perIPTTL {
		il.clients = make(map[string]*rate.Limiter)
		il.order = nil
		il.cleanup = time.Now()
	}
	lim, ok := il.clients[ip]
	if !ok {
		if len(il.clients) >= il.maxClients {
			// Drop the oldest tenth in one go so this is not done per request.
			drop := max(il.maxClients/10, 1)
			for _, old := range il.order[:drop] {
				delete(il.clients, old)
			}
			il.order = append([]string(nil), il.order[drop:]...)
		}
		lim = rate.NewLimiter(rate.Limit(float64(il.perMin)/60.0), il.perMin)
		il.clients[ip] = lim
		il.order = append(il.order, ip)
	}
	return lim.Allow()
}

// clientIP is the key for the rate limiter and the owner of stored uploads.
// A forwarding header is read only when the operator says a proxy sets it;
// otherwise any client could name its own address. A value that is not an
// address is ignored. An IPv6 address counts as its /64, the block one
// customer usually holds, so one customer is one bucket.
func (s *Server) clientIP(r *http.Request) string {
	for _, candidate := range s.forwardedCandidates(r) {
		if key, ok := addressKey(candidate); ok {
			return key
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if key, ok := addressKey(host); ok {
		return key
	}
	return host
}

// forwardedCandidates returns the header values that may hold the client's
// address, most trusted first.
func (s *Server) forwardedCandidates(r *http.Request) []string {
	if name := s.cfg.ClientIPHeader; name != "" {
		// The last element is the one the nearest proxy added; anything
		// before it may have been sent by the client.
		parts := strings.Split(r.Header.Get(name), ",")
		return []string{parts[len(parts)-1]}
	}
	if !s.cfg.TrustProxyHeaders {
		return nil
	}
	var out []string
	if v := r.Header.Get("Cf-Connecting-Ip"); v != "" {
		out = append(out, v)
	}
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		out = append(out, strings.Split(v, ",")[0])
	}
	return out
}

// addressKey parses one address and returns its limiter key: an IPv4 address
// as is, an IPv6 address masked to its /64.
func addressKey(raw string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return "", false
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		prefix, err := addr.Prefix(64)
		if err != nil {
			return "", false
		}
		addr = prefix.Addr()
	}
	return addr.String(), true
}

func (s *Server) rateLimit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := s.clientIP(r)
		if !s.rl.allow(ip) {
			s.rateLimitedTotal.Add(1)
			s.log.Warn("rate limited", "ip", ip, "path", r.URL.Path)
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		next(w, r)
	}
}

func originChecker(cfg Config, log *slog.Logger) func(*http.Request) bool {
	return func(r *http.Request) bool {
		if cfg.AllowAnyOrigin {
			return true
		}
		origin := r.Header.Get("Origin")
		if origin == "" {
			// CLI clients have no Origin header.
			return true
		}
		u, err := url.Parse(origin)
		if err != nil {
			log.Warn("invalid ws origin", "origin", origin)
			return false
		}
		// Pages served by this relay may always talk to it, whatever the port.
		if strings.EqualFold(u.Host, r.Host) {
			return true
		}
		origin = strings.ToLower(u.Scheme + "://" + u.Host)
		for _, allowed := range cfg.AllowedOrigins {
			if strings.EqualFold(origin, allowed) {
				return true
			}
		}
		log.Warn("rejected ws origin", "origin", origin)
		return false
	}
}
