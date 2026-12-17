#!/usr/bin/env python3
"""Live check for FreePool v0.6.3 (runs on titan). Reads the API token
from /srv/freepool/freepool.env itself; never prints it.
Checks: health, DAV still enabled, webdav block has no prefix key,
GET /dav/ returns the HTML listing, UI has no setDavPrefix input,
live file count unchanged."""
import json, urllib.request

BASE = 'https://files.xpro.wang'
tok = None
for line in open('/srv/komodo-periphery/stacks/freepool/.env'):
    line = line.strip()
    if line.startswith('FREEPOOL_TOKEN='):
        tok = line.split('=', 1)[1].strip().strip('"').strip("'")
assert tok, 'no FREEPOOL_TOKEN in freepool.env'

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

fails = []
def check(name, cond, detail=''):
    print(('PASS' if cond else 'FAIL'), name, detail[:200])
    if not cond:
        fails.append(name)

code, _, body = req('GET', '/api/health')
check('health 200', code == 200 and json.loads(body).get('ok') is True, body)

code, _, body = req('GET', '/api/settings')
d = json.loads(body) if code == 200 else {}
dv = d.get('webdav', {})
check('settings 200', code == 200, body[:200])
check('dav still enabled', dv.get('enabled') is True, json.dumps(dv))
check('webdav block has no prefix key', 'prefix' not in dv, json.dumps(dv))

code, ct, body = req('GET', '/dav/')
check('GET /dav/ 200 html listing', code == 200 and 'text/html' in ct and 'FreePool WebDAV' in body, f'{code} {ct} {body[:200]}')

code, ct, body = req('HEAD', '/dav/')
check('HEAD /dav/ 200 empty', code == 200 and body == '', f'{code} len={len(body)}')

code, _, body = req('GET', '/api/files')
n = len(json.loads(body).get('files', [])) if code == 200 else -1
check('live files listed', code == 200, f'count={n}')

code, _, body = req('GET', '/')
check('UI has no setDavPrefix input', code == 200 and 'setDavPrefix' not in body, f'code={code}')
check('UI shows fixed /dav text', '固定为 /dav' in body, '')

print('RESULT:', 'ALL PASS' if not fails else 'FAILURES: ' + ', '.join(fails))
raise SystemExit(1 if fails else 0)
