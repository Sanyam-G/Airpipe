package relay

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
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
		roomManager:  NewRoomManager(parent, log),
		rl:           newIPLimiter(cfg.RateLimitPerMin),
		pingInterval: defaultWSPingInterval,
	}
	s.upgrader = websocket.Upgrader{CheckOrigin: originChecker(cfg, log)}
	return s, nil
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

	room := s.roomManager.GetOrCreateRoom(token)
	if !room.AddClient(conn) {
		conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "room full"))
		return
	}
	defer func() {
		room.RemoveClient(conn)
		room.mu.Lock()
		isEmpty := len(room.clients) == 0
		room.mu.Unlock()
		if isEmpty {
			s.roomManager.DeleteRoom(token)
		}
	}()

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
			room.Broadcast(conn, message)
		}
	}
}

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	// Count the request against the store cap as it arrives, so parallel
	// uploads can't overshoot it while they are still being received.
	// Each client can hold at most a quarter of it (or one upload), so one
	// can't fill it for everyone else.
	owner := s.clientIP(r)
	body := &quotaReader{
		ReadCloser: http.MaxBytesReader(w, r.Body, s.cfg.MaxUploadBytes),
		store:      s.fileStore,
		owner:      owner,
		rc:         http.NewResponseController(w),
	}
	var kept int64
	defer func() { s.fileStore.Release(owner, body.n-kept) }()
	r.Body = body

	file, header, err := r.FormFile("file")
	if body.full {
		http.Error(w, "relay storage is full, try again in a few minutes", http.StatusInsufficientStorage)
		return
	}
	if err != nil {
		http.Error(w, "upload failed: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer file.Close()

	clientToken := r.FormValue("token")
	if legacyToken.MatchString(clientToken) {
		http.Error(w, legacyClientMsg, http.StatusUpgradeRequired)
		return
	}
	if clientToken != "" && !validToken.MatchString(clientToken) {
		http.Error(w, "invalid token format", http.StatusBadRequest)
		return
	}

	token, err := s.fileStore.Store(header.Filename, file, clientToken, owner)
	if err != nil {
		if errors.Is(err, errTokenExists) {
			http.Error(w, "token conflict", http.StatusConflict)
			return
		}
		s.log.Error("store failed", "err", err)
		http.Error(w, "storage failed", http.StatusInternalServerError)
		return
	}

	if sf, ok := s.fileStore.Get(token); ok {
		kept = sf.Size
		s.uploadsTotal.Add(1)
		s.uploadBytesTotal.Add(sf.Size)
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"token":    token,
		"filename": header.Filename,
	})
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
	out := strings.Replace(string(content), "__RELAY_URL__", baseURL(r), 1)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(out))
}

// baseURL is the address the client used to reach this relay.
func baseURL(r *http.Request) string {
	scheme := r.Header.Get("X-Forwarded-Proto")
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	return scheme + "://" + r.Host
}

func (s *Server) handleRobots(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("User-agent: *\nAllow: /\n\nSitemap: " + baseURL(r) + "/sitemap.xml\n"))
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	base := html.EscapeString(baseURL(r))
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n"))
	for _, p := range []string{"/", "/send", "/live", "/development"} {
		w.Write([]byte("  <url><loc>" + base + p + "</loc></url>\n"))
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
