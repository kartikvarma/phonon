#!/usr/bin/env bash
# Install phonon into ~/.local/bin (verified release archive by default, or from source).
#
# Quick install:
#   curl -fsSL https://raw.githubusercontent.com/kartikvarma/phonon/main/install.sh | bash
#
# Self-test (offline):
#   bash install.sh --test
#
# Environment variables:
#   BINDIR             Destination directory (default: ~/.local/bin)
#   PHONON_VERSION     Install a specific release tag (e.g. v0.1.0)
#   PHONON_FROM_SOURCE Set to 1 to always build from git source
#   PHONON_REF         Git branch or tag to build from source (implies source build; default: dev)
#   PHONON_TAGS        Go build tags (e.g. notreesitter, noembed; implies source build)
#   PHONON_MODEL       Model for setup without prompting (gemma2, qwen3, none)
#   PHONON_AGENT       How agents connect: skill (default), mcp, both, skip
#   PHONON_HOSTS       Comma-separated agents: claude,codex,pi,opencode,grok,copilot
#   PHONON_ROOT        Worktree registered for MCP (default: current directory)
set -eu

repo="kartikvarma/phonon"
ref="${PHONON_REF:-dev}"
bindir="${BINDIR:-${HOME}/.local/bin}"
url="https://github.com/${repo}.git"
tags="${PHONON_TAGS:-}"

die() {
	printf 'install.sh: %s\n' "$1" >&2
	exit 1
}

has_tag() {
	case " ${tags} " in
	*" $1 "*) return 0 ;;
	*) return 1 ;;
	esac
}

valid_tag() {
	case "$1" in
	"" | *[!A-Za-z0-9._+-]*) return 1 ;;
	*) return 0 ;;
	esac
}

detect_platform() {
	os=$(uname -s)
	arch=$(uname -m)
	case "$os" in
	Linux) os="linux" ;;
	Darwin) os="darwin" ;;
	*) return 1 ;;
	esac
	case "$arch" in
	x86_64 | amd64) arch="amd64" ;;
	aarch64 | arm64) arch="arm64" ;;
	*) return 1 ;;
	esac
	printf '%s/%s' "$os" "$arch"
}

sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
	else
		return 1
	fi
}

verify_checksum() {
	archive_path=$1
	checksums_path=$2
	archive_name=$3
	want=$(awk -v name="$archive_name" '$2 == name || $2 == ("*" name) { print $1; exit }' "$checksums_path" | tr '[:upper:]' '[:lower:]')
	[ -n "$want" ] || return 1
	got=$(sha256_file "$archive_path" | tr '[:upper:]' '[:lower:]') || die "sha256sum or shasum is required to verify release checksums"
	[ "$got" = "$want" ]
}

resolve_latest_tag() {
	command -v curl >/dev/null 2>&1 || return 1
	eff=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "https://github.com/${repo}/releases/latest" 2>/dev/null || true)
	case "$eff" in
	*/releases/tag/*)
		tag=${eff##*/releases/tag/}
		tag=${tag%%[?#]*}
		valid_tag "$tag" || return 1
		printf '%s' "$tag"
		;;
	*) return 1 ;;
	esac
}

install_release() {
	explicit=${PHONON_VERSION:-}
	plat=$(detect_platform) || {
		[ -n "$explicit" ] && die "unsupported platform for prebuilt release: $(uname -s)/$(uname -m)"
		return 1
	}
	os=${plat%%/*}
	arch=${plat##*/}

	command -v curl >/dev/null 2>&1 || {
		[ -n "$explicit" ] && die "curl is required to download release $explicit"
		return 1
	}
	command -v tar >/dev/null 2>&1 || {
		[ -n "$explicit" ] && die "tar is required to extract release $explicit"
		return 1
	}

	if [ -n "$explicit" ]; then
		valid_tag "$explicit" || die "invalid PHONON_VERSION: $explicit"
		tag=$explicit
	else
		tag=$(resolve_latest_tag) || return 1
	fi

	archive="phonon_${tag}_${os}_${arch}.tar.gz"
	base="https://github.com/${repo}/releases/download/${tag}"
	mkdir -p "$src/release"
	if ! curl -fsSL -o "$src/release/$archive" "${base}/${archive}"; then
		[ -n "$explicit" ] && die "failed to download ${base}/${archive}"
		return 1
	fi
	if ! curl -fsSL -o "$src/release/checksums.txt" "${base}/checksums.txt"; then
		[ -n "$explicit" ] && die "failed to download ${base}/checksums.txt"
		return 1
	fi
	verify_checksum "$src/release/$archive" "$src/release/checksums.txt" "$archive" || die "checksum verification failed for $archive"

	tar -C "$src/release" -xzf "$src/release/$archive"
	[ -x "$src/release/phonon" ] || [ -f "$src/release/phonon" ] || die "release archive missing phonon binary"
	mkdir -p "$bindir"
	cp "$src/release/phonon" "$dest"
	chmod 755 "$dest"
	agent_script="$src/release/install-agents.sh"
	skill_dir="$src/release/skills/phonon"
	printf 'installed %s (release %s)\n' "$dest" "$tag"
}

check_go_version() {
	goversion=$(go env GOVERSION 2>/dev/null || true)
	goversion=${goversion#go}
	major=${goversion%%.*}
	rest=${goversion#*.}
	minor=${rest%%.*}
	minor=${minor%%[^0-9]*}
	if [ "${major:-0}" -lt 1 ] || { [ "$major" -eq 1 ] && [ "${minor:-0}" -lt 26 ]; }; then
		die "Go 1.26 or newer is required (found ${goversion:-none})"
	fi
}

install_from_source() {
	command -v git >/dev/null 2>&1 || die "git is required"
	command -v go >/dev/null 2>&1 || die "Go 1.26 or newer is required"
	check_go_version

	if has_tag notreesitter; then
		export CGO_ENABLED=0
	elif command -v cc >/dev/null 2>&1 || command -v gcc >/dev/null 2>&1 || command -v clang >/dev/null 2>&1; then
		export CGO_ENABLED=1
	else
		printf 'install.sh: no C compiler found; building without tree-sitter\n' >&2
		export CGO_ENABLED=0
		tags=${tags:+${tags} }notreesitter
	fi

	if command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then
		gh repo clone "$repo" "$src/phonon" -- --depth 1 --branch "$ref"
	else
		git clone --depth 1 --branch "$ref" "$url" "$src/phonon"
	fi

	mkdir -p "$bindir"
	if [ -n "$tags" ]; then
		(cd "$src/phonon" && go build -tags "$tags" -o "$dest" ./cmd/phonon)
	else
		(cd "$src/phonon" && go build -o "$dest" ./cmd/phonon)
	fi
	chmod 755 "$dest"
	agent_script="$src/phonon/install-agents.sh"
	skill_dir="$src/phonon/skills/phonon"
	printf 'installed %s (built from %s)\n' "$dest" "$ref"
}

run_setup() {
	if has_tag noembed; then
		printf 'install.sh: built with noembed; skipping model setup\n' >&2
		return 0
	fi
	if [ -n "${PHONON_MODEL:-}" ]; then
		"$dest" setup --model "$PHONON_MODEL" --yes
	else
		"$dest" setup
	fi
}

self_test() {
	here=$(cd "$(dirname "$0")" && pwd)
	bash -n "$here/install.sh"
	plat=$(detect_platform)
	case "$plat" in
	linux/amd64 | linux/arm64 | darwin/amd64 | darwin/arm64) ;;
	*) die "unexpected detect_platform: $plat" ;;
	esac
	valid_tag "v0.1.0"
	! valid_tag ""
	! valid_tag "../bad"

	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	mkdir -p "$tmp/stage/skills/phonon" "$tmp/unpack" "$tmp/bin"
	cat <<EOF >"$tmp/stage/phonon"
#!/usr/bin/env bash
printf '%s\n' "\$*" > "${tmp}/args.txt"
EOF
	printf '#!/usr/bin/env bash\nexit 0\n' >"$tmp/stage/install-agents.sh"
	printf 'name: phonon\n' >"$tmp/stage/skills/phonon/SKILL.md"
	chmod 755 "$tmp/stage/phonon" "$tmp/stage/install-agents.sh"
	archive="phonon_v0.0.1-test_linux_amd64.tar.gz"
	tar -C "$tmp/stage" -czf "$tmp/$archive" phonon install-agents.sh skills
	sum=$(sha256_file "$tmp/$archive")
	printf '%s  %s\n' "$sum" "$archive" >"$tmp/checksums.txt"
	verify_checksum "$tmp/$archive" "$tmp/checksums.txt" "$archive"
	printf '0000  %s\n' "$archive" >"$tmp/bad-checksums.txt"
	if verify_checksum "$tmp/$archive" "$tmp/bad-checksums.txt" "$archive"; then
		die "bad checksum was accepted"
	fi
	tar -C "$tmp/unpack" -xzf "$tmp/$archive"
	test -f "$tmp/unpack/install-agents.sh"
	test -f "$tmp/unpack/skills/phonon/SKILL.md"

	dest="$tmp/stage/phonon"
	tags="noembed"
	run_setup 2>/dev/null
	test ! -e "$tmp/args.txt"

	tags=""
	PHONON_MODEL=qwen3 run_setup
	grep -qx 'setup --model qwen3 --yes' "$tmp/args.txt"
	printf 'ok\n'
}

if [ "${1:-}" = "--test" ]; then
	self_test
	exit 0
fi

src=$(mktemp -d)
trap 'rm -rf "$src"' EXIT
dest="${bindir}/phonon"

use_source=0
if [ "${PHONON_FROM_SOURCE:-}" = "1" ] || [ -n "${PHONON_REF:-}" ] || [ -n "${PHONON_TAGS:-}" ]; then
	use_source=1
fi

if [ "$use_source" -eq 0 ]; then
	if ! install_release; then
		printf 'install.sh: prebuilt release unavailable; building from source (%s)\n' "$ref" >&2
		use_source=1
	fi
fi

if [ "$use_source" -eq 1 ]; then
	install_from_source
fi

case ":${PATH}:" in
*":${bindir}:"*) ;;
*) printf 'install.sh: add %s to PATH\n' "$bindir" >&2 ;;
esac

if ! run_setup; then
	printf 'install.sh: setup failed; binary is installed\n' >&2
fi

PHONON_BIN="$dest" bash "$agent_script" "$skill_dir"
