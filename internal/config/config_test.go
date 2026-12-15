package config

import (
	"errors"
	"strings"
	"testing"
)

func TestParseTarget(t *testing.T) {
	cases := map[string]string{
		"3000":                   "http://localhost:3000",
		"127.0.0.1:8080":         "http://127.0.0.1:8080",
		"https://localhost:8443": "https://localhost:8443",
		"http://app:3000":        "http://app:3000",
		"https://example.test":   "https://example.test:443",
		":9000":                  "http://localhost:9000",
	}
	for in, want := range cases {
		got, err := ParseTarget(in)
		if err != nil || got.String() != want {
			t.Errorf("%s: got %v, %v; want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "0", "70000", "ftp://x:1", "http://x:1/path", "localhost"} {
		if _, err := ParseTarget(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestParseFile(t *testing.T) {
	src := `version: 1
inspector:
  enabled: true
  addr: 127.0.0.1:4041
tunnels:
  web:
    proto: http
    target: 3000
    subdomain: cal
  api:
    proto: http
    target: 127.0.0.1:8080
    subdomain: cal-api
    host_header: rewrite
    colour: blue
future_key: 1
`
	f, warns, err := Parse("c.yml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Tunnels) != 2 || f.Tunnels[0].Name != "api" || f.Tunnels[1].Target.String() != "http://localhost:3000" {
		t.Fatalf("tunnels: %+v", f.Tunnels)
	}
	if f.Tunnels[0].HostHeader != "rewrite" || f.Inspector.Addr != "127.0.0.1:4041" {
		t.Fatalf("fields: %+v", f)
	}
	if len(warns) != 2 || warns[0].Line != 15 || warns[1].Line != 16 {
		t.Fatalf("warnings: %+v", warns)
	}
}

func TestParseErrorsHaveLines(t *testing.T) {
	src := `tunnels:
  web:
    proto: udp
    target: nope
    subdomain: -bad-
  api:
    proto: http
`
	_, _, err := Parse("c.yml", []byte(src))
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("got %v", err)
	}
	lines := map[int]bool{}
	for _, p := range ve.Problems {
		lines[p.Line] = true
	}
	for _, l := range []int{3, 4, 5, 6} {
		if !lines[l] {
			t.Errorf("missing problem on line %d: %v", l, ve)
		}
	}
	if !strings.Contains(ve.Error(), "line 3") {
		t.Errorf("message: %s", ve)
	}
}

func TestInspectorMergeOrder(t *testing.T) {
	f := &File{}
	off := false
	f.Inspector.Enabled = &off
	f.Inspector.Addr = "127.0.0.1:5000"
	if en, addr := InspectorSettings(f, nil, ""); en || addr != "127.0.0.1:5000" {
		t.Fatalf("file: %v %s", en, addr)
	}
	t.Setenv("CULVERT_INSPECT", "true")
	t.Setenv("CULVERT_INSPECT_ADDR", "127.0.0.1:6000")
	if en, addr := InspectorSettings(f, nil, ""); !en || addr != "127.0.0.1:6000" {
		t.Fatalf("env: %v %s", en, addr)
	}
	if en, addr := InspectorSettings(f, &off, "127.0.0.1:7000"); en || addr != "127.0.0.1:7000" {
		t.Fatalf("flags: %v %s", en, addr)
	}
}

func TestValidSubdomain(t *testing.T) {
	for _, ok := range []string{"cal", "cal-api", "a1b", strings.Repeat("a", 40)} {
		if !ValidSubdomain(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"ab", "-ab", "ab-", "Cal", "a_b", strings.Repeat("a", 41)} {
		if ValidSubdomain(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}
