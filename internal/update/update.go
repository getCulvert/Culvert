// Package update is the daily new-version check (client.md A10): at most one
// request a day to GET /v1/client/latest, no token and no other data sent,
// never an automatic update. CULVERT_NO_UPDATE_CHECK=1 turns it off.
package update

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const every = 24 * time.Hour

type cache struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
}

// Check returns a one-line notice if a newer version than current exists,
// else "". It reads the cached answer when the last request was under a day
// ago. base is the API base URL; home is the ~/.culvert directory.
func Check(ctx context.Context, base, home, current string, now time.Time) string {
	if os.Getenv("CULVERT_NO_UPDATE_CHECK") == "1" || current == "dev" || current == "" {
		return ""
	}
	path := filepath.Join(home, "update-check.json")
	var c cache
	if b, err := os.ReadFile(path); err == nil {
		json.Unmarshal(b, &c)
	}
	if now.Sub(c.CheckedAt) >= every || now.Before(c.CheckedAt) {
		latest, err := fetch(ctx, base, current)
		// Record the attempt even when it fails, so an outage doesn't mean a
		// request on every run.
		c = cache{CheckedAt: now, Latest: c.Latest}
		if err == nil {
			c.Latest = latest
		}
		if b, err := json.Marshal(c); err == nil && os.MkdirAll(home, 0o700) == nil {
			os.WriteFile(path, b, 0o600)
		}
	}
	if c.Latest != "" && Newer(c.Latest, current) {
		return "culvert " + strings.TrimPrefix(c.Latest, "v") + " is available (you have " + strings.TrimPrefix(current, "v") + "). See https://getculvert.com/docs/installation"
	}
	return ""
}

func fetch(ctx context.Context, base, current string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", base+"/v1/client/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "culvert/"+strings.TrimPrefix(current, "v"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("version check: %s", resp.Status)
	}
	var out struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 4096)).Decode(&out); err != nil {
		return "", err
	}
	return out.Version, nil
}

// Newer reports whether version a is later than b ("v1.2.3" or "1.2.3";
// pre-release suffixes are ignored, so 1.2.3-rc1 counts as 1.2.3).
func Newer(a, b string) bool {
	pa, pb := parse(a), parse(b)
	if pa == nil || pb == nil {
		return false
	}
	for i := range 3 {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return false
}

func parse(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nil
		}
		out[i] = n
	}
	return out
}
