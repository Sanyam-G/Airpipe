package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Sanyam-G/Airpipe/v5/internal/crypto"
	"github.com/Sanyam-G/Airpipe/v5/internal/mailbox"
	"github.com/Sanyam-G/Airpipe/v5/internal/transfer"
)

// relayInfo is what a relay reports about itself on /health.
type relayInfo struct {
	Version         string `json:"version"`
	ProtocolVersion int    `json:"protocol_version"`
	MaxUploadBytes  int64  `json:"max_upload_bytes"`
	ExpirySeconds   int    `json:"expiry_seconds"`
	MaxWaitSeconds  int    `json:"max_wait_seconds"`
}

// maxWait is how long a client may wait in a room for the other side.
// Relays that do not report a limit close a quiet room after ten minutes.
func (r relayInfo) maxWait() time.Duration {
	if r.MaxWaitSeconds > 0 {
		return time.Duration(r.MaxWaitSeconds) * time.Second
	}
	return 10 * time.Minute
}

// durationText prints a wait limit in the largest unit that divides it.
func durationText(d time.Duration) string {
	secs := int(d / time.Second)
	switch {
	case secs >= 3600 && secs%3600 == 0:
		return plural(secs/3600, "hour")
	case secs >= 60 && secs%60 == 0:
		return plural(secs/60, "minute")
	}
	return plural(secs, "second")
}

// nobodyJoined is the error shown when the wait limit passes.
func nobodyJoined(wait time.Duration) error {
	return failf(exitNotFound, nil, "Nobody joined within %s.", durationText(wait))
}

// uploadLimit is the largest request body the relay stores. Relays that do
// not say get the limit the mailbox format itself has.
func (r relayInfo) uploadLimit() int64 {
	if r.MaxUploadBytes > 0 {
		return r.MaxUploadBytes
	}
	return mailbox.MaxFilePayload + 1<<20
}

// expiryText is how long the relay keeps a mailbox transfer, for display.
func (r relayInfo) expiryText() string {
	secs := r.ExpirySeconds
	if secs <= 0 {
		secs = 600
	}
	return durationText(time.Duration(secs) * time.Second)
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// checkRelay stops early when the relay speaks another protocol version, and
// returns the limits the relay reports.
// Mismatched versions derive different rooms, so the transfer would otherwise just wait.
func (c *cli) checkRelay(ctx context.Context, relay string) (relayInfo, error) {
	var h relayInfo
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, toHTTP(relay)+"/health", nil)
	if err != nil {
		return h, usagef("", "the relay address %q is not a valid URL", transfer.Printable(relay))
	}
	resp, err := quickHTTP.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return h, ctx.Err()
		}
		return h, unreachable(relay, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&h) != nil {
		return h, failf(exitRelay, nil, "%s answered, but not as an AirPipe relay (HTTP %d on /health). Check the address given with --relay.", relay, resp.StatusCode)
	}
	version := transfer.Printable(h.Version)
	switch want := int(transfer.ProtocolVersion); {
	case h.ProtocolVersion < want:
		return h, failf(exitRelay, nil, "The relay at %s runs an older AirPipe (%s, protocol %d) and this CLI needs protocol %d. Use a relay that was updated, or ask its operator to update it.", relay, version, h.ProtocolVersion, want)
	case h.ProtocolVersion > want:
		return h, failf(exitRelay, nil, "The relay at %s runs a newer AirPipe (%s). Update this CLI with: airpipe update (or brew upgrade airpipe).", relay, version)
	}
	return h, nil
}

// quickHTTP is for small relay requests, so a relay that accepts the
// connection but never answers can't hang the CLI.
var quickHTTP = &http.Client{Timeout: 20 * time.Second}

// relayHTTP carries mailbox uploads and downloads. Connecting, TLS and the
// wait for response headers are bounded here; a body that stops moving is
// ended by the stall watchdog, since a total timeout would cut large
// transfers on slow links.
var relayHTTP = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 60 * time.Second,
	IdleConnTimeout:       30 * time.Second,
}}

// stallTimeout is how long an upload or download may move no bytes.
var stallTimeout = 60 * time.Second

var errRelayStalled = errors.New("the relay stopped responding")

// watchdog cancels a transfer when touch is not called for the timeout.
type watchdog struct {
	mu      sync.Mutex
	last    time.Time
	timeout time.Duration
	cancel  context.CancelCauseFunc
	done    chan struct{}
}

func newWatchdog(parent context.Context, timeout time.Duration) (context.Context, *watchdog) {
	ctx, cancel := context.WithCancelCause(parent)
	w := &watchdog{last: time.Now(), timeout: timeout, cancel: cancel, done: make(chan struct{})}
	go func() {
		tick := time.NewTicker(timeout / 10)
		defer tick.Stop()
		for {
			select {
			case <-w.done:
				return
			case <-ctx.Done():
				return
			case now := <-tick.C:
				w.mu.Lock()
				idle := now.Sub(w.last)
				w.mu.Unlock()
				if idle >= w.timeout {
					cancel(fmt.Errorf("%w (no data for %s)", errRelayStalled, w.timeout))
					return
				}
			}
		}
	}()
	return ctx, w
}

func (w *watchdog) touch() {
	w.mu.Lock()
	w.last = time.Now()
	w.mu.Unlock()
}

func (w *watchdog) stop() {
	close(w.done)
	w.cancel(nil)
}

// watchedReader reports every read to the watchdog and to onRead.
type watchedReader struct {
	r      io.Reader
	w      *watchdog
	onRead func(n int)
}

func (wr *watchedReader) Read(p []byte) (int, error) {
	n, err := wr.r.Read(p)
	if n > 0 {
		wr.w.touch()
		if wr.onRead != nil {
			wr.onRead(n)
		}
	}
	return n, err
}

// uploadBody frames ciphertext as the multipart form the relay parses
// (token field, then the file part) without copying it, and returns the
// total length so the request carries a Content-Length.
func uploadBody(ciphertext []byte, clientToken string, wd *watchdog, onRead func(n int)) (io.Reader, string, int64, error) {
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	if clientToken != "" {
		if err := mw.WriteField("token", clientToken); err != nil {
			return nil, "", 0, err
		}
	}
	if _, err := mw.CreateFormFile("file", "encrypted.bin"); err != nil {
		return nil, "", 0, err
	}
	tail := "\r\n--" + mw.Boundary() + "--\r\n"
	total := int64(head.Len()) + int64(len(ciphertext)) + int64(len(tail))
	body := io.MultiReader(&head, &watchedReader{r: bytes.NewReader(ciphertext), w: wd, onRead: onRead}, strings.NewReader(tail))
	return body, mw.FormDataContentType(), total, nil
}

func (c *cli) uploadEncrypted(ctx context.Context, baseURL string, ciphertext []byte, clientToken string, info relayInfo) (string, error) {
	ctx, wd := newWatchdog(ctx, stallTimeout)
	defer wd.stop()

	total := int64(len(ciphertext))
	var written int64
	body, contentType, length, err := uploadBody(ciphertext, clientToken, wd, func(n int) {
		written += int64(n)
		c.progress("", false, written, total)
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/upload", body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", contentType)
	req.ContentLength = length

	resp, err := relayHTTP.Do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && errors.Is(cause, errRelayStalled) {
			return "", cause
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			return "", fmt.Errorf("%w (no answer after the upload)", errRelayStalled)
		}
		// No response arrived, so the relay's reason is unknown.
		return "", failf(exitRelay, err, "The relay closed the upload (%v). Try again, or use direct mode (-d).", unwrapURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", uploadRefusal(resp.StatusCode, strings.TrimSpace(string(text)), info)
	}

	var result struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil || result.Token == "" {
		return "", failf(exitRelay, err, "The relay accepted the upload but sent no token. Try again.")
	}
	return result.Token, nil
}

// uploadRefusal turns the relay's answer into one plain sentence.
func uploadRefusal(status int, text string, info relayInfo) error {
	const direct = "Use direct mode (-d), which has no size limit."
	switch {
	case status == http.StatusRequestEntityTooLarge, strings.Contains(text, "request body too large"):
		return failf(exitTooLarge, nil, "This relay stores up to %s per transfer and the upload is larger. %s", fmtLimit(info.mailboxLimit()), direct)
	case status == http.StatusInsufficientStorage:
		return failf(exitTooLarge, nil, "The relay's storage is full right now. Try again in a few minutes, or use direct mode (-d).")
	case status == http.StatusTooManyRequests:
		return failf(exitRelay, nil, "The relay is rate limiting this address. Wait a minute and try again.")
	case status == http.StatusRequestTimeout:
		return failf(exitRelay, nil, "The relay ended the upload because it was too slow. %s", direct)
	case status == http.StatusConflict:
		return failf(exitError, nil, "The relay already holds a transfer for this passphrase. Run send again for a new one.")
	}
	if text == "" {
		text = http.StatusText(status)
	}
	if status >= 500 {
		return failf(exitRelay, nil, "The relay could not store the upload (HTTP %d: %s). Try again in a few minutes.", status, transfer.Printable(text))
	}
	return failf(exitError, nil, "The relay refused the upload (HTTP %d: %s).", status, transfer.Printable(text))
}

func unwrapURLError(err error) error {
	for {
		inner := errors.Unwrap(err)
		if inner == nil {
			return err
		}
		err = inner
	}
}

// fmtLimit prints a size limit without a fraction when it is a whole number
// of megabytes ("500 MB").
func fmtLimit(b int64) string {
	if b >= 1<<20 && b%(1<<20) == 0 && b < 1<<30 {
		return fmt.Sprintf("%d MB", b>>20)
	}
	return fmtBytes(b)
}

// envelopeReserve is room left under the relay's cap for the multipart
// framing around the ciphertext (about 400 bytes).
const envelopeReserve = 1024

// mailboxLimit is the most a mailbox transfer holds on this relay: the
// relay's cap or the mailbox format's own limit, whichever is lower.
func (r relayInfo) mailboxLimit() int64 {
	if limit := r.uploadLimit(); limit < mailbox.MaxFilePayload {
		return limit
	}
	return mailbox.MaxFilePayload
}

// checkMailboxFits fails, before any file is read, when the encrypted upload
// of items cannot fit under the relay's cap. what names the thing being
// sent and sourceBytes is its size as the user sees it.
func checkMailboxFits(what string, items []mailbox.File, bundle bool, sourceBytes int64, info relayInfo) error {
	plain, err := mailbox.PlainSize(items, bundle)
	if err == nil && plain+crypto.Overhead <= info.uploadLimit()-envelopeReserve {
		return nil
	}
	if err != nil && sourceBytes <= info.mailboxLimit()-envelopeReserve {
		return err // not a size problem
	}
	verb := "is"
	if strings.HasPrefix(what, "these ") {
		verb = "are"
	}
	if sourceBytes <= info.mailboxLimit() {
		// The files alone fit; the framing and encryption do not. Saying
		// "500.0 MB; stores up to 500 MB" would read as equal sizes refused.
		return failf(exitTooLarge, nil, "%s %s %s, which with encryption added is more than the %s this relay stores per transfer. Use direct mode (-d), which has no size limit.",
			what, verb, fmtBytes(sourceBytes), fmtLimit(info.mailboxLimit()))
	}
	return failf(exitTooLarge, nil, "%s %s %s; this relay stores up to %s per transfer. Use direct mode (-d), which has no size limit.",
		what, verb, fmtBytes(sourceBytes), fmtLimit(info.mailboxLimit()))
}

// fetchMailbox downloads the stored ciphertext for token. It never holds
// more than the relay's own limit: a larger Content-Length is refused before
// the body is read, and a body without one is counted on disk first.
func (c *cli) fetchMailbox(ctx context.Context, baseURL, token string, info relayInfo) ([]byte, error) {
	ctx, wd := newWatchdog(ctx, stallTimeout)
	defer wd.stop()
	stalled := func(err error) error {
		if cause := context.Cause(ctx); cause != nil && errors.Is(cause, errRelayStalled) {
			return cause
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return failf(exitRelay, err, "The download from the relay stopped before it finished (%v). Run the download again.", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/raw/"+token, nil)
	if err != nil {
		return nil, err
	}
	resp, err := relayHTTP.Do(req)
	if err != nil {
		return nil, stalled(unwrapURLError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, failf(exitNotFound, nil, "The transfer is no longer on the relay: it expired between the lookup and the download. Ask the sender to send again.")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, failf(exitRelay, nil, "The relay answered HTTP %d instead of the transfer. Try again in a minute.", resp.StatusCode)
	}

	limit := info.uploadLimit()
	tooBig := failf(exitTooLarge, nil, "The relay sent more than its own limit of %s per transfer; stopped downloading.", fmtLimit(limit))
	var got int64
	body := &watchedReader{r: resp.Body, w: wd, onRead: func(n int) {
		got += int64(n)
		if resp.ContentLength > 0 {
			c.progress("", false, got, resp.ContentLength)
		}
	}}

	if resp.ContentLength > limit {
		return nil, tooBig
	}
	if resp.ContentLength >= 0 {
		buf := make([]byte, resp.ContentLength)
		if _, err := io.ReadFull(body, buf); err != nil {
			return nil, stalled(err)
		}
		return buf, nil
	}

	// No Content-Length (a proxy re-framed the body): count it on disk, so an
	// endless body costs no memory.
	spool, err := os.CreateTemp("", "airpipe-download-*")
	if err != nil {
		return nil, err
	}
	// Unlinked at once where the system allows it, so nothing is left behind
	// however the process ends; the deferred call covers the rest.
	defer os.Remove(spool.Name())
	defer spool.Close()
	os.Remove(spool.Name())
	n, err := io.Copy(spool, io.LimitReader(body, limit+1))
	if err != nil {
		return nil, stalled(err)
	}
	if n > limit {
		return nil, tooBig
	}
	buf := make([]byte, n)
	if _, err := spool.ReadAt(buf, 0); err != nil {
		return nil, err
	}
	return buf, nil
}

func toHTTP(url string) string {
	url = strings.Replace(url, "wss://", "https://", 1)
	url = strings.Replace(url, "ws://", "http://", 1)
	return url
}

func toWS(url string) string {
	url = strings.Replace(url, "https://", "wss://", 1)
	url = strings.Replace(url, "http://", "ws://", 1)
	return url
}
