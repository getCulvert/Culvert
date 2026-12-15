package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/getCulvert/Culvert/internal/auth"
	"github.com/getCulvert/Culvert/internal/config"
	"github.com/getCulvert/Culvert/internal/tunnel"
	"github.com/getCulvert/Culvert/pkg/protocol"
	"github.com/spf13/cobra"
)

// Exit codes (client.md A3).
const (
	ExitOK          = 0
	ExitError       = 1
	ExitAuth        = 2
	ExitUnavailable = 3
	ExitLimit       = 4
	ExitConfig      = 5
)

// ExitError carries an exit code with a message.
type ExitErr struct {
	Code int
	Err  error
}

func (e *ExitErr) Error() string { return e.Err.Error() }
func (e *ExitErr) Unwrap() error { return e.Err }

func exitf(code int, format string, a ...any) error {
	return &ExitErr{Code: code, Err: fmt.Errorf(format, a...)}
}

var (
	version    = "dev"
	configFlag string
	tokenFlag  string
	noColor    bool
	verbose    bool
)

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "culvert",
		Short:         "Share localhost with the world",
		Long:          "Culvert gives a local app a public HTTPS URL.\n\nDocs: https://getculvert.com/docs",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetVersionTemplate("culvert {{.Version}}\n")
	pf := root.PersistentFlags()
	pf.StringVar(&configFlag, "config", "", "config file (default ~/.culvert/config.yml)")
	pf.StringVar(&tokenFlag, "token", "", "auth token (prefer CULVERT_TOKEN: flags end up in shell history)")
	pf.BoolVar(&noColor, "no-color", false, "plain output")
	pf.BoolVar(&verbose, "verbose", false, "more detail, for debugging")
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) {
		if tokenFlag != "" {
			fmt.Fprintln(os.Stderr, "! --token shows up in your shell history. Prefer CULVERT_TOKEN.")
		}
	}
	root.AddCommand(newHTTP(), newTCP(), newStart(), newLogin(), newLogout(), newStatus(), newSubdomains(), newConfig(), newVersion())
	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute(v string) int {
	version = v
	err := newRoot().Execute()
	if err == nil {
		return ExitOK
	}
	fmt.Fprintln(os.Stderr, "culvert: "+err.Error())
	return exitCode(err)
}

func exitCode(err error) int {
	var ee *ExitErr
	if errors.As(err, &ee) {
		return ee.Code
	}
	if errors.Is(err, auth.ErrNoToken) {
		return ExitAuth
	}
	var ve *config.ValidationError
	if errors.As(err, &ve) {
		return ExitConfig
	}
	var te *tunnel.Error
	if errors.As(err, &te) {
		switch te.Code {
		case protocol.ErrorCode_AUTH:
			return ExitAuth
		case protocol.ErrorCode_FEATURE_DISABLED:
			return ExitUnavailable
		case protocol.ErrorCode_LIMIT_TUNNELS, protocol.ErrorCode_SUBDOMAIN_TAKEN, protocol.ErrorCode_SUBDOMAIN_NOT_ALLOWED:
			return ExitLimit
		}
	}
	return ExitError
}
