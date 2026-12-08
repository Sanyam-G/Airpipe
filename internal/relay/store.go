package relay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

var (
	errTokenExists = errors.New("token already exists")
	errStoreFull   = errors.New("relay storage is full")
)

type StoredFile struct {
	Path      string
	Filename  string
	Size      int64
	CreatedAt time.Time
	Owner     string // client IP charged for it against the per-client cap
}

// FileStore holds encrypted mailbox blobs on disk until they expire.
type FileStore struct {
	mu           sync.RWMutex
	files        map[string]*StoredFile
	dir          string
	expiry       time.Duration
	maxBytes     int64        // cap on stored blobs plus uploads in flight
	used         atomic.Int64 // bytes reserved against maxBytes
	perOwner     int64        // cap on what one client can hold reserved
	ownerMu      sync.Mutex
	owners       map[string]int64
	log          *slog.Logger
	ctx          context.Context
	cancel       context.CancelFunc
	expiredTotal atomic.Int64
	// now is the clock; tests replace it before anything is stored.
	now func() time.Time
}

func NewFileStore(parent context.Context, log *slog.Logger, expiry time.Duration, maxBytes, perOwner int64) (*FileStore, error) {
	dir, err := os.MkdirTemp("", "airpipe-*")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	fs := &FileStore{
		files:    make(map[string]*StoredFile),
		dir:      dir,
		expiry:   expiry,
		maxBytes: maxBytes,
		perOwner: perOwner,
		owners:   make(map[string]int64),
		log:      log,
		ctx:      ctx,
		cancel:   cancel,
		now:      time.Now,
	}
	go fs.cleanupLoop()
	return fs, nil
}

// Reserve claims n bytes of the store's capacity for owner, or reports that
// the store or owner's share of it is full. The caller releases whatever it
// does not leave stored.
func (fs *FileStore) Reserve(owner string, n int64) bool {
	fs.ownerMu.Lock()
	defer fs.ownerMu.Unlock()
	if fs.owners[owner]+n > fs.perOwner || fs.used.Load()+n > fs.maxBytes {
		return false
	}
	fs.owners[owner] += n
	fs.used.Add(n)
	return true
}

func (fs *FileStore) Release(owner string, n int64) {
	fs.ownerMu.Lock()
	defer fs.ownerMu.Unlock()
	if fs.owners[owner] -= n; fs.owners[owner] <= 0 {
		delete(fs.owners, owner)
	}
	fs.used.Add(-n)
}

// Reasons an upload is refused; also the label values of
// airpipe_uploads_refused_total.
const (
	refusedTooLarge    = "too_large"
	refusedStoreFull   = "store_full"
	refusedStalled     = "stalled"
	refusedIdle        = "idle"
	refusedTooLong     = "too_long"
	refusedBadRequest  = "bad_request"
	refusedBadToken    = "bad_token"
	refusedLegacy      = "legacy_client"
	refusedTokenExists = "token_exists"
	refusedStorage     = "storage_error"
)

var refusalReasons = []string{
	refusedTooLarge, refusedStoreFull, refusedStalled, refusedIdle, refusedTooLong,
	refusedBadRequest, refusedBadToken, refusedLegacy, refusedTokenExists, refusedStorage,
}

var (
	errUploadStalled = errors.New("upload stalled")
	errUploadIdle    = errors.New("upload idle")
	errUploadTooLong = errors.New("upload took too long")
)

// quotaReader reserves store capacity for each byte it reads and fails once
// the store is full. n is what it holds reserved. It also ends an upload that
// stops making progress, so a slow or silent client cannot hold its
// reservation and a connection for long.
type quotaReader struct {
	io.ReadCloser
	store *FileStore
	owner string
	rc    *http.ResponseController
	n     int64
	full  bool

	minBytes    int64 // per window
	window      time.Duration
	idle        time.Duration
	deadline    time.Time // start + max duration
	windowStart time.Time
	windowBytes int64
	stopped     error // set once a progress rule ended the upload
}

func newQuotaReader(body io.ReadCloser, store *FileStore, owner string, rc *http.ResponseController, cfg Config) *quotaReader {
	minBytes, window, idle, maxDuration := cfg.uploadLimits()
	now := time.Now()
	return &quotaReader{
		ReadCloser: body, store: store, owner: owner, rc: rc,
		minBytes: minBytes, window: window, idle: idle,
		deadline: now.Add(maxDuration), windowStart: now,
	}
}

func (q *quotaReader) Read(p []byte) (int, error) {
	if q.stopped != nil {
		return 0, q.stopped
	}
	now := time.Now()
	if !now.Before(q.deadline) {
		q.stopped = errUploadTooLong
		return 0, q.stopped
	}
	// One deadline serves all three rules, whichever comes first: nothing for
	// the idle time, the total duration, and the window. A window that is
	// still short of its minimum ends at windowEnd. One that already has its
	// minimum cannot fail, so the deadline is the end of the window after it:
	// a read that blocks that long spans a whole window with no bytes. (A
	// timed-out read cannot be resumed on a chunked body, so the deadline
	// must only fire when the upload is really over.)
	wake, onWake := now.Add(q.idle), errUploadIdle
	windowEnd := q.windowStart.Add(q.window)
	stallAt := windowEnd
	if q.windowBytes >= q.minBytes {
		stallAt = windowEnd.Add(q.window)
	}
	if stallAt.Before(wake) {
		wake, onWake = stallAt, errUploadStalled
	}
	if q.deadline.Before(wake) {
		wake, onWake = q.deadline, errUploadTooLong
	}
	q.rc.SetReadDeadline(wake)

	n, err := q.ReadCloser.Read(p)
	now = time.Now()
	if n > 0 {
		if !q.store.Reserve(q.owner, int64(n)) {
			q.full = true
			return 0, errStoreFull
		}
		q.n += int64(n)
		q.windowBytes += int64(n)
	}
	if errors.Is(err, io.EOF) {
		return n, err
	}
	if err != nil && isTimeout(err) {
		q.stopped = onWake
		return n, q.stopped
	}
	if !now.Before(windowEnd) {
		if q.windowBytes < q.minBytes {
			q.stopped = errUploadStalled
			return n, q.stopped
		}
		q.windowStart, q.windowBytes = now, 0
	}
	return n, err
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// has reports whether token is taken.
func (fs *FileStore) has(token string) bool {
	_, exists := fs.Get(token)
	return exists
}

// newTemp creates the file an upload is written to before it has a token.
func (fs *FileStore) newTemp() (*os.File, error) {
	return os.CreateTemp(fs.dir, "upload-*")
}

// commit files a finished temp file under clientToken (or a fresh token).
// On error the temp file is removed.
func (fs *FileStore) commit(tmpPath, filename string, size int64, clientToken, owner string) (string, error) {
	token := clientToken
	if token == "" {
		token = genToken()
	}
	fs.mu.Lock()
	if f, exists := fs.files[token]; exists && !fs.expireIfDueLocked(token, f) {
		fs.mu.Unlock()
		os.Remove(tmpPath)
		return "", errTokenExists
	}
	fs.files[token] = &StoredFile{
		Path:      tmpPath,
		Filename:  filename,
		Size:      size,
		CreatedAt: fs.now(),
		Owner:     owner,
	}
	fs.mu.Unlock()

	fs.log.Info("file stored", "token", shortToken(token), "bytes", size)
	return token, nil
}

func (fs *FileStore) Store(filename string, r io.Reader, clientToken, owner string) (string, error) {
	if clientToken != "" && fs.has(clientToken) {
		return "", errTokenExists
	}
	tmp, err := fs.newTemp()
	if err != nil {
		return "", err
	}
	size, err := io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp.Name())
		return "", err
	}
	return fs.commit(tmp.Name(), filename, size, clientToken, owner)
}

// Get returns the blob stored under token. A blob past its expiry is not
// found, and is removed here instead of waiting for the next sweep.
func (fs *FileStore) Get(token string) (*StoredFile, bool) {
	fs.mu.RLock()
	f, ok := fs.files[token]
	due := ok && fs.due(f)
	fs.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if !due {
		return f, true
	}
	fs.mu.Lock()
	if cur, still := fs.files[token]; still && cur == f {
		fs.expireIfDueLocked(token, f)
	}
	fs.mu.Unlock()
	return nil, false
}

// due reports whether f has reached its expiry.
func (fs *FileStore) due(f *StoredFile) bool {
	return fs.now().Sub(f.CreatedAt) >= fs.expiry
}

// expireIfDueLocked removes f when it has expired and reports whether it did.
// fs.mu is held for writing.
func (fs *FileStore) expireIfDueLocked(token string, f *StoredFile) bool {
	if !fs.due(f) {
		return false
	}
	os.Remove(f.Path)
	delete(fs.files, token)
	fs.Release(f.Owner, f.Size)
	fs.expiredTotal.Add(1)
	fs.log.Info("file expired", "token", shortToken(token))
	return true
}

func (fs *FileStore) Stats() (count int, totalBytes int64) {
	fs.mu.RLock()
	defer fs.mu.RUnlock()
	for _, f := range fs.files {
		count++
		totalBytes += f.Size
	}
	return
}

func (fs *FileStore) ExpiredTotal() int64 {
	return fs.expiredTotal.Load()
}

// sweepInterval is how often expired blobs are deleted from disk: a quarter
// of the expiry, at most a minute. Get enforces the expiry itself, so this
// only bounds how long an expired blob stays on disk.
func sweepInterval(expiry time.Duration) time.Duration {
	d := expiry / 4
	if d > time.Minute {
		d = time.Minute
	}
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	return d
}

func (fs *FileStore) cleanupLoop() {
	ticker := time.NewTicker(sweepInterval(fs.expiry))
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			fs.sweep()
		case <-fs.ctx.Done():
			return
		}
	}
}

// sweep removes every expired blob.
func (fs *FileStore) sweep() {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for token, f := range fs.files {
		fs.expireIfDueLocked(token, f)
	}
}

func (fs *FileStore) Shutdown() {
	fs.cancel()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, f := range fs.files {
		os.Remove(f.Path)
	}
	os.RemoveAll(fs.dir)
}

func genToken() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func shortToken(t string) string {
	if len(t) <= 4 {
		return t
	}
	return t[:4]
}
