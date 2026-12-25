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
		// Shift in place and zero the tail, so dropped entries (and their
		// bodies) aren't kept alive by the backing array.
		drop := len(list) - h.perRoom
		copy(list, list[drop:])
		clear(list[h.perRoom:])
		list = list[:h.perRoom]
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

// unmarkBackfilled lets a failed backfill be retried.
func (h *historyCache) unmarkBackfilled(room id.RoomID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.backfilled, room)
}

// eventSet is a set of event IDs that keeps at most cap entries, dropping the
// oldest first.
type eventSet struct {
	mu    sync.Mutex
	ring  []id.EventID
	next  int
	items map[id.EventID]struct{}
}

func newEventSet(capacity int) *eventSet {
	return &eventSet{ring: make([]id.EventID, capacity), items: make(map[id.EventID]struct{}, capacity)}
}

func (s *eventSet) add(e id.EventID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.items[e]; ok {
		return
	}
	if old := s.ring[s.next]; old != "" {
		delete(s.items, old)
	}
	s.ring[s.next] = e
	s.next = (s.next + 1) % len(s.ring)
	s.items[e] = struct{}{}
}

func (s *eventSet) has(e id.EventID) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.items[e]
	return ok
}
