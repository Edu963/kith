package matrix

import (
	"sort"
	"sync"

	"maunium.net/go/mautrix/id"
)

// historyCache keeps the most recent decrypted messages of each room in
// memory. It is filled from sync and, on first use of a room, by a backfill.
// Message bodies are never written to disk by kith.
type historyCache struct {
	mu         sync.Mutex
	perRoom    int
	rooms      map[id.RoomID][]HistoryEntry
	backfilled map[id.RoomID]bool
}

func newHistoryCache(perRoom int) *historyCache {
	return &historyCache{perRoom: perRoom, rooms: map[id.RoomID][]HistoryEntry{}, backfilled: map[id.RoomID]bool{}}
}

// add inserts or replaces (by event ID) an entry, keeping timestamp order.
func (h *historyCache) add(room id.RoomID, e HistoryEntry) {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.rooms[room]
	for i := range list {
		if list[i].EventID == e.EventID {
			list[i] = e
			return
		}
	}
	list = append(list, e)
	if n := len(list); n > 1 && list[n-1].Timestamp.Before(list[n-2].Timestamp) {
		sort.SliceStable(list, func(i, j int) bool { return list[i].Timestamp.Before(list[j].Timestamp) })
	}
	if len(list) > h.perRoom {
		list = list[len(list)-h.perRoom:]
	}
	h.rooms[room] = list
}

// edit replaces the body of an existing entry (m.replace).
func (h *historyCache) edit(room id.RoomID, target id.EventID, body string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, e := range h.rooms[room] {
		if e.EventID == target {
			h.rooms[room][i].Body = body
			return
		}
	}
}

func (h *historyCache) get(room id.RoomID, evt id.EventID) (HistoryEntry, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.rooms[room] {
		if e.EventID == evt {
			return e, true
		}
	}
	return HistoryEntry{}, false
}

// recent returns up to limit of the newest entries, oldest first.
func (h *historyCache) recent(room id.RoomID, limit int, filter func(HistoryEntry) bool) []HistoryEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	list := h.rooms[room]
	var out []HistoryEntry
	for i := len(list) - 1; i >= 0 && len(out) < limit; i-- {
		if filter == nil || filter(list[i]) {
			out = append(out, list[i])
		}
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// markBackfilled returns true the first time it is called for a room.
func (h *historyCache) markBackfilled(room id.RoomID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.backfilled[room] {
		return false
	}
	h.backfilled[room] = true
	return true
}
