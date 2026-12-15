// Package config loads ~/.culvert/config.yml and merges
// defaults < config file < CULVERT_* env vars < flags (client.md A5).
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const DefaultInspectAddr = "127.0.0.1:4040"

// Home is the Culvert state directory (~/.culvert, or $CULVERT_HOME).
func Home() string {
	if h := os.Getenv("CULVERT_HOME"); h != "" {
		return h
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, ".culvert")
}

// DefaultPath is the config file location unless --config or CULVERT_CONFIG say otherwise.
func DefaultPath() string { return filepath.Join(Home(), "config.yml") }

// Path resolves the config file path: flag, then CULVERT_CONFIG, then the default.
func Path(flag string) string {
	if flag != "" {
		return flag
	}
	if p := os.Getenv("CULVERT_CONFIG"); p != "" {
		return p
	}
	return DefaultPath()
}

// Target is where a tunnel forwards to.
type Target struct {
	Scheme string // http or https
	Host   string // host:port
}

func (t Target) String() string { return t.Scheme + "://" + t.Host }

// ParseTarget accepts "3000", "host:port", "http://host:port" or "https://host:port".
func ParseTarget(s string) (Target, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Target{}, errors.New("target is empty")
	}
	if p, err := strconv.Atoi(s); err == nil {
		if p < 1 || p > 65535 {
			return Target{}, fmt.Errorf("port %d is out of range", p)
		}
		return Target{Scheme: "http", Host: net.JoinHostPort("localhost", s)}, nil
	}
	scheme := "http"
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return Target{}, fmt.Errorf("invalid target %q", s)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return Target{}, fmt.Errorf("target scheme must be http or https, not %q", u.Scheme)
		}
		if u.Path != "" && u.Path != "/" {
			return Target{}, fmt.Errorf("target %q must not include a path", s)
		}
		scheme, s = u.Scheme, u.Host
		if u.Port() == "" {
			if scheme == "https" {
				s = net.JoinHostPort(u.Hostname(), "443")
			} else {
				s = net.JoinHostPort(u.Hostname(), "80")
			}
		}
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return Target{}, fmt.Errorf("invalid target %q: use a port, host:port or https://host:port", s)
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return Target{}, fmt.Errorf("invalid port in target %q", s)
	}
	if host == "" {
		host = "localhost"
	}
	return Target{Scheme: scheme, Host: net.JoinHostPort(host, port)}, nil
}

// Tunnel is one fully resolved tunnel.
type Tunnel struct {
	Name           string
	Proto          string // "http" or "tcp"
	Target         Target
	Subdomain      string
	HostHeader     string // "", "rewrite" or a literal value
	InsecureTarget bool
}

// File is the parsed config file.
type File struct {
	Version   int
	Inspector struct {
		Enabled *bool
		Addr    string
	}
	Tunnels []Tunnel // sorted by name
}

// Problem is a config error or warning with its line number.
type Problem struct {
	Line int
	Msg  string
}

func (p Problem) String() string {
	if p.Line > 0 {
		return fmt.Sprintf("line %d: %s", p.Line, p.Msg)
	}
	return p.Msg
}

// ValidationError lists every problem found in a config file.
type ValidationError struct {
	Path     string
	Problems []Problem
}

func (e *ValidationError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s has %d error(s):", e.Path, len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  " + p.String())
	}
	return b.String()
}

var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{1,38}[a-z0-9])$`)

// ValidSubdomain reports whether s is a syntactically valid label (client.md B6).
// The edge applies the blocklist and ownership rules.
func ValidSubdomain(s string) bool { return labelRe.MatchString(s) }

// Load reads and validates the file at path. A missing file returns
// os.ErrNotExist. Unknown keys are warnings, not errors.
func Load(path string) (*File, []Problem, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return Parse(path, data)
}

// Parse validates config file contents.
func Parse(path string, data []byte) (*File, []Problem, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, nil, &ValidationError{Path: path, Problems: []Problem{{Msg: strings.TrimPrefix(err.Error(), "yaml: ")}}}
	}
	f := &File{Version: 1}
	var warns, errs []Problem
	if len(doc.Content) == 0 {
		return f, nil, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil, nil, &ValidationError{Path: path, Problems: []Problem{{Line: root.Line, Msg: "the file must be a mapping"}}}
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		switch k.Value {
		case "version":
			n, err := strconv.Atoi(v.Value)
			if err != nil || n != 1 {
				errs = append(errs, Problem{v.Line, "version must be 1"})
			}
			f.Version = n
		case "inspector":
			parseInspector(f, v, &warns, &errs)
		case "tunnels":
			parseTunnels(f, v, &warns, &errs)
		default:
			warns = append(warns, Problem{k.Line, fmt.Sprintf("unknown key %q (ignored)", k.Value)})
		}
	}
	sort.Slice(f.Tunnels, func(i, j int) bool { return f.Tunnels[i].Name < f.Tunnels[j].Name })
	if len(errs) > 0 {
		return nil, warns, &ValidationError{Path: path, Problems: errs}
	}
	return f, warns, nil
}

func parseInspector(f *File, v *yaml.Node, warns, errs *[]Problem) {
	if v.Kind != yaml.MappingNode {
		*errs = append(*errs, Problem{v.Line, "inspector must be a mapping"})
		return
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		k, val := v.Content[i], v.Content[i+1]
		switch k.Value {
		case "enabled":
			b, err := strconv.ParseBool(val.Value)
			if err != nil {
				*errs = append(*errs, Problem{val.Line, "inspector.enabled must be true or false"})
				continue
			}
			f.Inspector.Enabled = &b
		case "addr":
			if _, _, err := net.SplitHostPort(val.Value); err != nil {
				*errs = append(*errs, Problem{val.Line, "inspector.addr must be host:port"})
				continue
			}
			f.Inspector.Addr = val.Value
		default:
			*warns = append(*warns, Problem{k.Line, fmt.Sprintf("unknown key inspector.%s (ignored)", k.Value)})
		}
	}
}

func parseTunnels(f *File, v *yaml.Node, warns, errs *[]Problem) {
	if v.Kind != yaml.MappingNode {
		*errs = append(*errs, Problem{v.Line, "tunnels must be a mapping of name: settings"})
		return
	}
	for i := 0; i+1 < len(v.Content); i += 2 {
		name, body := v.Content[i], v.Content[i+1]
		t := Tunnel{Name: name.Value, Proto: "http"}
		if body.Kind != yaml.MappingNode {
			*errs = append(*errs, Problem{body.Line, fmt.Sprintf("tunnel %q must be a mapping", name.Value)})
			continue
		}
		hasTarget := false
		for j := 0; j+1 < len(body.Content); j += 2 {
			k, val := body.Content[j], body.Content[j+1]
			switch k.Value {
			case "proto":
				if val.Value != "http" && val.Value != "tcp" {
					*errs = append(*errs, Problem{val.Line, fmt.Sprintf("tunnel %q: proto must be http or tcp", name.Value)})
				}
				t.Proto = val.Value
			case "target":
				tg, err := ParseTarget(val.Value)
				if err != nil {
					*errs = append(*errs, Problem{val.Line, fmt.Sprintf("tunnel %q: %v", name.Value, err)})
				}
				t.Target, hasTarget = tg, true
			case "subdomain":
				if !ValidSubdomain(val.Value) {
					*errs = append(*errs, Problem{val.Line, fmt.Sprintf("tunnel %q: subdomain must be 3-40 characters of a-z, 0-9 and -, not starting or ending with -", name.Value)})
				}
				t.Subdomain = val.Value
			case "host_header":
				t.HostHeader = val.Value
			case "insecure_target":
				b, err := strconv.ParseBool(val.Value)
				if err != nil {
					*errs = append(*errs, Problem{val.Line, fmt.Sprintf("tunnel %q: insecure_target must be true or false", name.Value)})
				}
				t.InsecureTarget = b
			default:
				*warns = append(*warns, Problem{k.Line, fmt.Sprintf("tunnel %q: unknown key %q (ignored)", name.Value, k.Value)})
			}
		}
		if !hasTarget {
			*errs = append(*errs, Problem{name.Line, fmt.Sprintf("tunnel %q: target is required", name.Value)})
		}
		f.Tunnels = append(f.Tunnels, t)
	}
}

// InspectorSettings applies defaults < file < env < flags for the inspector.
func InspectorSettings(f *File, flagEnabled *bool, flagAddr string) (enabled bool, addr string) {
	enabled, addr = true, DefaultInspectAddr
	if f != nil {
		if f.Inspector.Enabled != nil {
			enabled = *f.Inspector.Enabled
		}
		if f.Inspector.Addr != "" {
			addr = f.Inspector.Addr
		}
	}
	if v := os.Getenv("CULVERT_INSPECT"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			enabled = b
		}
	}
	if v := os.Getenv("CULVERT_INSPECT_ADDR"); v != "" {
		addr = v
	}
	if flagEnabled != nil {
		enabled = *flagEnabled
	}
	if flagAddr != "" {
		addr = flagAddr
	}
	return enabled, addr
}
