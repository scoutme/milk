import json, random, re, sys, urllib.request
c4 = json.loads(open('/tmp/gen/cap/candidate4w.jsonl').readline())
c2 = json.loads(open('/tmp/gen/cap/candidate2w.jsonl').readline())
cp = lambda r: json.loads(json.dumps(r))
def noblock(r):
    m = r['messages'][-1]; m['content'] = re.sub(r'<milk-context>.*?</milk-context>\s*', '', m['content'], flags=re.S); return r
def nopm(r):
    m = r['messages'][-1]; m['content'] = re.sub(r'\nFor symbols and signatures call project_map[^\n]*\n', '\n', m['content']); return r
def after(r):
    m = r['messages'][-1]; blk = re.search(r'<milk-context>.*?</milk-context>\s*', m['content'], flags=re.S).group(0)
    user = m['content'].replace(blk, '')
    blk = blk.strip().replace("The user's message follows the closing tag.", "The user's message precedes this block.")
    m['content'] = user + '\n\n' + blk; return r
def insys(r):
    m = r['messages'][-1]; blk = re.search(r'<milk-context>.*?</milk-context>\s*', m['content'], flags=re.S).group(0)
    inner = blk.split('\n', 2)[2].rsplit('</milk-context>', 1)[0].strip()
    m['content'] = m['content'].replace(blk, ''); r['messages'][0]['content'] += '\n\n' + inner; return r
V2 = {'W5_small_orient_in_sys': lambda: insys(cp(c4)), 'W6_small_block_after_user': lambda: after(cp(c4))}
V = {'W0_small_as_sent': lambda: cp(c4), 'W1_small_noblock': lambda: noblock(cp(c4)), 'W2_small_no_pm_line': lambda: nopm(cp(c4)), 'W4_standard_as_sent': lambda: cp(c2)}
assert 'For symbols' in c4['messages'][-1]['content'] and nopm(cp(c4))['messages'][-1]['content'].count('project_map') == 0
N = int(sys.argv[1]); random.seed(7); seeds = [random.randrange(1, 2**31) for _ in range(N)]
res = {}
for name, mk in (V2 if len(sys.argv) > 2 else V).items():
    h = 0
    for s in seeds:
        r = mk(); r['seed'] = s; r['stream'] = False; r.pop('stream_options', None)
        out = json.load(urllib.request.urlopen(urllib.request.Request('http://127.0.0.1:8080/v1/chat/completions', json.dumps(r).encode(), {'Content-Type': 'application/json'}), timeout=300))
        msg = out['choices'][0]['message']; names = [t['function']['name'] for t in msg.get('tool_calls') or []]
        h += 'record_memory' in names
        print(name, s, names or (msg.get('content') or '')[:70].replace('\n', ' '), flush=True)
    res[name] = f'{h}/{N}'
print('SUMMARY', json.dumps(res))
