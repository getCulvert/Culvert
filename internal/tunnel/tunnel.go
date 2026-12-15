// Package tunnel runs a client session against an edge: the control stream,
// OpenTunnel, Ping/Pong, GoAway, data streams, and reconnecting with backoff
// while keeping the same public URLs (client.md A7).
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/getCulvert/Culvert/pkg/transport"
)

// Spec is one tunnel to open.
type Spec struct {
	Name      string
	Proto     protocol.Proto
	Subdomain string
	// Serve handles one data stream. It must close conn when done.
	Serve func(conn net.Conn, h *protocol.StreamHeader)
}

// EventKind classifies events for the terminal.
type EventKind int

const (
	Online EventKind = iota
	Reconnecting
	Reconnected
	Notice
	Warning
)

// Opened is a tunnel's public URL.
type Opened struct {
	Name string
	URL  string
}

// Event is reported to the caller as things happen.
type Event struct {
	Kind      EventKind
	Tunnels   []Opened
	Transport transport.Kind
	Notice    protocol.NoticeKind
	Message   string
	Err       error
}

// Options configure Run.
type Options struct {
	Dial          func(ctx context.Context) (transport.Session, error)
	Token         string
	ClientVersion string
	Tunnels       []Spec
	OnEvent       func(Event)

	// Timings; zero means the spec default.
	PingInterval time.Duration // 15 s
	PingTimeout  time.Duration // 45 s
	SetupTimeout time.Duration // 15 s
	WakeCheck    time.Duration // 2 s: how often to look for a sleep/wake
	Backoff      *Backoff

	clock func() time.Time // wall clock; tests move it to fake a sleep
}

// Error is a fatal error from the edge; the CLI maps Code to an exit code.
type Error struct {
	Code protocol.ErrorCode
	Msg  string
}

func (e *Error) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return strings.ToLower(strings.ReplaceAll(e.Code.String(), "_", " "))
}

// Backoff is exponential backoff with full jitter.
type Backoff struct {
	Min, Max time.Duration
	attempt  int
}

// NewBackoff returns the spec default: 250 ms doubling to a 30 s cap.
func NewBackoff() *Backoff { return &Backoff{Min: 250 * time.Millisecond, Max: 30 * time.Second} }

// Next returns the next wait: a random duration in [0, min(Max, Min*2^n)].
func (b *Backoff) Next() time.Duration {
	ceil := b.Max
	if b.attempt < 30 {
		if c := b.Min << b.attempt; c > 0 && c < b.Max {
			ceil = c
		}
	}
	b.attempt++
	return time.Duration(rand.Int64N(int64(ceil) + 1))
}

// Reset starts over after a stable connection.
func (b *Backoff) Reset() { b.attempt = 0 }

const stableAfter = 60 * time.Second

type state struct {
	sessionID string
	labels    map[string]string // tunnel name -> label last assigned
}

func (o *Options) defaults() {
	if o.PingInterval == 0 {
		o.PingInterval = 15 * time.Second
	}
	if o.PingTimeout == 0 {
		o.PingTimeout = 45 * time.Second
	}
	if o.SetupTimeout == 0 {
		o.SetupTimeout = 15 * time.Second
	}
	if o.Backoff == nil {
		o.Backoff = NewBackoff()
	}
	if o.WakeCheck == 0 {
		o.WakeCheck = 2 * time.Second
	}
	if o.clock == nil {
		o.clock = time.Now
	}
	if o.OnEvent == nil {
		o.OnEvent = func(Event) {}
	}
}

// Run connects and keeps the tunnels up until ctx is cancelled (returns nil)
// or the edge reports a fatal error (returns *Error). Network errors never
// end Run: it reconnects.
func Run(ctx context.Context, o Options) error {
	o.defaults()
	st := &state{labels: map[string]string{}}
	first := true
	reconnectingShown := false
	wake := watchWake(ctx, o.WakeCheck, o.clock)
	// pause waits d, or less if the machine wakes from sleep meanwhile.
	pause := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		case <-wake:
			o.Backoff.Reset()
		}
		return true
	}
	for {
		if ctx.Err() != nil {
			return nil
		}
		sess, err := o.Dial(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if first {
				o.OnEvent(Event{Kind: Warning, Message: "Can't reach Culvert yet, retrying…", Err: err})
			} else if !reconnectingShown {
				o.OnEvent(Event{Kind: Reconnecting, Err: err})
				reconnectingShown = true
			}
			if !pause(o.Backoff.Next()) {
				return nil
			}
			continue
		}
		started := time.Now()
		// After a wake the session is almost certainly dead: drop it now and
		// resume on a fresh one.
		sctx, endSession := context.WithCancel(ctx)
		var woke atomic.Bool
		go func() {
			select {
			case <-wake:
				woke.Store(true)
				endSession()
			case <-sctx.Done():
			}
		}()
		res := runSession(sctx, sess, &o, st, first)
		endSession()
		if res.fatal != nil && !woke.Load() {
			return res.fatal
		}
		if res.established {
			first = false
			reconnectingShown = false
		}
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) > stableAfter || woke.Load() {
			o.Backoff.Reset()
		}
		if res.established && !reconnectingShown {
			reason := res.err
			if woke.Load() {
				reason = errWoke
			}
			o.OnEvent(Event{Kind: Reconnecting, Err: reason})
			reconnectingShown = true
		}
		wait := o.Backoff.Next()
		switch {
		case woke.Load():
			wait = 0
		case res.goAway != nil:
			wait = time.Duration(res.goAway.GetReconnectAfterMs()) * time.Millisecond
		}
		if wait > 0 && !pause(wait) {
			return nil
		}
	}
}

var errWoke = errors.New("the computer woke from sleep")

type sessionResult struct {
	established bool
	err         error
	goAway      *protocol.GoAway
	fatal       *Error
}

type control struct {
	conn net.Conn
	mu   sync.Mutex
}

func (c *control) send(m *protocol.Control) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return protocol.WriteFrame(c.conn, m)
}

func fatalCode(code protocol.ErrorCode) bool {
	switch code {
	case protocol.ErrorCode_AUTH, protocol.ErrorCode_SUSPENDED, protocol.ErrorCode_PROTOCOL_VERSION,
		protocol.ErrorCode_LIMIT_TUNNELS, protocol.ErrorCode_SUBDOMAIN_NOT_ALLOWED, protocol.ErrorCode_FEATURE_DISABLED,
		protocol.ErrorCode_SUBDOMAIN_TAKEN:
		return true
	}
	return false
}

func runSession(ctx context.Context, sess transport.Session, o *Options, st *state, first bool) (res sessionResult) {
	defer sess.Close("bye")

	setupCtx, cancel := context.WithTimeout(ctx, o.SetupTimeout)
	defer cancel()
	conn, err := sess.OpenStream(setupCtx)
	if err != nil {
		return sessionResult{err: err}
	}
	ctrl := &control{conn: conn}
	in := make(chan *protocol.Control, 16)
	readErr := make(chan error, 1)
	go func() {
		for {
			c, err := protocol.ReadControl(conn)
			if err != nil {
				readErr <- err
				close(in)
				return
			}
			in <- c
		}
	}()
	next := func() (*protocol.Control, error) {
		for {
			select {
			case c, ok := <-in:
				if !ok {
					return nil, <-readErr
				}
				if n := c.GetNotice(); n != nil {
					o.OnEvent(Event{Kind: Notice, Notice: n.GetKind(), Message: n.GetMessage()})
					continue
				}
				return c, nil
			case <-setupCtx.Done():
				return nil, errors.New("timed out talking to the edge")
			case <-sess.Done():
				return nil, errors.New("connection closed")
			}
		}
	}

	if err := ctrl.send(protocol.HelloMsg(&protocol.Hello{
		ProtocolVersion: protocol.Version, ClientVersion: o.ClientVersion,
		Os: runtime.GOOS, Arch: runtime.GOARCH, Token: o.Token, ResumeSessionId: st.sessionID,
	})); err != nil {
		return sessionResult{err: err}
	}
	c, err := next()
	if err != nil {
		return sessionResult{err: err}
	}
	if e := c.GetError(); e != nil {
		return sessionResult{fatal: &Error{Code: e.GetCode(), Msg: e.GetMessage()}}
	}
	welcome := c.GetWelcome()
	if welcome == nil {
		return sessionResult{err: fmt.Errorf("unexpected reply to Hello: %T", c.GetMsg())}
	}
	st.sessionID = welcome.GetSessionId()

	byID := map[string]*Spec{}
	var opened []Opened
	for i := range o.Tunnels {
		spec := &o.Tunnels[i]
		want := spec.Subdomain
		if l := st.labels[spec.Name]; l != "" {
			want = l
		}
		to, err := openTunnel(ctrl, next, spec, want)
		var te *Error
		if errors.As(err, &te) && te.Code == protocol.ErrorCode_SUBDOMAIN_TAKEN && !first && want != spec.Subdomain {
			// Our temporary name was given away after the grace period.
			to, err = openTunnel(ctrl, next, spec, spec.Subdomain)
			if err == nil {
				o.OnEvent(Event{Kind: Warning, Message: fmt.Sprintf("%s has a new URL: %s", spec.Name, to.GetPublicUrl())})
			}
		}
		if errors.As(err, &te) {
			if fatalCode(te.Code) {
				return sessionResult{fatal: te}
			}
			return sessionResult{err: te}
		}
		if err != nil {
			return sessionResult{err: err}
		}
		byID[to.GetTunnelId()] = spec
		st.labels[spec.Name] = labelOf(to.GetPublicUrl())
		opened = append(opened, Opened{Name: spec.Name, URL: to.GetPublicUrl()})
	}
	cancel() // setup done; from here on the session lives until it dies

	res.established = true
	if first {
		o.OnEvent(Event{Kind: Online, Tunnels: opened, Transport: sess.Kind()})
	} else {
		o.OnEvent(Event{Kind: Reconnected, Tunnels: opened, Transport: sess.Kind()})
	}

	// Data streams.
	go func() {
		for {
			s, err := sess.AcceptStream(ctx)
			if err != nil {
				return
			}
			go func(s net.Conn) {
				s.SetReadDeadline(time.Now().Add(10 * time.Second))
				h, err := protocol.ReadStreamHeader(s)
				if err != nil {
					s.Close()
					return
				}
				s.SetReadDeadline(time.Time{})
				spec, ok := byID[h.GetTunnelId()]
				if !ok {
					s.Close()
					return
				}
				spec.Serve(s, h)
			}(s)
		}
	}()

	// Keepalive.
	var lastPong atomic.Int64
	lastPong.Store(time.Now().UnixNano())
	ping := time.NewTicker(o.PingInterval)
	defer ping.Stop()
	var nonce uint64

	for {
		select {
		case <-ctx.Done():
			// Ctrl-C: close tunnels politely, within 2 s.
			done := make(chan struct{})
			go func() {
				for id := range byID {
					ctrl.send(protocol.CloseTunnelMsg(id))
				}
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			}
			return res
		case <-sess.Done():
			res.err = errors.New("connection lost")
			return res
		case <-ping.C:
			if time.Since(time.Unix(0, lastPong.Load())) > o.PingTimeout {
				res.err = errors.New("no response from the edge (ping timeout)")
				return res
			}
			nonce++
			if err := ctrl.send(protocol.PingMsg(nonce)); err != nil {
				res.err = err
				return res
			}
		case c, ok := <-in:
			if !ok {
				res.err = <-readErr
				return res
			}
			switch m := c.GetMsg().(type) {
			case *protocol.Control_Pong:
				lastPong.Store(time.Now().UnixNano())
			case *protocol.Control_Ping:
				ctrl.send(protocol.PongMsg(m.Ping.GetNonce()))
			case *protocol.Control_Notice:
				o.OnEvent(Event{Kind: Notice, Notice: m.Notice.GetKind(), Message: m.Notice.GetMessage()})
				if m.Notice.GetKind() == protocol.NoticeKind_NOTICE_SUSPENDED {
					res.fatal = &Error{Code: protocol.ErrorCode_SUSPENDED, Msg: m.Notice.GetMessage()}
					return res
				}
			case *protocol.Control_GoAway:
				res.goAway = m.GoAway
				res.err = errors.New("edge is restarting")
				return res
			case *protocol.Control_Error:
				if fatalCode(m.Error.GetCode()) {
					res.fatal = &Error{Code: m.Error.GetCode(), Msg: m.Error.GetMessage()}
					return res
				}
				o.OnEvent(Event{Kind: Warning, Message: m.Error.GetMessage()})
			}
		}
	}
}

func openTunnel(ctrl *control, next func() (*protocol.Control, error), spec *Spec, subdomain string) (*protocol.TunnelOpened, error) {
	if err := ctrl.send(protocol.OpenTunnelMsg(&protocol.OpenTunnel{LocalId: spec.Name, Proto: spec.Proto, RequestedSubdomain: subdomain})); err != nil {
		return nil, err
	}
	c, err := next()
	if err != nil {
		return nil, err
	}
	if e := c.GetError(); e != nil {
		return nil, &Error{Code: e.GetCode(), Msg: e.GetMessage()}
	}
	to := c.GetTunnelOpened()
	if to == nil || to.GetLocalId() != spec.Name {
		return nil, fmt.Errorf("unexpected reply to OpenTunnel: %v", c)
	}
	return to, nil
}

func labelOf(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		return host[:i]
	}
	return ""
}
