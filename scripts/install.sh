#!/bin/sh
# Culvert installer (client.md A10), served at https://getculvert.com/install.sh
#
#   curl -fsSL https://getculvert.com/install.sh | sh
#
# Downloads the release archive for this OS and CPU from GitHub Releases,
# checks its SHA-256 against the release's checksums.txt, and installs the
# culvert binary to /usr/local/bin, or ~/.local/bin without sudo.
#
# Options (environment):
#   CULVERT_VERSION      a release tag such as v1.2.3 (default: the latest)
#   CULVERT_INSTALL_DIR  where to put the binary
#
# Windows: use npm (npm i -g @getculvert/culvert) instead.
set -eu

repo="getCulvert/Culvert"

say() { printf '%s\n' "$*" >&2; }
die() { say "culvert install: $*"; exit 1; }

fetch() { # fetch URL [OUTPUT]
	if command -v curl >/dev/null 2>&1; then
		if [ $# -eq 2 ]; then curl -fsSL --proto '=https' --tlsv1.2 -o "$2" "$1"; else curl -fsSL --proto '=https' --tlsv1.2 "$1"; fi
	elif command -v wget >/dev/null 2>&1; then
		if [ $# -eq 2 ]; then wget -q --https-only -O "$2" "$1"; else wget -q --https-only -O - "$1"; fi
	else
		die "needs curl or wget"
	fi
}

case "$(uname -s)" in
	Darwin) os=darwin ;;
	Linux) os=linux ;;
	*) die "unsupported OS $(uname -s). On Windows: npm i -g @getculvert/culvert" ;;
esac
case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
	armv7* | armv8l) arch=armv7 ;;
	*) die "unsupported CPU $(uname -m)" ;;
esac
if [ "$os" = darwin ] && [ "$arch" = amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || echo 0)" = 1 ]; then
	arch=arm64 # a Rosetta shell on Apple silicon
fi

tag="${CULVERT_VERSION:-}"
if [ -z "$tag" ]; then
	# The latest release, from the API's JSON without needing jq.
	tag=$(fetch "https://api.github.com/repos/$repo/releases/latest" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)
	[ -n "$tag" ] || die "couldn't find the latest release"
fi
case "$tag" in v*) ;; *) tag="v$tag" ;; esac
version="${tag#v}"
archive="culvert_${version}_${os}_${arch}.tar.gz"
base="https://github.com/$repo/releases/download/$tag"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

say "Downloading culvert $version for $os/$arch…"
fetch "$base/$archive" "$tmp/$archive" || die "download failed: $base/$archive"
fetch "$base/checksums.txt" "$tmp/checksums.txt" || die "couldn't download checksums.txt"

want=$(awk -v f="$archive" '$2 == f || $2 == "*" f { print $1 }' "$tmp/checksums.txt")
[ -n "$want" ] || die "$archive is not in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
	got=$(sha256sum "$tmp/$archive" | awk '{ print $1 }')
elif command -v shasum >/dev/null 2>&1; then
	got=$(shasum -a 256 "$tmp/$archive" | awk '{ print $1 }')
else
	die "needs sha256sum or shasum to verify the download"
fi
[ "$got" = "$want" ] || die "checksum mismatch for $archive (expected $want, got $got). Not installing."

tar -xzf "$tmp/$archive" -C "$tmp" culvert
chmod 755 "$tmp/culvert"

dir="${CULVERT_INSTALL_DIR:-}"
sudo=""
if [ -z "$dir" ]; then
	dir=/usr/local/bin
	if [ ! -w "$dir" ]; then
		if command -v sudo >/dev/null 2>&1 && [ -t 0 ] && sudo -n true 2>/dev/null; then
			sudo=sudo
		elif command -v sudo >/dev/null 2>&1 && [ -r /dev/tty ]; then
			say "Installing to $dir needs sudo (or set CULVERT_INSTALL_DIR)."
			# shellcheck disable=SC2024 # the redirect is for sudo's password prompt
			if sudo -v </dev/tty; then sudo=sudo; else dir="$HOME/.local/bin"; fi
		else
			dir="$HOME/.local/bin"
		fi
	fi
fi
$sudo mkdir -p "$dir"
$sudo mv "$tmp/culvert" "$dir/culvert"

say "Installed culvert $version to $dir/culvert"
case ":$PATH:" in
	*":$dir:"*) ;;
	*) say "Add $dir to your PATH to run culvert." ;;
esac
say "Next: culvert login, then culvert http 3000"
