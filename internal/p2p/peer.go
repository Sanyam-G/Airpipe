package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

// DefaultSTUN is the STUN list used when the caller names none.
var DefaultSTUN = []string{
	"stun:stun.l.google.com:19302",
	"stun:stun1.l.google.com:19302",
	"stun:stun.cloudflare.com:3478",
}

// ParseSTUN reads a STUN setting: empty keeps the built-in list (nil), "none"
// means no STUN server (host candidates only), anything else is a comma
// separated list of host:port entries with an optional "stun:" prefix.
func ParseSTUN(v string) ([]string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	if strings.EqualFold(v, "none") {
		return []string{}, nil
	}
	out := []string{}
	for _, entry := range strings.Split(v, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if !strings.HasPrefix(entry, "stun:") && !strings.HasPrefix(entry, "stuns:") {
			if strings.Contains(entry, "://") || strings.HasPrefix(entry, "turn") {
				return nil, fmt.Errorf("unsupported STUN entry %q (want host:port)", entry)
			}
			entry = "stun:" + entry
		}
		out = append(out, entry)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("empty STUN list (use \"none\" for no STUN server)")
	}
	return out, nil
}

func iceServers(stun []string) []webrtc.ICEServer {
	if stun == nil {
		stun = DefaultSTUN
	}
	servers := make([]webrtc.ICEServer, 0, len(stun))
	for _, u := range stun {
		servers = append(servers, webrtc.ICEServer{URLs: []string{u}})
	}
	return servers
}

const backpressureHighMark = 8 << 20

type Role int

const (
	RoleOfferer Role = iota
	RoleAnswerer
)

type Peer struct {
	pc   *webrtc.PeerConnection
	dc   *webrtc.DataChannel
	role Role

	localCandidates chan webrtc.ICECandidateInit
	dataChannelOpen chan struct{}
	incoming        chan []byte

	// stallLimit is a time.Duration; see SetStallLimit.
	stallLimit atomic.Int64

	// closed: nothing more can be sent. It is closed when either side
	// closes the connection or the connection fails.
	closed     chan struct{}
	closedOnce sync.Once // guards closed
	// stop: the owner called Close or Discard, or the connection failed;
	// messages not yet handed to the reader are dropped.
	stop     chan struct{}
	stopOnce sync.Once
	// dcDone: the data channel handed over its last message.
	dcDone     chan struct{}
	dcDoneOnce sync.Once
	closeOnce  sync.Once // guards the teardown
	incomingMu sync.RWMutex
	incClosed  bool
}

// NewPeer uses the built-in STUN list.
func NewPeer(role Role) (*Peer, error) {
	return NewPeerWithSTUN(role, nil)
}

// NewPeerWithSTUN uses the given STUN list: nil means the built-in list, an
// empty list means none.
func NewPeerWithSTUN(role Role, stun []string) (*Peer, error) {
	api := webrtc.NewAPI()
	pc, err := api.NewPeerConnection(webrtc.Configuration{ICEServers: iceServers(stun)})
	if err != nil {
		return nil, fmt.Errorf("new peer connection: %w", err)
	}

	p := &Peer{
		pc:              pc,
		role:            role,
		localCandidates: make(chan webrtc.ICECandidateInit, 64),
		dataChannelOpen: make(chan struct{}),
		incoming:        make(chan []byte, 32),
		closed:          make(chan struct{}),
		stop:            make(chan struct{}),
		dcDone:          make(chan struct{}),
	}

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		// Drop on full buffer. Blocking here stalls pion's ICE agent and
		// eventually kills DTLS/SCTP consent.
		select {
		case p.localCandidates <- c.ToJSON():
		default:
		}
	})

	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		switch s {
		case webrtc.PeerConnectionStateFailed:
			p.Close()
		case webrtc.PeerConnectionStateClosed:
			// This side closed, or the other side did. What the other side
			// sent before it closed has arrived and may still be waiting
			// for the reader: a receiver that writes to a slow disk is
			// behind the network. Tearing down now would drop it, so the
			// teardown waits until the data channel handed over its last
			// message or the owner closes.
			p.markClosed()
			go func() {
				select {
				case <-p.dcDone:
				case <-p.stop:
				}
				p.Close()
			}()
		}
	})

	// Negotiated DataChannel: both sides create with the same ID, no OnDataChannel
	// needed. Avoids the race where offerer's OnOpen fires before answerer registers.
	ordered := true
	dcID := uint16(1)
	negotiated := true
	dc, dcErr := pc.CreateDataChannel("airpipe", &webrtc.DataChannelInit{
		Ordered:    &ordered,
		ID:         &dcID,
		Negotiated: &negotiated,
	})
	if dcErr != nil {
		pc.Close()
		return nil, fmt.Errorf("create data channel: %w", dcErr)
	}
	p.attachDataChannel(dc)

	return p, nil
}

func (p *Peer) attachDataChannel(dc *webrtc.DataChannel) {
	p.dc = dc
	var openOnce sync.Once
	dc.OnOpen(func() {
		openOnce.Do(func() { close(p.dataChannelOpen) })
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		// Pion reuses the buffer between callbacks.
		data := make([]byte, len(msg.Data))
		copy(data, msg.Data)
		p.deliver(data)
	})
	dc.OnClose(func() {
		// Runs after the last OnMessage returned.
		p.closeIncoming()
		p.dcDoneOnce.Do(func() { close(p.dcDone) })
	})
}

// deliver hands one message to the reader and waits for room. It gives up
// only when the owner stopped the peer, not when the other side closed: a
// message that arrived before the close still belongs to the reader.
func (p *Peer) deliver(data []byte) {
	// The read lock is held across the send so closeIncoming cannot close
	// the channel under it.
	p.incomingMu.RLock()
	defer p.incomingMu.RUnlock()
	if p.incClosed {
		return
	}
	select {
	case p.incoming <- data:
	case <-p.stop:
	}
}

// closeIncoming ends the reader's channel. A deliver in progress holds the
// read lock, so callers make sure it returns first: stop is closed, or the
// data channel has finished.
func (p *Peer) closeIncoming() {
	p.incomingMu.Lock()
	defer p.incomingMu.Unlock()
	if p.incClosed {
		return
	}
	p.incClosed = true
	close(p.incoming)
}

func (p *Peer) CreateOffer(ctx context.Context) (string, error) {
	if p.role != RoleOfferer {
		return "", errors.New("only offerer can create offer")
	}
	offer, err := p.pc.CreateOffer(nil)
	if err != nil {
		return "", err
	}
	if err := p.pc.SetLocalDescription(offer); err != nil {
		return "", err
	}
	return offer.SDP, nil
}

func (p *Peer) SetRemoteOffer(ctx context.Context, sdp string) (string, error) {
	if p.role != RoleAnswerer {
		return "", errors.New("only answerer can apply a remote offer")
	}
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  sdp,
	}); err != nil {
		return "", err
	}
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return "", err
	}
	if err := p.pc.SetLocalDescription(answer); err != nil {
		return "", err
	}
	return answer.SDP, nil
}

func (p *Peer) SetRemoteAnswer(ctx context.Context, sdp string) error {
	return p.pc.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  sdp,
	})
}

func (p *Peer) AddICECandidate(raw []byte) error {
	var c webrtc.ICECandidateInit
	if err := json.Unmarshal(raw, &c); err != nil {
		return fmt.Errorf("decode ICE candidate: %w", err)
	}
	return p.pc.AddICECandidate(c)
}

func (p *Peer) LocalICECandidates() <-chan webrtc.ICECandidateInit {
	return p.localCandidates
}

func (p *Peer) WaitOpen(ctx context.Context) error {
	select {
	case <-p.dataChannelOpen:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-p.closed:
		return errors.New("peer closed before datachannel opened")
	}
}

// ErrStalled is returned by Send when a stall limit is set and the other side
// took no data for that long.
var ErrStalled = errors.New("the other side stopped taking data")

// SetStallLimit makes Send and WaitDrain give up when the send buffer has not
// shrunk for d. Zero (the default) means they wait as long as it takes. A
// caller sets it once it has a reason to doubt the other side is still there.
func (p *Peer) SetStallLimit(d time.Duration) { p.stallLimit.Store(int64(d)) }

// stallWatch tracks whether the send buffer keeps shrinking.
type stallWatch struct {
	lowest   uint64
	progress time.Time
}

// stalled reports whether buffered has not gone down for limit.
func (w *stallWatch) stalled(buffered uint64, limit time.Duration, now time.Time) bool {
	if w.progress.IsZero() || buffered < w.lowest {
		w.lowest, w.progress = buffered, now
		return false
	}
	return limit > 0 && now.Sub(w.progress) >= limit
}

func (p *Peer) Send(data []byte) error {
	if p.dc == nil {
		return errors.New("datachannel not ready")
	}
	var watch stallWatch
	for {
		buffered := p.dc.BufferedAmount()
		if buffered <= backpressureHighMark {
			break
		}
		if watch.stalled(buffered, time.Duration(p.stallLimit.Load()), time.Now()) {
			return ErrStalled
		}
		select {
		case <-time.After(5 * time.Millisecond):
		case <-p.closed:
			return errors.New("peer closed")
		}
	}
	if err := p.dc.Send(data); err != nil {
		return fmt.Errorf("dc send: %w", err)
	}
	return nil
}

func (p *Peer) Messages() <-chan []byte { return p.incoming }

func (p *Peer) Closed() <-chan struct{} { return p.closed }

func (p *Peer) IsOpen() bool {
	select {
	case <-p.dataChannelOpen:
		return true
	default:
		return false
	}
}

func (p *Peer) Close() error {
	p.markClosed()
	p.stopOnce.Do(func() { close(p.stop) })
	p.closeOnce.Do(func() {
		if p.dc != nil {
			p.dc.Close()
		}
		p.pc.Close()
		p.closeIncoming()
	})
	return nil
}

func (p *Peer) markClosed() {
	p.closedOnce.Do(func() { close(p.closed) })
}

// Discard closes the peer without waiting for the teardown. Closing a pion
// connection waits for ICE gathering to stop, and gathering can sit in the
// lookup of a STUN host for seconds; a caller that gave up on the direct
// path and only needs to move on uses this. Closed() is closed on return.
func (p *Peer) Discard() {
	p.markClosed()
	p.stopOnce.Do(func() { close(p.stop) })
	go p.Close()
}

// WaitDrain blocks until the send buffer is empty and reports whether it
// emptied. It gives up when the buffer has not become smaller for idle (or
// for the stall limit, when one is set and shorter), or when the peer closes.
// A buffer that keeps shrinking is waited for however long it takes: a slow
// receiver is still receiving. Call before Close() so the last messages are
// not dropped.
func (p *Peer) WaitDrain(idle time.Duration) bool {
	if p.dc == nil {
		return true
	}
	return waitDrain(p.dc.BufferedAmount, idle, &p.stallLimit, p.closed, 10*time.Millisecond)
}

func waitDrain(bufferedAmount func() uint64, idle time.Duration, stallLimit *atomic.Int64, closed <-chan struct{}, poll time.Duration) bool {
	var watch stallWatch
	for {
		buffered := bufferedAmount()
		if buffered == 0 {
			return true
		}
		limit := idle
		if stall := time.Duration(stallLimit.Load()); stall > 0 && stall < limit {
			limit = stall
		}
		if limit <= 0 || watch.stalled(buffered, limit, time.Now()) {
			return false
		}
		select {
		case <-time.After(poll):
		case <-closed:
			return false
		}
	}
}
