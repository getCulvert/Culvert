// Package proxy forwards each edge data stream to the local target as
// HTTP/1.1, including WebSocket upgrades (client.md A8).
package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"

	"strings"
	"sync"
	"time"

	"github.com/getCulvert/Culvert/internal/config"
	"github.com/getCulvert/Culvert/internal/inspector"
)

// Event describes one finished exchange, for the terminal.
type Event struct {
	Tunnel   string
	Method   string
	Path     string
	Status   int
	Duration time.Duration
	Err      error
	Upgrade  bool
	Replay   bool
}

// Forwarder serves data streams for one tunnel.
type Forwarder struct {
	Name       string
	Target     config.Target
	HostHeader string // "", "rewrite" or a literal value
	Insecure   bool
	Store      *inspector.Store // nil when the inspector is off
	OnEvent    func(Event)

	once sync.Once
	tr   *http.Transport
}

const dialTimeout = 5 * time.Second

func (f *Forwarder) transport() *http.Transport {
	f.once.Do(func() {
		d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
		f.tr = &http.Transport{
			Proxy:                 nil, // never send local traffic through HTTPS_PROXY
			DialContext:           d.DialContext,
			TLSClientConfig:       &tls.Config{InsecureSkipVerify: f.Insecure}, //nolint:gosec // opt-in for self-signed dev certs
			TLSHandshakeTimeout:   dialTimeout,
			IdleConnTimeout:       90 * time.Second,
			MaxIdleConnsPerHost:   64,
			DisableCompression:    true,
			ExpectContinueTimeout: time.Second,
		}
	})
	return f.tr
}

// Serve handles HTTP/1.1 requests on conn until either side closes it.
func (f *Forwarder) Serve(conn net.Conn, remoteAddr string) {
	defer conn.Close()
	br := bufio.NewReaderSize(conn, 32<<10)
	for {
		req, err := http.ReadRequest(br)
		if err != nil {
			return
		}
		if !f.handle(conn, br, req, remoteAddr) {
			return
		}
	}
}

// Hop-by-hop headers, removed before forwarding (RFC 9110 7.6.1).
var hopHeaders = []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"}

func removeHop(h http.Header) {
	for _, f := range h.Values("Connection") {
		for _, k := range strings.Split(f, ",") {
			if k = strings.TrimSpace(k); k != "" {
				h.Del(k)
			}
		}
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
}

func isUpgrade(h http.Header) bool {
	if h.Get("Upgrade") == "" {
		return false
	}
	for _, v := range h.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "upgrade") {
				return true
			}
		}
	}
	return false
}

// prepare rewrites req to go to the target.
func (f *Forwarder) prepare(req *http.Request) (publicHost string) {
	publicHost = req.Host
	req.RequestURI = ""
	req.URL.Scheme = f.Target.Scheme
	req.URL.Host = f.Target.Host
	switch f.HostHeader {
	case "":
	case "rewrite":
		req.Host = f.Target.Host
	default:
		req.Host = f.HostHeader
	}
	if req.Header.Get("X-Forwarded-Proto") == "" {
		req.Header.Set("X-Forwarded-Proto", "https")
	}
	if req.Header.Get("X-Forwarded-Host") == "" {
		req.Header.Set("X-Forwarded-Host", publicHost)
	}
	return publicHost
}

// eofReader records whether the wrapped body was read to the end.
type eofReader struct {
	r    io.ReadCloser
	tee  io.Writer
	done bool
}

func (e *eofReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if n > 0 && e.tee != nil {
		e.tee.Write(p[:n])
	}
	if err == io.EOF {
		e.done = true
	}
	return n, err
}
func (e *eofReader) Close() error { return e.r.Close() }

func (f *Forwarder) handle(conn net.Conn, br *bufio.Reader, req *http.Request, remoteAddr string) (keepAlive bool) {
	start := time.Now()
	entry := &inspector.Entry{Tunnel: f.Name, Time: start, Method: req.Method, Path: req.URL.RequestURI(), Host: req.Host, RemoteAddr: remoteAddr}
	if fwd := req.Header.Get("X-Forwarded-For"); fwd != "" {
		entry.RemoteAddr = strings.TrimSpace(strings.Split(fwd, ",")[len(strings.Split(fwd, ","))-1])
	}
	entry.ReqHeader = req.Header.Clone()

	if isUpgrade(req.Header) {
		f.upgrade(conn, br, req, entry, start)
		return false
	}

	reqCap := &inspector.CapBuffer{}
	body := &eofReader{r: req.Body, tee: reqCap}
	if req.Body == nil || req.Body == http.NoBody || req.ContentLength == 0 {
		body.done = true
	} else {
		req.Body = body
	}
	wantClose := req.Close
	removeHop(req.Header)
	f.prepare(req)

	resp, err := f.transport().RoundTrip(req)
	if err != nil {
		f.writeBadGateway(conn, err)
		f.finish(entry, reqCap, nil, nil, 0, start, err)
		return false
	}
	defer resp.Body.Close()

	respCap := &inspector.CapBuffer{}
	resp.Body = &eofReader{r: resp.Body, tee: respCap}
	entry.RespHeader = resp.Header.Clone()
	removeHop(resp.Header)
	resp.Proto, resp.ProtoMajor, resp.ProtoMinor = "HTTP/1.1", 1, 1
	resp.TransferEncoding = nil
	unknownLen := resp.ContentLength < 0 && bodyAllowed(resp.StatusCode, req.Method)
	if unknownLen {
		resp.TransferEncoding = []string{"chunked"}
	}
	resp.Close = wantClose
	werr := resp.Write(conn)
	f.finish(entry, reqCap, respCap, resp, resp.StatusCode, start, werr)
	return werr == nil && !wantClose && body.done
}

func bodyAllowed(status int, method string) bool {
	if method == http.MethodHead {
		return false
	}
	return !(status >= 100 && status < 200) && status != http.StatusNoContent && status != http.StatusNotModified
}

func (f *Forwarder) finish(e *inspector.Entry, reqCap, respCap *inspector.CapBuffer, resp *http.Response, status int, start time.Time, err error) {
	e.DurationMs = float64(time.Since(start).Microseconds()) / 1000
	e.Status = status
	if reqCap != nil {
		e.ReqBody, e.ReqSize, e.ReqTruncated = reqCap.Bytes(), reqCap.Total, reqCap.Truncated
	}
	if respCap != nil {
		e.RespBody, e.RespSize, e.RespTruncated = respCap.Bytes(), respCap.Total, respCap.Truncated
	}
	if err != nil {
		e.Error = err.Error()
	}
	if f.Store != nil {
		f.Store.Add(e)
	}
	if f.OnEvent != nil {
		f.OnEvent(Event{Tunnel: f.Name, Method: e.Method, Path: e.Path, Status: status, Duration: time.Since(start), Err: err, Upgrade: e.Upgrade, Replay: e.Replay})
	}
}

// upgrade handles Connection: Upgrade (WebSockets) by dialling the target and
// copying bytes both ways. The inspector records the handshake only.
func (f *Forwarder) upgrade(conn net.Conn, br *bufio.Reader, req *http.Request, e *inspector.Entry, start time.Time) {
	e.Upgrade = true
	upType := req.Header.Get("Upgrade")
	f.prepare(req)
	removeHop(req.Header)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", upType)

	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	var target net.Conn
	var err error
	d := &net.Dialer{}
	if f.Target.Scheme == "https" {
		td := &tls.Dialer{NetDialer: d, Config: &tls.Config{InsecureSkipVerify: f.Insecure, NextProtos: []string{"http/1.1"}}} //nolint:gosec
		target, err = td.DialContext(ctx, "tcp", f.Target.Host)
	} else {
		target, err = d.DialContext(ctx, "tcp", f.Target.Host)
	}
	if err != nil {
		f.writeBadGateway(conn, err)
		f.finish(e, nil, nil, nil, 0, start, err)
		return
	}
	defer target.Close()
	if err := req.Write(target); err != nil {
		f.writeBadGateway(conn, err)
		f.finish(e, nil, nil, nil, 0, start, err)
		return
	}
	tbr := bufio.NewReader(target)
	resp, err := http.ReadResponse(tbr, req)
	if err != nil {
		f.writeBadGateway(conn, err)
		f.finish(e, nil, nil, nil, 0, start, err)
		return
	}
	e.RespHeader = resp.Header.Clone()
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Close = true
		werr := resp.Write(conn)
		resp.Body.Close()
		f.finish(e, nil, nil, nil, resp.StatusCode, start, werr)
		return
	}
	if err := resp.Write(conn); err != nil {
		f.finish(e, nil, nil, nil, resp.StatusCode, start, err)
		return
	}
	f.finish(e, nil, nil, nil, resp.StatusCode, start, nil)
	done := make(chan struct{}, 2)
	go func() { io.Copy(target, br); closeWrite(target); done <- struct{}{} }()
	go func() { io.Copy(conn, tbr); closeWrite(conn); done <- struct{}{} }()
	<-done
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
}

var badGateway = template.Must(template.New("502").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>502 · Culvert can't reach the app</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#FAFAF9;color:#18181B;font:16px/1.6 Inter,ui-sans-serif,system-ui,sans-serif}main{max-width:520px;padding:32px}
.k{display:inline-block;width:10px;height:10px;border-radius:50%;background:#F97316;margin-right:8px}h1{font-size:22px;margin:0 0 8px}code{font:14px "JetBrains Mono",ui-monospace,monospace;background:#fff;border:1px solid #E4E4E7;border-radius:6px;padding:1px 6px}p{color:#52525B}a{color:#18181B}</style></head>
<body><main><h1><span class="k"></span>Culvert can't reach <code>{{.}}</code></h1><p>Is your app running? The tunnel is up, but nothing answered on that address.</p><p><a href="https://getculvert.com/docs/troubleshooting">Troubleshooting</a></p></main></body></html>`))

func (f *Forwarder) writeBadGateway(conn net.Conn, cause error) {
	var buf bytes.Buffer
	_ = badGateway.Execute(&buf, f.Target.Host)
	resp := &http.Response{
		StatusCode: http.StatusBadGateway, ProtoMajor: 1, ProtoMinor: 1, Proto: "HTTP/1.1",
		Header:        http.Header{"Content-Type": {"text/html; charset=utf-8"}, "Cache-Control": {"no-store"}, "X-Culvert-Error": {"target-unreachable"}},
		ContentLength: int64(buf.Len()), Body: io.NopCloser(&buf), Close: true,
	}
	_ = resp.Write(conn)
	_ = cause
}

// Replay resends a captured request straight to the target, not through the
// tunnel, and records the result as a new entry tagged "replay".
func (f *Forwarder) Replay(ctx context.Context, e *inspector.Entry, edits *inspector.Edits) (*inspector.Entry, error) {
	method, path, header, body := e.Method, e.Path, e.ReqHeader.Clone(), e.ReqBody
	if edits != nil {
		if edits.Method != "" {
			method = strings.ToUpper(edits.Method)
		}
		if edits.Path != "" {
			if !strings.HasPrefix(edits.Path, "/") {
				return nil, errors.New("path must start with /")
			}
			path = edits.Path
		}
		if edits.Header != nil {
			header = http.Header(edits.Header).Clone()
		}
		if edits.Body != nil {
			body = []byte(*edits.Body)
		}
	}
	u, err := url.Parse(f.Target.String() + path)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header = header
	req.Header.Del("Content-Length")
	req.ContentLength = int64(len(body))
	req.Host = e.Host
	removeHop(req.Header)
	f.prepare(req)
	start := time.Now()
	ne := &inspector.Entry{Tunnel: f.Name, Time: start, Method: method, Path: path, Host: e.Host, ReqHeader: header.Clone(), Replay: true, ReplayOf: e.ID}
	reqCap := &inspector.CapBuffer{}
	reqCap.Write(body)
	resp, err := f.transport().RoundTrip(req)
	if err != nil {
		f.finish(ne, reqCap, nil, nil, 0, start, err)
		return ne, err
	}
	defer resp.Body.Close()
	respCap := &inspector.CapBuffer{}
	_, err = io.Copy(respCap, resp.Body)
	ne.RespHeader = resp.Header.Clone()
	f.finish(ne, reqCap, respCap, resp, resp.StatusCode, start, err)
	return ne, nil
}

// DescribeTarget is used in messages, e.g. "localhost:3000".
func (f *Forwarder) DescribeTarget() string { return f.Target.Host }

// String implements fmt.Stringer for logs.
func (f *Forwarder) String() string { return fmt.Sprintf("%s -> %s", f.Name, f.Target) }
