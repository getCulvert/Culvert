// Package api is the client for api.getculvert.com/v1 (client.md B8).
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// DefaultBase is the public control-plane API.
const DefaultBase = "https://api.getculvert.com"

// Base returns the API base URL, overridable with CULVERT_API for development.
func Base() string {
	if b := os.Getenv("CULVERT_API"); b != "" {
		return strings.TrimRight(b, "/")
	}
	return DefaultBase
}

// Client calls the public API.
type Client struct {
	Base      string
	Token     string
	UserAgent string
	HTTP      *http.Client
}

// New returns a client for the configured base URL.
func New(token, userAgent string) *Client {
	return &Client{Base: Base(), Token: token, UserAgent: userAgent, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// Error is a non-2xx API response.
type Error struct {
	Status  int
	Code    string `json:"error"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return fmt.Sprintf("API returned %d", e.Status)
}

// ErrUnauthorized means the token is missing, invalid or revoked.
var ErrUnauthorized = errors.New("not logged in, or the token was revoked: run culvert login")

// Do sends a JSON request and decodes a JSON response into out (if non-nil).
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode/100 != 2 {
		e := &Error{Status: resp.StatusCode}
		_ = json.Unmarshal(data, e)
		return e
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decoding API response: %w", err)
		}
	}
	return nil
}

// Me is GET /v1/me.
type Me struct {
	Email  string `json:"email"`
	Plan   string `json:"plan"`
	Limits struct {
		MaxTunnels          int   `json:"max_tunnels"`
		BandwidthBytesMonth int64 `json:"bandwidth_bytes_month"`
		MaxSubdomains       int   `json:"max_subdomains"`
	} `json:"limits"`
	Usage struct {
		BytesIn  int64  `json:"bytes_in"`
		BytesOut int64  `json:"bytes_out"`
		State    string `json:"state"`
	} `json:"usage"`
	Tunnels []struct {
		Hostname string    `json:"hostname"`
		Proto    string    `json:"proto"`
		OpenedAt time.Time `json:"opened_at"`
	} `json:"tunnels"`
}

func (c *Client) Me(ctx context.Context) (*Me, error) {
	var m Me
	return &m, c.Do(ctx, http.MethodGet, "/v1/me", nil, &m)
}

// Subdomain is one reserved subdomain.
type Subdomain struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

func (c *Client) Subdomains(ctx context.Context) ([]Subdomain, error) {
	var out struct {
		Subdomains []Subdomain `json:"subdomains"`
	}
	return out.Subdomains, c.Do(ctx, http.MethodGet, "/v1/subdomains", nil, &out)
}

func (c *Client) ReserveSubdomain(ctx context.Context, name string) error {
	return c.Do(ctx, http.MethodPost, "/v1/subdomains", map[string]string{"name": name}, nil)
}

func (c *Client) ReleaseSubdomain(ctx context.Context, name string) error {
	return c.Do(ctx, http.MethodDelete, "/v1/subdomains/"+name, nil, nil)
}

// RevokeToken revokes the token the client is using.
func (c *Client) RevokeToken(ctx context.Context) error {
	return c.Do(ctx, http.MethodDelete, "/v1/cli/token", nil, nil)
}
