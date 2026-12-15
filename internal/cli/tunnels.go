package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/getCulvert/Culvert/internal/api"
	"github.com/getCulvert/Culvert/internal/auth"
	"github.com/getCulvert/Culvert/internal/config"
	"github.com/getCulvert/Culvert/internal/dialer"
	"github.com/getCulvert/Culvert/internal/inspector"
	"github.com/getCulvert/Culvert/internal/proxy"
	"github.com/getCulvert/Culvert/internal/tunnel"
	"github.com/getCulvert/Culvert/internal/update"
	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/spf13/cobra"
)

type httpFlags struct {
	subdomain   string
	hostHeader  string
	inspect     bool
	inspectAddr string
	logFormat   string
	insecure    bool
}

func newHTTP() *cobra.Command {
	var f httpFlags
	cmd := &cobra.Command{
		Use:     "http <port|host:port|https://host:port>",
		Short:   "Open an HTTP tunnel",
		Example: "  culvert http 3000\n  culvert http 3000 --subdomain cal\n  culvert http 192.168.1.20:8123 --host-header rewrite",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target, err := config.ParseTarget(args[0])
			if err != nil {
				return exitf(ExitConfig, "%v", err)
			}
			if f.subdomain != "" && !config.ValidSubdomain(f.subdomain) {
				return exitf(ExitConfig, "--subdomain must be 3-40 characters of a-z, 0-9 and -, not starting or ending with -")
			}
			if f.logFormat != "text" && f.logFormat != "json" {
				return exitf(ExitConfig, "--log must be text or json")
			}
			file, _ := loadConfigQuiet()
			var flagInspect *bool
			if cmd.Flags().Changed("inspect") {
				flagInspect = &f.inspect
			}
			enabled, addr := config.InspectorSettings(file, flagInspect, f.inspectAddr)
			t := config.Tunnel{Name: "http", Proto: "http", Target: target, Subdomain: f.subdomain, HostHeader: f.hostHeader, InsecureTarget: f.insecure}
			return runTunnels([]config.Tunnel{t}, enabled, addr, newPrinter(f.logFormat, noColor))
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.subdomain, "subdomain", "", "use one of your reserved subdomains (or reserve it if you have a free slot)")
	fl.StringVar(&f.hostHeader, "host-header", "", `rewrite the Host header sent to your app ("rewrite" = the target's host)`)
	fl.BoolVar(&f.inspect, "inspect", true, "request inspector")
	fl.StringVar(&f.inspectAddr, "inspect-addr", "", "inspector address (default 127.0.0.1:4040)")
	fl.StringVar(&f.logFormat, "log", "text", "output format: text or json")
	fl.BoolVar(&f.insecure, "insecure-target", false, "skip certificate checks for an https:// target")
	return cmd
}

func newTCP() *cobra.Command {
	return &cobra.Command{
		Use:   "tcp <port|host:port>",
		Short: "Open a TCP tunnel (coming soon)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return exitf(ExitUnavailable, "TCP tunnels are coming soon.")
		},
	}
}

func newStart() *cobra.Command {
	var all bool
	var logFormat string
	cmd := &cobra.Command{
		Use:   "start [name...]",
		Short: "Start tunnels from the config file (all of them if no names are given)",
		RunE: func(cmd *cobra.Command, args []string) error {
			path := config.Path(configFlag)
			file, warns, err := config.Load(path)
			if errors.Is(err, os.ErrNotExist) {
				return exitf(ExitConfig, "no config file at %s. See https://getculvert.com/docs/config", path)
			}
			if err != nil {
				return err
			}
			p := newPrinter(logFormat, noColor)
			for _, w := range warns {
				p.warn("%s: %s", path, w)
			}
			var chosen []config.Tunnel
			if len(args) == 0 || all {
				chosen = file.Tunnels
			} else {
				byName := map[string]config.Tunnel{}
				for _, t := range file.Tunnels {
					byName[t.Name] = t
				}
				for _, n := range args {
					t, ok := byName[n]
					if !ok {
						return exitf(ExitConfig, "no tunnel named %q in %s", n, path)
					}
					chosen = append(chosen, t)
				}
			}
			if len(chosen) == 0 {
				return exitf(ExitConfig, "%s defines no tunnels", path)
			}
			for _, t := range chosen {
				if t.Proto == "tcp" {
					return exitf(ExitUnavailable, "tunnel %q: TCP tunnels are coming soon.", t.Name)
				}
			}
			enabled, addr := config.InspectorSettings(file, nil, "")
			return runTunnels(chosen, enabled, addr, p)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "start every tunnel (the default when no names are given)")
	cmd.Flags().StringVar(&logFormat, "log", "text", "output format: text or json")
	return cmd
}

func loadConfigQuiet() (*config.File, error) {
	f, _, err := config.Load(config.Path(configFlag))
	if err != nil {
		return nil, err
	}
	return f, nil
}

func runTunnels(tunnels []config.Tunnel, inspectOn bool, inspectAddr string, p *printer) error {
	token, _, err := auth.Resolve(tokenFlag)
	if err != nil {
		return &ExitErr{Code: ExitAuth, Err: err}
	}
	d, err := dialer.FromEnv()
	if err != nil {
		return exitf(ExitConfig, "%v", err)
	}

	var store *inspector.Store
	var insp *inspector.Server
	forwarders := map[string]*proxy.Forwarder{}
	if inspectOn {
		store = inspector.NewStore()
		insp, err = inspector.Listen(inspectAddr, store, func(ctx context.Context, e *inspector.Entry, ed *inspector.Edits) (*inspector.Entry, error) {
			f := forwarders[e.Tunnel]
			if f == nil {
				return nil, errors.New("that tunnel isn't running")
			}
			return f.Replay(ctx, e, ed)
		})
		if err != nil {
			p.warn("request inspector disabled: %v", err)
		} else {
			defer insp.Close()
			if insp.Exposed() {
				p.warn("the inspector is listening on %s, which other machines may reach. It shows full requests.", inspectAddr)
			}
		}
	}

	multi := len(tunnels) > 1
	info := map[string]tunnelInfo{}
	var specs []tunnel.Spec
	for _, t := range tunnels {
		f := &proxy.Forwarder{Name: t.Name, Target: t.Target, HostHeader: t.HostHeader, Insecure: t.InsecureTarget, Store: store}
		target := t.Target.String()
		f.OnEvent = func(e proxy.Event) { p.request(e, f.Target.Host, multi) }
		forwarders[t.Name] = f
		info[t.Name] = tunnelInfo{name: t.Name, target: target}
		specs = append(specs, tunnel.Spec{
			Name: t.Name, Proto: protocol.Proto_HTTP, Subdomain: t.Subdomain,
			Serve: func(conn net.Conn, h *protocol.StreamHeader) { f.Serve(conn, h.GetRemoteAddr()) },
		})
	}
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })

	inspURL := ""
	if insp != nil {
		inspURL = insp.URL()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		if msg := update.Check(ctx, api.Base(), config.Home(), version, time.Now()); msg != "" {
			p.updateAvailable(msg)
		}
	}()
	err = tunnel.Run(ctx, tunnel.Options{
		Dial:          d.Dial,
		Token:         token,
		ClientVersion: version,
		Tunnels:       specs,
		OnEvent:       func(e tunnel.Event) { p.tunnelEvent(e, info, inspURL) },
	})
	var te *tunnel.Error
	if errors.As(err, &te) {
		return &ExitErr{Code: exitCode(te), Err: errors.New(explain(te))}
	}
	return err
}

func explain(e *tunnel.Error) string {
	switch e.Code {
	case protocol.ErrorCode_AUTH:
		if strings.Contains(e.Msg, "revoked") || strings.Contains(e.Msg, "deleted") {
			return e.Msg // ended mid-session: say why
		}
		return "your token was rejected. Run culvert login, or check CULVERT_TOKEN."
	case protocol.ErrorCode_PROTOCOL_VERSION:
		return "this version of culvert is too old. Please update culvert."
	case protocol.ErrorCode_FEATURE_DISABLED:
		if e.Msg != "" {
			return e.Msg
		}
		return "that feature is coming soon."
	}
	msg := e.Error()
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return msg
}
