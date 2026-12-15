package tunnel

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getCulvert/Culvert/pkg/devcert"
	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/getCulvert/Culvert/pkg/protocol/testedge"
	"github.com/getCulvert/Culvert/pkg/transport"
)

type harness struct {
	edge   *testedge.Edge
	dial   func(ctx context.Context) (transport.Session, error)
	events chan Event
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	b, err := devcert.Generate([]string{"connect.localhost"})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{b.Cert}, NextProtos: []string{protocol.ALPN}, MinVersion: tls.VersionTLS13})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	h := &harness{edge: testedge.New("culvert.test"), events: make(chan Event, 32)}
	h.edge.Token = "cul_good"
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				if err := c.(*tls.Conn).Handshake(); err != nil {
					return
				}
				s, err := transport.NewYamuxServer(c)
				if err != nil {
					return
				}
				h.edge.Serve(context.Background(), s)
			}()
		}
	}()
	cliTLS := &tls.Config{RootCAs: b.Pool(), ServerName: "connect.localhost", NextProtos: []string{protocol.ALPN}, MinVersion: tls.VersionTLS13}
	h.dial = func(ctx context.Context) (transport.Session, error) {
		return transport.DialTLS(ctx, ln.Addr().String(), cliTLS, nil)
	}
	return h
}

func echoServe(conn net.Conn, _ *protocol.StreamHeader) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		body := "hello from " + req.URL.Path
		fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	}
}

func (h *harness) run(t *testing.T, token string, specs ...Spec) (cancel func(), done chan error) {
	t.Helper()
	ctx, cancelFn := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() {
		done <- Run(ctx, Options{
			Dial: h.dial, Token: token, ClientVersion: "test", Tunnels: specs,
			OnEvent:      func(e Event) { h.events <- e },
			PingInterval: 50 * time.Millisecond, PingTimeout: time.Second,
			Backoff: &Backoff{Min: 10 * time.Millisecond, Max: 50 * time.Millisecond},
		})
	}()
	t.Cleanup(cancelFn)
	return cancelFn, done
}

func (h *harness) wait(t *testing.T, kind EventKind) Event {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case e := <-h.events:
			if e.Kind == kind {
				return e
			}
		case <-deadline:
			t.Fatalf("timed out waiting for event %d", kind)
		}
	}
}

func get(t *testing.T, h *harness, s *testedge.Session, path string) string {
	t.Helper()
	conn, err := h.edge.OpenData(context.Background(), s, "web")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\n\r\n", path)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func TestOnlineAndServe(t *testing.T) {
	h := newHarness(t)
	h.run(t, "cul_good", Spec{Name: "web", Proto: protocol.Proto_HTTP, Subdomain: "cal", Serve: echoServe})
	e := h.wait(t, Online)
	if len(e.Tunnels) != 1 || e.Tunnels[0].URL != "https://cal.culvert.test" || e.Transport != transport.TCP {
		t.Fatalf("online event %+v", e)
	}
	if got := get(t, h, h.edge.Session(""), "/a"); got != "hello from /a" {
		t.Fatalf("got %q", got)
	}
}

func TestReconnectKeepsURL(t *testing.T) {
	h := newHarness(t)
	h.run(t, "cul_good", Spec{Name: "web", Proto: protocol.Proto_HTTP, Serve: echoServe})
	first := h.wait(t, Online)
	s1 := h.edge.Session("")
	h.edge.Kill(s1)
	h.wait(t, Reconnecting)
	again := h.wait(t, Reconnected)
	if again.Tunnels[0].URL != first.Tunnels[0].URL {
		t.Fatalf("URL changed: %s -> %s", first.Tunnels[0].URL, again.Tunnels[0].URL)
	}
	if hs := h.edge.Hellos; len(hs) < 2 || hs[len(hs)-1].GetResumeSessionId() != s1.ID {
		t.Fatalf("resume id not sent: %v", hs)
	}
	if got := get(t, h, h.edge.Session(s1.ID), "/b"); got != "hello from /b" {
		t.Fatalf("after reconnect got %q", got)
	}
}

func TestGoAwayReconnects(t *testing.T) {
	h := newHarness(t)
	h.run(t, "cul_good", Spec{Name: "web", Proto: protocol.Proto_HTTP, Subdomain: "cal", Serve: echoServe})
	h.wait(t, Online)
	h.edge.GoAway(h.edge.Session(""))
	if e := h.wait(t, Reconnected); e.Tunnels[0].URL != "https://cal.culvert.test" {
		t.Fatalf("got %+v", e)
	}
}

func TestAuthErrorIsFatal(t *testing.T) {
	h := newHarness(t)
	_, done := h.run(t, "cul_bad", Spec{Name: "web", Proto: protocol.Proto_HTTP, Serve: echoServe})
	select {
	case err := <-done:
		te, ok := err.(*Error)
		if !ok || te.Code != protocol.ErrorCode_AUTH {
			t.Fatalf("got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

func TestLimitIsFatal(t *testing.T) {
	h := newHarness(t)
	h.edge.Reject = func(*protocol.OpenTunnel) (protocol.ErrorCode, string) {
		return protocol.ErrorCode_LIMIT_TUNNELS, "Your plan allows 4 active tunnels."
	}
	_, done := h.run(t, "cul_good", Spec{Name: "web", Proto: protocol.Proto_HTTP, Serve: echoServe})
	err := <-done
	if te, ok := err.(*Error); !ok || te.Code != protocol.ErrorCode_LIMIT_TUNNELS || !strings.Contains(te.Error(), "4 active") {
		t.Fatalf("got %v", err)
	}
}

func TestNoticeAndCancel(t *testing.T) {
	h := newHarness(t)
	cancel, done := h.run(t, "cul_good", Spec{Name: "web", Proto: protocol.Proto_HTTP, Serve: echoServe})
	h.wait(t, Online)
	h.edge.Notify(h.edge.Session(""), protocol.NoticeKind_BANDWIDTH_100, "Bandwidth limit reached")
	if e := h.wait(t, Notice); e.Message != "Bandwidth limit reached" {
		t.Fatalf("notice %+v", e)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not stop Run within 3 s")
	}
}

func TestBackoff(t *testing.T) {
	b := NewBackoff()
	var mu sync.Mutex
	mu.Lock()
	defer mu.Unlock()
	for i := 0; i < 40; i++ {
		d := b.Next()
		if d < 0 || d > 30*time.Second {
			t.Fatalf("attempt %d: %v out of range", i, d)
		}
		if i == 0 && d > 250*time.Millisecond {
			t.Fatalf("first wait %v above 250ms", d)
		}
	}
	b.Reset()
	if d := b.Next(); d > 250*time.Millisecond {
		t.Fatalf("after reset %v", d)
	}
}
