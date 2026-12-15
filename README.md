<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset=".github/assets/culvert-typing-on-dark.svg">
    <img src=".github/assets/culvert-typing.svg" alt="Culvert" width="360">
  </picture>
</p>

<h3 align="center">Share localhost with the world.</h3>

<p align="center">
  The open-source client for Culvert: public HTTPS URLs for your local apps.
</p>

<p align="center">
  <a href="https://getculvert.com">Website</a> ·
  <a href="https://getculvert.com/docs">Docs</a> ·
  <a href="https://getculvert.com/docs/cli">CLI reference</a> ·
  <a href="https://getculvert.com/changelog">Changelog</a> ·
  <a href="https://status.getculvert.com">Status</a>
</p>

<p align="center">
  <a href="https://github.com/getCulvert/Culvert/actions/workflows/ci.yml"><img alt="CI" src="https://img.shields.io/github/actions/workflow/status/getCulvert/Culvert/ci.yml?branch=main&style=flat-square&labelColor=18181B&label=ci"></a>
  <a href="https://github.com/getCulvert/Culvert/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/getCulvert/Culvert?include_prereleases&style=flat-square&labelColor=18181B&color=F97316&label=release"></a>
  <img alt="Status: public beta" src="https://img.shields.io/badge/status-public%20beta-F97316?style=flat-square&labelColor=18181B">
  <a href="LICENSE"><img alt="License: MIT" src="https://img.shields.io/badge/license-MIT-FAFAF9?style=flat-square&labelColor=18181B"></a>
  <img alt="Platforms: macOS, Windows, Linux" src="https://img.shields.io/badge/platforms-macOS%20%7C%20Windows%20%7C%20Linux-FAFAF9?style=flat-square&labelColor=18181B">
</p>

---

`culvert` is a single binary that gives an app on your machine a permanent HTTPS address on the internet. Run one command and anyone can reach your `localhost`, without opening ports or touching your router.

```console
$ culvert http 3000
✓ Tunnel online
  https://cal.culvert.app  →  http://localhost:3000
  Inspector: http://localhost:4040
```

This repository holds the client and the wire protocol it speaks. It's MIT-licensed so you can read exactly what runs on your machine.

> **Public beta.** Commands and flags may still change before 1.0.

## Features

- **Permanent subdomain.** Your URL stays the same between restarts, on the free plan too.
- **No warning page.** Visitors see your app, not an interstitial.
- **Automatic HTTPS.** Every tunnel gets a valid certificate on `*.culvert.app`.
- **Request inspector.** See every request at `localhost:4040` and replay it with one click. Captures stay in memory on your machine and are never uploaded.
- **Resilient connection.** QUIC first, with a fallback to TLS on port 443 when UDP is blocked. After a network drop or a laptop sleep, it reconnects to the same URL.
- **Works behind proxies.** Honours `HTTPS_PROXY`.
- **Scriptable.** JSON output with `--log json` and documented exit codes for CI.

## Install

**macOS (Homebrew)**

```bash
brew install getculvert/tap/culvert
```

**macOS and Linux (install script)**

```bash
curl -fsSL https://getculvert.com/install.sh | sh
```

The script picks the build for your CPU and checks it against the release's `checksums.txt` before installing. Prefer to read it first? It's [`scripts/install.sh`](scripts/install.sh).

**Windows and anywhere with Node.js (npm)**

```bash
npx @getculvert/culvert http 3000
```

**Docker**

```bash
docker run --rm -it --network host -e CULVERT_TOKEN ghcr.io/getculvert/culvert http 3000
```

**Manual download**

Archives for macOS, Linux and Windows (x86-64 and ARM) are on the [releases page](https://github.com/getCulvert/Culvert/releases).

## Quickstart

```bash
# 1. Sign in (opens your browser)
culvert login

# 2. Expose the app running on port 3000
culvert http 3000

# 3. Open the https://….culvert.app URL from anywhere
```

Full walkthrough: [getculvert.com/docs/quickstart](https://getculvert.com/docs/quickstart)

## Usage

| Command | What it does |
|---|---|
| `culvert login` | Sign in through your browser and save a token on this machine |
| `culvert logout` | Revoke this machine's token and remove it |
| `culvert http <port>` | Expose a local web server over HTTPS |
| `culvert http <port> --subdomain <name>` | Serve on `<name>.culvert.app` |
| `culvert http <port> --host-header rewrite` | Send your app its own host name instead of the tunnel's |
| `culvert start [name...]` | Start tunnels from the config file (all of them if no names) |
| `culvert status` | Show your plan, usage this month and active tunnels |
| `culvert subdomains list\|reserve\|release` | Manage your reserved subdomains |
| `culvert config validate` | Check the config file |
| `culvert --help` | Show help for any command |

The target can be a port (`3000`), a host and port (`127.0.0.1:8080`) or a URL (`https://localhost:8443`). See the [CLI reference](https://getculvert.com/docs/cli) for every flag.

### Config file

Define several tunnels in `~/.culvert/config.yml`:

```yaml
version: 1
tunnels:
  web:
    proto: http
    target: 3000
    subdomain: cal
  api:
    proto: http
    target: 127.0.0.1:8080
    host_header: rewrite
```

```bash
culvert start
```

### CI and Docker

Pass a token with the `CULVERT_TOKEN` environment variable. Create a CI token in the [dashboard](https://app.getculvert.com).

```yaml
# GitHub Actions
- name: Start tunnel
  run: npx @getculvert/culvert http 3000 --log json &
  env:
    CULVERT_TOKEN: ${{ secrets.CULVERT_TOKEN }}
```

### Exit codes

| Code | Meaning |
|---|---|
| `0` | Success |
| `1` | Unexpected error |
| `2` | Not signed in, or the token was rejected |
| `3` | Culvert is unreachable |
| `4` | A plan limit was reached |
| `5` | Invalid flags or config file |

### Environment variables

| Variable | Purpose |
|---|---|
| `CULVERT_TOKEN` | Auth token, instead of `culvert login` |
| `HTTPS_PROXY` | Connect through an HTTP proxy |
| `CULVERT_NO_UPDATE_CHECK` | Set to `1` to turn off the daily new-version check |

## How it works

The client opens an outbound connection from your machine to Culvert's edge. Visitors reach `https://<name>.culvert.app`, and the edge forwards each request through that connection to your local port. Many requests share one connection as multiplexed streams.

The client tries QUIC (UDP 443) and TLS (TCP 443) together and remembers networks where UDP is blocked. If the connection drops, it reconnects with a resume ID and keeps the same URL.

Once a day the client checks whether a newer version exists and prints one line if so. The check sends no token or usage data, and the client never updates itself.

## Development

You need Go 1.27 or newer.

```bash
go build ./cmd/culvert         # build the binary
go test ./...                  # run the tests
go test ./pkg/protocol -fuzz=FuzzReadControl -fuzztime=30s
```

After editing `pkg/protocol/culvert.proto`, regenerate the code:

```bash
go run github.com/bufbuild/buf/cmd/buf@latest generate
```

<details>
<summary>Running against a local edge</summary>

| Variable | Purpose |
|---|---|
| `CULVERT_EDGE` | Edge host:port; the host is the TLS name (default `connect.culvert.app:443`) |
| `CULVERT_EDGE_ADDR` | Address to dial instead, e.g. `127.0.0.1:8443` |
| `CULVERT_EDGE_CA` | PEM file of an extra CA to trust |
| `CULVERT_TRANSPORT` | `auto` (default), `quic` or `tcp` |
| `CULVERT_API` | API base URL (default `https://api.getculvert.com`) |
| `CULVERT_HOME` | State directory (default `~/.culvert`) |
| `CULVERT_NO_KEYCHAIN` | Set to `1` to store the token in a file instead of the OS keychain |

</details>

<details>
<summary>Repository layout</summary>

| Path | What |
|---|---|
| `cmd/culvert` | main package |
| `internal/cli` | commands, terminal and JSON output, exit codes |
| `internal/tunnel` | session runner, keepalives, reconnect with resume, sleep and wake detection |
| `internal/dialer` | QUIC and TLS race, UDP-blocked memory, proxy support |
| `internal/proxy` | forwarding to the local service, WebSockets, error pages, replay |
| `internal/inspector` | request inspector at `localhost:4040` |
| `internal/config` | config file and merge order |
| `internal/auth` | device-code login and keychain token storage |
| `internal/api` | client for `api.getculvert.com` |
| `internal/update` | daily new-version check |
| `pkg/protocol` | wire protocol, shared with the edge |
| `pkg/transport` | QUIC and TLS stream sessions |
| `npm/`, `scripts/`, `.goreleaser.yaml`, `Dockerfile` | release packaging |

</details>

<details>
<summary>Releasing</summary>

Push a `v*` tag. The [release workflow](.github/workflows/release.yml) runs GoReleaser, which publishes the archives, `checksums.txt` with a keyless Sigstore signature, SBOMs, the Homebrew cask and the Docker image. It then publishes `@getculvert/culvert` and its platform packages to npm with provenance. Required secret: `HOMEBREW_TAP_TOKEN`. npm publishes through [trusted publishing](https://docs.npmjs.com/trusted-publishers), so there is no npm token.

To try a release locally without publishing:

```bash
docker run --rm -v "$PWD:/src" -w /src goreleaser/goreleaser release --snapshot --clean --skip=sign,sbom,docker,homebrew,publish
node npm/publish.mjs 0.1.0-SNAPSHOT-<commit> --dry-run
```

</details>

## Security and privacy

- Report security issues privately to security@getculvert.com. See [SECURITY.md](SECURITY.md).
- Found a Culvert URL being abused? [Report it](https://getculvert.com/abuse) or email abuse@getculvert.com.
- Read the [privacy policy](https://getculvert.com/privacy), [terms](https://getculvert.com/terms) and [acceptable use policy](https://getculvert.com/acceptable-use).

## Contributing

Bug reports and ideas are welcome as [issues](https://github.com/getCulvert/Culvert/issues). Please open an issue before a pull request. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Licence

The Culvert client is released under the [MIT licence](LICENSE).

---

<p align="center">
  <img src=".github/assets/culvert-mark.svg" alt="" width="28"><br>
  <sub>Built by the Culvert team in Australia.</sub>
</p>
