// Package inspector is the local request inspector at localhost:4040
// (client.md A9). Captures live in memory only and are never sent anywhere.
package inspector

import (
	"net/http"
	"sync"
	"time"
)

const (
	// MaxEntries is how many exchanges the ring buffer keeps.
	MaxEntries = 500
	// MaxBody is the per-body capture cap.
	MaxBody = 1 << 20
	// MaxTotalBytes caps captured bodies across the whole buffer.
	MaxTotalBytes = 64 << 20
)

// Entry is one captured exchange.
type Entry struct {
	ID            int64       `json:"id"`
	Tunnel        string      `json:"tunnel"`
	Time          time.Time   `json:"time"`
	Method        string      `json:"method"`
	Path          string      `json:"path"`
	Host          string      `json:"host"`
	RemoteAddr    string      `json:"remote_addr,omitempty"`
	ReqHeader     http.Header `json:"req_header"`
	ReqBody       []byte      `json:"req_body,omitempty"`
	ReqSize       int64       `json:"req_size"`
	ReqTruncated  bool        `json:"req_truncated"`
	Status        int         `json:"status"`
	RespHeader    http.Header `json:"resp_header,omitempty"`
	RespBody      []byte      `json:"resp_body,omitempty"`
	RespSize      int64       `json:"resp_size"`
	RespTruncated bool        `json:"resp_truncated"`
	DurationMs    float64     `json:"duration_ms"`
	Error         string      `json:"error,omitempty"`
	Upgrade       bool        `json:"upgrade,omitempty"`
	Replay        bool        `json:"replay,omitempty"`
	ReplayOf      int64       `json:"replay_of,omitempty"`
}

func (e *Entry) bodyBytes() int { return len(e.ReqBody) + len(e.RespBody) }

// Summary is the list view of an Entry.
type Summary struct {
	ID         int64     `json:"id"`
	Tunnel     string    `json:"tunnel"`
	Time       time.Time `json:"time"`
	Method     string    `json:"method"`
	Path       string    `json:"path"`
	Status     int       `json:"status"`
	DurationMs float64   `json:"duration_ms"`
	Size       int64     `json:"size"`
	Error      string    `json:"error,omitempty"`
	Upgrade    bool      `json:"upgrade,omitempty"`
	Replay     bool      `json:"replay,omitempty"`
}

func (e *Entry) Summary() Summary {
	return Summary{e.ID, e.Tunnel, e.Time, e.Method, e.Path, e.Status, e.DurationMs, e.RespSize, e.Error, e.Upgrade, e.Replay}
}

// Store is the in-memory ring buffer.
type Store struct {
	mu      sync.Mutex
	entries []*Entry // oldest first
	bytes   int
	nextID  int64
	subs    map[chan Event]struct{}
}

// Event is pushed to SSE subscribers.
type Event struct {
	Type  string   `json:"type"` // "add" or "clear"
	Entry *Summary `json:"entry,omitempty"`
}

func NewStore() *Store { return &Store{subs: map[chan Event]struct{}{}} }

// Add stores e, assigning its ID, and evicts the oldest entries past the caps.
func (s *Store) Add(e *Entry) {
	s.mu.Lock()
	s.nextID++
	e.ID = s.nextID
	s.entries = append(s.entries, e)
	s.bytes += e.bodyBytes()
	for len(s.entries) > MaxEntries || (s.bytes > MaxTotalBytes && len(s.entries) > 1) {
		s.bytes -= s.entries[0].bodyBytes()
		s.entries[0] = nil
		s.entries = s.entries[1:]
	}
	sum := e.Summary()
	s.broadcast(Event{Type: "add", Entry: &sum})
	s.mu.Unlock()
}

// List returns summaries, newest first.
func (s *Store) List() []Summary {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Summary, 0, len(s.entries))
	for i := len(s.entries) - 1; i >= 0; i-- {
		out = append(out, s.entries[i].Summary())
	}
	return out
}

// Get returns the entry with id, or nil.
func (s *Store) Get(id int64) *Entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}

// Clear drops every entry.
func (s *Store) Clear() {
	s.mu.Lock()
	s.entries, s.bytes = nil, 0
	s.broadcast(Event{Type: "clear"})
	s.mu.Unlock()
}

// Subscribe returns a channel of events and a cancel func.
func (s *Store) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 64)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}

func (s *Store) broadcast(ev Event) {
	for ch := range s.subs {
		select {
		case ch <- ev:
		default: // slow subscriber: drop; the UI resyncs on reconnect
		}
	}
}

// CapBuffer keeps the first MaxBody bytes written and counts the rest.
type CapBuffer struct {
	mu        sync.Mutex
	buf       []byte
	Total     int64
	Truncated bool
}

func (c *CapBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Total += int64(len(p))
	if room := MaxBody - len(c.buf); room > 0 {
		if len(p) > room {
			c.buf = append(c.buf, p[:room]...)
			c.Truncated = true
		} else {
			c.buf = append(c.buf, p...)
		}
	} else if len(p) > 0 {
		c.Truncated = true
	}
	return len(p), nil
}

// Bytes returns a copy of the captured bytes.
func (c *CapBuffer) Bytes() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.buf...)
}
