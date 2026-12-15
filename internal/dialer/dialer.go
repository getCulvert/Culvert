// Package dialer connects the client to an edge: QUIC on UDP 443 raced
// against TLS on TCP 443 started 300 ms later, with per-network memory of
// UDP-blocked networks and HTTPS_PROXY support (client.md A7).
package dialer

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/getCulvert/Culvert/internal/config"
	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/getCulvert/Culvert/pkg/transport"
)

// DefaultEdge is the production connection endpoint.
const DefaultEdge = "connect.culvert.app:443"

// Mode picks the carrier.
type Mode string

const (
	Auto Mode = "auto"
	QUIC Mode = "quic"
	TCP  Mode = "tcp"
)

const (
	tcpDelay    = 300 * time.Millisecond
	rememberFor = 24 * time.Hour
	dialTimeout = 15 * time.Second
)

// Dialer dials edge sessions.
type Dialer struct {
	Addr string // host:port; the host is also the TLS server name
	// DialAddr, when set, is the network address to dial instead of Addr
	// (CULVERT_EDGE_ADDR: staging, local development, tests).
	DialAddr string
	TLS      *tls.Config
	Mode     Mode
	// Proxy returns the proxy for the edge, or nil. Defaults to HTTPS_PROXY/NO_PROXY.
	Proxy func(*url.URL) (*url.URL, error)

	mu    sync.Mutex
	cache *netCache
}

// FromEnv builds a Dialer from CULVERT_EDGE, CULVERT_EDGE_CA and
// CULVERT_TRANSPORT (development overrides), defaulting to production.
func FromEnv() (*Dialer, error) {
	addr := os.Getenv("CULVERT_EDGE")
	if addr == "" {
		addr = DefaultEdge
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("CULVERT_EDGE must be host:port: %w", err)
	}
	tc := &tls.Config{ServerName: host, NextProtos: []string{protocol.ALPN}, MinVersion: tls.VersionTLS13}
	if ca := os.Getenv("CULVERT_EDGE_CA"); ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			return nil, fmt.Errorf("CULVERT_EDGE_CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("CULVERT_EDGE_CA: no certificates found")
		}
		tc.RootCAs = pool
	}
	mode := Mode(os.Getenv("CULVERT_TRANSPORT"))
	switch mode {
	case "":
		mode = Auto
	case Auto, QUIC, TCP:
	default:
		return nil, fmt.Errorf("CULVERT_TRANSPORT must be auto, quic or tcp")
	}
	return &Dialer{Addr: addr, DialAddr: os.Getenv("CULVERT_EDGE_ADDR"), TLS: tc, Mode: mode}, nil
}

func (d *Dialer) target() string {
	if d.DialAddr != "" {
		return d.DialAddr
	}
	return d.Addr
}

func (d *Dialer) proxyFor() (*url.URL, error) {
	pf := d.Proxy
	if pf == nil {
		pf = func(u *url.URL) (*url.URL, error) {
			return http.ProxyFromEnvironment(&http.Request{URL: u})
		}
	}
	return pf(&url.URL{Scheme: "https", Host: d.target()})
}

// Dial returns a session over whichever carrier connects first.
func (d *Dialer) Dial(ctx context.Context) (transport.Session, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	proxy, err := d.proxyFor()
	if err != nil {
		return nil, err
	}
	if proxy != nil {
		// QUIC can't cross an HTTP proxy: use TCP through CONNECT.
		return transport.DialTLS(ctx, d.target(), d.TLS.Clone(), connectDialer(proxy))
	}
	switch d.Mode {
	case QUIC:
		return transport.DialQUIC(ctx, d.target(), d.TLS.Clone())
	case TCP:
		return transport.DialTLS(ctx, d.target(), d.TLS.Clone(), nil)
	}

	key := d.networkKey()
	if d.remembered(key) {
		return transport.DialTLS(ctx, d.target(), d.TLS.Clone(), nil)
	}
	s, err := d.race(ctx)
	if err != nil {
		return nil, err
	}
	d.remember(key, s.Kind() == transport.TCP)
	return s, nil
}

type result struct {
	s   transport.Session
	err error
}

func (d *Dialer) race(ctx context.Context) (transport.Session, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan result, 2)
	go func() {
		s, err := transport.DialQUIC(ctx, d.target(), d.TLS.Clone())
		results <- result{s, err}
	}()
	go func() {
		select {
		case <-time.After(tcpDelay):
		case <-ctx.Done():
			results <- result{nil, ctx.Err()}
			return
		}
		s, err := transport.DialTLS(ctx, d.target(), d.TLS.Clone(), nil)
		results <- result{s, err}
	}()
	var errs []error
	for i := 0; i < 2; i++ {
		r := <-results
		if r.err == nil {
			cancel()
			// Close the loser if it also connects.
			go func(left int) {
				for j := 0; j < left; j++ {
					if l := <-results; l.s != nil {
						l.s.Close("lost the race")
					}
				}
			}(1 - i)
			return r.s, nil
		}
		errs = append(errs, r.err)
	}
	return nil, fmt.Errorf("could not reach %s: %w", d.target(), errors.Join(errs...))
}

// networkKey identifies the current network without location permissions:
// a hash of the local address and interface used to reach the edge.
func (d *Dialer) networkKey() string {
	c, err := net.Dial("udp", d.target()) // no packets are sent
	if err != nil {
		return "unknown"
	}
	defer c.Close()
	local := c.LocalAddr().(*net.UDPAddr).IP
	ifName := ""
	if ifs, err := net.Interfaces(); err == nil {
		for _, ifc := range ifs {
			addrs, _ := ifc.Addrs()
			for _, a := range addrs {
				if n, ok := a.(*net.IPNet); ok && n.IP.Equal(local) {
					ifName = ifc.Name
				}
			}
		}
	}
	sum := sha256.Sum256([]byte(ifName + "|" + local.String() + "|" + d.target()))
	return hex.EncodeToString(sum[:8])
}

type netCache struct {
	TCPOnly map[string]time.Time `json:"tcp_only"`
}

func cachePath() string { return filepath.Join(config.Home(), "netcache.json") }

func (d *Dialer) load() *netCache {
	if d.cache == nil {
		d.cache = &netCache{TCPOnly: map[string]time.Time{}}
		if b, err := os.ReadFile(cachePath()); err == nil {
			_ = json.Unmarshal(b, d.cache)
			if d.cache.TCPOnly == nil {
				d.cache.TCPOnly = map[string]time.Time{}
			}
		}
	}
	return d.cache
}

func (d *Dialer) remembered(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, ok := d.load().TCPOnly[key]
	return ok && time.Since(t) < rememberFor
}

func (d *Dialer) remember(key string, tcpOnly bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := d.load()
	_, had := c.TCPOnly[key]
	if tcpOnly {
		c.TCPOnly[key] = time.Now()
	} else {
		delete(c.TCPOnly, key)
	}
	for k, t := range c.TCPOnly {
		if time.Since(t) > rememberFor {
			delete(c.TCPOnly, k)
		}
	}
	if tcpOnly || had {
		if err := os.MkdirAll(config.Home(), 0o700); err == nil {
			b, _ := json.Marshal(c)
			_ = os.WriteFile(cachePath(), b, 0o600)
		}
	}
}

// connectDialer tunnels TCP through an HTTP proxy with CONNECT.
func connectDialer(proxy *url.URL) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		pa := proxy.Host
		if proxy.Port() == "" {
			if proxy.Scheme == "https" {
				pa = net.JoinHostPort(proxy.Hostname(), "443")
			} else {
				pa = net.JoinHostPort(proxy.Hostname(), "80")
			}
		}
		var nd net.Dialer
		c, err := nd.DialContext(ctx, "tcp", pa)
		if err != nil {
			return nil, fmt.Errorf("proxy %s: %w", proxy.Host, err)
		}
		if proxy.Scheme == "https" {
			tc := tls.Client(c, &tls.Config{ServerName: proxy.Hostname()})
			if err := tc.HandshakeContext(ctx); err != nil {
				c.Close()
				return nil, fmt.Errorf("proxy %s: %w", proxy.Host, err)
			}
			c = tc
		}
		if dl, ok := ctx.Deadline(); ok {
			c.SetDeadline(dl)
		}
		req := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
		if u := proxy.User; u != nil {
			pw, _ := u.Password()
			req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pw)) + "\r\n"
		}
		req += "\r\n"
		if _, err := c.Write([]byte(req)); err != nil {
			c.Close()
			return nil, err
		}
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			c.Close()
			return nil, fmt.Errorf("proxy %s: %w", proxy.Host, err)
		}
		if resp.StatusCode != http.StatusOK {
			c.Close()
			return nil, fmt.Errorf("proxy %s refused CONNECT: %s", proxy.Host, resp.Status)
		}
		if br.Buffered() > 0 {
			c.Close()
			return nil, errors.New("proxy sent data before the TLS handshake")
		}
		c.SetDeadline(time.Time{})
		return c, nil
	}
}
