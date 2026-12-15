// Package transport gives the client and the edge one Session interface over
// two carriers: QUIC on UDP 443, and TLS 1.3 on TCP 443 multiplexed with yamux
// (client.md A7). It lives in pkg/ rather than the client's internal/ tree so
// the private edge can use the same adapters.
package transport

import (
	"context"
	"net"
)

// Kind names the carrier under a Session.
type Kind string

const (
	QUIC Kind = "quic"
	TCP  Kind = "tcp"
)

// Stream is one bidirectional stream. It satisfies net.Conn so it can sit
// under net/http. Close releases both directions.
type Stream interface {
	net.Conn
}

// Session is a multiplexed connection between a client and an edge.
type Session interface {
	OpenStream(ctx context.Context) (Stream, error)
	AcceptStream(ctx context.Context) (Stream, error)
	Close(reason string) error
	// Done is closed when the session dies for any reason.
	Done() <-chan struct{}
	Kind() Kind
	LocalAddr() net.Addr
	RemoteAddr() net.Addr
}
