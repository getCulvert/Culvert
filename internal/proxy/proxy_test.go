package proxy

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/getCulvert/Culvert/internal/config"
	"github.com/getCulvert/Culvert/internal/inspector"
)

func target(t *testing.T, h http.Handler) config.Target {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	tg, _ := config.ParseTarget(strings.TrimPrefix(srv.URL, "http://"))
	return tg
}

func stream(t *testing.T, f *Forwarder) net.Conn {
	t.Helper()
	a, b := net.Pipe()
	go f.Serve(b, "")
	t.Cleanup(func() { a.Close() })
	a.SetDeadline(time.Now().Add(5 * time.Second))
	return a
}

func TestKeepAliveAndHeaders(t *testing.T) {
	var gotHost, gotProto, gotFwdHost string
	tg := target(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost, gotProto, gotFwdHost = r.Host, r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Host")
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s %s", r.Method, r.URL.Path, body)
	}))
	st := inspector.NewStore()
	f := &Forwarder{Name: "web", Target: tg, HostHeader: "rewrite", Store: st}
	c := stream(t, f)
	br := bufio.NewReader(c)
	for i := 0; i < 2; i++ {
		fmt.Fprintf(c, "POST /hook HTTP/1.1\r\nHost: cal.culvert.app\r\nContent-Length: 5\r\n\r\nhello")
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		b, _ := io.ReadAll(resp.Body)
		if string(b) != "POST /hook hello" {
			t.Fatalf("body %q", b)
		}
	}
	if gotHost != tg.Host || gotProto != "https" || gotFwdHost != "cal.culvert.app" {
		t.Fatalf("host %q proto %q fwdhost %q", gotHost, gotProto, gotFwdHost)
	}
	waitFor(t, func() bool { return len(st.List()) == 2 })
	if n := len(st.List()); n != 2 {
		t.Fatalf("inspector has %d entries", n)
	}
	e := st.Get(1)
	if string(e.ReqBody) != "hello" || e.Status != 200 || string(e.RespBody) != "POST /hook hello" {
		t.Fatalf("entry %+v", e)
	}
}

func TestStreamingResponse(t *testing.T) {
	tg := target(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 3; i++ {
			fmt.Fprintf(w, "data: %d\n\n", i)
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}))
	c := stream(t, &Forwarder{Target: tg})
	fmt.Fprintf(c, "GET /events HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(resp.Body)
	first := time.Now()
	line, _ := r.ReadString('\n')
	if line != "data: 0\n" || time.Since(first) > 40*time.Millisecond {
		t.Fatalf("first event %q not streamed promptly", line)
	}
}

func TestTargetDown(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()
	tg, _ := config.ParseTarget(addr)
	evs := make(chan Event, 1)
	c := stream(t, &Forwarder{Target: tg, OnEvent: func(e Event) { evs <- e }})
	fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 502 || !strings.Contains(string(b), "Is your app running?") || !strings.Contains(string(b), addr) {
		t.Fatalf("got %d %s", resp.StatusCode, b)
	}
	select {
	case ev := <-evs:
		if ev.Err == nil {
			t.Fatal("event should carry the error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
}

func TestWebSocketUpgrade(t *testing.T) {
	tg := target(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			http.Error(w, "no upgrade", 400)
			return
		}
		conn, brw, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		brw.Flush()
		io.Copy(conn, brw) // echo
	}))
	st := inspector.NewStore()
	c := stream(t, &Forwarder{Target: tg, Store: st})
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("handshake: %v %v", resp, err)
	}
	c.Write([]byte("ping-frame"))
	got := make([]byte, 10)
	if _, err := io.ReadFull(br, got); err != nil || string(got) != "ping-frame" {
		t.Fatalf("echo %q %v", got, err)
	}
	waitFor(t, func() bool { return st.Get(1) != nil })
	if e := st.Get(1); e == nil || !e.Upgrade || e.Status != 101 {
		t.Fatalf("inspector entry %+v", e)
	}
}

func TestReplay(t *testing.T) {
	tg := target(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "%s %s", r.Method, b)
	}))
	st := inspector.NewStore()
	f := &Forwarder{Target: tg, Store: st}
	orig := &inspector.Entry{ID: 1, Method: "POST", Path: "/x", Host: "cal.culvert.app", ReqHeader: http.Header{"Content-Type": {"text/plain"}}, ReqBody: []byte("one")}
	ne, err := f.Replay(t.Context(), orig, nil)
	if err != nil || string(ne.RespBody) != "POST one" || !ne.Replay {
		t.Fatalf("replay %+v %v", ne, err)
	}
	body := "two"
	ne, err = f.Replay(t.Context(), orig, &inspector.Edits{Method: "put", Body: &body})
	if err != nil || string(ne.RespBody) != "PUT two" {
		t.Fatalf("edited replay %q %v", ne.RespBody, err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200 && !cond(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
}
