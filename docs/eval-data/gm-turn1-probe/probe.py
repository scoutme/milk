import json, random, re, string, sys, urllib.request
c2 = json.loads(open('/tmp/gen/cap/candidate2.jsonl').readline())
c3 = json.loads(open('/tmp/gen/cap/candidate3.jsonl').readline())
def strip_ctx(r):
    m = r['messages'][-1]; m['content'] = re.sub(r'<milk-context>.*?</milk-context>\s*', '', m['content'], flags=re.S); return r
def no_concise(r):
    r['messages'][0]['content'] = r['messages'][0]['content'].replace('- Be concise.\n', ''); return r
def old_tools(r):
    r['tools'] = c2['tools']; return r
def line_in_sys(r):
    m = r['messages'][-1]; blk = re.search(r'<milk-context>.*?</milk-context>', m['content'], flags=re.S).group(0)
    line = [l for l in blk.split('\n') if 'tool_search' in l][0]
    strip_ctx(r); r['messages'][0]['content'] += '\n\n' + line; return r
V = {
 'G_small_line_in_system': lambda: line_in_sys(json.loads(json.dumps(c3))),
} if len(sys.argv) > 2 else {
 'A_standard': lambda: json.loads(json.dumps(c2)),
 'B_small': lambda: json.loads(json.dumps(c3)),
 'C_small_noctx': lambda: strip_ctx(json.loads(json.dumps(c3))),
 'D_small_noconcise': lambda: no_concise(json.loads(json.dumps(c3))),
 'E_small_oldtools': lambda: old_tools(json.loads(json.dumps(c3))),
 'F_small_noctx_noconcise': lambda: no_concise(strip_ctx(json.loads(json.dumps(c3)))),
}
assert '- Be concise.\n' in c3['messages'][0]['content']
N = int(sys.argv[1]); random.seed(7)
seeds = [random.randrange(1, 2**31) for _ in range(N)]
res = {}
for name, mk in V.items():
    hits = []
    for p in seeds:
        r = mk(); r['seed'] = p
        r['stream'] = False; r.pop('stream_options', None)
        req = urllib.request.Request('http://127.0.0.1:8080/v1/chat/completions', json.dumps(r).encode(), {'Content-Type': 'application/json'})
        out = json.load(urllib.request.urlopen(req, timeout=300))
        msg = out['choices'][0]['message']
        names = [t['function']['name'] for t in msg.get('tool_calls') or []]
        hits.append('record_memory' in names)
        print(name, p, names or (msg.get('content') or '')[:70].replace('\n', ' '), flush=True)
    res[name] = sum(hits)
print('SUMMARY', json.dumps({k: f'{v}/{N}' for k, v in res.items()}))
