package inspector

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

//go:embed ui/index.html
var indexHTML string

// Edits are optional changes for "Replay with edits".
type Edits struct {
	Method string              `json:"method,omitempty"`
	Path   string              `json:"path,omitempty"`
	Header map[string][]string `json:"header,omitempty"`
	Body   *string             `json:"body,omitempty"`
}

// Replayer resends a stored request straight to the local target.
type Replayer func(ctx context.Context, e *Entry, edits *Edits) (*Entry, error)

// Server serves the inspector UI and API on a loopback address.
type Server struct {
	Store  *Store
	Replay Replayer
	csrf   string
	port   string
	ln     net.Listener
	srv    *http.Server
	page   *template.Template
}

// Listen binds addr. If addr's port is 4040 and taken, it tries 4041-4049.
// It warns (via the returned bool) when binding a non-loopback address.
func Listen(addr string, store *Store, replay Replayer) (*Server, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ln net.Listener
	tries := []string{port}
	if port == "4040" {
		for p := 4041; p <= 4049; p++ {
			tries = append(tries, strconv.Itoa(p))
		}
	}
	for _, p := range tries {
		ln, err = net.Listen("tcp", net.JoinHostPort(host, p))
		if err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("inspector: %w", err)
	}
	tok := make([]byte, 24)
	_, _ = rand.Read(tok)
	s := &Server{Store: store, Replay: replay, csrf: hex.EncodeToString(tok), ln: ln}
	_, s.port, _ = net.SplitHostPort(ln.Addr().String())
	s.page = template.Must(template.New("index").Parse(indexHTML))
	s.srv = &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go s.srv.Serve(ln)
	return s, nil
}

// URL is the address users open.
func (s *Server) URL() string {
	host, _, _ := net.SplitHostPort(s.ln.Addr().String())
	if host == "127.0.0.1" || host == "::1" {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, s.port)
}

// Exposed reports whether the listener is reachable from other machines.
func (s *Server) Exposed() bool {
	host, _, _ := net.SplitHostPort(s.ln.Addr().String())
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

func (s *Server) Close() error { return s.srv.Close() }

// Handler returns the inspector's routes wrapped in the Host check.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.index)
	mux.HandleFunc("GET /api/requests", s.list)
	mux.HandleFunc("GET /api/requests/{id}", s.get)
	mux.HandleFunc("POST /api/requests/{id}/replay", s.csrfOnly(s.replay))
	mux.HandleFunc("DELETE /api/requests", s.csrfOnly(s.clear))
	mux.HandleFunc("GET /api/events", s.events)
	return s.hostCheck(mux)
}

// hostCheck rejects requests whose Host isn't localhost:<port> or
// 127.0.0.1:<port>, which blocks DNS rebinding (client.md A9).
func (s *Server) hostCheck(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.allowedHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) allowedHost(h string) bool {
	switch strings.ToLower(h) {
	case "localhost:" + s.port, "127.0.0.1:" + s.port, "[::1]:" + s.port:
		return true
	}
	if s.Exposed() {
		// Bound to a non-loopback address on purpose: also accept that address.
		return h == s.ln.Addr().String()
	}
	return false
}

func (s *Server) csrfOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Culvert-CSRF")
		if subtle.ConstantTimeCompare([]byte(got), []byte(s.csrf)) != 1 {
			http.Error(w, "missing or invalid CSRF token", http.StatusForbidden)
			return
		}
		h(w, r)
	}
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; img-src 'self' data:")
	w.Header().Set("Cache-Control", "no-store")
	_ = s.page.Execute(w, map[string]string{"CSRF": s.csrf})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"requests": s.Store.List()})
}

func (s *Server) entry(w http.ResponseWriter, r *http.Request) *Entry {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return nil
	}
	e := s.Store.Get(id)
	if e == nil {
		http.Error(w, "not found", http.StatusNotFound)
	}
	return e
}

func (s *Server) get(w http.ResponseWriter, r *http.Request) {
	if e := s.entry(w, r); e != nil {
		writeJSON(w, e)
	}
}

func (s *Server) replay(w http.ResponseWriter, r *http.Request) {
	e := s.entry(w, r)
	if e == nil {
		return
	}
	if e.Upgrade {
		http.Error(w, "upgrade requests (WebSockets) can't be replayed", http.StatusConflict)
		return
	}
	var edits *Edits
	if r.ContentLength != 0 {
		edits = new(Edits)
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2*MaxBody)).Decode(edits); err != nil {
			http.Error(w, "invalid edits", http.StatusBadRequest)
			return
		}
	}
	if e.ReqTruncated && (edits == nil || edits.Body == nil) {
		http.Error(w, "the request body was over 1 MB and wasn't fully captured, so it can't be replayed as-is", http.StatusConflict)
		return
	}
	ne, err := s.Replay(r.Context(), e, edits)
	if err != nil && ne == nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, ne.Summary())
}

func (s *Server) clear(w http.ResponseWriter, r *http.Request) {
	s.Store.Clear()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch, cancel := s.Store.Subscribe()
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	tick := time.NewTicker(25 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case ev := <-ch:
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
			fl.Flush()
		}
	}
}

// ErrNoReplay is returned when replay isn't configured.
var ErrNoReplay = errors.New("replay unavailable")
