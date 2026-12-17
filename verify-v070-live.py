#!/usr/bin/env python3
"""Live check for FreePool v0.7.0 (runs on titan). Reads the API token
from /srv/komodo-periphery/stacks/freepool/.env itself; never prints it.

Checks: health, the NEW React UI shell serves at / (root marker +
hashed /assets/* JS/CSS load with 200), DAV still enabled with the
user's settings untouched, GET /dav/ still returns the HTML listing,
live file count reported (read-only), settings GET-only.

READ-ONLY: never POSTs settings, never disables DAV, never changes
the DAV password, never uploads or deletes any file.
"""
import json
import re
import urllib.error
import urllib.request

BASE = 'https://files.xpro.wang'
tok = None
for line in open('/srv/komodo-periphery/stacks/freepool/.env'):
    line = line.strip()
    if line.startswith('FREEPOOL_TOKEN='):
        tok = line.split('=', 1)[1].strip().strip('"').strip("'")
assert tok, 'no FREEPOOL_TOKEN in Komodo stack .env'

fails = []


def check(name, cond, detail=''):
    print(('PASS' if cond else 'FAIL'), name, str(detail)[:200])
    if not cond:
        fails.append(name)


def req(method, path, headers=None):
    h = {'Authorization': 'Bearer ' + tok, 'User-Agent': 'freepool-verify/1.0'}
    if headers:
        h.update(headers)
    r = urllib.request.Request(BASE + path, method=method, headers=h)
    try:
        with urllib.request.urlopen(r, timeout=30) as resp:
            return resp.status, resp.headers.get('Content-Type', ''), resp.read().decode('utf-8', 'replace')
    except urllib.error.HTTPError as e:
        return e.code, e.headers.get('Content-Type', ''), e.read().decode('utf-8', 'replace')


code, _, body = req('GET', '/api/health')
check('health 200', code == 200 and json.loads(body).get('ok') is True, body)

code, ct, shell = req('GET', '/')
check('GET / 200 new UI shell', code == 200 and 'text/html' in ct and '<div id="root">' in shell, f'{code} {ct}')
check('shell has no old single-file markers', 'id="login"' not in shell and 'showLogin' not in shell, '')
m_js = re.search(r'/assets/index-[^"]+\.js', shell)
m_css = re.search(r'/assets/index-[^"]+\.css', shell)
check('shell references hashed JS + CSS', bool(m_js) and bool(m_css), f'js={m_js.group(0) if m_js else None}')
if m_js:
    code, ct, _ = req('GET', m_js.group(0))
    check('JS asset 200 javascript', code == 200 and 'javascript' in ct, f'{code} {ct}')
if m_css:
    code, ct, _ = req('GET', m_css.group(0))
    check('CSS asset 200 css', code == 200 and 'css' in ct, f'{code} {ct}')
code, _, _ = req('GET', '/index.html')
check('GET /index.html 200', code == 200, code)

code, _, body = req('GET', '/api/settings')
d = json.loads(body) if code == 200 else {}
dv = d.get('webdav', {})
check('settings 200', code == 200, body[:200])
check('DAV still enabled (untouched)', dv.get('enabled') is True, json.dumps(dv))
check('webdav block has no prefix key', 'prefix' not in dv, json.dumps(dv))

code, ct, body = req('GET', '/dav/')
check('GET /dav/ still 200 html listing', code == 200 and 'text/html' in ct and 'FreePool WebDAV' in body, f'{code} {ct}')

code, _, body = req('GET', '/api/files')
n = len(json.loads(body).get('files', [])) if code == 200 else -1
check('live files listed (read-only)', code == 200, f'count={n}')
code, _, body = req('GET', '/api/quota')
q = json.loads(body) if code == 200 else {}
check('quota 200, 4 backends', code == 200 and len(q.get('backends', [])) == 4, f'{code} backends={len(q.get("backends", []))}')
code, _, body = req('GET', '/api/nodes')
nd = json.loads(body) if code == 200 else {}
check('nodes 200, 3 up', code == 200 and len([x for x in nd.get('nodes', []) if x.get('is_up')]) == 3,
      f'{code} nodes={len(nd.get("nodes", []))}')

print('RESULT:', 'ALL PASS' if not fails else 'FAILURES: ' + ', '.join(fails))
raise SystemExit(1 if fails else 0)
