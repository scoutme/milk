#!/bin/bash
# MiMo idle-gap probe on the current build. Each gap gets its own state root, its own workdir and its own
# ~3K-token random filler in turn 1, so the only thing a cache hit on turn 2 can come from is that session's own
# history (plus the shared system prompt and tools). One-shot processes exit between turns: nothing warms the cache.
# Gaps run concurrently because the prefixes are unique and the processes only sleep.
BIN=/home/user/.milk/eval/bins/milk-candidate6
OUT=/tmp/gen/idle
GAPS="${GAPS:-3 12 20 30}"
for g in $GAPS; do
  R=$HOME/.milk-idle-$g; W=$OUT/work-$g
  rm -rf "$R" "$W"; mkdir -p "$R" "$W"
  cp ~/.milk/eval/configs/tq-seed-minimal.json "$R/config.json"
  python3 - "$g" "$W/filler.txt" <<'PY'
import random, sys
g, out = sys.argv[1], sys.argv[2]
rnd = random.Random(f"idle-{g}-{random.random()}")
syl = ["ka","to","mi","ra","su","ne","lo","vi","da","pe","zu","ho","fa","ti","gro","bel","nor","quin","sel","dra"]
words = ["".join(rnd.choice(syl) for _ in range(rnd.randint(2,3))) for _ in range(1500)]
open(out, "w").write(" ".join(words))
PY
  (
    cd "$W" || exit 1
    P1="This block is random filler for a caching test. Ignore its content. Reply with exactly: ok. $(cat filler.txt)"
    MILK_CONFIG_ROOT=$R $BIN --new --primary "$P1" --output-format stream-json > turn1.json 2> turn1.err
    echo "idle-$g turn1 done $(date +%T)"
    python3 - "$R" "$W/snap1.json" <<'PY'
import json, glob, sys
t={}
for f in glob.glob(sys.argv[1]+'/sessions/*.json'):
    try: t.update(json.load(open(f)).get('tokens') or {})
    except Exception: pass
json.dump(t, open(sys.argv[2],'w'))
PY
    sleep $((g*60))
    MILK_CONFIG_ROOT=$R $BIN --primary "Reply with exactly: ok again" --output-format stream-json > turn2.json 2> turn2.err
    echo "idle-$g turn2 done $(date +%T)"
    python3 - "$R" "$W/snap2.json" <<'PY'
import json, glob, sys
t={}
for f in glob.glob(sys.argv[1]+'/sessions/*.json'):
    try: t.update(json.load(open(f)).get('tokens') or {})
    except Exception: pass
json.dump(t, open(sys.argv[2],'w'))
PY
  ) &
done
wait
python3 - $GAPS <<'PY'
import json, os, sys
for g in sys.argv[1:]:
    W=f'/tmp/gen/idle/work-{g}'
    try:
        a=json.load(open(W+'/snap1.json')); b=json.load(open(W+'/snap2.json'))
    except Exception as e:
        print(f"gap {g} min: MISSING ({e})"); continue
    def tot(d,k): return sum(v.get(k,0) for v in d.values())
    p1,c1=tot(a,'prompt'),tot(a,'cache_read')
    dp,dc=tot(b,'prompt')-p1,tot(b,'cache_read')-c1
    print(f"gap {g:>2} min: turn1 uncached={p1} cached={c1} | turn2 uncached={dp} cached={dc} | turn2 cached share={dc/(dp+dc):.1%}" if dp+dc else f"gap {g}: no tokens")
print("MIMO_IDLE_DONE")
PY
