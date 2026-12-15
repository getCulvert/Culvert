package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/getCulvert/Culvert/internal/proxy"
	"github.com/getCulvert/Culvert/internal/tunnel"
	"golang.org/x/term"
)

// printer writes terminal output (client.md A4): text with colour on a TTY,
// plain text otherwise, or one JSON object per event with --log json.
type printer struct {
	mu    sync.Mutex
	out   io.Writer
	json  bool
	color bool
	tty   bool
	// warned502 avoids repeating the "is your app running?" hint per request.
	warned502 map[string]time.Time
	shown100  bool
	// The version-check notice waits until the URLs are printed.
	online       bool
	updateNotice string
}

// updateAvailable prints the new-version line once the tunnel is online.
func (p *printer) updateAvailable(msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.online {
		p.printUpdate(msg)
		return
	}
	p.updateNotice = msg
}

func (p *printer) printUpdate(msg string) {
	if p.json {
		p.emit(map[string]any{"event": "update_available", "message": msg})
		return
	}
	fmt.Fprintln(os.Stderr, p.c(cDim, "↑ "+msg))
}

func newPrinter(logFormat string, noColor bool) *printer {
	tty := term.IsTerminal(int(os.Stdout.Fd()))
	p := &printer{out: os.Stdout, json: logFormat == "json", tty: tty, warned502: map[string]time.Time{}}
	p.color = tty && !noColor && !p.json && os.Getenv("NO_COLOR") == ""
	return p
}

const (
	cReset  = "\033[0m"
	cGreen  = "\033[32m"
	cYellow = "\033[33m"
	cRed    = "\033[31m"
	cCyan   = "\033[36m"
	cDim    = "\033[2m"
	cBold   = "\033[1m"
	cOrange = "\033[38;5;208m"
)

func (p *printer) c(code, s string) string {
	if !p.color {
		return s
	}
	return code + s + cReset
}

func (p *printer) emit(fields map[string]any) {
	fields["time"] = time.Now().UTC().Format(time.RFC3339Nano)
	b, _ := json.Marshal(fields)
	fmt.Fprintln(p.out, string(b))
}

func (p *printer) width() int {
	if p.tty {
		if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 40 {
			return w
		}
	}
	return 100
}

type tunnelInfo struct {
	name, target string
}

func (p *printer) tunnelEvent(e tunnel.Event, info map[string]tunnelInfo, inspectorURL string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e.Kind == tunnel.Online {
		defer func() {
			p.online = true
			if p.updateNotice != "" {
				p.printUpdate(p.updateNotice)
				p.updateNotice = ""
			}
		}()
	}
	if p.json {
		f := map[string]any{}
		switch e.Kind {
		case tunnel.Online, tunnel.Reconnected:
			if e.Kind == tunnel.Online {
				f["event"] = "online"
			} else {
				f["event"] = "reconnected"
			}
			var ts []map[string]string
			for _, t := range e.Tunnels {
				ts = append(ts, map[string]string{"name": t.Name, "url": t.URL, "target": info[t.Name].target})
			}
			f["tunnels"], f["transport"] = ts, string(e.Transport)
			if inspectorURL != "" {
				f["inspector"] = inspectorURL
			}
		case tunnel.Reconnecting:
			f["event"] = "reconnecting"
			if e.Err != nil {
				f["error"] = e.Err.Error()
			}
		case tunnel.Notice:
			f["event"], f["kind"], f["message"] = "notice", e.Notice.String(), e.Message
		case tunnel.Warning:
			f["event"], f["message"] = "warning", e.Message
			if e.Err != nil {
				f["error"] = e.Err.Error()
			}
		}
		p.emit(f)
		return
	}
	switch e.Kind {
	case tunnel.Online:
		fmt.Fprintln(p.out, p.c(cGreen, "✓")+" Tunnel online")
		multi := len(e.Tunnels) > 1
		for _, t := range e.Tunnels {
			if multi {
				fmt.Fprintf(p.out, "  %-8s %s  →  %s\n", t.Name, p.c(cBold, t.URL), info[t.Name].target)
			} else {
				fmt.Fprintf(p.out, "  %s  →  %s\n", p.c(cBold, t.URL), info[t.Name].target)
			}
		}
		if inspectorURL != "" {
			fmt.Fprintf(p.out, "  Inspector: %s\n", inspectorURL)
		}
		fmt.Fprintln(p.out)
	case tunnel.Reconnecting:
		fmt.Fprintln(p.out, p.c(cYellow, "↻")+" Reconnecting…")
	case tunnel.Reconnected:
		fmt.Fprintln(p.out, p.c(cGreen, "✓")+" Reconnected (same URL)")
	case tunnel.Notice:
		if e.Notice.String() == "BANDWIDTH_100" {
			if p.shown100 {
				return
			}
			p.shown100 = true
		}
		fmt.Fprintln(p.out, p.c(cYellow, "! "+e.Message))
	case tunnel.Warning:
		msg := e.Message
		if e.Err != nil && verbose {
			msg += " (" + e.Err.Error() + ")"
		}
		fmt.Fprintln(p.out, p.c(cYellow, "! "+msg))
	}
}

func (p *printer) request(e proxy.Event, target string, multi bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ms := float64(e.Duration.Microseconds()) / 1000
	if p.json {
		f := map[string]any{"event": "request", "tunnel": e.Tunnel, "method": e.Method, "path": e.Path, "status": e.Status, "duration_ms": ms}
		if e.Err != nil {
			f["error"] = e.Err.Error()
		}
		if e.Upgrade {
			f["upgrade"] = true
		}
		if e.Replay {
			f["replay"] = true
		}
		p.emit(f)
		return
	}
	status := "ERR"
	if e.Status > 0 {
		status = fmt.Sprint(e.Status)
	}
	col := cDim
	switch {
	case e.Status >= 500 || e.Status == 0:
		col = cRed
	case e.Status >= 400:
		col = cYellow
	case e.Status >= 300:
		col = cCyan
	case e.Status >= 200:
		col = cGreen
	}
	prefix := "  "
	if multi {
		prefix = fmt.Sprintf("  %-8s ", e.Tunnel)
	}
	pathW := p.width() - len(prefix) - 5 - 2 - 5 - 9
	if pathW > 48 {
		pathW = 48
	}
	if pathW < 10 {
		pathW = 10
	}
	path := e.Path
	if len([]rune(path)) > pathW {
		path = string([]rune(path)[:pathW-1]) + "…"
	}
	tag := ""
	if e.Replay {
		tag = p.c(cDim, "  replay")
	}
	if e.Upgrade && e.Status == 101 {
		tag = p.c(cDim, "  websocket")
	}
	fmt.Fprintf(p.out, "%s%-5s %-*s %s %8s%s\n", prefix, e.Method, pathW, path, p.c(col, fmt.Sprintf("%3s", status)), formatMs(ms), tag)
	if e.Err != nil && e.Status == 0 || e.Status == 502 && e.Err != nil {
		if t, ok := p.warned502[target]; !ok || time.Since(t) > 10*time.Second {
			p.warned502[target] = time.Now()
			fmt.Fprintln(p.out, p.c(cYellow, fmt.Sprintf("  ! Culvert can't reach %s. Is your app running?", target)))
		}
	}
}

func formatMs(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.1fs", ms/1000)
	}
	return fmt.Sprintf("%.0fms", ms)
}

func (p *printer) warn(format string, a ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	msg := fmt.Sprintf(format, a...)
	if p.json {
		p.emit(map[string]any{"event": "warning", "message": msg})
		return
	}
	fmt.Fprintln(os.Stderr, p.c(cYellow, "! "+msg))
}
