package relay

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
	"github.com/Sanyam-G/Airpipe/v5/web"
	"github.com/gorilla/websocket"
)

var validToken = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Clients before AirPipe v5 derive 16-hex tokens with a fast hash. They can't
// pair with v5 clients, so the relay tells them to update instead of letting them wait.
var legacyToken = regexp.MustCompile(`^[0-9a-f]{16}$`)

// Sent as a WebSocket close reason, so it must stay under 123 bytes.
const legacyClientMsg = "This relay runs AirPipe v5 and your client is older. Update with: airpipe update (or brew upgrade airpipe)"

// Clients send 64 KB chunks plus a few bytes of framing; anything near this
// limit is not an AirPipe client.
const maxWSMessageBytes = 1 << 20

// Proxies such as Cloudflare drop a websocket after ~100 s without traffic,
// which cut off senders still waiting for their receiver. Clients answer
// pings on their own, so a ping now and then keeps the socket open.
const defaultWSPingInterval = 30 * time.Second

type Server struct {
	cfg         Config
	log         *slog.Logger
	version     string
	startedAt   time.Time
	fileStore   *FileStore
	roomManager *RoomManager
	upgrader    websocket.Upgrader
	rl          *ipLimiter
	// pingInterval is fixed after New; tests shorten it before serving.
	pingInterval time.Duration

	uploadsTotal       atomic.Int64
	uploadBytesTotal   atomic.Int64
	downloadsTotal     atomic.Int64
	downloadBytesTotal atomic.Int64
	wsConnectionsTotal atomic.Int64
	rateLimitedTotal   atomic.Int64
	// Ciphertext frames passed from one room client to the other.
	relayedMessagesTotal atomic.Int64
	relayedBytesTotal    atomic.Int64

	uploadsRefusedTotal atomic.Int64
	refusedMu           sync.Mutex
	refusedByReason     map[string]int64
}

func New(parent context.Context, cfg Config, log *slog.Logger, version string) (*Server, error) {
	store, err := NewFileStore(parent, log, cfg.FileExpiry, cfg.MaxStoreBytes, max(cfg.MaxUploadBytes, cfg.MaxStoreBytes/4))
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:          cfg,
		log:          log,
		version:      version,
		startedAt:    time.Now(),
		fileStore:    store,
		roomManager:  NewRoomManager(parent, log, cfg.MaxWait),
		rl:           newIPLimiter(cfg.RateLimitPerMin),
		pingInterval: defaultWSPingInterval,

		refusedByReason: make(map[string]int64),
	}
	s.upgrader = websocket.Upgrader{CheckOrigin: originChecker(cfg, log)}
	if cfg.PublicURL != "" && !validBaseURL(cfg.PublicURL) {
		log.Warn("AIRPIPE_PUBLIC_URL is not http(s)://host[:port]; the install script and the sitemap are served without an address", "value", cfg.PublicURL)
	}
	return s, nil
}

// NewHTTPServer returns the http.Server the relay runs with. Idle keep-alive
// connections are closed after two minutes and request headers are capped,
// so a client cannot hold a connection or memory without sending requests.
// There is no read or write timeout: uploads, downloads and websockets set
// their own limits.
func NewHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func (s *Server) Shutdown() {
	s.fileStore.Shutdown()
	s.roomManager.Shutdown()
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(StaticFS()))))
	mux.Handle("GET /site/", http.StripPrefix("/site/", http.FileServer(http.FS(web.FS()))))
	mux.HandleFunc("GET /", s.handleLandingPage)
	mux.HandleFunc("GET /development", s.handleDevelopmentPage)
	mux.HandleFunc("GET /send", s.handleSendPage)
	mux.HandleFunc("GET /install.sh", s.handleInstall)
	mux.HandleFunc("GET /robots.txt", s.handleRobots)
	mux.HandleFunc("GET /sitemap.xml", s.handleSitemap)
	mux.HandleFunc("POST /upload", s.rateLimit(s.handleUploadFile))
	mux.HandleFunc("GET /d/{token}", s.handleDownloadPage)
	mux.HandleFunc("GET /raw/{token}", s.handleRawDownload)
	mux.HandleFunc("GET /u/{token}", s.handleUploadPage)
	mux.HandleFunc("GET /live", s.handleLiveSendPage)
	mux.HandleFunc("GET /ws/{token}", s.rateLimit(s.handleWebSocket))
	mux.HandleFunc("GET /room/{token}", s.rateLimit(s.handleRoomStatus))
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	return mux
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	legacy := legacyToken.MatchString(token)
	if !legacy && !validToken.MatchString(token) {
		http.Error(w, "invalid token", http.StatusBadRequest)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.log.Warn("websocket upgrade failed", "err", err)
		return
	}
	defer conn.Close()
	conn.SetReadLimit(maxWSMessageBytes)

	if legacy {
		// Old clients only print errors read from an open socket, so close with
		// the reason and wait for their close reply before dropping TCP.
		conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, legacyClientMsg))
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}

	room, joined := s.roomManager.Join(token, conn)
	if !joined {
		conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "room full"))
		return
	}
	defer s.roomManager.Leave(room, conn)

	// A client that answers pings is alive, so its room is not idle. There is
	// no read deadline on purpose: a v5.1.0 sender does not read (and so does
	// not answer pings) while it sends over the relay.
	conn.SetPongHandler(func(string) error {
		room.touch()
		return nil
	})

	stopPing := make(chan struct{})
	defer close(stopPing)
	go func() {
		t := time.NewTicker(s.pingInterval)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)) != nil {
					return
				}
			case <-stopPing:
				return
			}
		}
	}()

	s.wsConnectionsTotal.Add(1)
	s.log.Info("client joined room", "token", shortToken(token), "ip", s.clientIP(r))

	for {
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			break
		}
		if messageType == websocket.BinaryMessage {
			s.relayedMessagesTotal.Add(1)
			s.relayedBytesTotal.Add(int64(len(message)))
			room.Broadcast(conn, message)
		}
	}
}

// handleUploadFile stores one mailbox blob. The multipart body is read as a
// stream: the file part goes straight to the store's temp file, so memory
// stays flat whatever the upload size, and nothing is buffered twice.
func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	// Count the request against the store cap as it arrives, so parallel
	// uploads can't overshoot it while they are still being received.
	// Each client can hold at most a quarter of it (or one upload), so one
	// can't fill it for everyone else.
	owner := s.clientIP(r)
	body := newQuotaReader(http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes), s.fileStore, owner, http.NewResponseController(w), s.cfg)
	var kept int64
	defer func() { s.fileStore.Release(owner, body.n-kept) }()
	r.Body = body

	var tmpPath string // temp file not yet committed to the store
	defer func() {
		if tmpPath != "" {
			os.Remove(tmpPath)
		}
	}()
	refuse := func(reason string, status int, msg string) {
		s.uploadRefused(reason)
		s.log.Warn("upload refused", "reason", reason, "status", status, "ip", owner, "bytes_read", body.n)
		http.Error(w, msg, status)
	}
	// readFailed maps an error from reading the body to a response.
	readFailed := func(err error) {
		var tooLarge *http.MaxBytesError
		switch {
		case body.full:
			refuse(refusedStoreFull, http.StatusInsufficientStorage, "relay storage is full, try again in a few minutes")
		case errors.Is(body.stopped, errUploadStalled):
			refuse(refusedStalled, http.StatusRequestTimeout, "upload too slow: the relay ends uploads that stop making progress")
		case errors.Is(body.stopped, errUploadIdle):
			refuse(refusedIdle, http.StatusRequestTimeout, "upload stopped: nothing arrived for too long")
		case errors.Is(body.stopped, errUploadTooLong):
			refuse(refusedTooLong, http.StatusRequestTimeout, "upload took too long")
		case errors.As(err, &tooLarge):
			refuse(refusedTooLarge, http.StatusRequestEntityTooLarge, "upload failed: http: request body too large")
		default:
			refuse(refusedBadRequest, http.StatusBadRequest, "upload failed: "+err.Error())
		}
	}
	checkToken := func(token string) bool {
		if legacyToken.MatchString(token) {
			refuse(refusedLegacy, http.StatusUpgradeRequired, legacyClientMsg)
			return false
		}
		if token != "" && !validToken.MatchString(token) {
			refuse(refusedBadToken, http.StatusBadRequest, "invalid token format")
			return false
		}
		if token != "" && s.fileStore.has(token) {
			refuse(refusedTokenExists, http.StatusConflict, "token conflict")
			return false
		}
		return true
	}

	mr, err := r.MultipartReader()
	if err != nil {
		readFailed(err)
		return
	}
	var clientToken, filename string
	var size int64
	tokenSeen, fileSeen := false, false
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			readFailed(err)
			return
		}
		switch {
		case part.FormName() == "token" && part.FileName() == "" && !tokenSeen:
			// Released clients send the token first, so a bad one is
			// refused before the file is read.
			raw, err := io.ReadAll(io.LimitReader(part, 129))
			if err != nil {
				readFailed(err)
				return
			}
			tokenSeen = true
			clientToken = string(raw)
			if !checkToken(clientToken) {
				return
			}
		case part.FormName() == "file" && part.FileName() != "" && !fileSeen:
			fileSeen = true
			filename = part.FileName()
			tmp, err := s.fileStore.newTemp()
			if err != nil {
				s.log.Error("store failed", "err", err)
				refuse(refusedStorage, http.StatusInternalServerError, "storage failed")
				return
			}
			tmpPath = tmp.Name()
			n, copyErr := io.Copy(tmp, part)
			closeErr := tmp.Close()
			if copyErr != nil {
				// A read error is the client's; a write error is the disk's.
				if body.full || body.stopped != nil || isBodyReadError(copyErr) {
					readFailed(copyErr)
				} else {
					s.log.Error("store failed", "err", copyErr)
					refuse(refusedStorage, http.StatusInternalServerError, "storage failed")
				}
				return
			}
			if closeErr != nil {
				s.log.Error("store failed", "err", closeErr)
				refuse(refusedStorage, http.StatusInternalServerError, "storage failed")
				return
			}
			size = n
		}
	}
	if !fileSeen {
		readFailed(http.ErrMissingFile)
		return
	}
	// The token may have come after the file.
	if !checkToken(clientToken) {
		return
	}

	path := tmpPath
	tmpPath = "" // commit removes the file itself when it fails
	token, err := s.fileStore.commit(path, filename, size, clientToken, owner)
	if err != nil {
		if errors.Is(err, errTokenExists) {
			refuse(refusedTokenExists, http.StatusConflict, "token conflict")
			return
		}
		s.log.Error("store failed", "err", err)
		refuse(refusedStorage, http.StatusInternalServerError, "storage failed")
		return
	}
	kept = size
	s.uploadsTotal.Add(1)
	s.uploadBytesTotal.Add(size)

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"token":    token,
		"filename": filename,
	})
}

// isBodyReadError reports errors that come from the request body rather than
// from writing the temp file.
func isBodyReadError(err error) bool {
	var tooLarge *http.MaxBytesError
	var pathErr *os.PathError
	if errors.As(err, &tooLarge) {
		return true
	}
	return !errors.As(err, &pathErr)
}

func (s *Server) uploadRefused(reason string) {
	s.uploadsRefusedTotal.Add(1)
	s.refusedMu.Lock()
	s.refusedByReason[reason]++
	s.refusedMu.Unlock()
}

func (s *Server) handleDownloadPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	// Always serve the page. It probes /raw first; if 404, it falls back to
	// joining the live WS room for passphrase-derived P2P pairing.
	writeStatic(w, "download.html")
}

func (s *Server) handleRawDownload(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	sf, ok := s.fileStore.Get(token)
	if !ok {
		http.Error(w, "not found or expired", http.StatusNotFound)
		return
	}
	f, err := os.Open(sf.Path)
	if err != nil {
		s.log.Error("open stored file", "err", err)
		http.Error(w, "file unavailable", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	if r.Method != http.MethodHead {
		s.downloadsTotal.Add(1)
		s.downloadBytesTotal.Add(sf.Size)
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", sf.CreatedAt, f)
}

func (s *Server) handleUploadPage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if token == "" {
		http.Error(w, "missing token", http.StatusBadRequest)
		return
	}
	writeStatic(w, "sender.html")
}

func (s *Server) handleLiveSendPage(w http.ResponseWriter, r *http.Request) {
	writeStatic(w, "live-send.html")
}

func (s *Server) handleLandingPage(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if s.cfg.MinimalUI {
		writeStatic(w, "send.html")
		return
	}
	writeFromFS(w, web.FS(), "index.html")
}

func (s *Server) handleDevelopmentPage(w http.ResponseWriter, r *http.Request) {
	writeFromFS(w, web.FS(), "development.html")
}

func (s *Server) handleSendPage(w http.ResponseWriter, r *http.Request) {
	writeStatic(w, "send.html")
}

func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	content, err := fs.ReadFile(StaticFS(), "install.sh")
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	// The address goes into a shell script that people pipe into sh. It is
	// written only when it passed the check in baseURL; otherwise the script
	// is served with an empty value and skips its relay step.
	base, _ := s.baseURL(r)
	out := strings.Replace(string(content), "__RELAY_URL__", base, 1)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	// The script differs per relay address: a shared cache must not hand one
	// visitor's copy to another.
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(out))
}

var (
	validHostPort = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
	validIPv6Host = regexp.MustCompile(`^\[[0-9A-Fa-f:.]+\](:[0-9]{1,5})?$`)
)

// validBaseURL reports whether raw is "http://host[:port]" or
// "https://host[:port]" with nothing else: no path, no user, no character
// that means anything to a shell or to HTML.
func validBaseURL(raw string) bool {
	scheme, host, found := strings.Cut(raw, "://")
	if !found || (scheme != "http" && scheme != "https") {
		return false
	}
	return validHostPort.MatchString(host) || validIPv6Host.MatchString(host)
}

// baseURL is the address people reach this relay at: AIRPIPE_PUBLIC_URL when
// set, otherwise what the request says. The request's scheme and Host header
// are chosen by whoever sends the request, so they are used only when they
// pass validBaseURL; ok is false, and the string empty, when they do not.
func (s *Server) baseURL(r *http.Request) (base string, ok bool) {
	if s.cfg.PublicURL != "" {
		// Set and not usable: say nothing, and never fall back to what the
		// request claims. New logs the mistake once at start.
		if !validBaseURL(s.cfg.PublicURL) {
			return "", false
		}
		return s.cfg.PublicURL, true
	}
	scheme := r.Header.Get("X-Forwarded-Proto")
	if scheme == "" {
		scheme = "http"
		if r.TLS != nil {
			scheme = "https"
		}
	}
	base = scheme + "://" + r.Host
	if !validBaseURL(base) {
		return "", false
	}
	return base, true
}

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	body := "User-agent: *\nAllow: /\n"
	if base, ok := s.baseURL(r); ok {
		body += "\nSitemap: " + base + "/sitemap.xml\n"
	}
	w.Write([]byte(body))
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n"))
	// A sitemap needs absolute addresses; without a usable one it is empty.
	if base, ok := s.baseURL(r); ok {
		base = html.EscapeString(base)
		for _, p := range []string{"/", "/send", "/live", "/development"} {
			w.Write([]byte("  <url><loc>" + base + p + "</loc></url>\n"))
		}
	}
	w.Write([]byte("</urlset>\n"))
}

func (s *Server) handleRoomStatus(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if !validToken.MatchString(token) {
		http.Error(w, "invalid token", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"waiting": s.roomManager.Waiting(token),
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{
		"status":           "ok",
		"version":          s.version,
		"protocol_version": int(transfer.ProtocolVersion),
		"max_upload_bytes": s.cfg.MaxUploadBytes,
		"expiry_seconds":   int(s.cfg.FileExpiry.Seconds()),
		"max_wait_seconds": int(s.roomManager.maxWait.Seconds()),
	}
	// Live stats are operator data; hidden unless AIRPIPE_PUBLIC_STATS is set.
	if s.cfg.PublicStats {
		fileCount, bytes := s.fileStore.Stats()
		body["uptime_seconds"] = int(time.Since(s.startedAt).Seconds())
		body["active_files"] = fileCount
		body["active_bytes"] = bytes
		body["active_ws_rooms"] = s.roomManager.ActiveRooms()
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(body)
}

func writeStatic(w http.ResponseWriter, name string) {
	writeFromFS(w, StaticFS(), name)
}

func writeFromFS(w http.ResponseWriter, fsys fs.FS, name string) {
	content, err := fs.ReadFile(fsys, name)
	if err != nil {
		http.Error(w, "page not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(content)
}
