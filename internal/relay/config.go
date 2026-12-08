package relay

import (
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Port string
	// Listen is a full listen address such as "127.0.0.1:8080". Empty means
	// every interface on Port.
	Listen          string
	AllowedOrigins  []string
	AllowAnyOrigin  bool
	RateLimitPerMin int
	LogFormat       string
	MaxUploadBytes  int64
	MaxStoreBytes   int64
	FileExpiry      time.Duration
	// MaxWait is how long a room may hold one client that nobody joined.
	MaxWait     time.Duration
	MinimalUI   bool
	PublicStats bool
	// TrustProxyHeaders enables Cf-Connecting-Ip / X-Forwarded-For for rate
	// limiting. Only set it when a proxy in front strips client-sent copies.
	TrustProxyHeaders bool
	// ClientIPHeader names the one header the proxy in front sets to the
	// client's address (for example "Cf-Connecting-Ip"). When set it is the
	// only header read.
	ClientIPHeader string
	// PublicURL is the address people reach this relay at, such as
	// "https://relay.example.com". When empty it is taken from each request
	// and used only if it passes a strict check.
	PublicURL string
	// CSP is how the content security policy of the pages is sent:
	// CSPEnforce (the default), CSPReportOnly or CSPOff.
	CSP string

	// An upload is ended when fewer than UploadMinBytes arrive in an
	// UploadWindow, when nothing arrives for UploadIdleTimeout, or when it
	// runs longer than UploadMaxDuration. Zero values mean the defaults.
	UploadMinBytes    int64
	UploadWindow      time.Duration
	UploadIdleTimeout time.Duration
	UploadMaxDuration time.Duration
}

const (
	// defaultMaxWait matches how long the CLI sender waits for its receiver.
	defaultMaxWait = 30 * time.Minute

	defaultUploadMinBytes    = 240 << 10
	defaultUploadWindow      = 30 * time.Second
	defaultUploadIdleTimeout = time.Minute
	defaultUploadMaxDuration = 2 * time.Hour
)

// uploadLimits returns the upload progress limits with defaults filled in.
func (c Config) uploadLimits() (minBytes int64, window, idle, maxDuration time.Duration) {
	minBytes, window, idle, maxDuration = c.UploadMinBytes, c.UploadWindow, c.UploadIdleTimeout, c.UploadMaxDuration
	if minBytes <= 0 {
		minBytes = defaultUploadMinBytes
	}
	if window <= 0 {
		window = defaultUploadWindow
	}
	if idle <= 0 {
		idle = defaultUploadIdleTimeout
	}
	if maxDuration <= 0 {
		maxDuration = defaultUploadMaxDuration
	}
	return minBytes, window, idle, maxDuration
}

func LoadConfig() Config {
	c := Config{
		Port:              getenv("PORT", "8080"),
		Listen:            strings.TrimSpace(os.Getenv("AIRPIPE_LISTEN")),
		RateLimitPerMin:   getenvInt("AIRPIPE_RATE_LIMIT_PER_MIN", 60),
		LogFormat:         getenv("AIRPIPE_LOG_FORMAT", "json"),
		MaxUploadBytes:    int64(getenvInt("AIRPIPE_MAX_UPLOAD_MB", 500)) << 20,
		MaxStoreBytes:     int64(getenvInt("AIRPIPE_MAX_STORE_MB", 2048)) << 20,
		FileExpiry:        getenvDuration("AIRPIPE_FILE_EXPIRY", 10*time.Minute),
		MaxWait:           getenvDuration("AIRPIPE_MAX_WAIT", defaultMaxWait),
		MinimalUI:         getenvBool("AIRPIPE_MINIMAL_UI"),
		PublicStats:       getenvBool("AIRPIPE_PUBLIC_STATS"),
		TrustProxyHeaders: getenvBool("AIRPIPE_TRUST_PROXY_HEADERS"),
		ClientIPHeader:    strings.TrimSpace(os.Getenv("AIRPIPE_CLIENT_IP_HEADER")),
		PublicURL:         strings.TrimRight(strings.TrimSpace(os.Getenv("AIRPIPE_PUBLIC_URL")), "/"),
		UploadMaxDuration: getenvDuration("AIRPIPE_UPLOAD_MAX_DURATION", defaultUploadMaxDuration),
		UploadWindow:      getenvDuration("AIRPIPE_UPLOAD_WINDOW", defaultUploadWindow),
		CSP:               cspMode(os.Getenv("AIRPIPE_CSP")),
	}
	// Only needed for pages served from a different domain; same-origin is always allowed.
	raw := strings.TrimSpace(os.Getenv("AIRPIPE_ALLOWED_ORIGINS"))
	if raw == "" {
		c.AllowedOrigins = nil
	} else if raw == "*" {
		c.AllowAnyOrigin = true
	} else {
		for _, o := range strings.Split(raw, ",") {
			if v := strings.TrimSpace(o); v != "" {
				c.AllowedOrigins = append(c.AllowedOrigins, v)
			}
		}
	}
	// A cap below one upload would reject every upload.
	c.MaxStoreBytes = max(c.MaxStoreBytes, c.MaxUploadBytes)
	return c
}

// ListenAddr is the address the relay binds: AIRPIPE_LISTEN when set,
// otherwise every interface on PORT.
func (c Config) ListenAddr() string {
	if c.Listen != "" {
		return c.Listen
	}
	return ":" + c.Port
}

func NewLogger(format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: slog.LevelInfo}
	if format == "text" {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func getenvBool(key string) bool {
	switch strings.ToLower(os.Getenv(key)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func getenvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func getenvDuration(key string, fallback time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

// cspMode reads AIRPIPE_CSP: "report-only" sends the policy without
// enforcing it, "off" sends none, anything else enforces it.
func cspMode(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "report-only", "report":
		return CSPReportOnly
	case "off", "none", "false", "0":
		return CSPOff
	}
	return CSPEnforce
}
