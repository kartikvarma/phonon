#!/usr/bin/env bash
# Install phonon from the dev branch into ~/.local/bin.
#
# Private repo (after `gh auth login`):
#   curl -fsSL -H "Authorization: Bearer $(gh auth token)" \
#     https://raw.githubusercontent.com/kartikvarma/phonon/dev/install.sh | bash
#
# Public repo:
#   curl -fsSL https://raw.githubusercontent.com/kartikvarma/phonon/dev/install.sh | bash
#
# BINDIR overrides the destination. PHONON_REF overrides the git branch.
# PHONON_TAGS=notreesitter skips the C compiler and the grammar download.
# PHONON_AGENT=skill|mcp|both|skip chooses how agents connect.
#   skill (recommended) is the default when a terminal is available.
# PHONON_HOSTS=claude,codex,pi,opencode,grok,copilot limits which agents.
# PHONON_ROOT is the worktree registered for MCP. Default is the current directory.
set -eu

repo="kartikvarma/phonon"
ref="${PHONON_REF:-dev}"
bindir="${BINDIR:-${HOME}/.local/bin}"
url="https://github.com/${repo}.git"

die() {
	printf 'install.sh: %s\n' "$1" >&2
	exit 1
}

command -v git >/dev/null 2>&1 || die "git is required"
command -v go >/dev/null 2>&1 || die "Go 1.26 or newer is required"

goversion=$(go env GOVERSION 2>/dev/null || true)
goversion=${goversion#go}
major=${goversion%%.*}
rest=${goversion#*.}
minor=${rest%%.*}
minor=${minor%%[^0-9]*}
if [ "${major:-0}" -lt 1 ] || { [ "$major" -eq 1 ] && [ "${minor:-0}" -lt 26 ]; }; then
	die "Go 1.26 or newer is required (found ${goversion:-none})"
fi

tags="${PHONON_TAGS:-}"
if [ -z "$tags" ]; then
	if command -v cc >/dev/null 2>&1 || command -v gcc >/dev/null 2>&1 || command -v clang >/dev/null 2>&1; then
		export CGO_ENABLED=1
	else
		printf 'install.sh: no C compiler found; building without tree-sitter\n' >&2
		export CGO_ENABLED=0
		tags="notreesitter"
	fi
else
	case " $tags " in
	*" notreesitter "*) export CGO_ENABLED=0 ;;
	*) export CGO_ENABLED=1 ;;
	esac
fi

src=$(mktemp -d)
trap 'rm -rf "$src"' EXIT

if command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
	gh repo clone "$repo" "$src/phonon" -- --depth 1 --branch "$ref"
else
	git clone --depth 1 --branch "$ref" "$url" "$src/phonon"
fi

mkdir -p "$bindir"
dest="${bindir}/phonon"
if [ -n "$tags" ]; then
	(cd "$src/phonon" && go build -tags "$tags" -o "$dest" ./cmd/phonon)
else
	(cd "$src/phonon" && go build -o "$dest" ./cmd/phonon)
fi
chmod 755 "$dest"

printf 'installed %s\n' "$dest"
case ":${PATH}:" in
*":${bindir}:"*) ;;
*) printf 'install.sh: add %s to PATH\n' "$bindir" >&2 ;;
esac

if ! "$dest" setup; then
	printf 'install.sh: setup failed; binary is installed\n' >&2
fi

PHONON_BIN="$dest" bash "$src/phonon/install-agents.sh" "$src/phonon/skills/phonon"
