package main

// Redis metadata store: the same Store interface on Redis (or any
// Redis-protocol server: self-hosted, Upstash, Redis Cloud).
//
// Key layout (prefix "fp:"):
//
//	fp:backend:<name>   hash: endpoint, bucket, region, capacity_bytes,
//	                     public_endpoint, ord
//	fp:backends         list of backend names, in backends.json order
//	fp:file:<id>        hash: name, folder_id, size, sha256, content_type, backend,
//	                     bucket, obj_key, status, created_at, version,
//	                     expires_at, deleted_at (absent when unset)
//	fp:files:all        sorted set, score=created_at, member=id
//	fp:files:trash      sorted set, score=deleted_at, member=id
//	fp:intents          sorted set, score=expires_at, member=id
//	                     (only initiated/multipart rows)
//	fp:hash:<sha256>:<size>  string -> id, only for completed live files
//	fp:used:<backend>       counter: completed live bytes
//	fp:reserved:<backend>   counter: unexpired initiated/multipart bytes
//
// Folders (v0.5.0, metadata-only — no backend objects):
//
//	fp:folder:<id>      hash: parent_id, name, created_at, updated_at
//	fp:folders:all      set of all folder ids
//	fp:folders:children:<parent>  set of direct child folder ids
//	                     (parent is the parent id, or "-" for root)
//	fp:folder:name:<parent>:<name>  string -> folder id, the
//	                     (parent_id, name) uniqueness index. Parent ids
//	                     are 16-hex random ids, so the ":" separator
//	                     cannot collide across parents even when a
//	                     folder name itself contains ":".
//
// Folder writes go through Lua scripts (same atomicity rule as file
// status transitions): create/rename/move check the name index and
// update hash + sets + index in one step, so two concurrent creators
// of the same name cannot both win.
//
// Dead properties for WebDAV (v0.6.0):
//
//	fp:props:<type>:<id>  hash: field = Clark name "{ns}local",
//	                     value = the raw inner XML of the property
//	                     element. type is "file" or "folder"
//	                     (the root collection is a folder with id "").
//
// SQL computes usage with SUM on every read; Redis cannot, so the
// counters are maintained by the same atomic step that changes a
// file's status (Lua scripts below). If they ever drift, RecountUsage
// re-derives them from a full scan (called by /api/reconcile).
//
// One deliberate difference from SQL: the SQL reserved figure counts
// only intents whose expires_at is still in the future, evaluated at
// read time. The Redis counters count an intent from creation until
// it is completed, expired or deleted, so between an intent's expiry
// moment and the next /api/reconcile the Redis reserved figure is
// higher (conservative: it can only block placement, never
// over-allocate). Reconcile heals it exactly.
//
// Leases are plain fields, exactly like the SQL stores; no Redis TTL
// is relied on for correctness.

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const redisPrefix = "fp:"

type redisStore struct {
	client *redis.Client
}

func (s *redisStore) Close() error { return s.client.Close() }

// openRedisStore connects to Redis. dsn is a redis:// or rediss:// URL
// (redis.ParseURL handles auth, db, TLS) or a bare host:port; empty
// means 127.0.0.1:6379.
func openRedisStore(dsn string) (*redisStore, error) {
	var opts *redis.Options
	var err error
	if dsn == "" {
		dsn = "127.0.0.1:6379"
	}
	if strings.HasPrefix(dsn, "redis://") || strings.HasPrefix(dsn, "rediss://") {
		opts, err = redis.ParseURL(dsn)
		if err != nil {
			return nil, err
		}
	} else {
		opts = &redis.Options{Addr: dsn}
	}
	client := redis.NewClient(opts)
	if err := client.Ping(context.Background()).Err(); err != nil {
		client.Close()
		return nil, err
	}
	return &redisStore{client: client}, nil
}

func backendKey(name string) string { return redisPrefix + "backend:" + name }
func fileKey(id string) string      { return redisPrefix + "file:" + id }
func usedKey(backend string) string { return redisPrefix + "used:" + backend }
func reservedKey(backend string) string {
	return redisPrefix + "reserved:" + backend
}
func hashKey(sha256 string, size int64) string {
	return redisPrefix + "hash:" + sha256 + ":" + strconv.FormatInt(size, 10)
}

func folderKey(id string) string { return redisPrefix + "folder:" + id }
func folderParentKey(parentID string) string {
	if parentID == "" {
		parentID = "-"
	}
	return parentID
}
func folderChildrenKey(parentID string) string {
	return redisPrefix + "folders:children:" + folderParentKey(parentID)
}
func folderNameKey(parentID, name string) string {
	return redisPrefix + "folder:name:" + folderParentKey(parentID) + ":" + name
}

func parseRedisInt(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func parseRedisFile(id string, m map[string]string) *fileRecord {
	if len(m) == 0 {
		return nil
	}
	f := &fileRecord{}
	f.ID = id
	f.Name = m["name"]
	f.FolderID = m["folder_id"]
	f.Size = parseRedisInt(m["size"])
	f.SHA256 = m["sha256"]
	f.ContentType = m["content_type"]
	f.Backend = m["backend"]
	f.Bucket = m["bucket"]
	f.ObjKey = m["obj_key"]
	f.Status = m["status"]
	f.Starred = m["starred"] == "1"
	f.CreatedAt = parseRedisInt(m["created_at"])
	f.UpdatedAt = parseRedisInt(m["updated_at"])
	if f.UpdatedAt == 0 {
		// Rows written before updated_at existed (or never
		// backfilled) were last uploaded when they were created.
		f.UpdatedAt = f.CreatedAt
	}
	f.Version = int(parseRedisInt(m["version"]))
	if v, ok := m["expires_at"]; ok && v != "" {
		n := parseRedisInt(v)
		f.ExpiresAt = &n
	}
	if v, ok := m["deleted_at"]; ok && v != "" {
		n := parseRedisInt(v)
		f.DeletedAt = &n
	}
	// The overwrite snapshot (v0.14.6): four hash fields written
	// by beginOverwriteScript, cleared by cancel/complete. The
	// presence of old_size is what marks a pending overwrite.
	if v, ok := m["old_size"]; ok && v != "" {
		f.OverwriteSnapshot = &overwriteSnapshot{
			Size:        parseRedisInt(v),
			SHA256:      m["old_sha256"],
			ContentType: m["old_content_type"],
			Version:     int(parseRedisInt(m["old_version"])),
		}
	}
	return f
}

func (s *redisStore) ListBackends() ([]Backend, error) {
	ctx := context.Background()
	names, err := s.client.LRange(ctx, redisPrefix+"backends", 0, -1).Result()
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return []Backend{}, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(names))
	for i, name := range names {
		cmds[i] = pipe.HGetAll(ctx, backendKey(name))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	out := make([]Backend, 0, len(names))
	for i, name := range names {
		m, err := cmds[i].Result()
		if err != nil || len(m) == 0 {
			continue
		}
		out = append(out, Backend{
			Name:           name,
			Endpoint:       m["endpoint"],
			Bucket:         m["bucket"],
			Region:         m["region"],
			CapacityBytes:  parseRedisInt(m["capacity_bytes"]),
			PublicEndpoint: m["public_endpoint"],
		})
	}
	return out, nil
}

func (s *redisStore) DiskBackends() ([]Backend, error) {
	all, err := s.ListBackends()
	if err != nil {
		return nil, err
	}
	var out []Backend
	for _, b := range all {
		if strings.HasSuffix(b.Name, "-disk") {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *redisStore) BackendByName(name string) (*Backend, error) {
	m, err := s.client.HGetAll(context.Background(), backendKey(name)).Result()
	if err != nil {
		return nil, err
	}
	if len(m) == 0 {
		return nil, ErrNotFound
	}
	return &Backend{
		Name:           name,
		Endpoint:       m["endpoint"],
		Bucket:         m["bucket"],
		Region:         m["region"],
		CapacityBytes:  parseRedisInt(m["capacity_bytes"]),
		PublicEndpoint: m["public_endpoint"],
	}, nil
}

func (s *redisStore) SaveBackends(backends []Backend) error {
	ctx := context.Background()
	_, err := s.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Del(ctx, redisPrefix+"backends")
		for i, b := range backends {
			pipe.HSet(ctx, backendKey(b.Name), map[string]any{
				"endpoint":        b.Endpoint,
				"bucket":          b.Bucket,
				"region":          b.Region,
				"capacity_bytes":  b.CapacityBytes,
				"public_endpoint": b.PublicEndpoint,
				"ord":             i,
			})
			pipe.RPush(ctx, redisPrefix+"backends", b.Name)
		}
		return nil
	})
	return err
}

// DeleteBackend removes one backend from the list and deletes its
// hash. Idempotent: a missing name is a no-op.
func (s *redisStore) DeleteBackend(name string) error {
	ctx := context.Background()
	_, err := s.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.LRem(ctx, redisPrefix+"backends", 0, name)
		pipe.Del(ctx, backendKey(name))
		return nil
	})
	return err
}

// repointFileScript: 1 = repointed, 0 = not found, 2 = row is on a
// different backend already, 3 = wrong status (only completed and
// deleted rows may move; initiated/multipart intents are not
// objects yet). A completed row moves its used counter from the old
// backend to the new one; a deleted (trash) row carries no used
// bytes, so no counter moves. DeletedAt is untouched.
var repointFileScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
local backend = redis.call('HGET', KEYS[1], 'backend')
if backend ~= ARGV[1] then return 2 end
if status ~= 'completed' and status ~= 'deleted' then return 3 end
local size = redis.call('HGET', KEYS[1], 'size')
redis.call('HSET', KEYS[1], 'backend', ARGV[2], 'bucket', ARGV[3], 'obj_key', ARGV[4])
if status == 'completed' then
  redis.call('INCRBY', 'fp:used:' .. ARGV[1], -tonumber(size))
  redis.call('INCRBY', 'fp:used:' .. ARGV[2], tonumber(size))
end
return 1
`)

func (s *redisStore) RepointFile(id, fromBackend, toBackend, toBucket, toKey string) (bool, error) {
	ctx := context.Background()
	res, err := repointFileScript.Run(ctx, s.client,
		[]string{fileKey(id)}, fromBackend, toBackend, toBucket, toKey).Int()
	if err != nil {
		return false, err
	}
	switch res {
	case 1:
		return true, nil
	case 0:
		return false, ErrNotFound
	default: // 2 = already elsewhere, 3 = wrong status
		return false, nil
	}
}

// BackendFileCounts counts live / trash / unfinished-upload rows
// for one backend. Expired rows are not counted.
func (s *redisStore) BackendFileCounts(backend string) (live, trash, intents int, err error) {
	rows, err := s.ListBackendFiles(backend)
	if err != nil {
		return 0, 0, 0, err
	}
	for _, f := range rows {
		switch f.Status {
		case "completed":
			live++
		case "deleted":
			trash++
		case "initiated", "multipart":
			intents++
		}
	}
	return live, trash, intents, nil
}

// discardBackendFilesScript deletes one backend's file rows and
// their index entries atomically. ARGV[1] is the backend; then per
// file: id, status, size, sha. KEYS[1..3] are fp:files:all,
// fp:files:trash, fp:intents. Counters move with the rows (used
// for completed files, reserved for intents); the dedup index entry
// is removed only when it still points at the discarded row, so a
// surviving duplicate keeps its pointer.
var discardBackendFilesScript = redis.NewScript(`
local backend = ARGV[1]
local n = math.floor((#ARGV - 1) / 4)
for i = 0, n - 1 do
  local id = ARGV[2 + i*4]
  local status = ARGV[3 + i*4]
  local size = tonumber(ARGV[4 + i*4])
  local sha = ARGV[5 + i*4]
  redis.call('DEL', 'fp:file:' .. id)
  redis.call('ZREM', KEYS[1], id)
  redis.call('ZREM', KEYS[2], id)
  redis.call('ZREM', KEYS[3], id)
  if status == 'completed' then
    redis.call('INCRBY', 'fp:used:' .. backend, -size)
    if sha ~= '' then
      local hk = 'fp:hash:' .. sha .. ':' .. size
      if redis.call('GET', hk) == id then redis.call('DEL', hk) end
    end
  elseif status == 'initiated' or status == 'multipart' then
    redis.call('INCRBY', 'fp:reserved:' .. backend, -size)
  end
end
return 1
`)

func (s *redisStore) DiscardBackendFiles(backend string) (live, trash, intents int, err error) {
	ctx := context.Background()
	all, err := s.ListAllFiles()
	if err != nil {
		return 0, 0, 0, err
	}
	type victim struct {
		id, status string
		size       int64
		sha        string
	}
	var victims []victim
	for _, f := range all {
		if f.Backend != backend {
			continue
		}
		switch f.Status {
		case "completed":
			live++
		case "deleted", "purging":
			trash++
		case "initiated", "multipart", "expired":
			intents++
		default:
			continue
		}
		victims = append(victims, victim{id: f.ID, status: f.Status, size: f.Size})
	}
	if len(victims) == 0 {
		return live, trash, intents, nil
	}
	// sha for completed rows (dedup index cleanup).
	pipe := s.client.Pipeline()
	cmds := make([]*redis.StringCmd, len(victims))
	for i, v := range victims {
		if v.status == "completed" {
			cmds[i] = pipe.HGet(ctx, fileKey(v.id), "sha256")
		}
	}
	_, _ = pipe.Exec(ctx)
	for i, v := range victims {
		if v.status == "completed" && cmds[i] != nil {
			if sha, _ := cmds[i].Result(); sha != "" {
				victims[i].sha = sha
			}
		}
	}
	args := []any{backend}
	for _, v := range victims {
		args = append(args, v.id, v.status, v.size, v.sha)
	}
	if err := discardBackendFilesScript.Run(ctx, s.client,
		[]string{redisPrefix + "files:all", redisPrefix + "files:trash", redisPrefix + "intents"},
		args...).Err(); err != nil {
		return 0, 0, 0, err
	}
	for _, v := range victims {
		// Best-effort: orphaned props are unreachable anyway.
		_ = s.DeletePropsFor("file", v.id)
	}
	return live, trash, intents, nil
}

func (s *redisStore) BackendUsage(name string) (used, reserved int64, err error) {
	ctx := context.Background()
	vals, err := s.client.MGet(ctx, usedKey(name), reservedKey(name)).Result()
	if err != nil {
		return 0, 0, err
	}
	if v, ok := vals[0].(string); ok {
		used = parseRedisInt(v)
	}
	if v, ok := vals[1].(string); ok {
		reserved = parseRedisInt(v)
	}
	return used, reserved, nil
}

func (s *redisStore) GetFile(id string) (*fileRecord, error) {
	m, err := s.client.HGetAll(context.Background(), fileKey(id)).Result()
	if err != nil {
		return nil, err
	}
	f := parseRedisFile(id, m)
	if f == nil {
		return nil, ErrNotFound
	}
	return f, nil
}

func (s *redisStore) FileByHash(sha256 string, size int64) (*fileRecord, error) {
	ctx := context.Background()
	id, err := s.client.Get(ctx, hashKey(sha256, size)).Result()
	if err == redis.Nil {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	f, err := s.GetFile(id)
	if err != nil {
		return nil, err
	}
	// Defensive: the index is maintained to point only at completed
	// live files, but never trust it blindly.
	if f.Status != "completed" || f.DeletedAt != nil {
		return nil, ErrNotFound
	}
	return f, nil
}

// allFileRecords scans every file row (full records, sha intact).
// ListAllFiles and the path lookups share it; at personal scale
// (hundreds of rows) a full scan is the same cost the list API
// already pays. Redis has no (folder_id, name) index for files
// (only folders have one), so path lookups filter in Go.
func (s *redisStore) allFileRecords() ([]*fileRecord, error) {
	ctx := context.Background()
	ids, err := s.client.ZRange(ctx, redisPrefix+"files:all", 0, -1).Result()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []*fileRecord{}, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		cmds[i] = pipe.HGetAll(ctx, fileKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	out := make([]*fileRecord, 0, len(ids))
	for i, id := range ids {
		m, err := cmds[i].Result()
		if err != nil {
			return nil, err
		}
		if f := parseRedisFile(id, m); f != nil {
			out = append(out, f)
		}
	}
	return out, nil
}

// fileByPath picks the newest row at (folderID, name) matching
// pred (created_at desc, id desc — the SQL ORDER BY). It returns
// ErrNotFound when no row matches.
func (s *redisStore) fileByPath(folderID, name string, pred func(*fileRecord) bool) (*fileRecord, error) {
	recs, err := s.allFileRecords()
	if err != nil {
		return nil, err
	}
	var best *fileRecord
	for _, f := range recs {
		if f.FolderID != folderID || f.Name != name || !pred(f) {
			continue
		}
		if best == nil || f.CreatedAt > best.CreatedAt ||
			(f.CreatedAt == best.CreatedAt && f.ID > best.ID) {
			best = f
		}
	}
	if best == nil {
		return nil, ErrNotFound
	}
	return best, nil
}

func (s *redisStore) LiveFileByPath(folderID, name string) (*fileRecord, error) {
	return s.fileByPath(folderID, name, func(f *fileRecord) bool {
		return f.Status == "completed" && f.DeletedAt == nil
	})
}

func (s *redisStore) PendingFileByPath(folderID, name string) (*fileRecord, error) {
	now := time.Now().Unix()
	return s.fileByPath(folderID, name, func(f *fileRecord) bool {
		return (f.Status == "initiated" || f.Status == "multipart") &&
			f.ExpiresAt != nil && *f.ExpiresAt > now
	})
}

func (s *redisStore) ListFiles(trash bool) ([]FileRow, error) {
	ctx := context.Background()
	key := redisPrefix + "files:all"
	if trash {
		key = redisPrefix + "files:trash"
	}
	ids, err := s.client.ZRevRange(ctx, key, 0, 199).Result()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []FileRow{}, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		cmds[i] = pipe.HGetAll(ctx, fileKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	out := make([]FileRow, 0, len(ids))
	for i, id := range ids {
		m, err := cmds[i].Result()
		if err != nil {
			return nil, err
		}
		f := parseRedisFile(id, m)
		if f == nil {
			continue
		}
		// The list API never exposed sha256 (the SQL list query does
		// not select it); keep the Redis response byte-identical.
		f.SHA256 = ""
		if trash {
			if f.Status != "deleted" || f.DeletedAt == nil {
				continue
			}
		} else if f.Status != "completed" || f.DeletedAt != nil {
			// Live list shows finished files only: in-progress intents
			// (initiated/multipart) are not downloadable yet, and
			// expired intents must not linger as phantom folders.
			continue
		}
		out = append(out, f.FileRow)
	}
	return out, nil
}

// Lua scripts: each status transition moves the file row and its
// counters in one atomic step, so a crash mid-transition cannot
// leave the counters out of sync with the rows.

var createFileScript = redis.NewScript(`
local status = ARGV[8]
redis.call('HSET', KEYS[1],
  'name', ARGV[1], 'size', ARGV[2], 'sha256', ARGV[3],
  'content_type', ARGV[4], 'backend', ARGV[5], 'bucket', ARGV[6],
  'obj_key', ARGV[7], 'status', status, 'created_at', ARGV[9],
  'updated_at', ARGV[9],
  'version', ARGV[10], 'folder_id', ARGV[13])
if ARGV[11] ~= '' then
  redis.call('HSET', KEYS[1], 'expires_at', ARGV[11])
end
redis.call('ZADD', KEYS[2], ARGV[9], ARGV[12])
if status == 'completed' then
  redis.call('INCRBY', KEYS[4], ARGV[2])
  if ARGV[3] ~= '' then
    redis.call('SET', KEYS[5], ARGV[12])
  end
elseif status == 'initiated' or status == 'multipart' then
  redis.call('INCRBY', KEYS[3], ARGV[2])
  if ARGV[11] ~= '' then
    redis.call('ZADD', KEYS[6], ARGV[11], ARGV[12])
  end
end
return 1
`)

// Returns 1 = created, 2 = already completed, 3 = wrong state
// (deleted/expired/purging — only initiated/multipart may complete),
// 0 = not found. ARGV[1] is the file id, ARGV[2] is now (Unix
// seconds). When the row carries the old_* overwrite snapshot this
// completion publishes an overwrite, so updated_at refreshes to the
// latest upload time. A new file has no snapshot fields and keeps
// the updated_at set at creation. created_at is never changed, and
// neither is the fp:files:all score (its score is created_at).
var completeFileScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status == 'completed' then return 2 end
if status ~= 'initiated' and status ~= 'multipart' then return 3 end
local backend = redis.call('HGET', KEYS[1], 'backend')
local size = redis.call('HGET', KEYS[1], 'size')
local sha = redis.call('HGET', KEYS[1], 'sha256')
local oldVersion = redis.call('HGET', KEYS[1], 'old_version')
redis.call('HSET', KEYS[1], 'status', 'completed')
if oldVersion then
  redis.call('HSET', KEYS[1], 'updated_at', ARGV[2])
end
redis.call('HDEL', KEYS[1], 'expires_at')
redis.call('HDEL', KEYS[1], 'old_size', 'old_sha256', 'old_content_type', 'old_version')
redis.call('ZREM', KEYS[2], ARGV[1])
redis.call('INCRBY', 'fp:reserved:' .. backend, -tonumber(size))
redis.call('INCRBY', 'fp:used:' .. backend, size)
if sha and sha ~= '' then
  redis.call('SET', 'fp:hash:' .. sha .. ':' .. size, ARGV[1])
end
return 1
`)

// Returns 1 = reused, 3 = wrong state (only completed files may
// be reused for an overwrite), 0 = not found. The row's previous
// metadata is persisted as four old_* hash fields in the same
// script, so a later discard / abort / lease expiry can restore
// the previous file without the caller remembering it (see
// expireFileScript).
var beginOverwriteScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status ~= 'completed' then return 3 end
local backend = redis.call('HGET', KEYS[1], 'backend')
local oldSize = redis.call('HGET', KEYS[1], 'size')
local oldSha = redis.call('HGET', KEYS[1], 'sha256')
local oldCtype = redis.call('HGET', KEYS[1], 'content_type')
local oldVersion = redis.call('HGET', KEYS[1], 'version')
redis.call('HSET', KEYS[1], 'status', ARGV[1], 'size', ARGV[2],
  'sha256', ARGV[3], 'content_type', ARGV[4], 'expires_at', ARGV[5],
  'old_size', oldSize, 'old_sha256', oldSha or '',
  'old_content_type', oldCtype or '', 'old_version', oldVersion)
redis.call('HINCRBY', KEYS[1], 'version', 1)
-- Only completed files reach here, so the old size leaves 'used'
-- and the new size enters 'reserved'; the dedup index drops the
-- old hash until the new upload completes.
redis.call('INCRBY', 'fp:used:' .. backend, -tonumber(oldSize))
redis.call('INCRBY', 'fp:reserved:' .. backend, tonumber(ARGV[2]))
if oldSha and oldSha ~= '' then
  redis.call('DEL', 'fp:hash:' .. oldSha .. ':' .. oldSize)
end
redis.call('ZADD', KEYS[2], ARGV[5], ARGV[6])
return 1
`)

// Returns 1 = rolled back, 3 = wrong state (already completed /
// expired, or a newer overwrite cycle began — the version guard
// is what tells a stale cancel from the current one), 0 = not found.
var cancelOverwriteScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status ~= 'initiated' and status ~= 'multipart' then return 3 end
local version = tonumber(redis.call('HGET', KEYS[1], 'version'))
if version ~= tonumber(ARGV[4]) + 1 then return 3 end
local backend = redis.call('HGET', KEYS[1], 'backend')
local curSize = redis.call('HGET', KEYS[1], 'size')
redis.call('HSET', KEYS[1], 'status', 'completed', 'size', ARGV[1],
  'sha256', ARGV[2], 'content_type', ARGV[3], 'version', ARGV[4])
redis.call('HDEL', KEYS[1], 'expires_at')
redis.call('HDEL', KEYS[1], 'old_size', 'old_sha256', 'old_content_type', 'old_version')
redis.call('ZREM', KEYS[2], ARGV[5])
redis.call('INCRBY', 'fp:reserved:' .. backend, -tonumber(curSize))
redis.call('INCRBY', 'fp:used:' .. backend, tonumber(ARGV[1]))
if ARGV[2] ~= '' then
  redis.call('SET', 'fp:hash:' .. ARGV[2] .. ':' .. ARGV[1], ARGV[5])
end
return 1
`)

// Returns 1 = expired, 2 = not an active intent, 4 = rolled back
// to the pre-overwrite file, 0 = not found. A row carrying the
// old_* snapshot fields is a live file whose replacement never
// arrived: expiring it would lose the previous file, so the
// snapshot is restored instead (status completed, old metadata
// and version, usage back to used, dedup index restored). The
// script is atomic, so a concurrent complete or newer overwrite
// cycle cannot interleave with the rollback.
var expireFileScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status ~= 'initiated' and status ~= 'multipart' then return 2 end
local backend = redis.call('HGET', KEYS[1], 'backend')
local size = redis.call('HGET', KEYS[1], 'size')
local oldSize = redis.call('HGET', KEYS[1], 'old_size')
if oldSize then
  local oldSha = redis.call('HGET', KEYS[1], 'old_sha256')
  local oldCtype = redis.call('HGET', KEYS[1], 'old_content_type')
  local oldVersion = redis.call('HGET', KEYS[1], 'old_version')
  redis.call('HSET', KEYS[1], 'status', 'completed', 'size', oldSize,
    'sha256', oldSha or '', 'content_type', oldCtype or '', 'version', oldVersion)
  redis.call('HDEL', KEYS[1], 'expires_at', 'old_size', 'old_sha256', 'old_content_type', 'old_version')
  redis.call('ZREM', KEYS[2], ARGV[1])
  redis.call('INCRBY', 'fp:reserved:' .. backend, -tonumber(size))
  redis.call('INCRBY', 'fp:used:' .. backend, tonumber(oldSize))
  if oldSha and oldSha ~= '' then
    redis.call('SET', 'fp:hash:' .. oldSha .. ':' .. oldSize, ARGV[1])
  end
  return 4
end
redis.call('HSET', KEYS[1], 'status', 'expired')
redis.call('HDEL', KEYS[1], 'expires_at')
redis.call('ZREM', KEYS[2], ARGV[1])
redis.call('INCRBY', 'fp:reserved:' .. backend, -tonumber(size))
return 1
`)

// Returns 1 = trashed, 2 = already deleted, 3 = wrong state (only
// completed files may be soft-deleted; initiated/multipart intents
// are expired by reconcile, not trashed), 0 = not found.
var softDeleteScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status == 'deleted' then return 2 end
if status ~= 'completed' then return 3 end
local backend = redis.call('HGET', KEYS[1], 'backend')
local size = redis.call('HGET', KEYS[1], 'size')
local sha = redis.call('HGET', KEYS[1], 'sha256')
redis.call('HSET', KEYS[1], 'status', 'deleted', 'deleted_at', ARGV[2])
redis.call('ZADD', KEYS[2], ARGV[2], ARGV[1])
-- Only completed files reach here (other states return 3 above),
-- so only the used counter and the dedup index move.
redis.call('INCRBY', 'fp:used:' .. backend, -tonumber(size))
if sha and sha ~= '' then
  redis.call('DEL', 'fp:hash:' .. sha .. ':' .. size)
end
return 1
`)

// Returns 1 = restored, 2 = not in trash, 0 = not found.
var restoreScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status ~= 'deleted' then return 2 end
local backend = redis.call('HGET', KEYS[1], 'backend')
local size = redis.call('HGET', KEYS[1], 'size')
local sha = redis.call('HGET', KEYS[1], 'sha256')
redis.call('HSET', KEYS[1], 'status', 'completed')
redis.call('HDEL', KEYS[1], 'deleted_at')
redis.call('ZREM', KEYS[2], ARGV[1])
redis.call('INCRBY', 'fp:used:' .. backend, size)
if sha and sha ~= '' then
  redis.call('SET', 'fp:hash:' .. sha .. ':' .. size, ARGV[1])
end
return 1
`)

// claimPurgeScript atomically moves deleted -> purging.
// Returns 1 = claimed, 2 = already purging (another purge in
// flight), 3 = wrong state, 0 = not found.
var claimPurgeScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
if status == 'purging' then return 2 end
if status ~= 'deleted' then return 3 end
redis.call('HSET', KEYS[1], 'status', 'purging')
return 1
`)

// finishPurgeScript deletes a purging row and appends the audit
// entry (ARGV[1], a JSON string built by the caller) in one atomic
// step. Returns 1 = purged, 0 = row not in purging state.
var finishPurgeScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if status ~= 'purging' then return 0 end
redis.call('DEL', KEYS[1])
redis.call('ZREM', KEYS[2], ARGV[2])
redis.call('ZREM', KEYS[3], ARGV[2])
redis.call('ZREM', KEYS[4], ARGV[2])
redis.call('LPUSH', KEYS[5], ARGV[1])
redis.call('LTRIM', KEYS[5], 0, 9999)
return 1
`)

func (s *redisStore) CreateFile(f *fileRecord) error {
	ctx := context.Background()
	expires := ""
	if f.ExpiresAt != nil {
		expires = strconv.FormatInt(*f.ExpiresAt, 10)
	}
	_, err := createFileScript.Run(ctx, s.client,
		[]string{
			fileKey(f.ID),
			redisPrefix + "files:all",
			reservedKey(f.Backend),
			usedKey(f.Backend),
			hashKey(f.SHA256, f.Size),
			redisPrefix + "intents",
		},
		f.Name, f.Size, f.SHA256, f.ContentType, f.Backend, f.Bucket,
		f.ObjKey, f.Status, f.CreatedAt, f.Version, expires, f.ID,
		f.FolderID,
	).Result()
	return err
}

func (s *redisStore) CompleteFile(id string) (bool, error) {
	ctx := context.Background()
	res, err := completeFileScript.Run(ctx, s.client,
		[]string{fileKey(id), redisPrefix + "intents"}, id, time.Now().Unix()).Int()
	if err != nil {
		return false, err
	}
	switch res {
	case 0:
		return false, ErrNotFound
	case 1:
		return true, nil
	default: // 2 = already completed, 3 = wrong state
		return false, nil
	}
}

func (s *redisStore) BeginOverwrite(id, status string, size int64, sha256, contentType string, expiresAt int64) error {
	ctx := context.Background()
	res, err := beginOverwriteScript.Run(ctx, s.client,
		[]string{fileKey(id), redisPrefix + "intents"},
		status, size, sha256, contentType, expiresAt, id).Int()
	if err != nil {
		return err
	}
	switch res {
	case 0:
		return ErrNotFound
	case 3:
		return ErrWrongState
	default:
		return nil
	}
}

func (s *redisStore) CancelOverwrite(id string, old *fileRecord) error {
	ctx := context.Background()
	res, err := cancelOverwriteScript.Run(ctx, s.client,
		[]string{fileKey(id), redisPrefix + "intents"},
		old.Size, old.SHA256, old.ContentType, old.Version, id).Int()
	if err != nil {
		return err
	}
	switch res {
	case 0:
		return ErrNotFound
	case 3:
		return ErrWrongState
	default:
		return nil
	}
}

func (s *redisStore) ExpireFile(id string) error {
	ctx := context.Background()
	// 1 = expired, 2 = not an active intent, 4 = rolled back to
	// the pre-overwrite file (see expireFileScript): all three
	// leave nothing pending, so all three are success here.
	res, err := expireFileScript.Run(ctx, s.client,
		[]string{fileKey(id), redisPrefix + "intents"}, id).Int()
	if err != nil {
		return err
	}
	if res == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *redisStore) ExpireIntents(now int64) (int64, error) {
	ctx := context.Background()
	ids, err := s.client.ZRangeByScore(ctx, redisPrefix+"intents",
		&redis.ZRangeBy{Min: "0", Max: strconv.FormatInt(now, 10)}).Result()
	if err != nil {
		return 0, err
	}
	var expired int64
	for _, id := range ids {
		res, err := expireFileScript.Run(ctx, s.client,
			[]string{fileKey(id), redisPrefix + "intents"}, id).Int()
		if err != nil {
			return expired, err
		}
		// 1 = expired, 4 = rolled back to the previous file:
		// both swept the intent out of the pending set.
		if res == 1 || res == 4 {
			expired++
		}
	}
	return expired, nil
}

func (s *redisStore) SoftDelete(id string, now int64) error {
	ctx := context.Background()
	res, err := softDeleteScript.Run(ctx, s.client,
		[]string{fileKey(id), redisPrefix + "files:trash", redisPrefix + "intents"},
		id, now).Int()
	if err != nil {
		return err
	}
	switch res {
	case 0:
		return ErrNotFound
	case 3:
		return ErrWrongState
	default: // 1 = trashed, 2 = already deleted (idempotent)
		return nil
	}
}

func (s *redisStore) Restore(id string) error {
	ctx := context.Background()
	res, err := restoreScript.Run(ctx, s.client,
		[]string{fileKey(id), redisPrefix + "files:trash"}, id).Int()
	if err != nil {
		return err
	}
	switch res {
	case 0:
		return ErrNotFound
	case 2:
		return ErrWrongState
	default:
		return nil
	}
}

func (s *redisStore) ClaimForPurge(id string) (*fileRecord, error) {
	ctx := context.Background()
	res, err := claimPurgeScript.Run(ctx, s.client,
		[]string{fileKey(id)}, id).Int()
	if err != nil {
		return nil, err
	}
	switch res {
	case 0:
		return nil, ErrNotFound
	case 1:
		return s.GetFile(id)
	default: // 2 = already purging, 3 = wrong state
		return nil, ErrWrongState
	}
}

func (s *redisStore) FinishPurge(id string, e AuditEntry) error {
	ctx := context.Background()
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	res, err := finishPurgeScript.Run(ctx, s.client,
		[]string{
			fileKey(id),
			redisPrefix + "files:all",
			redisPrefix + "files:trash",
			redisPrefix + "intents",
			redisPrefix + "audit",
		}, string(data), id).Int()
	if err != nil {
		return err
	}
	if res == 0 {
		return ErrWrongState
	}
	return nil
}

func (s *redisStore) UnclaimPurge(id string) error {
	ctx := context.Background()
	// Only a purging row rolls back to trash; anything else is
	// already decided (purged or restored) and must not move.
	_, err := s.client.Eval(ctx, `
		if redis.call('HGET', KEYS[1], 'status') == 'purging' then
			redis.call('HSET', KEYS[1], 'status', 'deleted')
			return 1
		end
		return 0
	`, []string{fileKey(id)}).Result()
	return err
}

// --- metadata-only folders (v0.5.0) ---

// createFolderScript: 1 = created, 0 = name already taken in parent.
var createFolderScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[4]) == 1 then return 0 end
redis.call('HSET', KEYS[1],
  'parent_id', ARGV[2], 'name', ARGV[3],
  'created_at', ARGV[4], 'updated_at', ARGV[5])
redis.call('SADD', KEYS[2], ARGV[1])
redis.call('SADD', KEYS[3], ARGV[1])
redis.call('SET', KEYS[4], ARGV[1])
return 1
`)

// renameFolderScript: 1 = renamed, 0 = not found, 2 = name taken.
var renameFolderScript = redis.NewScript(`
local old = redis.call('HGET', KEYS[1], 'name')
if not old then return 0 end
if old == ARGV[2] then
  redis.call('HSET', KEYS[1], 'updated_at', ARGV[3])
  return 1
end
if redis.call('EXISTS', KEYS[3]) == 1 then return 2 end
redis.call('HSET', KEYS[1], 'name', ARGV[2], 'updated_at', ARGV[3])
redis.call('DEL', KEYS[2])
redis.call('SET', KEYS[3], ARGV[1])
return 1
`)

// moveFolderScript: 1 = moved, 0 = not found, 2 = name taken in the
// new parent, 3 = parent changed concurrently (expected old parent
// no longer matches), 4 = new parent does not exist.
var moveFolderScript = redis.NewScript(`
local parent = redis.call('HGET', KEYS[1], 'parent_id')
if not parent then return 0 end
if parent ~= ARGV[3] then return 3 end
if ARGV[2] ~= '' then
  if redis.call('EXISTS', KEYS[6]) == 0 then return 4 end
end
if redis.call('EXISTS', KEYS[5]) == 1 then return 2 end
redis.call('HSET', KEYS[1], 'parent_id', ARGV[2], 'updated_at', ARGV[4])
redis.call('SREM', KEYS[2], ARGV[1])
redis.call('SADD', KEYS[3], ARGV[1])
redis.call('DEL', KEYS[4])
redis.call('SET', KEYS[5], ARGV[1])
return 1
`)

// moveFileScript: 1 = moved, 0 = not found, 2 = folder changed
// concurrently (current folder_id != expected).
var moveFileScript = redis.NewScript(`
local status = redis.call('HGET', KEYS[1], 'status')
if not status then return 0 end
local cur = redis.call('HGET', KEYS[1], 'folder_id')
if not cur then cur = '' end
if cur ~= ARGV[1] then return 2 end
redis.call('HSET', KEYS[1], 'folder_id', ARGV[2])
return 1
`)

func parseRedisFolder(id string, m map[string]string) *Folder {
	if len(m) == 0 {
		return nil
	}
	return &Folder{
		ID:        id,
		ParentID:  m["parent_id"],
		Name:      m["name"],
		Starred:   m["starred"] == "1",
		CreatedAt: parseRedisInt(m["created_at"]),
		UpdatedAt: parseRedisInt(m["updated_at"]),
	}
}

func (s *redisStore) CreateFolder(f *Folder) error {
	ctx := context.Background()
	res, err := createFolderScript.Run(ctx, s.client,
		[]string{
			folderKey(f.ID),
			folderChildrenKey(f.ParentID),
			redisPrefix + "folders:all",
			folderNameKey(f.ParentID, f.Name),
		},
		f.ID, f.ParentID, f.Name, f.CreatedAt, f.UpdatedAt,
	).Int()
	if err != nil {
		return err
	}
	if res == 0 {
		return ErrConflict
	}
	return nil
}

func (s *redisStore) GetFolder(id string) (*Folder, error) {
	m, err := s.client.HGetAll(context.Background(), folderKey(id)).Result()
	if err != nil {
		return nil, err
	}
	f := parseRedisFolder(id, m)
	if f == nil {
		return nil, ErrNotFound
	}
	return f, nil
}

func (s *redisStore) GetFolderByParentAndName(parentID, name string) (*Folder, error) {
	ctx := context.Background()
	id, err := s.client.Get(ctx, folderNameKey(parentID, name)).Result()
	if err == redis.Nil {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.GetFolder(id)
}

func (s *redisStore) listFoldersByIDs(ids []string) ([]Folder, error) {
	ctx := context.Background()
	if len(ids) == 0 {
		return []Folder{}, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		cmds[i] = pipe.HGetAll(ctx, folderKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	out := make([]Folder, 0, len(ids))
	for i, id := range ids {
		m, err := cmds[i].Result()
		if err != nil {
			return nil, err
		}
		if f := parseRedisFolder(id, m); f != nil {
			out = append(out, *f)
		}
	}
	return out, nil
}

func (s *redisStore) ListFolders(parentID string) ([]Folder, error) {
	ctx := context.Background()
	ids, err := s.client.SMembers(ctx, folderChildrenKey(parentID)).Result()
	if err != nil {
		return nil, err
	}
	out, err := s.listFoldersByIDs(ids)
	if err != nil {
		return nil, err
	}
	sortFoldersByName(out)
	return out, nil
}

func (s *redisStore) ListAllFolders() ([]Folder, error) {
	ctx := context.Background()
	ids, err := s.client.SMembers(ctx, redisPrefix+"folders:all").Result()
	if err != nil {
		return nil, err
	}
	out, err := s.listFoldersByIDs(ids)
	if err != nil {
		return nil, err
	}
	sortFoldersByParentName(out)
	return out, nil
}

func (s *redisStore) RenameFolder(id, name string, now int64) error {
	ctx := context.Background()
	cur, err := s.GetFolder(id)
	if err != nil {
		return err // ErrNotFound
	}
	res, err := renameFolderScript.Run(ctx, s.client,
		[]string{
			folderKey(id),
			folderNameKey(cur.ParentID, cur.Name),
			folderNameKey(cur.ParentID, name),
		},
		id, name, now,
	).Int()
	if err != nil {
		return err
	}
	switch res {
	case 0:
		return ErrNotFound
	case 2:
		return ErrConflict
	default:
		return nil
	}
}

func (s *redisStore) MoveFolder(id, parentID string, now int64) error {
	ctx := context.Background()
	cur, err := s.GetFolder(id)
	if err != nil {
		return err // ErrNotFound
	}
	keys := []string{
		folderKey(id),
		folderChildrenKey(cur.ParentID),
		folderChildrenKey(parentID),
		folderNameKey(cur.ParentID, cur.Name),
		folderNameKey(parentID, cur.Name),
		folderKey(parentID), // existence probe for the new parent
	}
	res, err := moveFolderScript.Run(ctx, s.client, keys,
		id, parentID, cur.ParentID, now,
	).Int()
	if err != nil {
		return err
	}
	switch res {
	case 0:
		return ErrNotFound
	case 2:
		return ErrConflict
	case 3:
		return ErrWrongState
	case 4:
		return ErrNotFound
	default:
		return nil
	}
}

func (s *redisStore) DeleteFolderRow(id string) error {
	ctx := context.Background()
	cur, err := s.GetFolder(id)
	if err != nil {
		return err // ErrNotFound
	}
	_, err = s.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Del(ctx, folderKey(id))
		pipe.SRem(ctx, folderChildrenKey(cur.ParentID), id)
		pipe.SRem(ctx, redisPrefix+"folders:all", id)
		pipe.Del(ctx, folderNameKey(cur.ParentID, cur.Name))
		return nil
	})
	return err
}

func (s *redisStore) ListAllFiles() ([]FileRow, error) {
	recs, err := s.allFileRecords()
	if err != nil {
		return nil, err
	}
	if len(recs) == 0 {
		return []FileRow{}, nil
	}
	out := make([]FileRow, 0, len(recs))
	for _, f := range recs {
		// The list API never exposed sha256 (the SQL list query does
		// not select it); keep the Redis response byte-identical.
		fr := f.FileRow
		fr.SHA256 = ""
		out = append(out, fr)
	}
	return out, nil
}

func (s *redisStore) MoveFile(id, folderID string) (bool, error) {
	ctx := context.Background()
	cur, err := s.GetFile(id)
	if err != nil {
		return false, err // ErrNotFound
	}
	res, err := moveFileScript.Run(ctx, s.client,
		[]string{fileKey(id)}, cur.FolderID, folderID).Int()
	if err != nil {
		return false, err
	}
	switch res {
	case 0:
		return false, ErrNotFound
	case 1:
		return true, nil
	default: // 2 = moved concurrently
		if _, err := s.GetFile(id); err != nil {
			return false, err
		}
		return false, nil
	}
}

func (s *redisStore) SetFileStarred(id string, starred bool) error {
	ctx := context.Background()
	if _, err := s.GetFile(id); err != nil {
		return err // ErrNotFound
	}
	val := "0"
	if starred {
		val = "1"
	}
	return s.client.HSet(ctx, fileKey(id), "starred", val).Err()
}

func (s *redisStore) SetFolderStarred(id string, starred bool) error {
	ctx := context.Background()
	if _, err := s.GetFolder(id); err != nil {
		return err // ErrNotFound
	}
	val := "0"
	if starred {
		val = "1"
	}
	return s.client.HSet(ctx, folderKey(id), "starred", val).Err()
}

func (s *redisStore) SetFileFolderAndName(id, folderID, name string) error {
	ctx := context.Background()
	return s.client.HSet(ctx, fileKey(id),
		"folder_id", folderID, "name", name).Err()
}

// AppendAudit assigns a sequence id, then pushes the JSON entry to
// the head of fp:audit (kept to the newest 10000). The INCR and the
// push are separate commands; a crash between them can only leave a
// gap in the sequence, never a duplicate or lost entry.
func (s *redisStore) AppendAudit(e AuditEntry) error {
	ctx := context.Background()
	id, err := s.client.Incr(ctx, redisPrefix+"audit:seq").Result()
	if err != nil {
		return err
	}
	e.ID = id
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = s.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.LPush(ctx, redisPrefix+"audit", data)
		pipe.LTrim(ctx, redisPrefix+"audit", 0, 9999)
		return nil
	})
	return err
}

// auditFilterMatch reports whether e passes f — the filter shared
// by ListAudit and CountAudit.
func auditFilterMatch(f AuditFilter, e AuditEntry) bool {
	if f.Action != "" && e.Action != f.Action {
		return false
	}
	if f.Backend != "" && e.Backend != f.Backend {
		return false
	}
	if f.Result != "" && e.Result != f.Result {
		return false
	}
	if f.Client != "" && e.Client != f.Client {
		return false
	}
	if f.Query != "" {
		hay := strings.ToLower(e.Action + "\x00" + e.Name + "\x00" + e.Detail + "\x00" + e.Error)
		if !strings.Contains(hay, strings.ToLower(f.Query)) {
			return false
		}
	}
	return true
}

func (s *redisStore) ListAudit(limit int, f AuditFilter) ([]AuditEntry, error) {
	ctx := context.Background()
	// Fetch generously, then filter in Go: the newest entries for a
	// rare action may sit far down the list. The list is trimmed
	// to 10000, so fetching the whole list stays personal-scale.
	raw, err := s.client.LRange(ctx, redisPrefix+"audit", 0, 9999).Result()
	if err != nil {
		return nil, err
	}
	var out []AuditEntry
	for _, r := range raw {
		var e AuditEntry
		if err := json.Unmarshal([]byte(r), &e); err != nil {
			continue
		}
		if !auditFilterMatch(f, e) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	if out == nil {
		out = []AuditEntry{}
	}
	return out, nil
}

// CountAudit counts the audit entries matching f, scanning the same
// list ListAudit reads (trimmed to 10000) with the same filter.
func (s *redisStore) CountAudit(f AuditFilter) (int, error) {
	ctx := context.Background()
	raw, err := s.client.LRange(ctx, redisPrefix+"audit", 0, 9999).Result()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range raw {
		var e AuditEntry
		if err := json.Unmarshal([]byte(r), &e); err != nil {
			continue
		}
		if auditFilterMatch(f, e) {
			n++
		}
	}
	return n, nil
}

func (s *redisStore) ListBackendFiles(backend string) ([]FileRow, error) {
	ctx := context.Background()
	ids, err := s.client.ZRange(ctx, redisPrefix+"files:all", 0, -1).Result()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []FileRow{}, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		cmds[i] = pipe.HGetAll(ctx, fileKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	var out []FileRow
	for i, id := range ids {
		m, err := cmds[i].Result()
		if err != nil {
			return nil, err
		}
		f := parseRedisFile(id, m)
		if f == nil || f.Backend != backend {
			continue
		}
		switch f.Status {
		case "completed", "deleted", "initiated", "multipart":
			f.SHA256 = ""
			out = append(out, f.FileRow)
		}
	}
	return out, nil
}

func (s *redisStore) TrashCandidates(olderThan int64) ([]TrashEntry, error) {
	ctx := context.Background()
	ids, err := s.client.ZRangeByScore(ctx, redisPrefix+"files:trash",
		&redis.ZRangeBy{Min: "0", Max: strconv.FormatInt(olderThan, 10), Offset: 0, Count: trashBatchLimit}).Result()
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []TrashEntry{}, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		cmds[i] = pipe.HGetAll(ctx, fileKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0, len(ids))
	for i, id := range ids {
		m, err := cmds[i].Result()
		if err != nil {
			return nil, err
		}
		f := parseRedisFile(id, m)
		if f == nil || f.Status != "deleted" || f.DeletedAt == nil {
			continue
		}
		out = append(out, TrashEntry{
			ID: f.ID, Name: f.Name, Size: f.Size, Backend: f.Backend,
			Bucket: f.Bucket, Key: f.ObjKey, DeletedAt: *f.DeletedAt,
		})
	}
	return out, nil
}

func (s *redisStore) TrashCount() (int, error) {
	ctx := context.Background()
	// Count only rows whose status is 'deleted': a row claimed
	// for purge stays in the trash set until FinishPurge removes
	// it, so ZCARD alone would over-count it. The scan is fine
	// here — TrashCount runs once per batch call, not per file.
	ids, err := s.client.ZRange(ctx, redisPrefix+"files:trash", 0, -1).Result()
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	pipe := s.client.Pipeline()
	cmds := make([]*redis.MapStringStringCmd, len(ids))
	for i, id := range ids {
		cmds[i] = pipe.HGetAll(ctx, fileKey(id))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return 0, err
	}
	n := 0
	for _, cmd := range cmds {
		m, err := cmd.Result()
		if err != nil {
			return 0, err
		}
		if m["status"] == "deleted" {
			n++
		}
	}
	return n, nil
}

// ListPurging returns every row in the 'purging' state: a purge
// was claimed but neither finished nor rolled back, which only
// happens when the process died (or panicked) mid-purge.
func (s *redisStore) ListPurging() ([]FileRow, error) {
	recs, err := s.allFileRecords()
	if err != nil {
		return nil, err
	}
	out := make([]FileRow, 0)
	for _, f := range recs {
		if f.Status != "purging" {
			continue
		}
		fr := f.FileRow
		fr.SHA256 = ""
		out = append(out, fr)
	}
	return out, nil
}

// Settings live in the fp:settings hash (one field per key). A
// missing field reads as ErrNotFound, like the SQL stores.
func (s *redisStore) GetSetting(key string) (string, error) {
	v, err := s.client.HGet(context.Background(), redisPrefix+"settings", key).Result()
	if err == redis.Nil {
		return "", ErrNotFound
	}
	return v, err
}

func (s *redisStore) SetSetting(key, value string) error {
	return s.client.HSet(context.Background(), redisPrefix+"settings", key, value).Err()
}

// Dead properties for WebDAV (v0.6.0): one hash per owner,
// fp:props:<type>:<id>, field = Clark name "{ns}local", value = the
// raw inner XML of the property element.
func propsKey(ownerType, ownerID string) string {
	return redisPrefix + "props:" + ownerType + ":" + ownerID
}

func (s *redisStore) SetProp(ownerType, ownerID, name, value string) error {
	return s.client.HSet(context.Background(), propsKey(ownerType, ownerID), name, value).Err()
}

func (s *redisStore) GetProps(ownerType, ownerID string) (map[string]string, error) {
	m, err := s.client.HGetAll(context.Background(), propsKey(ownerType, ownerID)).Result()
	if err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]string{}
	}
	return m, nil
}

func (s *redisStore) DeleteProp(ownerType, ownerID, name string) error {
	return s.client.HDel(context.Background(), propsKey(ownerType, ownerID), name).Err()
}

func (s *redisStore) DeletePropsFor(ownerType, ownerID string) error {
	return s.client.Del(context.Background(), propsKey(ownerType, ownerID)).Err()
}

// RecountUsage re-derives the used/reserved counters from a full scan
// of fp:files:all, so counter drift (crashed scripts, manual edits)
// self-heals on the next /api/reconcile.
func (s *redisStore) RecountUsage() error {
	ctx := context.Background()
	ids, err := s.client.ZRange(ctx, redisPrefix+"files:all", 0, -1).Result()
	if err != nil {
		return err
	}
	used := map[string]int64{}
	reserved := map[string]int64{}
	now := time.Now().Unix()
	if len(ids) > 0 {
		pipe := s.client.Pipeline()
		cmds := make([]*redis.MapStringStringCmd, len(ids))
		for i, id := range ids {
			cmds[i] = pipe.HGetAll(ctx, fileKey(id))
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return err
		}
		for i, id := range ids {
			m, err := cmds[i].Result()
			if err != nil {
				return err
			}
			f := parseRedisFile(id, m)
			if f == nil || f.DeletedAt != nil {
				continue
			}
			switch f.Status {
			case "completed":
				used[f.Backend] += f.Size
			case "initiated", "multipart":
				if f.ExpiresAt != nil && *f.ExpiresAt > now {
					reserved[f.Backend] += f.Size
				}
			}
		}
	}
	// Rewrite counters for every backend known to the store, so a
	// backend whose files all vanished resets to zero instead of
	// keeping a stale value.
	backends, err := s.ListBackends()
	if err != nil {
		return err
	}
	_, err = s.client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		for _, b := range backends {
			pipe.Set(ctx, usedKey(b.Name), used[b.Name], 0)
			pipe.Set(ctx, reservedKey(b.Name), reserved[b.Name], 0)
		}
		return nil
	})
	return err
}
