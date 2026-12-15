// Package auth runs the device-code login flow and stores the CLI token
// (client.md A3, A6).
//
// Token precedence: --token, then CULVERT_TOKEN, then the OS keychain, then
// ~/.culvert/credentials (mode 0600) where no keychain exists.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/getCulvert/Culvert/internal/api"
	"github.com/getCulvert/Culvert/internal/config"
	"github.com/zalando/go-keyring"
)

const keychainService = "culvert"

// ErrNoToken means no token was found anywhere.
var ErrNoToken = errors.New("not logged in: run culvert login, or set CULVERT_TOKEN")

// credentials is the on-disk record. With a keychain it holds only the
// email (the keychain account name); without one it also holds the token.
type credentials struct {
	Email string `json:"email"`
	Store string `json:"store"` // "keychain" or "file"
	Token string `json:"token,omitempty"`
}

func credPath() string { return filepath.Join(config.Home(), "credentials") }

func readCreds() (*credentials, error) {
	data, err := os.ReadFile(credPath())
	if err != nil {
		return nil, err
	}
	var c credentials
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s is corrupt: %w", credPath(), err)
	}
	return &c, nil
}

func writeCreds(c *credentials) error {
	if err := os.MkdirAll(config.Home(), 0o700); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(c, "", "  ")
	tmp := credPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, credPath())
}

// Resolve finds the token to use and says where it came from.
func Resolve(flagToken string) (token, source string, err error) {
	if flagToken != "" {
		return flagToken, "--token", nil
	}
	if t := os.Getenv("CULVERT_TOKEN"); t != "" {
		return t, "CULVERT_TOKEN", nil
	}
	c, err := readCreds()
	if errors.Is(err, os.ErrNotExist) {
		return "", "", ErrNoToken
	}
	if err != nil {
		return "", "", err
	}
	if c.Store == "file" && c.Token != "" {
		return c.Token, "credentials file", nil
	}
	t, err := keyring.Get(keychainService, c.Email)
	if err != nil {
		return "", "", fmt.Errorf("reading the token from the keychain: %w (run culvert login)", err)
	}
	return t, "keychain", nil
}

// Save stores token for email, preferring the OS keychain. CULVERT_NO_KEYCHAIN=1
// skips the keychain (headless machines, containers) and uses the 0600 file.
func Save(token, email string) (where string, err error) {
	if os.Getenv("CULVERT_NO_KEYCHAIN") == "1" {
		return credPath(), writeCreds(&credentials{Email: email, Store: "file", Token: token})
	}
	if err := keyring.Set(keychainService, email, token); err == nil {
		return "keychain", writeCreds(&credentials{Email: email, Store: "keychain"})
	}
	return credPath(), writeCreds(&credentials{Email: email, Store: "file", Token: token})
}

// Delete removes the stored token from wherever it is.
func Delete() error {
	c, err := readCreds()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil && c.Store == "keychain" {
		if err := keyring.Delete(keychainService, c.Email); err != nil && !errors.Is(err, keyring.ErrNotFound) {
			return err
		}
	}
	if err := os.Remove(credPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DeviceCode is the response to POST /v1/cli/device-code.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURL string `json:"verification_url"`
	Interval        int    `json:"interval"`
	ExpiresIn       int    `json:"expires_in"`
}

// Prompt is shown to the user while login waits for approval.
type Prompt func(dc *DeviceCode, browserOpened bool)

// Login runs the device-code flow (RFC 8628) and returns the token and email.
// clientInfo is shown on the approval page so the user can recognise the
// request. It holds the culvert version, OS and architecture only.
func Login(ctx context.Context, c *api.Client, clientInfo string, openBrowser func(string) error, prompt Prompt) (token, email string, err error) {
	var dc DeviceCode
	if err := c.Do(ctx, http.MethodPost, "/v1/cli/device-code", map[string]string{"client_info": clientInfo}, &dc); err != nil {
		return "", "", fmt.Errorf("starting login: %w", err)
	}
	if dc.Interval <= 0 {
		dc.Interval = 5
	}
	if dc.ExpiresIn <= 0 {
		dc.ExpiresIn = 600
	}
	opened := openBrowser != nil && openBrowser(dc.VerificationURL) == nil
	prompt(&dc, opened)

	interval := time.Duration(dc.Interval) * time.Second
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	for {
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(interval):
		}
		if time.Now().After(deadline) {
			return "", "", errors.New("the login code expired: run culvert login again")
		}
		var out struct {
			Token string `json:"token"`
			Email string `json:"email"`
		}
		err := c.Do(ctx, http.MethodPost, "/v1/cli/token", map[string]string{"device_code": dc.DeviceCode}, &out)
		var ae *api.Error
		switch {
		case err == nil && out.Token != "":
			return out.Token, out.Email, nil
		case errors.As(err, &ae) && ae.Code == "authorization_pending":
		case errors.As(err, &ae) && ae.Code == "slow_down":
			interval += 5 * time.Second
		case errors.As(err, &ae) && ae.Code == "access_denied":
			return "", "", errors.New("login was denied in the browser")
		case errors.As(err, &ae) && ae.Code == "expired_token":
			return "", "", errors.New("the login code expired: run culvert login again")
		case err != nil:
			return "", "", fmt.Errorf("waiting for login: %w", err)
		}
	}
}
