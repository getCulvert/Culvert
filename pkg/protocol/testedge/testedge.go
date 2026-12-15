// Package testedge is a minimal in-process edge for client tests
// (client.md A11). It speaks the real protocol over a transport.Session but
// keeps everything in memory and does no routing of public traffic: tests
// open data streams directly with OpenData.
package testedge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/getCulvert/Culvert/pkg/transport"
)

// Edge accepts client sessions.
type Edge struct {
	Domain string // public URLs are https://<label>.<Domain>
	Token  string // the only accepted token ("" accepts any)
	// Reject, when set, can refuse an OpenTunnel with an error code.
	Reject func(*protocol.OpenTunnel) (protocol.ErrorCode, string)

	mu       sync.Mutex
	sessions map[string]*Session // by session id
	byTunnel map[string]*Session // by tunnel id
	Hellos   []*protocol.Hello
}

// Session is one connected client.
type Session struct {
	ID      string
	sess    transport.Session
	ctrl    net.Conn
	wmu     sync.Mutex
	Tunnels map[string]string // local id -> tunnel id
	URLs    map[string]string // local id -> public url
}

func New(domain string) *Edge {
	return &Edge{Domain: domain, sessions: map[string]*Session{}, byTunnel: map[string]*Session{}}
}

func rid() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Session) send(c *protocol.Control) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return protocol.WriteFrame(s.ctrl, c)
}

// Serve runs one session until it ends.
func (e *Edge) Serve(ctx context.Context, sess transport.Session) error {
	ctrl, err := sess.AcceptStream(ctx)
	if err != nil {
		return err
	}
	ctrl.SetDeadline(time.Now().Add(5 * time.Second))
	c, err := protocol.ReadControl(ctrl)
	if err != nil {
		return err
	}
	ctrl.SetDeadline(time.Time{})
	hello := c.GetHello()
	if hello == nil {
		return errors.New("first message was not Hello")
	}
	s := &Session{sess: sess, ctrl: ctrl, Tunnels: map[string]string{}, URLs: map[string]string{}}
	e.mu.Lock()
	e.Hellos = append(e.Hellos, hello)
	e.mu.Unlock()
	if e.Token != "" && hello.GetToken() != e.Token {
		s.send(protocol.ErrorMsg(protocol.ErrorCode_AUTH, "invalid token"))
		sess.Close("auth")
		return nil
	}
	s.ID = hello.GetResumeSessionId()
	if s.ID == "" {
		s.ID = rid()
	}
	e.mu.Lock()
	e.sessions[s.ID] = s
	e.mu.Unlock()
	if err := s.send(protocol.WelcomeMsg(&protocol.Welcome{SessionId: s.ID, Account: &protocol.Account{Email: "dev@example.test", Plan: "free"}, Limits: &protocol.Limits{MaxTunnels: 4}})); err != nil {
		return err
	}
	for {
		c, err := protocol.ReadControl(ctrl)
		if err != nil {
			return nil
		}
		switch m := c.GetMsg().(type) {
		case *protocol.Control_OpenTunnel:
			ot := m.OpenTunnel
			if e.Reject != nil {
				if code, msg := e.Reject(ot); code != protocol.ErrorCode_ERROR_UNSPECIFIED {
					s.send(protocol.ErrorMsg(code, msg))
					continue
				}
			}
			label := ot.GetRequestedSubdomain()
			if label == "" {
				label = "t" + rid()
			}
			tid := rid()
			url := fmt.Sprintf("https://%s.%s", label, e.Domain)
			s.Tunnels[ot.GetLocalId()], s.URLs[ot.GetLocalId()] = tid, url
			e.mu.Lock()
			e.byTunnel[tid] = s
			e.mu.Unlock()
			s.send(protocol.TunnelOpenedMsg(&protocol.TunnelOpened{LocalId: ot.GetLocalId(), TunnelId: tid, PublicUrl: url}))
		case *protocol.Control_Ping:
			s.send(protocol.PongMsg(m.Ping.GetNonce()))
		case *protocol.Control_CloseTunnel:
		}
	}
}

// Session returns the latest session for id, or any session if id is "".
func (e *Edge) Session(id string) *Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	if id != "" {
		return e.sessions[id]
	}
	for _, s := range e.sessions {
		return s
	}
	return nil
}

// OpenData opens a data stream for the tunnel with the given local id.
func (e *Edge) OpenData(ctx context.Context, s *Session, localID string) (net.Conn, error) {
	tid, ok := s.Tunnels[localID]
	if !ok {
		return nil, fmt.Errorf("no tunnel %q", localID)
	}
	st, err := s.sess.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	if err := protocol.WriteFrame(st, &protocol.StreamHeader{TunnelId: tid, RemoteAddr: "203.0.113.9:4444", Proto: protocol.Proto_HTTP, Tls: true}); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

// Notify sends a Notice to the session.
func (e *Edge) Notify(s *Session, kind protocol.NoticeKind, msg string) error {
	return s.send(protocol.NoticeMsg(kind, msg))
}

// GoAway asks the session to reconnect.
func (e *Edge) GoAway(s *Session) error { return s.send(protocol.GoAwayMsg("test", 0)) }

// Kill drops the session's transport without warning.
func (e *Edge) Kill(s *Session) { s.sess.Close("killed") }
