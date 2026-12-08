package relay

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// roomIdleLimit closes a room in which nothing was relayed and no client
// answered a ping for this long: its clients are gone without saying so.
const roomIdleLimit = 10 * time.Minute

// waitLimitReason is the close reason sent to a client nobody joined.
const waitLimitReason = "wait limit reached"

// Room pairs exactly two WebSocket clients and relays binary frames between them.
type Room struct {
	token        string
	clients      []*websocket.Conn
	mu           sync.Mutex
	createdAt    time.Time
	lastActivity time.Time
	paired       bool // two clients were in the room at some point
	now          func() time.Time
}

type RoomManager struct {
	rooms  map[string]*Room
	mu     sync.RWMutex
	log    *slog.Logger
	ctx    context.Context
	cancel context.CancelFunc

	// now is the clock; tests replace it before any room exists.
	now func() time.Time
	// maxWait is how long a room may hold one client that nobody joined.
	maxWait time.Duration

	closedTotal    atomic.Int64 // rooms that ended, for any reason
	lifetimeNanos  atomic.Int64 // summed lifetime of the rooms that ended
	waitLimitTotal atomic.Int64 // rooms closed because nobody joined in time
	idleTotal      atomic.Int64 // rooms closed because their clients went silent
}

func NewRoomManager(parent context.Context, log *slog.Logger, maxWait time.Duration) *RoomManager {
	ctx, cancel := context.WithCancel(parent)
	if maxWait <= 0 {
		maxWait = defaultMaxWait
	}
	rm := &RoomManager{
		rooms:   make(map[string]*Room),
		log:     log,
		ctx:     ctx,
		cancel:  cancel,
		now:     time.Now,
		maxWait: maxWait,
	}
	go rm.cleanupLoop()
	return rm
}

func (rm *RoomManager) GetOrCreateRoom(token string) *Room {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return rm.getOrCreateLocked(token)
}

func (rm *RoomManager) getOrCreateLocked(token string) *Room {
	if room, exists := rm.rooms[token]; exists {
		return room
	}
	now := rm.now()
	room := &Room{token: token, clients: make([]*websocket.Conn, 0, 2), createdAt: now, lastActivity: now, now: rm.now}
	rm.rooms[token] = room
	return room
}

// Join adds conn to the room for token, creating it when needed. It reports
// false when the room already has two clients. Lookup and join happen under
// one lock, so a room cannot be deleted between the two.
func (rm *RoomManager) Join(token string, conn *websocket.Conn) (*Room, bool) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	room := rm.getOrCreateLocked(token)
	return room, room.AddClient(conn)
}

// Leave removes conn from room, ends the remaining peer's connection, and
// deletes the room once it is empty.
func (rm *RoomManager) Leave(room *Room, conn *websocket.Conn) {
	room.RemoveClient(conn)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	room.mu.Lock()
	empty := len(room.clients) == 0
	room.mu.Unlock()
	// The map may already hold a newer room under the same token.
	if empty && rm.rooms[room.token] == room {
		rm.deleteLocked(room)
	}
}

// deleteLocked removes room and records its lifetime. rm.mu is held.
func (rm *RoomManager) deleteLocked(room *Room) {
	delete(rm.rooms, room.token)
	rm.closedTotal.Add(1)
	rm.lifetimeNanos.Add(int64(rm.now().Sub(room.createdAt)))
}

// Waiting reports whether a room exists with exactly one connected client.
func (rm *RoomManager) Waiting(token string) bool {
	waiting, _ := rm.Status(token)
	return waiting
}

// Status reports whether the room for token holds exactly one client
// (waiting) or two (full). Both are false when no room exists.
func (rm *RoomManager) Status(token string) (waiting, full bool) {
	rm.mu.RLock()
	room, exists := rm.rooms[token]
	rm.mu.RUnlock()
	if !exists {
		return false, false
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	return len(room.clients) == 1, len(room.clients) >= 2
}

func (rm *RoomManager) DeleteRoom(token string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if room, ok := rm.rooms[token]; ok {
		rm.deleteLocked(room)
	}
}

func (rm *RoomManager) ActiveRooms() int {
	rm.mu.RLock()
	defer rm.mu.RUnlock()
	return len(rm.rooms)
}

func (rm *RoomManager) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			rm.sweep()
		case <-rm.ctx.Done():
			return
		}
	}
}

// sweep closes rooms whose clients went silent and rooms that waited past
// the limit for a second client.
func (rm *RoomManager) sweep() {
	now := rm.now()
	type ending struct {
		conns  []*websocket.Conn
		reason string
	}
	var endings []ending

	rm.mu.Lock()
	for _, room := range rm.rooms {
		room.mu.Lock()
		reason := ""
		switch {
		case !room.paired && now.Sub(room.createdAt) >= rm.maxWait:
			reason = waitLimitReason
			rm.waitLimitTotal.Add(1)
		case now.Sub(room.lastActivity) > roomIdleLimit:
			reason = "idle"
			rm.idleTotal.Add(1)
		}
		if reason == "" {
			room.mu.Unlock()
			continue
		}
		endings = append(endings, ending{conns: room.clients, reason: reason})
		room.clients = nil
		room.mu.Unlock()
		rm.deleteLocked(room)
		rm.log.Info("room closed", "token", shortToken(room.token), "reason", reason)
	}
	rm.mu.Unlock()

	// Network writes happen outside the locks.
	for _, e := range endings {
		for _, conn := range e.conns {
			if e.reason == waitLimitReason {
				_ = conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseNormalClosure, waitLimitReason), time.Now().Add(5*time.Second))
			}
			conn.Close()
		}
	}
}

func (rm *RoomManager) Shutdown() {
	rm.cancel()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	for _, room := range rm.rooms {
		room.mu.Lock()
		for _, conn := range room.clients {
			conn.Close()
		}
		room.mu.Unlock()
	}
}

func (room *Room) clock() time.Time {
	if room.now != nil {
		return room.now()
	}
	return time.Now()
}

func (room *Room) AddClient(conn *websocket.Conn) bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	if len(room.clients) >= 2 {
		return false
	}
	room.clients = append(room.clients, conn)
	if len(room.clients) == 2 {
		room.paired = true
	}
	room.lastActivity = room.clock()
	return true
}

// touch records that a client of the room is alive (it answered a ping).
func (room *Room) touch() {
	room.mu.Lock()
	room.lastActivity = room.clock()
	room.mu.Unlock()
}

// RemoveClient drops conn and kicks any remaining peer.
func (room *Room) RemoveClient(conn *websocket.Conn) {
	room.mu.Lock()
	nBefore := len(room.clients)
	idx := -1
	for i, c := range room.clients {
		if c == conn {
			idx = i
			break
		}
	}
	if idx < 0 {
		room.mu.Unlock()
		return
	}
	room.clients = append(room.clients[:idx], room.clients[idx+1:]...)

	var toKick []*websocket.Conn
	if nBefore == 2 && len(room.clients) == 1 {
		toKick = append(toKick, room.clients[0])
		room.clients = room.clients[:0]
	}
	room.mu.Unlock()

	for _, oc := range toKick {
		_ = oc.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "peer disconnected"))
		oc.Close()
	}
}

func (room *Room) Broadcast(sender *websocket.Conn, message []byte) {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.lastActivity = room.clock()
	for _, conn := range room.clients {
		if conn != sender {
			_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteMessage(websocket.BinaryMessage, message); err != nil {
				conn.Close()
			}
		}
	}
}
