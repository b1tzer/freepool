#!/usr/bin/env python3
"""Verify live files.xpro.wang after the v0.5.0 folder-model deploy (runs on titan).
Token is read from the Komodo stack env file (never printed).
Full round-trip: create folder -> upload into it -> download byte-identical
-> rename folder -> list shows new path -> move file -> delete folder (trash)
-> restore -> purge -> reconcile clean, final files 0. Plus legacy '/'-name
upload compat and the ?prefix= shim."""
import json, subprocess, hashlib, os, sys

ENV_FILE = '/srv/komodo-periphery/stacks/freepool/.env'
env = {}
for line in open(ENV_FILE):
    if '=' in line and not line.startswith('#'):
        k, v = line.strip().split('=', 1)
        env[k] = v
TOK = env['FREEPOOL_TOKEN']
B = 'https://files.xpro.wang'
UA = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36'
fails = []

def req(method, path, data=None, headers=None, out=None, data_file=None,
        auth=True):
    url = path if path.startswith('http') else B + path
    cmd = ['curl', '-s', '-w', '\n%{http_code}', '-A', UA, '-X', method]
    if auth:
        cmd += ['-H', 'Authorization: Bearer ' + TOK]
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
code, body = req('GET', '/api/folders?tree=1')
tree = j(body).get('folders', [])
check('migrated verify folder exists', code == 200 and any(f.get('path') == 'verify' for f in tree), body[:200])

# --- create folders ---
code, body = req('POST', '/api/folders', json.dumps({'parent_id': '', 'name': 'v050-test'}),
                 {'Content-Type': 'application/json'})
check('create folder v050-test', code == 201, body)
fid_root = j(body)['folder']['id']
code, body = req('POST', '/api/folders', json.dumps({'parent_id': fid_root, 'name': '2026'}),
                 {'Content-Type': 'application/json'})
check('create nested folder 2026', code == 201, body)
fid_nested = j(body)['folder']['id']

# --- upload into the nested folder (flat key) ---
payload = os.urandom(64 * 1024)
open('/tmp/v050.bin', 'wb').write(payload)
sha = hashlib.sha256(payload).hexdigest()
code, body = req('POST', '/api/upload-intent',
                 json.dumps({'name': 'roundtrip.bin', 'folder_id': fid_nested,
                             'size': len(payload), 'sha256': sha}),
                 {'Content-Type': 'application/json'})
d = j(body)
check('intent 200', code == 200, body[:200])
check('obj_key is flat file_id', d.get('key') == d.get('file_id'), body[:200])
code, _ = req('PUT', d['upload_url'], data_file='/tmp/v050.bin', auth=False,
              headers={'Content-Type': 'application/octet-stream'})
check('PUT 200', code == 200)
code, body = req('POST', '/api/complete', json.dumps({'file_id': d['file_id']}),
                 {'Content-Type': 'application/json'})
check('complete 200', code == 200, body[:200])
file_id = d['file_id']

# --- download byte-identical (302 without Bearer) ---
loc = subprocess.run(
    ['curl', '-s', '-D', '-', '-o', '/dev/null', '-A', UA,
     '-H', 'Authorization: Bearer ' + TOK, B + '/api/download?id=' + file_id],
    capture_output=True, text=True, timeout=60).stdout
presigned = [l.split('location: ', 1)[1].strip() for l in loc.splitlines()
             if l.lower().startswith('location: ')][0]
code, _ = req('GET', presigned, out='/tmp/v050-dl.bin', auth=False)
dl = open('/tmp/v050-dl.bin', 'rb').read()
check('download sha match', code == 200 and hashlib.sha256(dl).hexdigest() == sha)

# --- list in folder, rename folder, list shows new path ---
code, body = req('GET', '/api/files?folder_id=' + fid_nested)
v = j(body)
check('folder lists the file', code == 200 and len(v.get('files', [])) == 1 and v['files'][0]['name'] == 'roundtrip.bin', body[:300])
check('breadcrumb has v050-test/2026', [c['name'] for c in v.get('breadcrumb', [])] == ['根目录', 'v050-test', '2026'], body[:300])
code, body = req('POST', '/api/folders/' + fid_nested + '/rename',
                 json.dumps({'name': '2027'}), {'Content-Type': 'application/json'})
check('rename folder 2026->2027', code == 200, body[:200])
code, body = req('GET', '/api/files?folder_id=' + fid_nested)
v = j(body)
check('breadcrumb follows rename', [c['name'] for c in v.get('breadcrumb', [])] == ['根目录', 'v050-test', '2027'], body[:300])

# --- move file to root ---
code, body = req('POST', '/api/files/' + file_id + '/move',
                 json.dumps({'folder_id': ''}), {'Content-Type': 'application/json'})
check('move file to root', code == 200, body[:200])
code, body = req('GET', '/api/files')
check('file listed at root', code == 200 and any(f['id'] == file_id for f in j(body).get('files', [])), body[:300])

# --- delete the (now empty) folder tree, then legacy-name upload compat ---
# (distinct payload so sha256 dedup does not return the roundtrip file)
payload2 = os.urandom(32 * 1024)
open('/tmp/v050b.bin', 'wb').write(payload2)
sha2 = hashlib.sha256(payload2).hexdigest()
code, body = req('DELETE', '/api/folders/' + fid_root)
check('delete folder tree', code == 200 and j(body).get('folders_deleted') == 2, body[:200])
code, body = req('POST', '/api/upload-intent',
                 json.dumps({'name': 'legacy/v050.bin', 'size': len(payload2), 'sha256': sha2}),
                 {'Content-Type': 'application/json'})
d2 = j(body)
check('legacy /-name intent', code == 200, body[:200])
code, _ = req('PUT', d2['upload_url'], data_file='/tmp/v050b.bin', auth=False,
              headers={'Content-Type': 'application/octet-stream'})
code, body = req('POST', '/api/complete', json.dumps({'file_id': d2['file_id']}),
                 {'Content-Type': 'application/json'})
check('legacy complete', code == 200, body[:200])
code, body = req('GET', '/api/folders?tree=1')
check('legacy folders auto-created', any(f.get('path') == 'legacy' for f in j(body).get('folders', [])), body[:200])
code, body = req('GET', '/api/files?prefix=legacy/')
check('?prefix= shim works', code == 200 and len(j(body).get('files', [])) == 1, body[:300])
legacy_id = j(body)['files'][0]['id']
code, body = req('GET', '/api/folders?tree=1')
legacy_folder = [f for f in j(body)['folders'] if f.get('path') == 'legacy'][0]
code, body = req('DELETE', '/api/folders/' + legacy_folder['id'])
check('delete legacy folder trashes file', code == 200 and j(body).get('files_trashed') == 1, body[:200])
code, body = req('GET', '/api/files?trash=1')
check('trashed file visible at trash root', code == 200 and any(f['id'] == legacy_id for f in j(body).get('files', [])), body[:300])
code, body = req('POST', '/api/files/' + legacy_id + '/restore', '{}',
                 {'Content-Type': 'application/json'})
check('restore re-parents to root', code == 200, body[:200])
code, body = req('GET', '/api/files')
check('restored file at root', any(f['id'] == legacy_id for f in j(body).get('files', [])), body[:300])

# --- purge both test files, reconcile clean ---
for fid in (file_id, legacy_id):
    code, body = req('DELETE', '/api/files/' + fid)
    check('soft-delete ' + fid[:8], code == 200, body[:120])
    code, body = req('POST', '/api/files/' + fid + '/purge', '{}',
                     {'Content-Type': 'application/json'})
    check('purge ' + fid[:8], code == 200, body[:120])
code, body = req('GET', '/api/files')
v = j(body)
# files must be empty; only the migrated (empty) verify folder may remain.
check('final files 0', code == 200 and v.get('files') == [] and
      all(f.get('name') == 'verify' for f in v.get('folders', [])), body[:300])
code, body = req('POST', '/api/reconcile', '{}', {'Content-Type': 'application/json'})
r = j(body)
check('reconcile clean', code == 200 and r.get('missing') == [] and r.get('orphans') == [] and r.get('dangling_folders') == [], body[:300])

print()
print('RESULT:', 'ALL PASS' if not fails else f'{len(fails)} FAILURES: {fails}')
sys.exit(1 if fails else 0)
