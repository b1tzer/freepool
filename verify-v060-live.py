#!/usr/bin/env python3
"""Verify live files.xpro.wang after the v0.6.0 WebDAV deploy (runs on titan).
Token is read from the Komodo stack env file (never printed).
Flow: preflight (health/auth-config/quota/nodes) -> DAV disabled returns
404 -> enable WebDAV via the Settings API (random throwaway password, never
printed) -> full DAV round-trip with curl: MKCOL -> relay PUT -> PROPFIND
-> GET byte-identical -> Range GET -> MOVE -> LOCK + PUT-without-token 423
-> PUT-with-token -> UNLOCK -> redirect-mode PUT (307 + lazy complete)
-> DELETE -> purge -> reconcile clean, final files 0 -> disable WebDAV
again and confirm the site is healthy with DAV off."""
import json, subprocess, hashlib, os, sys, secrets, re

ENV_FILE = '/srv/komodo-periphery/stacks/freepool/.env'
env = {}
for line in open(ENV_FILE):
    if '=' in line and not line.startswith('#'):
        k, v = line.strip().split('=', 1)
        env[k] = v
TOK = env['FREEPOOL_TOKEN']
B = 'https://files.xpro.wang'
DAV = B + '/dav'
UA = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36'
DAV_PASS = secrets.token_hex(12)  # throwaway; never printed
fails = []

def req(method, path, data=None, headers=None, out=None, data_file=None,
        auth=True, dav_auth=False):
    url = path if path.startswith('http') else B + path
    cmd = ['curl', '-s', '-w', '\n%{http_code}', '-A', UA, '-X', method]
    if auth:
        cmd += ['-H', 'Authorization: Bearer ' + TOK]
    if dav_auth:
        cmd += ['-u', 'dav:' + DAV_PASS]
    if headers:
        for k, v in headers.items():
            cmd += ['-H', k + ': ' + v]
    if data is not None:
        cmd += ['--data-binary', data]
    if data_file is not None:
        cmd += ['--data-binary', '@' + data_file]
    if out:
        cmd += ['-o', out]
    cmd.append(url)
    r = subprocess.run(cmd, capture_output=True, text=True, timeout=60)
    body, code = r.stdout.rsplit('\n', 1)
    return int(code), body

def check(name, cond, detail=''):
    print(('PASS' if cond else 'FAIL'), name, detail[:200])
    if not cond:
        fails.append(name)

def j(body):
    return json.loads(body)

def set_dav(enabled, relay=True, backend=''):
    code, body = req('POST', '/api/settings', json.dumps({'webdav': {
        'enabled': enabled, 'prefix': '/dav', 'username': 'dav',
        'password': DAV_PASS, 'backend': backend, 'relay_uploads': relay,
        'max_upload_bytes': 5368709120, 'lock_timeout_seconds': 3600,
        'max_depth': 1}}), {'Content-Type': 'application/json'})
    check(f'settings dav_enabled={enabled} relay={relay}', code == 200, body[:200])
    return code == 200

# --- preflight ---
code, body = req('GET', '/api/health')
check('health 200', code == 200 and j(body).get('ok') is True, body)
code, body = req('GET', '/api/auth-config')
check('auth-config github+google', code == 200 and j(body).get('github_enabled') and j(body).get('google_enabled'), body)
code, body = req('GET', '/api/quota')
q = j(body)
check('quota 4 backends', code == 200 and len(q.get('backends', [])) == 4, body[:300])
code, body = req('GET', '/api/nodes')
n = j(body)
check('nodes 3 up', code == 200 and len(n.get('nodes', [])) == 3 and all(x.get('is_up') for x in n['nodes']), body[:300])

# --- DAV disabled before enabling ---
code, body = req('GET', '/api/settings')
check('dav starts disabled', code == 200 and j(body).get('webdav', {}).get('enabled') is False, body[:300])
code, body = req('PROPFIND', '/dav/', '', dav_auth=True, auth=False)
check('disabled DAV returns 404', code == 404, body[:120])

# --- enable WebDAV ---
set_dav(True)
code, body = req('GET', '/api/settings')
check('dav enabled in settings', j(body).get('webdav', {}).get('enabled') is True, body[:300])

# --- MKCOL + relay PUT ---
code, body = req('MKCOL', '/dav/v060-test', '', dav_auth=True, auth=False)
check('MKCOL v060-test 201', code == 201, body[:120])
code, body = req('MKCOL', '/dav/v060-test', '', dav_auth=True, auth=False)
check('MKCOL existing 405', code == 405, body[:120])
payload = os.urandom(64 * 1024)
open('/tmp/v060.bin', 'wb').write(payload)
sha = hashlib.sha256(payload).hexdigest()
code, body = req('PUT', '/dav/v060-test/roundtrip.bin', data_file='/tmp/v060.bin',
                 headers={'Content-Type': 'application/octet-stream'},
                 dav_auth=True, auth=False)
check('relay PUT 201', code == 201, body[:200])

# --- PROPFIND lists it ---
code, body = req('PROPFIND', '/dav/v060-test',
                 '<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>',
                 headers={'Content-Type': 'application/xml', 'Depth': '1'},
                 dav_auth=True, auth=False)
check('PROPFIND 207 lists file', code == 207 and 'roundtrip.bin' in body
      and 'getcontentlength' in body and str(len(payload)) in body, body[:300])

# --- GET byte-identical via the 302 ---
loc = subprocess.run(
    ['curl', '-s', '-D', '-', '-o', '/dev/null', '-A', UA,
     '-u', 'dav:' + DAV_PASS, DAV + '/v060-test/roundtrip.bin'],
    capture_output=True, text=True, timeout=60).stdout
presigned = [l.split('location: ', 1)[1].strip() for l in loc.splitlines()
             if l.lower().startswith('location: ')][0]
code, _ = req('GET', presigned, out='/tmp/v060-dl.bin', auth=False)
dl = open('/tmp/v060-dl.bin', 'rb').read()
check('GET sha match', code == 200 and hashlib.sha256(dl).hexdigest() == sha)

# --- Range GET relayed (raw bytes: random payload is not UTF-8) ---
r = subprocess.run(
    ['curl', '-s', '-w', '\n%{http_code}', '-A', UA,
     '-u', 'dav:' + DAV_PASS, '-H', 'Range: bytes=0-9',
     DAV + '/v060-test/roundtrip.bin'],
    capture_output=True, timeout=60)
range_body, range_code = r.stdout.rsplit(b'\n', 1)
check('Range GET 206 first 10 bytes', int(range_code) == 206 and range_body == payload[:10],
      repr(range_body)[:120])

# --- MOVE ---
code, body = req('MOVE', '/dav/v060-test/roundtrip.bin', '',
                 headers={'Destination': DAV + '/v060-test/renamed.bin'},
                 dav_auth=True, auth=False)
check('MOVE 201', code == 201, body[:120])
code, body = req('PROPFIND', '/dav/v060-test/roundtrip.bin', '',
                 headers={'Depth': '0'}, dav_auth=True, auth=False)
check('old path 404 after MOVE', code == 404, body[:120])

# --- LOCK: PUT without token 423, with token 204, UNLOCK ---
code, body = req('LOCK', '/dav/v060-test/renamed.bin',
                 '<?xml version="1.0"?><D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype><D:owner>verify-v060</D:owner></D:lockinfo>',
                 headers={'Content-Type': 'application/xml'},
                 dav_auth=True, auth=False)
m = re.search(r'opaquelocktoken:[0-9a-f]+', body)
check('LOCK 200 with token', code == 200 and m is not None, body[:200])
token = m.group(0) if m else ''
code, body = req('PUT', '/dav/v060-test/renamed.bin', data_file='/tmp/v060.bin',
                 headers={'Content-Type': 'application/octet-stream'},
                 dav_auth=True, auth=False)
check('PUT without lock token 423', code == 423, body[:120])
code, body = req('PUT', '/dav/v060-test/renamed.bin', data_file='/tmp/v060.bin',
                 headers={'Content-Type': 'application/octet-stream',
                          'If': '(<' + token + '>) '},
                 dav_auth=True, auth=False)
check('PUT with lock token 204', code == 204, body[:120])
code, body = req('UNLOCK', '/dav/v060-test/renamed.bin', '',
                 headers={'Lock-Token': '<' + token + '>'},
                 dav_auth=True, auth=False)
check('UNLOCK 204', code == 204, body[:120])

# --- redirect mode: 307 + lazy completion ---
set_dav(True, relay=False)
payload2 = os.urandom(32 * 1024)
open('/tmp/v060b.bin', 'wb').write(payload2)
sha2 = hashlib.sha256(payload2).hexdigest()
# One PUT, headers captured: the 307 Location is the presigned URL.
loc2 = subprocess.run(
    ['curl', '-s', '-D', '-', '-o', '/dev/null', '-A', UA,
     '-u', 'dav:' + DAV_PASS, '-X', 'PUT',
     '--data-binary', '@/tmp/v060b.bin',
     '-H', 'Content-Type: application/octet-stream',
     DAV + '/v060-test/redirect.bin'],
    capture_output=True, text=True, timeout=60).stdout
redir = [l.split('location: ', 1)[1].strip() for l in loc2.splitlines()
         if l.lower().startswith('location: ')][0] if 'location: ' in loc2.lower() else ''
check('redirect PUT 307 with Location', 'location: ' in loc2.lower() and redir != '', loc2[:200])
code, _ = req('PUT', redir, data_file='/tmp/v060b.bin', auth=False,
              headers={'Content-Type': 'application/octet-stream'})
check('direct PUT to presigned URL 200', code == 200)
code, body = req('PROPFIND', '/dav/v060-test/redirect.bin', '',
                 headers={'Depth': '0'}, dav_auth=True, auth=False)
check('lazy complete: file visible after direct PUT', code == 207 and 'redirect.bin' in body, body[:200])
set_dav(True, relay=True)

# --- DELETE, purge, reconcile ---
code, body = req('DELETE', '/dav/v060-test', '', dav_auth=True, auth=False)
check('DELETE folder tree 204', code == 204, body[:120])
code, body = req('GET', '/api/files?trash=1')
trash = j(body).get('files', [])
# 3: renamed.bin (live) + its overwritten version (already in trash
# from the PUT-with-token overwrite) + redirect.bin.
check('trashed files visible', code == 200 and len(trash) == 3, body[:300])
for f in trash:
    code, body = req('POST', '/api/files/' + f['id'] + '/purge', '{}',
                     {'Content-Type': 'application/json'})
    check('purge ' + f['name'], code == 200, body[:120])
code, body = req('GET', '/api/files')
v = j(body)
check('final files 0', code == 200 and v.get('files') == [] and
      all(f.get('name') == 'verify' for f in v.get('folders', [])), body[:300])
code, body = req('POST', '/api/reconcile', '{}', {'Content-Type': 'application/json'})
r = j(body)
check('reconcile clean', code == 200 and r.get('missing') == [] and r.get('orphans') == [] and r.get('dangling_folders') == [], body[:300])

# --- disable WebDAV again; site stays healthy ---
set_dav(False)
code, body = req('GET', '/api/health')
check('health 200 after disable', code == 200 and j(body).get('ok') is True, body)
code, body = req('PROPFIND', '/dav/', '', dav_auth=True, auth=False)
check('DAV 404 again after disable', code == 404, body[:120])

print()
print('RESULT:', 'ALL PASS' if not fails else f'{len(fails)} FAILURES: {fails}')
sys.exit(1 if fails else 0)
