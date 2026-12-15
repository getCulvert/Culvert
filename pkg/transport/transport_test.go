package transport

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"testing"
	"time"

	"github.com/getCulvert/Culvert/pkg/devcert"
	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/quic-go/quic-go"
)

func pair(t *testing.T, kind Kind) (client, server Session) {
	t.Helper()
	bundle, err := devcert.Generate([]string{"connect.localhost"})
	if err != nil {
		t.Fatal(err)
	}
	srvConf := &tls.Config{Certificates: []tls.Certificate{bundle.Cert}, NextProtos: []string{protocol.ALPN}, MinVersion: tls.VersionTLS13}
	cliConf := &tls.Config{RootCAs: bundle.Pool(), ServerName: "connect.localhost", NextProtos: []string{protocol.ALPN}, MinVersion: tls.VersionTLS13}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	srvCh := make(chan Session, 1)
	var addr string
	switch kind {
	case QUIC:
		ln, err := quic.ListenAddr("127.0.0.1:0", srvConf, QUICConfig())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		addr = ln.Addr().String()
		go func() {
			c, err := ln.Accept(ctx)
			if err == nil {
				srvCh <- NewQUICSession(c)
			}
		}()
		client, err = DialQUIC(ctx, addr, cliConf)
		if err != nil {
			t.Fatal(err)
		}
	case TCP:
		ln, err := tls.Listen("tcp", "127.0.0.1:0", srvConf)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		addr = ln.Addr().String()
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if err := c.(*tls.Conn).Handshake(); err != nil {
				return
			}
			s, err := NewYamuxServer(c)
			if err == nil {
				srvCh <- s
			}
		}()
		client, err = DialTLS(ctx, addr, cliConf, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	select {
	case server = <-srvCh:
	case <-ctx.Done():
		t.Fatal("server session not accepted")
	}
	t.Cleanup(func() { client.Close("test"); server.Close("test") })
	return client, server
}

func TestStreamsBothWays(t *testing.T) {
	for _, k := range []Kind{QUIC, TCP} {
		t.Run(string(k), func(t *testing.T) {
			cli, srv := pair(t, k)
			ctx := context.Background()
			// client opens (control stream direction)
			go func() {
				st, err := srv.AcceptStream(ctx)
				if err != nil {
					return
				}
				io.Copy(st, st)
				st.Close()
			}()
			st, err := cli.OpenStream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			echo(t, st)
			// server opens (data stream direction)
			go func() {
				st, err := cli.AcceptStream(ctx)
				if err != nil {
					return
				}
				io.Copy(st, st)
				st.Close()
			}()
			st2, err := srv.OpenStream(ctx)
			if err != nil {
				t.Fatal(err)
			}
			echo(t, st2)
			if cli.Kind() != k {
				t.Fatalf("kind %s", cli.Kind())
			}
		})
	}
}

func echo(t *testing.T, st net.Conn) {
	t.Helper()
	msg := []byte("hello over the culvert")
	if _, err := st.Write(msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	st.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(st, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(msg) {
		t.Fatalf("got %q", got)
	}
	st.Close()
}

func TestDoneOnClose(t *testing.T) {
	for _, k := range []Kind{QUIC, TCP} {
		t.Run(string(k), func(t *testing.T) {
			cli, srv := pair(t, k)
			srv.Close("bye")
			select {
			case <-cli.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("client session not done after server close")
			}
		})
	}
}
