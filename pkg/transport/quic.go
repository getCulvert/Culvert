package transport

import (
	"context"
	"crypto/tls"
	"net"
	"time"

	"github.com/quic-go/quic-go"
)

// QUICConfig is shared by both ends. Liveness is also checked by the protocol
// Ping/Pong; these values only keep NAT bindings open and drop dead paths.
func QUICConfig() *quic.Config {
	return &quic.Config{
		HandshakeIdleTimeout:  5 * time.Second,
		MaxIdleTimeout:        60 * time.Second,
		KeepAlivePeriod:       15 * time.Second,
		MaxIncomingStreams:    4096,
		MaxIncomingUniStreams: -1,
	}
}

type quicSession struct{ c *quic.Conn }

// NewQUICSession wraps an established QUIC connection.
func NewQUICSession(c *quic.Conn) Session { return &quicSession{c: c} }

// DialQUIC dials addr over QUIC.
func DialQUIC(ctx context.Context, addr string, tlsConf *tls.Config) (Session, error) {
	c, err := quic.DialAddr(ctx, addr, tlsConf, QUICConfig())
	if err != nil {
		return nil, err
	}
	return NewQUICSession(c), nil
}

func (s *quicSession) OpenStream(ctx context.Context) (Stream, error) {
	st, err := s.c.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}
	return &quicStream{Stream: st, conn: s.c}, nil
}

func (s *quicSession) AcceptStream(ctx context.Context) (Stream, error) {
	st, err := s.c.AcceptStream(ctx)
	if err != nil {
		return nil, err
	}
	return &quicStream{Stream: st, conn: s.c}, nil
}

func (s *quicSession) Close(reason string) error { return s.c.CloseWithError(0, reason) }
func (s *quicSession) Done() <-chan struct{}     { return s.c.Context().Done() }
func (s *quicSession) Kind() Kind                { return QUIC }
func (s *quicSession) LocalAddr() net.Addr       { return s.c.LocalAddr() }
func (s *quicSession) RemoteAddr() net.Addr      { return s.c.RemoteAddr() }

type quicStream struct {
	*quic.Stream
	conn *quic.Conn
}

func (s *quicStream) LocalAddr() net.Addr  { return s.conn.LocalAddr() }
func (s *quicStream) RemoteAddr() net.Addr { return s.conn.RemoteAddr() }

// Close sends FIN and stops reading, so the stream is released on both sides.
func (s *quicStream) Close() error {
	s.Stream.CancelRead(0)
	return s.Stream.Close()
}

// CloseWrite half-closes the stream.
func (s *quicStream) CloseWrite() error { return s.Stream.Close() }
