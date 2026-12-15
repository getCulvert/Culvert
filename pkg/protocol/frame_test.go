package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"google.golang.org/protobuf/proto"
)

func TestControlRoundTrip(t *testing.T) {
	msgs := []*Control{
		HelloMsg(&Hello{ProtocolVersion: Version, ClientVersion: "1.0.0", Os: "darwin", Arch: "arm64", Token: "cul_x"}),
		WelcomeMsg(&Welcome{SessionId: "s1", Account: &Account{Email: "a@b.c", Plan: "free"}, Limits: &Limits{MaxTunnels: 4}}),
		ErrorMsg(ErrorCode_LIMIT_TUNNELS, "too many"),
		OpenTunnelMsg(&OpenTunnel{LocalId: "web", Proto: Proto_HTTP, RequestedSubdomain: "cal"}),
		TunnelOpenedMsg(&TunnelOpened{LocalId: "web", TunnelId: "t1", PublicUrl: "https://cal.culvert.app"}),
		CloseTunnelMsg("t1"),
		NoticeMsg(NoticeKind_BANDWIDTH_80, "80% used"),
		GoAwayMsg("deploy", 0),
		PingMsg(7),
		PongMsg(7),
	}
	var buf bytes.Buffer
	for _, m := range msgs {
		if err := WriteFrame(&buf, m); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range msgs {
		got, err := ReadControl(&buf)
		if err != nil {
			t.Fatalf("msg %d: %v", i, err)
		}
		if !proto.Equal(got, want) {
			t.Fatalf("msg %d: got %v want %v", i, got, want)
		}
	}
	if _, err := ReadControl(&buf); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF at end, got %v", err)
	}
}

func TestFrameTooLarge(t *testing.T) {
	var hdr [4]byte
	binary.BigEndian.PutUint32(hdr[:], MaxFrameSize+1)
	if _, err := ReadControl(bytes.NewReader(hdr[:])); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestTruncatedFrame(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, PingMsg(1))
	b := buf.Bytes()[:buf.Len()-1]
	if _, err := ReadControl(bytes.NewReader(b)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("got %v", err)
	}
}

func TestEmptyControlRejected(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, &Control{})
	if _, err := ReadControl(&buf); err == nil {
		t.Fatal("expected error")
	}
}

func TestStreamHeader(t *testing.T) {
	var buf bytes.Buffer
	want := &StreamHeader{TunnelId: "t1", RemoteAddr: "1.2.3.4:5", Proto: Proto_HTTP, Tls: true}
	_ = WriteFrame(&buf, want)
	got, err := ReadStreamHeader(&buf)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("got %v, %v", got, err)
	}
	buf.Reset()
	_ = WriteFrame(&buf, &StreamHeader{Proto: Proto_HTTP})
	if _, err := ReadStreamHeader(&buf); err == nil {
		t.Fatal("expected error for missing tunnel id")
	}
}

func FuzzReadControl(f *testing.F) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, HelloMsg(&Hello{ProtocolVersion: 1, Token: "cul_abc"}))
	f.Add(buf.Bytes())
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, data []byte) {
		c, err := ReadControl(bytes.NewReader(data))
		if err != nil {
			return
		}
		// Anything we accept must re-encode and decode to the same message.
		var out bytes.Buffer
		if err := WriteFrame(&out, c); err != nil {
			t.Fatal(err)
		}
		c2, err := ReadControl(&out)
		if err != nil || !proto.Equal(c, c2) {
			t.Fatalf("re-decode mismatch: %v", err)
		}
	})
}

func FuzzReadStreamHeader(f *testing.F) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, &StreamHeader{TunnelId: "t", Proto: Proto_HTTP, Tls: true})
	f.Add(buf.Bytes())
	f.Add([]byte{0, 0, 0, 2, 0x0a, 0x00})
	f.Fuzz(func(t *testing.T, data []byte) {
		h, err := ReadStreamHeader(bytes.NewReader(data))
		if err == nil && (h.GetTunnelId() == "" || h.GetProto() == Proto_PROTO_UNSPECIFIED) {
			t.Fatal("accepted an invalid header")
		}
	})
}
