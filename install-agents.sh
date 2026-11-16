#!/usr/bin/env bash
# Point installed agents at context-engine.
#
# Usage: install-agents.sh SKILL_DIR
#        install-agents.sh --test
#
# CONTEXT_ENGINE_AGENT=skill|mcp|both|skip
#   skill (recommended) copies the skill. mcp writes a per-worktree server.
# CONTEXT_ENGINE_HOSTS=claude,codex,pi,opencode,grok,copilot
# CONTEXT_ENGINE_BIN   binary name or path in MCP entries (default: ace)
# CONTEXT_ENGINE_ROOT is the worktree for MCP. Default is the current directory.
# With no terminal and no CONTEXT_ENGINE_AGENT, this exits 0 and changes nothing.
set -eu

die() {
	printf 'install-agents: %s\n' "$1" >&2
	exit 1
}

merge() {
	python3 - "$1" "$2" "$root" "$bin" <<'PY' || die "could not update $1"
import json, os, sys

path, mode, root, command = sys.argv[1:5]
args = ["mcp", "--root", root]

def save(path, text):
    directory = os.path.dirname(path)
    if directory:
        os.makedirs(directory, exist_ok=True)
    tmp = path + ".install-tmp"
    with open(tmp, "w") as handle:
        handle.write(text)
    os.replace(tmp, path)

if mode in ("mcp", "opencode"):
    data = {}
    if os.path.exists(path) and os.path.getsize(path) > 0:
        with open(path) as handle:
            try:
                data = json.load(handle)
            except json.JSONDecodeError as exc:
                raise SystemExit("invalid JSON: %s" % exc)
        if not isinstance(data, dict):
            raise SystemExit("not a JSON object")
    if mode == "mcp":
        servers = data.get("mcpServers")
        if servers is None:
            servers = {}
            data["mcpServers"] = servers
        if not isinstance(servers, dict):
            raise SystemExit("mcpServers is not an object")
        servers["context-engine"] = {
            "type": "stdio",
            "command": command,
            "args": args,
        }
    else:
        mcp = data.get("mcp")
        if mcp is None:
            mcp = {}
            data["mcp"] = mcp
        if not isinstance(mcp, dict):
            raise SystemExit("mcp is not an object")
        mcp["context-engine"] = {
            "type": "local",
            "command": [command] + args,
            "enabled": True,
        }
    save(path, json.dumps(data, indent=2) + "\n")
else:
    header = "[mcp_servers.context-engine]"
    body = "command = %s\nargs = %s\n" % (json.dumps(command), json.dumps(args))
    if mode == "grok":
        body += "enabled = true\n"
    elif mode != "codex":
        raise SystemExit("unknown mode")
    text = ""
    if os.path.exists(path):
        with open(path) as handle:
            text = handle.read()
    kept = []
    skipping = False
    for line in text.splitlines(keepends=True):
        stripped = line.strip()
        if stripped == header:
            skipping = True
            continue
        if skipping:
            if stripped.startswith("[") and stripped != header:
                skipping = False
                kept.append(line)
            continue
        kept.append(line)
    # ponytail: drop and rewrite our table; a hand-edited table is replaced on reinstall
    block = header + "\n" + body.rstrip() + "\n"
    tail = "".join(kept).rstrip()
    save(path, (tail + "\n\n" + block) if tail else block)
PY
}

detect_hosts() {
	found=
	for name in claude codex pi opencode grok copilot; do
		if command -v "$name" >/dev/null 2>&1; then
			if [ -n "$found" ]; then
				found="$found,$name"
			else
				found=$name
			fi
		fi
	done
	printf '%s' "$found"
}

want() {
	case ",${hosts}," in
	*",$1,"*) return 0 ;;
	*) return 1 ;;
	esac
}

validate_hosts() {
	rest=$hosts
	while [ -n "$rest" ]; do
		h=${rest%%,*}
		case $rest in
		*,*) rest=${rest#*,} ;;
		*) rest= ;;
		esac
		case $h in
		claude | codex | pi | opencode | grok | copilot) ;;
		"") ;;
		*) die "unknown agent: $h" ;;
		esac
	done
}

link_skill() {
	dest=$1
	if [ -e "$dest" ] && [ ! -L "$dest" ]; then
		printf 'install-agents: leaving existing %s\n' "$dest" >&2
		return 0
	fi
	mkdir -p "$(dirname "$dest")"
	ln -sfn "$canonical" "$dest"
	printf 'linked %s\n' "$dest"
}

install_skill() {
	[ -f "$skill_dir/SKILL.md" ] || die "missing $skill_dir/SKILL.md"
	canonical="${HOME}/.agents/skills/context-engine"
	mkdir -p "$canonical"
	cp "$skill_dir/SKILL.md" "$canonical/SKILL.md"
	printf 'skill %s\n' "$canonical"
	if want claude; then
		link_skill "${HOME}/.claude/skills/context-engine"
	fi
	if want codex; then
		link_skill "${HOME}/.codex/skills/context-engine"
	fi
	if want pi; then
		link_skill "${HOME}/.pi/agent/skills/context-engine"
	fi
}

install_mcp() {
	command -v python3 >/dev/null 2>&1 || die "python3 is required to write MCP config"
	bin=${CONTEXT_ENGINE_BIN:-ace}
	root=${CONTEXT_ENGINE_ROOT:-$PWD}
	root=$(cd "$root" && pwd -P) || die "root is not a directory"
	if [ "$root" = / ]; then
		die "refusing MCP config in /"
	fi
	if want claude || want copilot; then
		merge "$root/.mcp.json" mcp
		printf 'mcp %s\n' "$root/.mcp.json"
	fi
	if want pi; then
		merge "$root/.pi/mcp.json" mcp
		printf 'mcp %s\n' "$root/.pi/mcp.json"
	fi
	if want opencode; then
		if [ -e "$root/opencode.jsonc" ]; then
			printf 'install-agents: skipping OpenCode; %s is not plain JSON\n' "$root/opencode.jsonc" >&2
		else
			merge "$root/opencode.json" opencode
			printf 'mcp %s\n' "$root/opencode.json"
		fi
	fi
	if want codex; then
		merge "$root/.codex/config.toml" codex
		printf 'mcp %s\n' "$root/.codex/config.toml"
	fi
	if want grok; then
		merge "$root/.grok/config.toml" grok
		printf 'mcp %s\n' "$root/.grok/config.toml"
	fi
}

run() {
	skill_dir=${1:?usage: install-agents.sh SKILL_DIR}
	if [ -z "${CONTEXT_ENGINE_AGENT:-}" ]; then
		if [ ! -r /dev/tty ]; then
			printf 'install-agents: no terminal; skipped. Set CONTEXT_ENGINE_AGENT=skill to install the skill.\n' >&2
			exit 0
		fi
		printf 'How should agents use context-engine?\n  1) skill (recommended)\n  2) mcp\n  3) both\n  4) skip\nChoice [1]: ' >/dev/tty
		IFS= read -r choice </dev/tty || choice=
		case ${choice:-1} in
		1 | skill) agent=skill ;;
		2 | mcp) agent=mcp ;;
		3 | both) agent=both ;;
		4 | skip) agent=skip ;;
		*) die "unknown choice: $choice" ;;
		esac
	else
		agent=$CONTEXT_ENGINE_AGENT
	fi
	case $agent in
	skill | mcp | both | skip) ;;
	*) die "unknown CONTEXT_ENGINE_AGENT: $agent" ;;
	esac
	if [ "$agent" = skip ]; then
		exit 0
	fi

	detected=$(detect_hosts)
	if [ -n "${CONTEXT_ENGINE_HOSTS+x}" ]; then
		hosts=$CONTEXT_ENGINE_HOSTS
	elif [ -r /dev/tty ]; then
		printf 'Agents found: %s\nWhich agents? [all]: ' "${detected:-none}" >/dev/tty
		IFS= read -r hosts </dev/tty || hosts=
		if [ -z "$hosts" ] || [ "$hosts" = all ] || [ "$hosts" = ALL ]; then
			hosts=$detected
		fi
	else
		hosts=$detected
	fi
	hosts=$(printf '%s' "$hosts" | tr '[:upper:]' '[:lower:]' | tr -d ' ')
	validate_hosts
	if [ -z "$hosts" ]; then
		printf 'install-agents: no agents selected\n' >&2
	fi

	case $agent in
	skill | both) install_skill ;;
	esac
	case $agent in
	mcp | both) install_mcp ;;
	esac
}

self_test() {
	here=$(cd "$(dirname "$0")" && pwd)
	bash -n "$here/install-agents.sh"
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	skill="$here/skills/context-engine"

	HOME="$tmp/home" CONTEXT_ENGINE_AGENT=skill CONTEXT_ENGINE_HOSTS=claude,codex,pi \
		bash "$here/install-agents.sh" "$skill" >/dev/null
	test -f "$tmp/home/.agents/skills/context-engine/SKILL.md"
	grep -q 'name: context-engine' "$tmp/home/.agents/skills/context-engine/SKILL.md"
	test "$(readlink "$tmp/home/.claude/skills/context-engine")" = "$tmp/home/.agents/skills/context-engine"
	test "$(readlink "$tmp/home/.codex/skills/context-engine")" = "$tmp/home/.agents/skills/context-engine"
	test "$(readlink "$tmp/home/.pi/agent/skills/context-engine")" = "$tmp/home/.agents/skills/context-engine"
	test ! -e "$tmp/home/.config/opencode/skills/context-engine"

	mkdir -p "$tmp/home2/.claude/skills/context-engine"
	echo keep >"$tmp/home2/.claude/skills/context-engine/SKILL.md"
	HOME="$tmp/home2" CONTEXT_ENGINE_AGENT=skill CONTEXT_ENGINE_HOSTS=claude \
		bash "$here/install-agents.sh" "$skill" >/dev/null
	grep -q keep "$tmp/home2/.claude/skills/context-engine/SKILL.md"
	test -f "$tmp/home2/.agents/skills/context-engine/SKILL.md"

	proj="$tmp/proj"
	mkdir -p "$proj/.codex"
	proj=$(cd "$proj" && pwd -P)
	printf 'model = "x"\n' >"$proj/.codex/config.toml"
	printf '{"mcp":{"other":{"type":"local","command":["true"],"enabled":true}}}\n' >"$proj/opencode.json"
	printf '{"mcpServers":{"other":{"command":"true"}}}\n' >"$proj/.mcp.json"
	HOME="$tmp/home3" CONTEXT_ENGINE_AGENT=both CONTEXT_ENGINE_HOSTS=claude,codex,pi,opencode,grok,copilot \
		CONTEXT_ENGINE_ROOT="$proj" bash "$here/install-agents.sh" "$skill" >/dev/null
	HOME="$tmp/home3" CONTEXT_ENGINE_AGENT=mcp CONTEXT_ENGINE_HOSTS=codex,grok \
		CONTEXT_ENGINE_ROOT="$proj" bash "$here/install-agents.sh" "$skill" >/dev/null
	python3 - "$proj" <<'PY'
import json, sys
root = sys.argv[1]
mcp = json.load(open(root + "/.mcp.json"))
entry = mcp["mcpServers"]["context-engine"]
assert entry["type"] == "stdio"
assert entry["command"] == "ace"
assert entry["args"] == ["mcp", "--root", root]
assert mcp["mcpServers"]["other"]["command"] == "true"
pi = json.load(open(root + "/.pi/mcp.json"))
assert pi["mcpServers"]["context-engine"]["args"][2] == root
op = json.load(open(root + "/opencode.json"))
assert op["mcp"]["other"]["command"] == ["true"]
assert op["mcp"]["context-engine"]["command"] == ["ace", "mcp", "--root", root]
assert op["mcp"]["context-engine"]["enabled"] is True
PY
	test "$(grep -c '\[mcp_servers.context-engine\]' "$proj/.codex/config.toml")" = 1
	grep -q 'model = "x"' "$proj/.codex/config.toml"
	grep -q 'command = "ace"' "$proj/.codex/config.toml"
	if grep -q '^enabled' "$proj/.codex/config.toml"; then
		die "codex config gained enabled"
	fi
	grep -q '^enabled = true$' "$proj/.grok/config.toml"
	test -f "$tmp/home3/.agents/skills/context-engine/SKILL.md"

	lone="$tmp/lone"
	mkdir -p "$lone"
	lone=$(cd "$lone" && pwd -P)
	HOME="$tmp/home3" CONTEXT_ENGINE_AGENT=mcp CONTEXT_ENGINE_HOSTS=pi \
		CONTEXT_ENGINE_BIN="$tmp/context-engine" CONTEXT_ENGINE_ROOT="$lone" \
		bash "$here/install-agents.sh" "$skill" >/dev/null
	python3 - "$lone" "$tmp/context-engine" <<'PY'
import json, sys
pi = json.load(open(sys.argv[1] + "/.pi/mcp.json"))
assert pi["mcpServers"]["context-engine"]["command"] == sys.argv[2]
PY

	printf '{\n  // note\n  "mcpServers": {}\n}\n' >"$proj/.mcp.json"
	if HOME="$tmp/home3" CONTEXT_ENGINE_AGENT=mcp CONTEXT_ENGINE_HOSTS=claude \
		CONTEXT_ENGINE_ROOT="$proj" bash "$here/install-agents.sh" "$skill" >/dev/null; then
		die "invalid JSON was accepted"
	fi
	grep -q note "$proj/.mcp.json"

	HOME="$tmp/home4" CONTEXT_ENGINE_AGENT=skip bash "$here/install-agents.sh" "$skill" >/dev/null
	test ! -e "$tmp/home4/.agents"

	if HOME="$tmp/home5" CONTEXT_ENGINE_AGENT=skill CONTEXT_ENGINE_HOSTS=gh \
		bash "$here/install-agents.sh" "$skill" >/dev/null; then
		die "unknown agent was accepted"
	fi

	HOME="$tmp/home6" CONTEXT_ENGINE_AGENT=skill CONTEXT_ENGINE_HOSTS= \
		bash "$here/install-agents.sh" "$skill" >/dev/null
	test -f "$tmp/home6/.agents/skills/context-engine/SKILL.md"
	test ! -e "$tmp/home6/.claude"
	mkdir -p "$tmp/empty-root"
	HOME="$tmp/home6" CONTEXT_ENGINE_AGENT=mcp CONTEXT_ENGINE_HOSTS= \
		CONTEXT_ENGINE_ROOT="$tmp/empty-root" bash "$here/install-agents.sh" "$skill" >/dev/null
	test ! -e "$tmp/empty-root/.mcp.json"
	printf 'ok\n'
}

if [ "${1:-}" = --test ]; then
	self_test
	exit 0
fi

run "${1:-}"
