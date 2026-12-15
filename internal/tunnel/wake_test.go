package tunnel

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getCulvert/Culvert/pkg/protocol"
)

// fakeWall is the real clock plus a jump that a test can add to, standing in
// for time spent asleep.
type fakeWall struct{ skew atomic.Int64 }

func (f *fakeWall) now() time.Time        { return time.Now().Add(time.Duration(f.skew.Load())) }
func (f *fakeWall) sleep(d time.Duration) { f.skew.Add(int64(d)) }

func TestWatchWake(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var w fakeWall
	ch := watchWake(ctx, 10*time.Millisecond, w.now)
	select {
	case <-ch:
		t.Fatal("wake reported without a sleep")
	case <-time.After(100 * time.Millisecond):
	}
	w.sleep(2 * time.Second) // an NTP-sized step is ignored
	select {
	case <-ch:
		t.Fatal("small clock step counted as a wake")
	case <-time.After(50 * time.Millisecond):
	}
	w.sleep(10 * time.Minute)
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatal("wake not detected")
	}
}

// After a wake the client reconnects at once, resumes its session and keeps
// its URL, even though the old session never reported a failure.
func TestWakeReconnectsAndKeepsURL(t *testing.T) {
	h := newHarness(t)
	var w fakeWall
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go Run(ctx, Options{
		Dial: h.dial, Token: "cul_good", ClientVersion: "test",
		Tunnels:      []Spec{{Name: "web", Proto: protocol.Proto_HTTP, Serve: echoServe}},
		OnEvent:      func(e Event) { h.events <- e },
		PingInterval: time.Hour, PingTimeout: time.Hour, // only the wake can end the session
		WakeCheck: 10 * time.Millisecond,
		Backoff:   &Backoff{Min: time.Hour, Max: time.Hour}, // would stall if the wake didn't skip it
		clock:     w.now,
	})
	first := h.wait(t, Online)
	s1 := h.edge.Session("")
	w.sleep(30 * time.Minute)
	if e := h.wait(t, Reconnecting); e.Err != errWoke {
		t.Fatalf("reconnect reason %v", e.Err)
	}
	again := h.wait(t, Reconnected)
	if again.Tunnels[0].URL != first.Tunnels[0].URL {
		t.Fatalf("URL changed: %s -> %s", first.Tunnels[0].URL, again.Tunnels[0].URL)
	}
	if hs := h.edge.Hellos; hs[len(hs)-1].GetResumeSessionId() != s1.ID {
		t.Fatal("session not resumed")
	}
}
