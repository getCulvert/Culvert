package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"google.golang.org/protobuf/proto"
)

const (
	// Version is the protocol version this package speaks.
	Version uint32 = 1
	// MinVersion is the oldest protocol version an edge still accepts.
	MinVersion uint32 = 1
	// ALPN is the TLS application protocol for client sessions.
	ALPN = "culvert/1"
	// MaxFrameSize is the largest frame either side accepts. Larger frames are
	// a protocol error and close the session.
	MaxFrameSize = 1 << 20
)

// ErrFrameTooLarge is returned when a frame's length prefix exceeds MaxFrameSize.
var ErrFrameTooLarge = errors.New("protocol: frame too large")

// WriteFrame writes m as one length-prefixed frame. It makes a single Write
// call so that concurrent writers serialised by a mutex never interleave.
func WriteFrame(w io.Writer, m proto.Message) error {
	body, err := proto.Marshal(m)
	if err != nil {
		return fmt.Errorf("protocol: marshal: %w", err)
	}
	if len(body) > MaxFrameSize {
		return ErrFrameTooLarge
	}
	buf := make([]byte, 4+len(body))
	binary.BigEndian.PutUint32(buf, uint32(len(body)))
	copy(buf[4:], body)
	_, err = w.Write(buf)
	return err
}

// ReadFrame reads one length-prefixed frame into m.
func ReadFrame(r io.Reader, m proto.Message) error {
	body, err := readRaw(r)
	if err != nil {
		return err
	}
	if err := proto.Unmarshal(body, m); err != nil {
		return fmt.Errorf("protocol: unmarshal: %w", err)
	}
	return nil
}

func readRaw(r io.Reader) ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n > MaxFrameSize {
		return nil, ErrFrameTooLarge
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return body, nil
}

// ReadControl reads one Control envelope. A frame with no message set is an error.
func ReadControl(r io.Reader) (*Control, error) {
	c := new(Control)
	if err := ReadFrame(r, c); err != nil {
		return nil, err
	}
	if c.GetMsg() == nil {
		return nil, errors.New("protocol: empty control message")
	}
	return c, nil
}

// ReadStreamHeader reads and validates the first frame of a data stream.
func ReadStreamHeader(r io.Reader) (*StreamHeader, error) {
	h := new(StreamHeader)
	if err := ReadFrame(r, h); err != nil {
		return nil, err
	}
	if h.GetTunnelId() == "" {
		return nil, errors.New("protocol: stream header without tunnel id")
	}
	if h.GetProto() == Proto_PROTO_UNSPECIFIED {
		return nil, errors.New("protocol: stream header without proto")
	}
	return h, nil
}

// Envelope helpers keep call sites short.

func HelloMsg(m *Hello) *Control     { return &Control{Msg: &Control_Hello{Hello: m}} }
func WelcomeMsg(m *Welcome) *Control { return &Control{Msg: &Control_Welcome{Welcome: m}} }
func ErrorMsg(code ErrorCode, msg string) *Control {
	return &Control{Msg: &Control_Error{Error: &Error{Code: code, Message: msg}}}
}
func OpenTunnelMsg(m *OpenTunnel) *Control { return &Control{Msg: &Control_OpenTunnel{OpenTunnel: m}} }
func TunnelOpenedMsg(m *TunnelOpened) *Control {
	return &Control{Msg: &Control_TunnelOpened{TunnelOpened: m}}
}
func CloseTunnelMsg(id string) *Control {
	return &Control{Msg: &Control_CloseTunnel{CloseTunnel: &CloseTunnel{TunnelId: id}}}
}
func NoticeMsg(kind NoticeKind, msg string) *Control {
	return &Control{Msg: &Control_Notice{Notice: &Notice{Kind: kind, Message: msg}}}
}
func GoAwayMsg(reason string, afterMs uint32) *Control {
	return &Control{Msg: &Control_GoAway{GoAway: &GoAway{Reason: reason, ReconnectAfterMs: afterMs}}}
}
func PingMsg(nonce uint64) *Control { return &Control{Msg: &Control_Ping{Ping: &Ping{Nonce: nonce}}} }
func PongMsg(nonce uint64) *Control { return &Control{Msg: &Control_Pong{Pong: &Pong{Nonce: nonce}}} }
