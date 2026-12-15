package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/getCulvert/Culvert/internal/api"
	"github.com/getCulvert/Culvert/internal/auth"
	"github.com/getCulvert/Culvert/internal/config"
	"github.com/spf13/cobra"
)

func userAgent() string {
	return fmt.Sprintf("culvert/%s (%s; %s)", version, runtime.GOOS, runtime.GOARCH)
}

func apiClient() (*api.Client, error) {
	token, _, err := auth.Resolve(tokenFlag)
	if err != nil {
		return nil, &ExitErr{Code: ExitAuth, Err: err}
	}
	return api.New(token, userAgent()), nil
}

func apiErr(err error) error {
	if errors.Is(err, api.ErrUnauthorized) {
		return &ExitErr{Code: ExitAuth, Err: err}
	}
	return err
}

func openBrowser(url string) error {
	if runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
		return errors.New("no display")
	}
	if os.Getenv("SSH_CONNECTION") != "" {
		return errors.New("over ssh")
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func newLogin() *cobra.Command {
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in through your browser",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c := api.New("", userAgent())
			ctx, cancel := context.WithTimeout(cmd.Context(), 11*time.Minute)
			defer cancel()
			browser := openBrowser
			if noBrowser {
				browser = nil
			}
			info := fmt.Sprintf("culvert %s · %s/%s", cmd.Root().Version, runtime.GOOS, runtime.GOARCH)
			token, email, err := auth.Login(ctx, c, info, browser, func(dc *auth.DeviceCode, opened bool) {
				if opened {
					fmt.Printf("Opened your browser to log in. Check that it shows this code:\n\n    %s\n\n", dc.UserCode)
				} else {
					fmt.Printf("Open this link on any device to log in:\n\n    %s\n\nand check that it shows this code:\n\n    %s\n\n", dc.VerificationURL, dc.UserCode)
				}
				fmt.Println("Waiting for you to approve…")
			})
			if err != nil {
				return &ExitErr{Code: ExitAuth, Err: err}
			}
			where, err := auth.Save(token, email)
			if err != nil {
				return err
			}
			fmt.Printf("✓ Logged in as %s (token saved in %s)\n", email, where)
			return nil
		},
	}
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the login link instead of opening a browser")
	return cmd
}

func newLogout() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Revoke this machine's token and remove it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			token, src, err := auth.Resolve("")
			if errors.Is(err, auth.ErrNoToken) {
				fmt.Println("Not logged in.")
				return nil
			}
			if err == nil {
				ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
				defer cancel()
				if rerr := api.New(token, userAgent()).RevokeToken(ctx); rerr != nil && !errors.Is(rerr, api.ErrUnauthorized) {
					fmt.Fprintf(os.Stderr, "! Couldn't revoke the token on the server (%v). Revoke it from the dashboard.\n", rerr)
				}
			}
			if src == "CULVERT_TOKEN" {
				fmt.Println("The token came from CULVERT_TOKEN; unset it to stop using it.")
			}
			if err := auth.Delete(); err != nil {
				return err
			}
			fmt.Println("✓ Logged out")
			return nil
		},
	}
}

func humanBytes(n int64) string {
	const gb = 1 << 30
	if n >= gb {
		return fmt.Sprintf("%.1f GB", float64(n)/gb)
	}
	return fmt.Sprintf("%.0f MB", float64(n)/(1<<20))
}

func newStatus() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show account, plan, usage this month and active tunnels",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := apiClient()
			if err != nil {
				return err
			}
			me, err := c.Me(cmd.Context())
			if err != nil {
				return apiErr(err)
			}
			used := me.Usage.BytesIn + me.Usage.BytesOut
			fmt.Printf("Account:  %s\nPlan:     %s\nUsage:    %s of %s this month", me.Email, me.Plan, humanBytes(used), humanBytes(me.Limits.BandwidthBytesMonth))
			if me.Usage.State == "over_limit" {
				fmt.Print(" (over the limit: traffic is slowed down)")
			}
			fmt.Printf("\nTunnels:  %d of %d active\n", len(me.Tunnels), me.Limits.MaxTunnels)
			for _, t := range me.Tunnels {
				fmt.Printf("  https://%s  (%s, since %s)\n", t.Hostname, t.Proto, t.OpenedAt.Local().Format("15:04"))
			}
			return nil
		},
	}
}

func newSubdomains() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "subdomains",
		Short: "List, reserve and release your subdomains",
	}
	list := &cobra.Command{
		Use: "list", Short: "List reserved subdomains", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := apiClient()
			if err != nil {
				return err
			}
			subs, err := c.Subdomains(cmd.Context())
			if err != nil {
				return apiErr(err)
			}
			if len(subs) == 0 {
				fmt.Println("No reserved subdomains yet.")
			}
			for _, s := range subs {
				fmt.Printf("%s.culvert.app\n", s.Name)
			}
			return nil
		},
	}
	reserve := &cobra.Command{
		Use: "reserve <name>", Short: "Reserve a subdomain", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !config.ValidSubdomain(args[0]) {
				return exitf(ExitConfig, "subdomains are 3-40 characters of a-z, 0-9 and -, not starting or ending with -")
			}
			c, err := apiClient()
			if err != nil {
				return err
			}
			if err := c.ReserveSubdomain(cmd.Context(), args[0]); err != nil {
				var ae *api.Error
				if errors.As(err, &ae) && (ae.Status == 409 || ae.Status == 403) {
					return &ExitErr{Code: ExitLimit, Err: err}
				}
				return apiErr(err)
			}
			fmt.Printf("✓ Reserved %s.culvert.app\n", args[0])
			return nil
		},
	}
	release := &cobra.Command{
		Use: "release <name>", Short: "Release a subdomain", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := apiClient()
			if err != nil {
				return err
			}
			if err := c.ReleaseSubdomain(cmd.Context(), args[0]); err != nil {
				return apiErr(err)
			}
			fmt.Printf("✓ Released %s.culvert.app\n", args[0])
			return nil
		},
	}
	cmd.AddCommand(list, reserve, release)
	return cmd
}

func newConfig() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Show or check the config file"}
	path := &cobra.Command{
		Use: "path", Short: "Print the config file location", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) { fmt.Println(config.Path(configFlag)) },
	}
	validate := &cobra.Command{
		Use: "validate", Short: "Check the config file", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			p := config.Path(configFlag)
			f, warns, err := config.Load(p)
			for _, w := range warns {
				fmt.Printf("warning: %s\n", w)
			}
			if errors.Is(err, os.ErrNotExist) {
				return exitf(ExitConfig, "no config file at %s", p)
			}
			if err != nil {
				return err
			}
			fmt.Printf("✓ %s is valid (%d tunnel(s))\n", p, len(f.Tunnels))
			return nil
		},
	}
	cmd.AddCommand(path, validate)
	return cmd
}

func newVersion() *cobra.Command {
	return &cobra.Command{
		Use: "version", Short: "Print the client version (same as --version)", Args: cobra.NoArgs,
		Run: func(cmd *cobra.Command, args []string) { fmt.Println("culvert " + version) },
	}
}
