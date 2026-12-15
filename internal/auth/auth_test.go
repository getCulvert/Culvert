package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/getCulvert/Culvert/internal/api"
	"github.com/zalando/go-keyring"
)

func TestPrecedence(t *testing.T) {
	keyring.MockInit()
	t.Setenv("CULVERT_HOME", t.TempDir())
	t.Setenv("CULVERT_TOKEN", "")
	if _, _, err := Resolve(""); err != ErrNoToken {
		t.Fatalf("want ErrNoToken, got %v", err)
	}
	if _, err := Save("cul_keychain", "a@b.c"); err != nil {
		t.Fatal(err)
	}
	if tok, src, _ := Resolve(""); tok != "cul_keychain" || src != "keychain" {
		t.Fatalf("keychain: %s %s", tok, src)
	}
	t.Setenv("CULVERT_TOKEN", "cul_env")
	if tok, src, _ := Resolve(""); tok != "cul_env" || src != "CULVERT_TOKEN" {
		t.Fatalf("env: %s %s", tok, src)
	}
	if tok, _, _ := Resolve("cul_flag"); tok != "cul_flag" {
		t.Fatalf("flag: %s", tok)
	}
	t.Setenv("CULVERT_TOKEN", "")
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Resolve(""); err != ErrNoToken {
		t.Fatalf("after delete: %v", err)
	}
}

func TestFileFallbackIsPrivate(t *testing.T) {
	keyring.MockInitWithError(keyring.ErrUnsupportedPlatform)
	dir := t.TempDir()
	t.Setenv("CULVERT_HOME", dir)
	t.Setenv("CULVERT_TOKEN", "")
	where, err := Save("cul_file", "a@b.c")
	if err != nil {
		t.Fatal(err)
	}
	if where != filepath.Join(dir, "credentials") {
		t.Fatalf("where: %s", where)
	}
	// Windows has no Unix modes (every file reports 0666); access there comes
	// from the profile directory's ACL.
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(where)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode().Perm())
		}
	}
	if tok, src, _ := Resolve(""); tok != "cul_file" || src != "credentials file" {
		t.Fatalf("got %s %s", tok, src)
	}
}

func TestDeviceFlow(t *testing.T) {
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cli/device-code":
			json.NewEncoder(w).Encode(DeviceCode{DeviceCode: "dev", UserCode: "ABCD-EFGH", VerificationURL: "https://app.getculvert.com/cli?code=ABCD-EFGH", Interval: 1, ExpiresIn: 60})
		case "/v1/cli/token":
			var body map[string]string
			json.NewDecoder(r.Body).Decode(&body)
			if body["device_code"] != "dev" {
				w.WriteHeader(400)
				return
			}
			if polls.Add(1) < 2 {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]string{"error": "authorization_pending"})
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"token": "cul_new", "email": "a@b.c"})
		}
	}))
	defer srv.Close()
	c := &api.Client{Base: srv.URL, HTTP: srv.Client()}
	var shown string
	tok, email, err := loginWithInterval(t, c, &shown)
	if err != nil || tok != "cul_new" || email != "a@b.c" || shown != "ABCD-EFGH" {
		t.Fatalf("got %q %q %v shown=%q", tok, email, err, shown)
	}
}

func loginWithInterval(t *testing.T, c *api.Client, shown *string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*1e9)
	defer cancel()
	return Login(ctx, c, "culvert test", nil, func(dc *DeviceCode, _ bool) { *shown = dc.UserCode })
}
