package inspector

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	st := NewStore()
	s, err := Listen("127.0.0.1:0", st, func(ctx context.Context, e *Entry, ed *Edits) (*Entry, error) {
		ne := &Entry{Method: e.Method, Path: e.Path, Status: 200, Replay: true, ReplayOf: e.ID}
		st.Add(ne)
		return ne, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func do(t *testing.T, s *Server, method, path, host, csrf string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://"+s.ln.Addr().String()+path, nil)
	req.Host = host
	if csrf != "" {
		req.Header.Set("X-Culvert-CSRF", csrf)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHostCheckBlocksRebinding(t *testing.T) {
	s := newTestServer(t)
	for _, h := range []string{"localhost:" + s.port, "127.0.0.1:" + s.port} {
		if code, _ := do(t, s, "GET", "/api/requests", h, ""); code != 200 {
			t.Errorf("%s: got %d", h, code)
		}
	}
	for _, h := range []string{"evil.example:" + s.port, "localhost", "localhost:1", "127.0.0.1.nip.io:" + s.port} {
		if code, _ := do(t, s, "GET", "/api/requests", h, ""); code != 403 {
			t.Errorf("%s: got %d, want 403", h, code)
		}
	}
}

func TestCSRFRequiredForActions(t *testing.T) {
	s := newTestServer(t)
	s.Store.Add(&Entry{Method: "GET", Path: "/x", Status: 200})
	h := "localhost:" + s.port
	if code, _ := do(t, s, "POST", "/api/requests/1/replay", h, ""); code != 403 {
		t.Fatalf("replay without token: %d", code)
	}
	if code, _ := do(t, s, "DELETE", "/api/requests", h, "wrong"); code != 403 {
		t.Fatalf("clear with bad token: %d", code)
	}
	code, body := do(t, s, "POST", "/api/requests/1/replay", h, s.csrf)
	if code != 200 || !strings.Contains(body, `"replay":true`) {
		t.Fatalf("replay: %d %s", code, body)
	}
	if code, _ := do(t, s, "DELETE", "/api/requests", h, s.csrf); code != 204 {
		t.Fatalf("clear: %d", code)
	}
	if len(s.Store.List()) != 0 {
		t.Fatal("not cleared")
	}
	// The page carries the token for the UI, and sends no CORS headers.
	code, page := do(t, s, "GET", "/", h, "")
	if code != 200 || !strings.Contains(page, s.csrf) {
		t.Fatalf("index: %d", code)
	}
}

func TestStoreCaps(t *testing.T) {
	st := NewStore()
	for i := 0; i < MaxEntries+20; i++ {
		st.Add(&Entry{Method: "GET"})
	}
	if n := len(st.List()); n != MaxEntries {
		t.Fatalf("entries %d", n)
	}
	big := make([]byte, MaxBody)
	for i := 0; i < 80; i++ {
		st.Add(&Entry{ReqBody: big})
	}
	if st.bytes > MaxTotalBytes {
		t.Fatalf("bytes %d over cap", st.bytes)
	}
	var cb CapBuffer
	cb.Write(make([]byte, MaxBody+10))
	if !cb.Truncated || cb.Total != MaxBody+10 || len(cb.Bytes()) != MaxBody {
		t.Fatalf("capbuffer %v %d", cb.Truncated, cb.Total)
	}
}
