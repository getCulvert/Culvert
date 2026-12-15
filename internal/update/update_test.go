package update

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v1.2.0", "v1.1.9", true}, {"1.10.0", "1.9.9", true}, {"v1.2.3", "v1.2.3", false},
		{"v1.2.3", "v1.3.0", false}, {"v1.2.4-rc1", "v1.2.3", true}, {"garbage", "v1.0.0", false}, {"v2.0.0", "dev", false},
	} {
		if got := Newer(c.a, c.b); got != c.want {
			t.Errorf("Newer(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

func TestCheckOncePerDay(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/client/latest" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected request %s %v", r.URL.Path, r.Header)
		}
		w.Write([]byte(`{"version":"v1.4.0"}`))
	}))
	defer srv.Close()
	home := t.TempDir()
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	ctx := context.Background()

	if msg := Check(ctx, srv.URL, home, "v1.3.2", now); !strings.Contains(msg, "1.4.0 is available (you have 1.3.2)") {
		t.Fatalf("msg %q", msg)
	}
	if msg := Check(ctx, srv.URL, home, "v1.3.2", now.Add(time.Hour)); msg == "" || hits.Load() != 1 {
		t.Fatalf("second run: msg %q, hits %d", msg, hits.Load())
	}
	if msg := Check(ctx, srv.URL, home, "v1.4.0", now.Add(2*time.Hour)); msg != "" {
		t.Fatalf("up to date but got %q", msg)
	}
	Check(ctx, srv.URL, home, "v1.3.2", now.Add(25*time.Hour))
	if hits.Load() != 2 {
		t.Fatalf("hits %d after a day", hits.Load())
	}
	t.Setenv("CULVERT_NO_UPDATE_CHECK", "1")
	if Check(ctx, srv.URL, home, "v1.3.2", now.Add(50*time.Hour)) != "" || hits.Load() != 2 {
		t.Fatal("check ran while disabled")
	}
}

func TestCheckSurvivesOutage(t *testing.T) {
	home := t.TempDir()
	if msg := Check(context.Background(), "http://127.0.0.1:1", home, "v1.0.0", time.Now()); msg != "" {
		t.Fatalf("msg %q", msg)
	}
}
