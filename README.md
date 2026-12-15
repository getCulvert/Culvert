# Culvert client

`culvert` gives a local app a public HTTPS URL. Spec: `../client.md`, Part A.

```bash
culvert http 3000
```

| Path | What |
|---|---|
| `cmd/culvert` | main package |
| `internal/cli` | cobra commands, terminal output, exit codes (A3, A4) |
| `internal/tunnel` | session, Ping/Pong, GoAway, reconnect with resume (A7) |
| `internal/dialer` | QUIC vs TCP race, UDP-blocked memory, `HTTPS_PROXY` (A7) |
| `internal/proxy` | local forwarding, WebSockets, 502 page, replay (A8) |
| `internal/inspector` | request inspector at localhost:4040 (A9) |
| `internal/config` | config file and merge order (A5) |
| `internal/auth` | device-code login, keychain token storage (A6) |
| `internal/api` | client for `api.getculvert.com/v1` |
| `pkg/protocol` | wire protocol, shared with the edge |
| `pkg/transport` | QUIC and TLS+yamux sessions, shared with the edge |
| `pkg/devcert` | throwaway CA for development and tests |
| `internal/update` | the daily new-version check (A10) |
| `npm/`, `scripts/install.sh`, `.goreleaser.yaml`, `Dockerfile` | distribution (A10) |

The request inspector keeps captures in memory only. Nothing it records is sent to Culvert's servers.

## Releases

Push a `v*` tag. `.github/workflows/release.yml` runs GoReleaser, which builds the release archives for macOS, Linux and Windows, `checksums.txt` with a keyless cosign signature, SBOMs, the Homebrew cask in `getCulvert/homebrew-tap` and `ghcr.io/getculvert/culvert`. Then `npm/publish.mjs` publishes `@getculvert/culvert` and its seven platform packages with provenance. Secrets: `HOMEBREW_TAP_TOKEN`, `NPM_TOKEN`.

Try a release locally without publishing (needs a git repo and a tag):

```bash
docker run --rm -v "$PWD:/src" -w /src goreleaser/goreleaser release --snapshot --clean --skip=sign,sbom,docker,homebrew,publish
node npm/publish.mjs 0.1.0-SNAPSHOT-<commit> --dry-run
```

## Development

```bash
go test ./...                       # unit tests
go test ./pkg/protocol -fuzz=FuzzReadControl -fuzztime=30s
go run github.com/bufbuild/buf/cmd/buf@latest generate   # after editing culvert.proto
```

To run against a local edge (see `../server/README.md`), point the client at it:

| Variable | Purpose |
|---|---|
| `CULVERT_EDGE` | Edge host:port; the host is the TLS name (default `connect.culvert.app:443`) |
| `CULVERT_EDGE_ADDR` | Address to dial instead, e.g. `127.0.0.1:8443` |
| `CULVERT_EDGE_CA` | PEM file of an extra CA to trust (the dev edge writes one) |
| `CULVERT_TRANSPORT` | `auto` (default), `quic` or `tcp` |
| `CULVERT_API` | API base URL (default `https://api.getculvert.com`) |
| `CULVERT_HOME` | State directory (default `~/.culvert`) |
