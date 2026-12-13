#!/usr/bin/env bash
set -euo pipefail

bin=""
model="gemma2"
cache_dir=""
report=""
allow_fallback=0
require_provider=""

while [ $# -gt 0 ]; do
	case "$1" in
	--bin)
		bin="$2"
		shift 2
		;;
	--model)
		model="$2"
		shift 2
		;;
	--cache-dir)
		cache_dir="$2"
		shift 2
		;;
	--report)
		report="$2"
		shift 2
		;;
	--allow-fallback)
		allow_fallback=1
		shift
		;;
	--require-provider)
		require_provider="$2"
		shift 2
		;;
	*)
		printf 'usage: %s [--bin PATH] [--model gemma2|qwen3|none] [--cache-dir PATH] [--report PATH] [--allow-fallback] [--require-provider NAME]\n' "$0" >&2
		exit 2
		;;
	esac
done

tmp_base=$(mktemp -d /tmp/phonon-regress.XXXXXX)
repo="$tmp_base/repo"
mkdir -p "$repo" "$repo/py" "$repo/web"

export PHONON_CONFIG_DIR="$tmp_base/config"
export PHONON_CACHE_DIR="${cache_dir:-$tmp_base/cache}"
export PHONON_MODEL="$model"
mkdir -p "$PHONON_CONFIG_DIR" "$PHONON_CACHE_DIR"

cleanup() {
	if [ -f "$repo/.phonon/daemon.pid" ]; then
		pid=$(cat "$repo/.phonon/daemon.pid" 2>/dev/null || true)
		if [ -n "${pid:-}" ]; then
			kill "$pid" 2>/dev/null || true
		fi
	fi
	rm -rf "$tmp_base"
}
trap cleanup EXIT

if [ -z "$bin" ]; then
	bin="$tmp_base/phonon"
	go build -tags notreesitter -o "$bin" ./cmd/phonon
fi

cat >"$repo/auth.go" <<'EOF'
package main

func VerifyToken(tok string) bool {
	return checkSig(tok)
}

func checkSig(tok string) bool {
	return len(tok) > 3
}
EOF

cat >"$repo/main.go" <<'EOF'
package main

func main() {
	_ = VerifyToken("abcd")
}
EOF

cat >"$repo/py/service.py" <<'EOF'
def verify_session(token: str) -> bool:
    return len(token) > 3
EOF

cat >"$repo/web/app.ts" <<'EOF'
export function authHeader(tok: string): string {
  return "Bearer " + tok;
}
EOF

if [ "$model" != "none" ]; then
	"$bin" prefetch --model "$model"
fi

"$bin" setup --model "$model" --yes
test -f "$PHONON_CONFIG_DIR/phonon/config.json"

if [ "$model" != "none" ]; then
	lock_free=0
	for _ in $(seq 1 200); do
		if [ ! -e "$PHONON_CACHE_DIR/models/$model.lock" ]; then
			lock_free=1
			break
		fi
		sleep 0.05
	done
	test "$lock_free" -eq 1
fi

"$bin" status --root "$repo" | grep -q "phase:"

ready_json=""
for _ in $(seq 1 600); do
	status_out=$("$bin" status --json --root "$repo")
	if python3 - "$status_out" "$model" "$allow_fallback" <<'PY'
import json, sys
d = json.loads(sys.argv[1])
model = sys.argv[2]
allow_fb = sys.argv[3] == "1"
st = d.get("status", {})
if not d.get("ok") or st.get("phase") != "ready":
    sys.exit(1)
if model != "none" and not allow_fb and st.get("chunksEmbedded", 0) <= 0:
    msg = st.get("message", "")
    if "unavailable" in msg.lower():
        print("embeddings unavailable: " + msg, file=sys.stderr)
        sys.exit(2)
    sys.exit(1)
PY
	then
		ready_json="$status_out"
		break
	else
		rc=$?
		if [ "$rc" -eq 2 ]; then
			exit 1
		fi
	fi
	sleep 0.2
done
test -n "$ready_json"

"$bin" find auth --root "$repo" | grep -q "auth.go"
"$bin" search VerifyToken --root "$repo" | grep -q "auth.go"
"$bin" search VerifyToken --semantic --root "$repo" | grep -q "VerifyToken"
"$bin" define VerifyToken --root "$repo" | grep -q "auth.go"
"$bin" callers VerifyToken --root "$repo" | grep -q "^edges\["
"$bin" map VerifyToken --root "$repo" | grep -q "VerifyToken"
"$bin" pack VerifyToken --root "$repo" | grep -q "focal\["

ids1=$("$bin" tokens VerifyToken --format ids --json --root "$repo")
ids2=$("$bin" tokens VerifyToken --format ids --json --root "$repo")
vec_fp16=$("$bin" tokens VerifyToken --format vec --dtype fp16 --json --root "$repo")
vec_int8=$("$bin" tokens VerifyToken --format vec --dtype int8 --json --root "$repo")

python3 - "$ids1" "$ids2" "$vec_fp16" "$vec_int8" "$model" "$allow_fallback" <<'PY'
import base64, json, math, struct, sys

ids1 = json.loads(sys.argv[1])
ids2 = json.loads(sys.argv[2])
fp16 = json.loads(sys.argv[3])
int8 = json.loads(sys.argv[4])
model = sys.argv[5]
allow_fb = sys.argv[6] == "1"

assert ids1["ok"] and ids1["tokens"]["format"] == "ids"
assert len(ids1["tokens"]["ids"]) > 0
assert ids1["tokens"]["ids"] == ids2["tokens"]["ids"], "ids not deterministic"

for label, obj, elem_bytes in [("fp16", fp16, 2), ("int8", int8, 1)]:
    assert obj["ok"], f"{label} not ok: {obj}"
    tok = obj["tokens"]
    assert tok["format"] == "vec" and tok["dtype"] == label
    shape = tok["shape"]
    assert len(shape) == 2, f"{label} bad shape {shape}"
    n, d = shape
    if model != "none" and not allow_fb:
        assert n > 0 and d > 0, f"{label} expected non-empty tensor, got {shape}"
    else:
        if n == 0:
            assert obj["partial"] is True
            continue
    raw = base64.b64decode(tok.get("tensor", "")) if tok.get("tensor") else open(tok["tensorPath"], "rb").read()
    assert len(raw) == n * d * elem_bytes, f"{label} len={len(raw)} want={n*d*elem_bytes}"
    assert len(tok["spans"]) == n
    if label == "fp16":
        vals = struct.unpack(f"<{n*d}e", raw)
        assert all(math.isfinite(v) for v in vals), "non-finite fp16 value"
        assert any(v != 0.0 for v in vals), "all-zero fp16 tensor"
    else:
        assert len(tok.get("scales", [])) == n, f"int8 scales mismatch: {len(tok.get('scales', []))} vs {n}"
PY

mcp_out=$(printf '%s\n%s\n%s\n%s\n' \
	'{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}' \
	'{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}' \
	'{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"find","arguments":{"query":"auth","scope":"path","limit":10}}}' \
	'{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"pack_context","arguments":{"query":"VerifyToken"}}}' \
	| "$bin" mcp --root "$repo")
printf '%s\n' "$mcp_out" | grep -q 'pack_context'
printf '%s\n' "$mcp_out" | grep -q 'auth.go'
printf '%s\n' "$mcp_out" | grep -q 'focal\['

printf '\nfunc WatchAdded() int { return 99 }\n' >>"$repo/auth.go"
watch_ok=0
for _ in $(seq 1 100); do
	if "$bin" define WatchAdded --root "$repo" | grep -q "WatchAdded"; then
		watch_ok=1
		break
	fi
	sleep 0.05
done
test "$watch_ok" -eq 1

if [ "$model" != "none" ] && [ "$allow_fallback" -eq 0 ]; then
	reused_ok=0
	for _ in $(seq 1 60); do
		if [ "$(grep -c 'phase=embedding' "$repo/.phonon/daemon.log" 2>/dev/null || echo 0)" -ge 2 ]; then
			reused=$(grep 'phase=embedding' "$repo/.phonon/daemon.log" | tail -n 1 | sed -n 's/.*reused=\([0-9][0-9]*\).*/\1/p')
			if [ "${reused:-0}" -gt 0 ]; then
				reused_ok=1
				break
			fi
		fi
		sleep 0.2
	done
	test "$reused_ok" -eq 1
fi

pid=$(cat "$repo/.phonon/daemon.pid")
rss_kb=0
if [ -r "/proc/$pid/status" ]; then
	rss_kb=$(awk '/^VmRSS:/ {print $2}' "/proc/$pid/status" 2>/dev/null || echo 0)
elif command -v ps >/dev/null 2>&1; then
	rss_kb=$(ps -o rss= -p "$pid" 2>/dev/null | tr -d ' ' || echo 0)
fi
final_status=$("$bin" status --json --root "$repo")

if [ -n "$require_provider" ] && [ "$model" != "none" ]; then
	if grep -q 'failed, using CPU' "$repo/.phonon/daemon.log" 2>/dev/null; then
		grep 'failed, using CPU' "$repo/.phonon/daemon.log" >&2
		exit 1
	fi
	python3 - "$final_status" "$require_provider" <<'PY'
import json, sys
st = json.loads(sys.argv[1]).get("status", {})
got = st.get("provider", "")
want = sys.argv[2]
if got != want:
    print(f"provider = {got!r}, want {want!r}", file=sys.stderr)
    sys.exit(1)
PY
fi

kill -TERM "$pid"
for _ in $(seq 1 100); do
	if ! kill -0 "$pid" 2>/dev/null; then
		break
	fi
	sleep 0.05
done
test ! -e "$repo/.phonon/daemon.sock"
test -z "$(find "$repo/.phonon/tmp" -name 'vec-*.bin' 2>/dev/null || true)"

summary=$(python3 - "$final_status" "${rss_kb:-0}" "$model" <<'PY'
import json, platform, sys
st = json.loads(sys.argv[1]).get("status", {})
out = {
    "os": platform.system().lower(),
    "arch": platform.machine().lower(),
    "requestedModel": sys.argv[3],
    "model": st.get("model", ""),
    "accelerator": st.get("accelerator", ""),
    "provider": st.get("provider", ""),
    "phase": st.get("phase", ""),
    "filesListed": st.get("filesListed", 0),
    "filesIndexed": st.get("filesIndexed", 0),
    "filesSymbolled": st.get("filesSymbolled", 0),
    "filesEmbedded": st.get("filesEmbedded", 0),
    "chunksEmbedded": st.get("chunksEmbedded", 0),
    "walkMs": st.get("walkMs", 0),
    "trigramMs": st.get("trigramMs", 0),
    "symbolMs": st.get("symbolMs", 0),
    "embedMs": st.get("embedMs", 0),
    "indexBytes": st.get("indexBytes", 0),
    "daemonRssKB": int(sys.argv[2] or 0),
}
print(json.dumps(out, indent=2))
PY
)

if [ -n "$report" ]; then
	mkdir -p "$(dirname "$report")"
	printf '%s\n' "$summary" >"$report"
fi
printf '%s\n' "$summary"
