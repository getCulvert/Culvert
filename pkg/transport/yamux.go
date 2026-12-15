package transport

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"time"

	"github.com/hashicorp/yamux"
)

// YamuxConfig is shared by both ends. yamux's own keepalive is off: liveness
// comes from the protocol Ping/Pong (client.md A7).
func YamuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.EnableKeepAlive = false
	c.AcceptBacklog = 1024
	c.MaxStreamWindowSize = 4 << 20
	c.ConnectionWriteTimeout = 30 * time.Second
	c.StreamOpenTimeout = 30 * time.Second
	c.LogOutput = io.Discard
	return c
}

type yamuxSession struct {
	s    *yamux.Session
	conn net.Conn
}

// NewYamuxClient wraps a client-side TLS connection.
func NewYamuxClient(conn net.Conn) (Session, error) {
	s, err := yamux.Client(conn, YamuxConfig())
	if err != nil {
		return nil, err
	}
	return &yamuxSession{s: s, conn: conn}, nil
}

// NewYamuxServer wraps an edge-side TLS connection.
func NewYamuxServer(conn net.Conn) (Session, error) {
	s, err := yamux.Server(conn, YamuxConfig())
	if err != nil {
		return nil, err
	}
	return &yamuxSession{s: s, conn: conn}, nil
}

// DialTLS dials addr over TCP with TLS 1.3 and starts a yamux client. dial may
// be nil (plain net.Dialer) or a proxy-aware dialer.
func DialTLS(ctx context.Context, addr string, tlsConf *tls.Config, dial func(ctx context.Context, network, addr string) (net.Conn, error)) (Session, error) {
	if dial == nil {
		d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		dial = d.DialContext
	}
	raw, err := dial(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	tc := tls.Client(raw, tlsConf)
	if err := tc.HandshakeContext(ctx); err != nil {
		raw.Close()
		return nil, err
	}
	s, err := NewYamuxClient(tc)
	if err != nil {
		tc.Close()
		return nil, err
	}
	return s, nil
}

func (y *yamuxSession) OpenStream(ctx context.Context) (Stream, error) {
	type res struct {
		st  *yamux.Stream
		err error
	}
	ch := make(chan res, 1)
	go func() {
		st, err := y.s.OpenStream()
		ch <- res{st, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return r.st, nil
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.st != nil {
				r.st.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

func (y *yamuxSession) AcceptStream(ctx context.Context) (Stream, error) {
	st, err := y.s.AcceptStreamWithContext(ctx)
	if err != nil {
		return nil, err
	}
	return st, nil
}

func (y *yamuxSession) Close(string) error    { return y.s.Close() }
func (y *yamuxSession) Done() <-chan struct{} { return y.s.CloseChan() }
func (y *yamuxSession) Kind() Kind            { return TCP }
func (y *yamuxSession) LocalAddr() net.Addr   { return y.conn.LocalAddr() }
func (y *yamuxSession) RemoteAddr() net.Addr  { return y.conn.RemoteAddr() }
