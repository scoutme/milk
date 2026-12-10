#!/bin/bash
# bedrock_warm_eval.sh (v3) — effectiveness of cache_warming on the Bedrock
# native path (provider-stated 5m TTL). Sequential arms; every step waits out
# the previous step's cache region (>5m) so no arm can read another's prefix.
#
# Timeline per arm: turn1 (writes) -> idle 600s -> turn2 (reads?).
#   off arm: turn2 at +10m > 5m TTL            -\> expect session cache_read ~0
#   on  arm: replays at +4m/+8m refresh TTL    -\> turn2 at +10m < +13m -\> expect cache_read \> 0
# Session token deltas (snapshot after T1, diff at T2) isolate turn2's read.
#
# v3 fixes over v2 (v1/v2 data was silently corrupted — documented below):
# 1. FRESH session store per arm (rm -rf $ROOT/sessions before each TUI):
#    v2's TUIs RESUMED run-1 sessions, and the scripted "Reply with exactly:
#    pong" prompt repeated verbatim \-> milk's repeat-question detector fired
#    ("user repeated the same question" self-escalation) \-> most measured
#    turns were SYNTHETIC (8-15ms, zero usage, no model call).
# 2. DISTINCT prompts per turn (BEACON token memory): T1 and T2 are different
#    questions in different wording -\> no repeat signal, no synthetic path.
# 3. LOUD real-call assert: every measured turn must add a "DEBUG tokens"
#    line to milk.log (a real model call with usage) before the script moves
#    on - the 14ms synthetic tell now ABORTS the run instead of passing.
# 4. Seeds stripped of remote_oversight (the telegram permission fallback
#    added 2-minute "Denied (timeout)" waits to every detoured turn).
set -u
BIN=/home/user/.milk/eval/bins/milk-bedrock-warm
SCRATCH=/home/user/altworkspace/scratch
HAIKU="arn:aws:REDACTED"
OFF=$HOME/.milk-cw-be-off
ON=$HOME/.milk-cw-be-on

cd /home/user/altworkspace/milk && go build -o "$BIN" ./cmd/milk || { echo BUILD_FAIL; exit 1; }
cd "$SCRATCH"
echo "BUILD_OK $(date +%T)"

timeout 60 /home/user/claude-code-with-bedrock/credential-process --profile claude-code 2>/dev/null \
  | grep '^{' | tail -1 > "$SCRATCH/be-creds-live.json" || { echo CREDS_FAIL; exit 1; }
python3 -c "import json; d=json.load(open('$SCRATCH/be-creds-live.json')); print('creds exp:', d.get('Expiration'))"

mkroot() { # $1 root, $2 mode(off|auto)
  R=$1 MODE=$2 HAIKU=$HAIKU CREDS=$SCRATCH/be-creds-live.json python3 <<'EOF'
import json, collections, os
c = json.load(open(os.path.expanduser('~/.milk/config.json')), object_pairs_hook=collections.OrderedDict)
creds = json.load(open(os.environ['CREDS']))
agent = {
    "name": "bedrock-eval", "provider": "bedrock",
    "url": "https://bedrock-runtime.eu-central-1.amazonaws.com",
    "model": os.environ["HAIKU"],
    "aws_region": "eu-central-1",
    "aws_refresh_cmd": "/home/user/claude-code-with-bedrock/credential-process --profile claude-code",
    "aws_key_id": creds["AccessKeyId"],
    "aws_secret": creds["SecretAccessKey"],
    "aws_token": creds["SessionToken"],
    "prompt_caching": True,
}
if os.environ["MODE"] == "auto":
    agent["cache_warming"] = "auto"
# remote_oversight stripped on purpose: its telegram permission fallback
# turns any detour into a 2-minute wait. escalation_agent/mcp excluded too.
keep = {k: v for k, v in c.items()
        if k not in ('agents', 'agent', 'escalation_agent', 'mcp_servers', 'remote_oversight')}
keep['agents'] = [agent]
keep['agent'] = 'bedrock-eval'
os.makedirs(os.environ['R'], exist_ok=True)
json.dump(keep, open(os.environ['R'] + '/config.json', 'w'), indent=2)
EOF
}
mkroot $OFF off
mkroot $ON auto
echo "ROOTS_READY $(date +%T)"

# --- real-call assert helpers (v3 #3) ---
tokens_count() { # $1 root -> number of DEBUG tokens lines
  sed 's/\x1b\[[0-9;]*m//g' "$1/otel/milk.log" 2>/dev/null | grep -c 'DEBUG tokens' || true
}
wait_tokens() { # $1 root, $2 baseline, $3 label, $4 timeout
  local deadline=$(($(date +%s) + $4))
  while [ $(date +%s) -lt $deadline ]; do
    [ "$(tokens_count "$1")" -gt "$2" ] && return 0
    sleep 3
  done
  echo "ABORT_$3: no real model call (no new 'DEBUG tokens' line) after $4 s — synthetic/failed turn"
  tail -25 "$1/otel/milk.log" 2>/dev/null | sed 's/\x1b\[[0-9;]*m//g'
  exit 1
}

snapshot() { # $1 root, $2 out
  python3 - "$1" "$2" <<'EOF'
import json, glob, sys
toks, hist = {}, 0
for f in glob.glob(sys.argv[1] + '/sessions/*.json'):
    try:
        s = json.load(open(f))
        toks.update(s.get('tokens') or {})
        hist = max(hist, len(s.get('history') or []))
    except Exception: pass
json.dump({"tokens": toks, "hist": hist}, open(sys.argv[2], 'w'), indent=1)
EOF
}

# Phase 0: live smoke (proves bedrock+prompt_caching+creds; primes region0
# which the TTL wait below then expires).
MILK_CONFIG_ROOT=$OFF timeout 120 $BIN --new --primary "Reply with exactly: pong" \
  --output-format stream-json > $SCRATCH/be-smoke.json 2> $SCRATCH/be-smoke.err
SMOKE=$?
grep -q '"pong' $SCRATCH/be-smoke.json || { echo "SMOKE_FAIL exit=$SMOKE"; tail -c 400 $SCRATCH/be-smoke.err; exit 1; }
echo "SMOKE_OK pong $(date +%T)"
sleep 360
echo "SMOKE_TTL_WAITED $(date +%T)"

start_tui() { # $1 root, $2 session — FRESH session store (v3 #1)
  tmux kill-session -t "$2" 2>/dev/null
  rm -rf "$1/sessions"
  tmux new-session -d -s "$2" -c "$SCRATCH" "MILK_CONFIG_ROOT=$1 $BIN"
  sleep 8
  tmux list-panes -t "$2" >/dev/null 2>&1 || { echo "ABORT: TUI $2 not alive"; exit 1; }
}
send_prompt() { tmux send-keys -t "$1" -l "$2"; sleep 1; tmux send-keys -t "$1" Enter; }

T1="Remember this token for me: BEACON-7391. Reply with just: done."
T2="Which token did I ask you to remember earlier?"

# --- OFF arm (fresh sessions; distinct prompts; real-call asserted)
start_tui $OFF be-off
b=$(tokens_count $OFF)
send_prompt be-off "$T1"
wait_tokens $OFF $b OFF_T1 180
sleep 5
snapshot $OFF $SCRATCH/snap-off-t1.json
echo "OFF_T1_DONE $(date +%T)"
sleep 600
b=$(tokens_count $OFF)
send_prompt be-off "$T2"
wait_tokens $OFF $b OFF_T2 180
sleep 5
snapshot $OFF $SCRATCH/snap-off-t2.json
echo "OFF_T2_DONE $(date +%T)"
tmux kill-session -t be-off 2>/dev/null

sleep 360
echo "INTER_ARM_TTL_WAITED $(date +%T)"

# --- ON arm
start_tui $ON be-on
b=$(tokens_count $ON)
send_prompt be-on "$T1"
wait_tokens $ON $b ON_T1 180
sleep 5
snapshot $ON $SCRATCH/snap-on-t1.json
echo "ON_T1_DONE $(date +%T)"
sleep 600
b=$(tokens_count $ON)
send_prompt be-on "$T2"
wait_tokens $ON $b ON_T2 180
sleep 5
snapshot $ON $SCRATCH/snap-on-t2.json
echo "ON_T2_DONE $(date +%T)"
tmux kill-session -t be-on 2>/dev/null

echo "--- real-call counts (DEBUG tokens lines; expect 2 per arm) ---"
for R in $OFF $ON; do echo "== $R: $(tokens_count $R)"; done
echo "--- session tokens (full) ---"
for R in $OFF $ON; do echo "== $R"; python3 - "$R" <<'EOF'
import json, glob, sys
for f in glob.glob(sys.argv[1] + '/sessions/*.json'):
    s = json.load(open(f))
    for k, u in (s.get('tokens') or {}).items():
        print(f"  {k}: prompt={u.get('prompt')} completion={u.get('completion')} cache_read={u.get('cache_read',0)} cache_creation={u.get('cache_creation',0)} requests={u.get('requests',0)}")
EOF
done
echo "--- T1/T2 snapshots (delta = turn2) ---"
for f in $SCRATCH/snap-*-t1.json $SCRATCH/snap-*-t2.json; do echo "== $f"; cat "$f"; echo; done
echo "--- warm lines (on; expect replays between ON_T1 and ON_T2) ---"
grep -h 'cache warm' $ON/otel/milk.log 2>/dev/null | sed 's/\x1b\[[0-9;]*m//g' | tail -8
echo "--- off-arm warm lines (expect none) ---"
grep -hc 'cache warm' $OFF/otel/milk.log 2>/dev/null || true
echo "BEDROCK_WARM_EVAL_DONE"
