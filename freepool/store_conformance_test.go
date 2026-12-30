package main

// Store conformance: the same scenarios run against every Store
// implementation (SQLite, Redis, and — when a server is available —
// MySQL and PostgreSQL), so a backend swap cannot silently change
// placement, leases, dedup, trash or quota math.
//
// SQLite and Redis (miniredis) always run. A real Redis runs too when
// FREEPOOL_TEST_REDIS_ADDR is set (it uses DB 15 and flushes it).
// MySQL/PostgreSQL run when FREEPOOL_TEST_MYSQL_DSN /
// FREEPOOL_TEST_PG_DSN is set; they are skipped by default because
// they need a server.

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func ptrInt64(v int64) *int64 { return &v }

func newFile(id, backend string, size int64, status string, createdAt int64, expiresAt *int64) *fileRecord {
	return &fileRecord{FileRow: FileRow{
		ID: id, Name: "f-" + id, Size: size, ContentType: "text/plain",
		Backend: backend, Bucket: "b", ObjKey: "k/" + id, Status: status,
		CreatedAt: createdAt, Version: 1,
	}, ExpiresAt: expiresAt}
}

// runConformance executes every scenario against a fresh store from
// newStore (one store per scenario: pickBackend is global over all
// backends, so scenarios must not share a store). Each scenario uses
// its own backend names as well, so a failure names its scenario.
func runConformance(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()

	t.Run("CreateCompleteAndUsage", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c1", Endpoint: "https://c1.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c1-f1", "c1", 100, "initiated", now, ptrInt64(now+900))); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		used, reserved, err := s.BackendUsage("c1")
		if err != nil || used != 0 || reserved != 100 {
			t.Fatalf("after intent: used=%d reserved=%d err=%v (want 0, 100)", used, reserved, err)
		}
		if applied, err := s.CompleteFile("c1-f1"); err != nil || !applied {
			t.Fatalf("CompleteFile: applied=%v err=%v", applied, err)
		}
		used, reserved, err = s.BackendUsage("c1")
		if err != nil || used != 100 || reserved != 0 {
			t.Fatalf("after complete: used=%d reserved=%d err=%v (want 100, 0)", used, reserved, err)
		}
		f, err := s.GetFile("c1-f1")
		if err != nil || f.Status != "completed" || f.ExpiresAt != nil {
			t.Fatalf("GetFile after complete: %+v err %v", f, err)
		}
		// Completing twice is a no-op success (the handler relies on it):
		// applied=false, err=nil, and the handler re-reads "completed".
		if applied, err := s.CompleteFile("c1-f1"); err != nil || applied {
			t.Fatalf("second CompleteFile: applied=%v err=%v (want false, nil)", applied, err)
		}
		used, _, _ = s.BackendUsage("c1")
		if used != 100 {
			t.Fatalf("double complete changed usage to %d", used)
		}
	})

	t.Run("Dedup", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c2", Endpoint: "https://c2.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		f := newFile("c2-f1", "c2", 100, "completed", now, nil)
		f.SHA256 = "abc123"
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		dup, err := s.FileByHash("abc123", 100)
		if err != nil || dup.ID != "c2-f1" {
			t.Fatalf("FileByHash: got %+v err %v", dup, err)
		}
		if _, err := s.FileByHash("abc123", 101); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wrong size should be ErrNotFound, got %v", err)
		}
		if _, err := s.FileByHash("nope", 100); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unknown hash should be ErrNotFound, got %v", err)
		}
		// Soft-deleted files are not dedup targets; restoring brings
		// the target back.
		if err := s.SoftDelete("c2-f1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
		if _, err := s.FileByHash("abc123", 100); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted file should not dedup, got %v", err)
		}
		if err := s.Restore("c2-f1"); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if _, err := s.FileByHash("abc123", 100); err != nil {
			t.Fatalf("restored file should dedup again: %v", err)
		}
	})

	t.Run("BestFitPick", func(t *testing.T) {
		// Exercise the 85% cap explicitly; the default is 95% (a 5% reserve).
		setWriteStopFraction(t, 0.85)
		s := newStore(t)
		saveBackends(t, s,
			Backend{Name: "c3-small", Endpoint: "https://s.example", Bucket: "b", Region: "auto", CapacityBytes: 100},
			Backend{Name: "c3-big", Endpoint: "https://l.example", Bucket: "b", Region: "auto", CapacityBytes: 2000},
		)
		// Effective free: small 85, big 1700. 50 fits both -> small wins.
		b, err := pickBackend(s, 50)
		if err != nil || b == nil || b.Name != "c3-small" {
			t.Fatalf("expected c3-small, got %+v err %v", b, err)
		}
		// 100 fits only big.
		b, err = pickBackend(s, 100)
		if err != nil || b == nil || b.Name != "c3-big" {
			t.Fatalf("expected c3-big, got %+v err %v", b, err)
		}
		// Nothing fits 2000.
		b, err = pickBackend(s, 2000)
		if err != nil || b != nil {
			t.Fatalf("expected nil, got %+v err %v", b, err)
		}
	})

	t.Run("ExpireIntents", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c4", Endpoint: "https://c4.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		// Both intents start live (handlers only ever create intents
		// with a future expiry); ExpireIntents is driven with a
		// later "now" so the stale one expires and the live one does
		// not.
		if err := s.CreateFile(newFile("c4-f1", "c4", 100, "initiated", now, ptrInt64(now+10))); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if err := s.CreateFile(newFile("c4-f2", "c4", 50, "multipart", now, ptrInt64(now+3600))); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if _, reserved, _ := s.BackendUsage("c4"); reserved != 150 {
			t.Fatalf("reserved before expire: got %d, want 150", reserved)
		}
		if n, err := s.ExpireIntents(now); err != nil || n != 0 {
			t.Fatalf("ExpireIntents(now): n=%d err=%v (want 0)", n, err)
		}
		n, err := s.ExpireIntents(now + 20)
		if err != nil || n != 1 {
			t.Fatalf("ExpireIntents(now+20): n=%d err=%v (want 1)", n, err)
		}
		f, err := s.GetFile("c4-f1")
		if err != nil || f.Status != "expired" {
			t.Fatalf("expired file status: %+v err %v", f, err)
		}
		if _, reserved, _ := s.BackendUsage("c4"); reserved != 50 {
			t.Fatalf("reserved after expire: got %d, want 50", reserved)
		}
		// Second pass expires nothing.
		if n, _ := s.ExpireIntents(now + 20); n != 0 {
			t.Fatalf("second ExpireIntents: n=%d, want 0", n)
		}
	})

	t.Run("SoftDeleteRestoreTrash", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c5", Endpoint: "https://c5.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c5-f1", "c5", 100, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if err := s.CreateFile(newFile("c5-f2", "c5", 200, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		// Trash an 8-day-old deletion; keep the other file live.
		if err := s.SoftDelete("c5-f1", now-8*24*3600); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
		live, err := s.ListFiles(false)
		if err != nil {
			t.Fatalf("ListFiles: %v", err)
		}
		for _, f := range live {
			if f.ID == "c5-f1" {
				t.Fatalf("deleted file still in live list")
			}
		}
		trash, err := s.ListFiles(true)
		if err != nil {
			t.Fatalf("ListFiles trash: %v", err)
		}
		found := false
		for _, f := range trash {
			if f.ID == "c5-f1" {
				found = true
				if f.DeletedAt == nil {
					t.Fatalf("trash entry missing deleted_at")
				}
			}
		}
		if !found {
			t.Fatalf("deleted file missing from trash list: %+v", trash)
		}
		cands, err := s.TrashCandidates(now - TrashRetentionSeconds)
		if err != nil {
			t.Fatalf("TrashCandidates: %v", err)
		}
		if len(cands) != 1 || cands[0].ID != "c5-f1" {
			t.Fatalf("TrashCandidates: got %+v, want [c5-f1]", cands)
		}
		// Usage drops on delete and comes back on restore.
		if used, _, _ := s.BackendUsage("c5"); used != 200 {
			t.Fatalf("used after delete: got %d, want 200", used)
		}
		if err := s.Restore("c5-f1"); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		if used, _, _ := s.BackendUsage("c5"); used != 300 {
			t.Fatalf("used after restore: got %d, want 300", used)
		}
	})

	t.Run("ListFilesHidesUnfinishedIntents", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c5b", Endpoint: "https://c5b.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		// One finished file plus one in-progress intent and one
		// expired intent under the same folder prefix — the
		// regression is the expired rows aggregating into a phantom
		// "verify" folder after reconcile expires them.
		rows := []struct {
			id, name, status string
			size             int64
		}{
			{"c5b-f1", "verify/done.bin", "completed", 100},
			{"c5b-f2", "verify/pending.bin", "initiated", 100},
			{"c5b-f3", "verify/stale.bin", "expired", 100},
		}
		for _, r := range rows {
			f := newFile(r.id, "c5b", r.size, r.status, now, ptrInt64(now+900))
			f.Name = r.name
			if err := s.CreateFile(f); err != nil {
				t.Fatalf("CreateFile %s: %v", r.id, err)
			}
		}
		live, err := s.ListFiles(false)
		if err != nil {
			t.Fatalf("ListFiles: %v", err)
		}
		if len(live) != 1 || live[0].ID != "c5b-f1" {
			t.Fatalf("live list: got %+v, want only [c5b-f1]", live)
		}
	})

	t.Run("QuotaWriteStop", func(t *testing.T) {
		// Exercise the 85% cap explicitly; the default is 95% (a 5% reserve).
		setWriteStopFraction(t, 0.85)
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c6", Endpoint: "https://c6.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c6-f1", "c6", 800, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		// Effective free is 850-800=50: 100 does not fit, 50 does.
		if b, _ := pickBackend(s, 100); b != nil {
			t.Fatalf("85%% write-stop should block 100 bytes, got %s", b.Name)
		}
		// Reserved counts too: an 800-byte live intent on top of the
		// 800 completed bytes leaves nothing.
		if err := s.CreateFile(newFile("c6-f2", "c6", 800, "initiated", now, ptrInt64(now+900))); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if b, _ := pickBackend(s, 1); b != nil {
			t.Fatalf("reserved bytes should block placement, got %s", b.Name)
		}
	})

	t.Run("BackendOrder", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s,
			Backend{Name: "c7-b", Endpoint: "https://b.example", Bucket: "b", Region: "auto", CapacityBytes: 100},
			Backend{Name: "c7-a-disk", Endpoint: "https://a.example", Bucket: "b", Region: "auto", CapacityBytes: 100},
			Backend{Name: "c7-c-disk", Endpoint: "https://c.example", Bucket: "b", Region: "auto", CapacityBytes: 100},
		)
		all, err := s.ListBackends()
		if err != nil {
			t.Fatalf("ListBackends: %v", err)
		}
		var names []string
		for _, b := range all {
			if strings.HasPrefix(b.Name, "c7-") {
				names = append(names, b.Name)
			}
		}
		if len(names) != 3 || names[0] != "c7-b" || names[1] != "c7-a-disk" || names[2] != "c7-c-disk" {
			t.Fatalf("backend order wrong: %v", names)
		}
		disks, err := s.DiskBackends()
		if err != nil {
			t.Fatalf("DiskBackends: %v", err)
		}
		var diskNames []string
		for _, b := range disks {
			if strings.HasPrefix(b.Name, "c7-") {
				diskNames = append(diskNames, b.Name)
			}
		}
		if len(diskNames) != 2 || diskNames[0] != "c7-a-disk" || diskNames[1] != "c7-c-disk" {
			t.Fatalf("disk backends wrong: %v", diskNames)
		}
		if _, err := s.BackendByName("c7-b"); err != nil {
			t.Fatalf("BackendByName: %v", err)
		}
		if _, err := s.BackendByName("c7-missing"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing backend should be ErrNotFound, got %v", err)
		}
	})

	t.Run("RecountUsage", func(t *testing.T) {
		s := newStore(t)
		// Recounting must not change correct usage (SQL: no-op,
		// Redis: re-derives the counters from the rows).
		saveBackends(t, s, Backend{Name: "c8", Endpoint: "https://c8.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c8-f1", "c8", 100, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if err := s.CreateFile(newFile("c8-f2", "c8", 50, "initiated", now, ptrInt64(now+900))); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if err := s.RecountUsage(); err != nil {
			t.Fatalf("RecountUsage: %v", err)
		}
		if used, reserved, _ := s.BackendUsage("c8"); used != 100 || reserved != 50 {
			t.Fatalf("usage after recount: used=%d reserved=%d (want 100, 50)", used, reserved)
		}
	})

	t.Run("PurgeAndAudit", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c9", Endpoint: "https://c9.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c9-f1", "c9", 100, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		// Soft-deleting an initiated file is a wrong-state error.
		if err := s.CreateFile(newFile("c9-f2", "c9", 50, "initiated", now, ptrInt64(now+900))); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if err := s.SoftDelete("c9-f2", now); !errors.Is(err, ErrWrongState) {
			t.Fatalf("SoftDelete initiated: got %v, want ErrWrongState", err)
		}
		// Claim, then a second claim loses, then unclaim restores.
		if _, err := s.ClaimForPurge("c9-f1"); err != nil {
			// c9-f1 is completed, not deleted yet: claiming must fail.
			if !errors.Is(err, ErrWrongState) {
				t.Fatalf("ClaimForPurge completed: got %v, want ErrWrongState", err)
			}
		} else {
			t.Fatalf("ClaimForPurge completed: should have failed")
		}
		if err := s.SoftDelete("c9-f1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
		rec, err := s.ClaimForPurge("c9-f1")
		if err != nil || rec == nil || rec.ID != "c9-f1" {
			t.Fatalf("ClaimForPurge: rec=%+v err=%v", rec, err)
		}
		if _, err := s.ClaimForPurge("c9-f1"); !errors.Is(err, ErrWrongState) {
			t.Fatalf("second ClaimForPurge: got %v, want ErrWrongState", err)
		}
		// Restoring a purging row loses; unclaiming brings it back.
		if err := s.Restore("c9-f1"); !errors.Is(err, ErrWrongState) {
			t.Fatalf("Restore purging: got %v, want ErrWrongState", err)
		}
		if err := s.UnclaimPurge("c9-f1"); err != nil {
			t.Fatalf("UnclaimPurge: %v", err)
		}
		if f, err := s.GetFile("c9-f1"); err != nil || f.Status != "deleted" {
			t.Fatalf("after unclaim: %+v err %v", f, err)
		}
		// Claim again and finish: row gone, audit entry recorded.
		if _, err := s.ClaimForPurge("c9-f1"); err != nil {
			t.Fatalf("re-claim: %v", err)
		}
		audit := AuditEntry{Ts: now, Action: "purge", FileID: "c9-f1", Name: "f-c9-f1",
			Backend: "c9", ObjKey: "k/c9-f1", Result: "ok", Detail: `{"size":100}`}
		if err := s.FinishPurge("c9-f1", audit); err != nil {
			t.Fatalf("FinishPurge: %v", err)
		}
		if _, err := s.GetFile("c9-f1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("purged row should be gone, got %v", err)
		}
		if _, err := s.ClaimForPurge("c9-f1"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("claim purged row: got %v, want ErrNotFound", err)
		}
		// Audit round-trip: append two more entries, filter by action.
		if err := s.AppendAudit(AuditEntry{Ts: now, Action: "delete", FileID: "c9-f2", Result: "ok"}); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
		if err := s.AppendAudit(AuditEntry{Ts: now, Action: "purge", FileID: "c9-f2", Result: "failed", Error: "boom"}); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
		all, err := s.ListAudit(10, AuditFilter{})
		if err != nil || len(all) < 3 {
			t.Fatalf("ListAudit all: %d entries, err %v", len(all), err)
		}
		purges, err := s.ListAudit(10, AuditFilter{Action: "purge"})
		if err != nil || len(purges) != 2 {
			t.Fatalf("ListAudit purge: %d entries, err %v (want 2)", len(purges), err)
		}
		if purges[0].Result != "failed" || purges[0].Error != "boom" {
			t.Fatalf("newest purge entry wrong: %+v", purges[0])
		}
		// ListBackendFiles covers all object-bearing statuses.
		rows, err := s.ListBackendFiles("c9")
		if err != nil {
			t.Fatalf("ListBackendFiles: %v", err)
		}
		ids := map[string]bool{}
		for _, r := range rows {
			ids[r.ID] = true
		}
		if !ids["c9-f2"] || ids["c9-f1"] {
			t.Fatalf("ListBackendFiles: got %v, want [c9-f2] only", ids)
		}
	})

	t.Run("TrashCountAndListPurging", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c10", Endpoint: "https://c10.example", Bucket: "b", Region: "auto", CapacityBytes: 100000})
		now := time.Now().Unix()
		for i := 0; i < 3; i++ {
			if err := s.CreateFile(newFile(fmt.Sprintf("c10-f%d", i), "c10", 100, "completed", now, nil)); err != nil {
				t.Fatalf("CreateFile %d: %v", i, err)
			}
		}
		if c, err := s.TrashCount(); err != nil || c != 0 {
			t.Fatalf("TrashCount=%d err=%v, want 0", c, err)
		}
		for i := 0; i < 2; i++ {
			if err := s.SoftDelete(fmt.Sprintf("c10-f%d", i), now); err != nil {
				t.Fatalf("SoftDelete %d: %v", i, err)
			}
		}
		if c, err := s.TrashCount(); err != nil || c != 2 {
			t.Fatalf("TrashCount=%d err=%v, want 2", c, err)
		}
		// Claiming one for purge removes it from the trash count
		// (it is 'purging', not 'deleted') and ListPurging finds it.
		if _, err := s.ClaimForPurge("c10-f0"); err != nil {
			t.Fatalf("ClaimForPurge: %v", err)
		}
		if c, err := s.TrashCount(); err != nil || c != 1 {
			t.Fatalf("TrashCount after claim=%d err=%v, want 1", c, err)
		}
		purging, err := s.ListPurging()
		if err != nil || len(purging) != 1 || purging[0].ID != "c10-f0" {
			t.Fatalf("ListPurging=%v err=%v, want [c10-f0]", purging, err)
		}
		if err := s.UnclaimPurge("c10-f0"); err != nil {
			t.Fatalf("UnclaimPurge: %v", err)
		}
		if c, err := s.TrashCount(); err != nil || c != 2 {
			t.Fatalf("TrashCount after unclaim=%d err=%v, want 2", c, err)
		}
		if purging, err := s.ListPurging(); err != nil || len(purging) != 0 {
			t.Fatalf("ListPurging after unclaim=%v err=%v, want []", purging, err)
		}
		// TrashCandidates is capped at the batch limit: 205 expired
		// files yield the oldest 200.
		base := now - 8*24*3600
		for i := 0; i < 205; i++ {
			f := newFile(fmt.Sprintf("c10-x%d", i), "c10", 100, "completed", base, nil)
			if err := s.CreateFile(f); err != nil {
				t.Fatalf("CreateFile x%d: %v", i, err)
			}
			if err := s.SoftDelete(f.ID, base-int64(i)); err != nil {
				t.Fatalf("SoftDelete x%d: %v", i, err)
			}
		}
		cands, err := s.TrashCandidates(now - 7*24*3600)
		if err != nil {
			t.Fatalf("TrashCandidates: %v", err)
		}
		if len(cands) != 200 {
			t.Fatalf("TrashCandidates=%d, want 200", len(cands))
		}
		seen := map[string]bool{}
		for _, c := range cands {
			seen[c.ID] = true
		}
		for i := 0; i < 5; i++ {
			if seen[fmt.Sprintf("c10-x%d", i)] {
				t.Fatalf("TrashCandidates includes c10-x%d, one of the 5 newest", i)
			}
		}
	})

	t.Run("Settings", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.GetSetting("oauth.github.enabled"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing setting should be ErrNotFound, got %v", err)
		}
		if err := s.SetSetting("oauth.github.enabled", "1"); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}
		if err := s.SetSetting("oauth.github.client_id", "Ov23test"); err != nil {
			t.Fatalf("SetSetting: %v", err)
		}
		if got, err := s.GetSetting("oauth.github.enabled"); err != nil || got != "1" {
			t.Fatalf("GetSetting: got %q err %v", got, err)
		}
		// Overwrite works; other keys are independent.
		if err := s.SetSetting("oauth.github.enabled", "0"); err != nil {
			t.Fatalf("SetSetting overwrite: %v", err)
		}
		if got, _ := s.GetSetting("oauth.github.enabled"); got != "0" {
			t.Fatalf("overwrite: got %q", got)
		}
		if got, _ := s.GetSetting("oauth.github.client_id"); got != "Ov23test" {
			t.Fatalf("other key changed: got %q", got)
		}
	})

	t.Run("DavProps", func(t *testing.T) {
		s := newStore(t)
		// Empty at first; set + overwrite + independent owners.
		if props, err := s.GetProps("file", "c12-f1"); err != nil || len(props) != 0 {
			t.Fatalf("empty props: %v err %v", props, err)
		}
		if err := s.SetProp("file", "c12-f1", "{urn:x}color", "red"); err != nil {
			t.Fatalf("SetProp: %v", err)
		}
		if err := s.SetProp("file", "c12-f1", "{DAV:}displayname", "pretty"); err != nil {
			t.Fatalf("SetProp: %v", err)
		}
		if err := s.SetProp("folder", "c12-dir", "{urn:x}color", "blue"); err != nil {
			t.Fatalf("SetProp folder: %v", err)
		}
		props, err := s.GetProps("file", "c12-f1")
		if err != nil || len(props) != 2 || props["{urn:x}color"] != "red" || props["{DAV:}displayname"] != "pretty" {
			t.Fatalf("GetProps: %v err %v", props, err)
		}
		if props, err := s.GetProps("folder", "c12-dir"); err != nil || len(props) != 1 || props["{urn:x}color"] != "blue" {
			t.Fatalf("folder props leaked into file props: %v err %v", props, err)
		}
		// Overwrite one value; the other survives.
		if err := s.SetProp("file", "c12-f1", "{urn:x}color", "green"); err != nil {
			t.Fatalf("SetProp overwrite: %v", err)
		}
		if props, _ := s.GetProps("file", "c12-f1"); props["{urn:x}color"] != "green" || props["{DAV:}displayname"] != "pretty" {
			t.Fatalf("overwrite: %v", props)
		}
		// Delete one prop; deleting a missing prop is a no-op.
		if err := s.DeleteProp("file", "c12-f1", "{DAV:}displayname"); err != nil {
			t.Fatalf("DeleteProp: %v", err)
		}
		if err := s.DeleteProp("file", "c12-f1", "{urn:x}nope"); err != nil {
			t.Fatalf("DeleteProp missing: %v", err)
		}
		if props, _ := s.GetProps("file", "c12-f1"); len(props) != 1 || props["{urn:x}color"] != "green" {
			t.Fatalf("after delete: %v", props)
		}
		// DeletePropsFor clears the whole owner, nothing else.
		if err := s.DeletePropsFor("file", "c12-f1"); err != nil {
			t.Fatalf("DeletePropsFor: %v", err)
		}
		if props, _ := s.GetProps("file", "c12-f1"); len(props) != 0 {
			t.Fatalf("after DeletePropsFor: %v", props)
		}
		if props, _ := s.GetProps("folder", "c12-dir"); len(props) != 1 {
			t.Fatalf("DeletePropsFor hit another owner: %v", props)
		}
	})

	t.Run("Folders", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c11", Endpoint: "https://c11.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		// Create nested folders; duplicate names 409.
		photos := &Folder{ID: "c11-photos", ParentID: "", Name: "照片", CreatedAt: now, UpdatedAt: now}
		if err := s.CreateFolder(photos); err != nil {
			t.Fatalf("CreateFolder: %v", err)
		}
		if err := s.CreateFolder(&Folder{ID: "c11-dup", ParentID: "", Name: "照片", CreatedAt: now, UpdatedAt: now}); !errors.Is(err, ErrConflict) {
			t.Fatalf("duplicate folder: got %v, want ErrConflict", err)
		}
		y2026 := &Folder{ID: "c11-2026", ParentID: "c11-photos", Name: "2026", CreatedAt: now, UpdatedAt: now}
		if err := s.CreateFolder(y2026); err != nil {
			t.Fatalf("CreateFolder 2026: %v", err)
		}
		if f, err := s.GetFolderByParentAndName("c11-photos", "2026"); err != nil || f.ID != "c11-2026" {
			t.Fatalf("GetFolderByParentAndName: %+v err %v", f, err)
		}
		if _, err := s.GetFolderByParentAndName("c11-photos", "2030"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("missing segment: got %v, want ErrNotFound", err)
		}
		kids, err := s.ListFolders("c11-photos")
		if err != nil || len(kids) != 1 || kids[0].Name != "2026" {
			t.Fatalf("ListFolders: %+v err %v", kids, err)
		}
		// Files carry folder_id; ListAllFiles sees them all.
		for _, f := range []*fileRecord{
			newFile("c11-f1", "c11", 100, "completed", now, nil),
			newFile("c11-f2", "c11", 200, "completed", now, nil),
		} {
			if err := s.CreateFile(f); err != nil {
				t.Fatalf("CreateFile: %v", err)
			}
		}
		if applied, err := s.MoveFile("c11-f1", "c11-2026"); err != nil || !applied {
			t.Fatalf("MoveFile: applied=%v err=%v", applied, err)
		}
		if f, _ := s.GetFile("c11-f1"); f.FolderID != "c11-2026" || f.Name != "f-c11-f1" {
			t.Fatalf("moved file: %+v (name must be untouched)", f)
		}
		all, err := s.ListAllFiles()
		if err != nil {
			t.Fatalf("ListAllFiles: %v", err)
		}
		seen := map[string]bool{}
		for _, f := range all {
			seen[f.ID] = true
		}
		if !seen["c11-f1"] || !seen["c11-f2"] {
			t.Fatalf("ListAllFiles: got %v", seen)
		}
		// Rename: a clash in the same parent 409s; renaming to a
		// free name works and keeps the id (files do not move).
		if err := s.RenameFolder("c11-2026", "2026", now); err != nil {
			t.Fatalf("rename to same name: %v", err)
		}
		if err := s.CreateFolder(&Folder{ID: "c11-2027", ParentID: "c11-photos", Name: "2027", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateFolder 2027: %v", err)
		}
		if err := s.RenameFolder("c11-2026", "2027", now); !errors.Is(err, ErrConflict) {
			t.Fatalf("rename clash: got %v, want ErrConflict", err)
		}
		if err := s.RenameFolder("c11-2026", "2028", now); err != nil {
			t.Fatalf("rename: %v", err)
		}
		if f, _ := s.GetFolder("c11-2026"); f.Name != "2028" {
			t.Fatalf("renamed folder: %+v", f)
		}
		// Move folder to the root; a move into a missing parent is
		// the handler's 400, but the store reports the parent is
		// gone only when it must resolve it — MoveFolder itself
		// moves by id, so the cycle/conflict guards live above it.
		if err := s.MoveFolder("c11-2026", "", now); err != nil {
			t.Fatalf("MoveFolder to root: %v", err)
		}
		if f, _ := s.GetFolder("c11-2026"); f.ParentID != "" {
			t.Fatalf("moved folder: %+v", f)
		}
		// DeleteFolderRow on a missing row is ErrNotFound.
		if err := s.DeleteFolderRow("c11-2026"); err != nil {
			t.Fatalf("DeleteFolderRow: %v", err)
		}
		if _, err := s.GetFolder("c11-2026"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted folder should be gone, got %v", err)
		}
		if err := s.DeleteFolderRow("c11-2026"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("second DeleteFolderRow: got %v, want ErrNotFound", err)
		}
		// The file that lived in the deleted folder is now
		// dangling; the store reports it verbatim — reconcile (the
		// handler) flags it, and a move re-parents it.
		if f, _ := s.GetFile("c11-f1"); f.FolderID != "c11-2026" {
			t.Fatalf("file folder after folder delete: got %q", f.FolderID)
		}
		if applied, err := s.MoveFile("c11-f1", ""); err != nil || !applied {
			t.Fatalf("MoveFile to root: applied=%v err=%v", applied, err)
		}
	})

	t.Run("Starred", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c15", Endpoint: "https://c15.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		// New rows default to unstarred.
		if err := s.CreateFile(newFile("c15-f1", "c15", 100, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		if err := s.CreateFolder(&Folder{ID: "c15-d1", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatalf("CreateFolder: %v", err)
		}
		if f, _ := s.GetFile("c15-f1"); f.Starred {
			t.Fatalf("new file should not be starred: %+v", f)
		}
		if f, _ := s.GetFolder("c15-d1"); f.Starred {
			t.Fatalf("new folder should not be starred: %+v", f)
		}
		// Toggle on: visible through every list path.
		if err := s.SetFileStarred("c15-f1", true); err != nil {
			t.Fatalf("SetFileStarred: %v", err)
		}
		if err := s.SetFolderStarred("c15-d1", true); err != nil {
			t.Fatalf("SetFolderStarred: %v", err)
		}
		if f, _ := s.GetFile("c15-f1"); !f.Starred {
			t.Fatalf("file star did not stick: %+v", f)
		}
		if f, _ := s.GetFolder("c15-d1"); !f.Starred {
			t.Fatalf("folder star did not stick: %+v", f)
		}
		live, _ := s.ListFiles(false)
		if len(live) != 1 || !live[0].Starred {
			t.Fatalf("ListFiles should carry starred: %+v", live)
		}
		all, _ := s.ListAllFiles()
		if len(all) != 1 || !all[0].Starred {
			t.Fatalf("ListAllFiles should carry starred: %+v", all)
		}
		kids, _ := s.ListFolders("")
		if len(kids) != 1 || !kids[0].Starred {
			t.Fatalf("ListFolders should carry starred: %+v", kids)
		}
		// Toggle off again; missing rows are ErrNotFound.
		if err := s.SetFileStarred("c15-f1", false); err != nil {
			t.Fatalf("SetFileStarred off: %v", err)
		}
		if f, _ := s.GetFile("c15-f1"); f.Starred {
			t.Fatalf("file unstar did not stick")
		}
		if err := s.SetFileStarred("c15-nope", true); !errors.Is(err, ErrNotFound) {
			t.Fatalf("star missing file: got %v, want ErrNotFound", err)
		}
		if err := s.SetFolderStarred("c15-nope", true); !errors.Is(err, ErrNotFound) {
			t.Fatalf("star missing folder: got %v, want ErrNotFound", err)
		}
	})

	t.Run("AuditFilters", func(t *testing.T) {
		s := newStore(t)
		now := time.Now().Unix()
		seed := []AuditEntry{
			{Ts: now, Action: "upload-intent", FileID: "a1", Name: "photos/cat.jpg", Backend: "c16-a", Result: "ok", Client: "Web界面"},
			{Ts: now, Action: "purge", FileID: "a2", Name: "photos/dog.jpg", Backend: "c16-a", Result: "ok", Client: "floccus"},
			{Ts: now, Action: "purge", FileID: "a3", Name: "docs/report.pdf", Backend: "c16-b", Result: "failed", Error: "object still present", Client: "floccus"},
			{Ts: now, Action: "login", Result: "failed", Error: "invalid username or password", Client: "curl"},
		}
		for _, e := range seed {
			if err := s.AppendAudit(e); err != nil {
				t.Fatalf("AppendAudit: %v", err)
			}
		}
		// q matches the virtual path (name).
		got, err := s.ListAudit(10, AuditFilter{Query: "photos"})
		if err != nil || len(got) != 2 {
			t.Fatalf("q=photos: %d entries, err %v", len(got), err)
		}
		// q is case-insensitive and also matches the error message.
		got, err = s.ListAudit(10, AuditFilter{Query: "STILL PRESENT"})
		if err != nil || len(got) != 1 || got[0].Action != "purge" {
			t.Fatalf("q=message: %+v err %v", got, err)
		}
		// backend + result combine with AND.
		got, err = s.ListAudit(10, AuditFilter{Backend: "c16-a", Result: "ok"})
		if err != nil || len(got) != 2 {
			t.Fatalf("backend+result: %d entries, err %v", len(got), err)
		}
		got, err = s.ListAudit(10, AuditFilter{Result: "failed"})
		if err != nil || len(got) != 2 {
			t.Fatalf("result=failed: %d entries, err %v", len(got), err)
		}
		// action + q combine.
		got, err = s.ListAudit(10, AuditFilter{Action: "purge", Query: "dog"})
		if err != nil || len(got) != 1 {
			t.Fatalf("action+q: %d entries, err %v", len(got), err)
		}
		// No match is an empty list, not an error.
		got, err = s.ListAudit(10, AuditFilter{Query: "zzz-no-such-thing"})
		if err != nil || len(got) != 0 {
			t.Fatalf("no match: %d entries, err %v", len(got), err)
		}
		// Client is an exact match, and ListAudit agrees with CountAudit.
		got, err = s.ListAudit(10, AuditFilter{Client: "floccus"})
		if err != nil || len(got) != 2 {
			t.Fatalf("client=floccus: %d entries, err %v", len(got), err)
		}
		if n, err := s.CountAudit(AuditFilter{Client: "floccus"}); err != nil || n != 2 {
			t.Fatalf("count client=floccus: %d, err %v (want 2)", n, err)
		}
		got, err = s.ListAudit(10, AuditFilter{Client: "Web界面"})
		if err != nil || len(got) != 1 || got[0].FileID != "a1" {
			t.Fatalf("client=Web界面: %+v err %v", got, err)
		}
		if n, err := s.CountAudit(AuditFilter{Client: "Web界面"}); err != nil || n != 1 {
			t.Fatalf("count client=Web界面: %d, err %v (want 1)", n, err)
		}
		// Client combines with other filters (AND), and an unknown
		// client matches nothing in both list and count.
		got, err = s.ListAudit(10, AuditFilter{Client: "floccus", Result: "failed"})
		if err != nil || len(got) != 1 || got[0].FileID != "a3" {
			t.Fatalf("client+result: %+v err %v", got, err)
		}
		if n, err := s.CountAudit(AuditFilter{Client: "floccus", Result: "failed"}); err != nil || n != 1 {
			t.Fatalf("count client+result: %d, err %v (want 1)", n, err)
		}
		got, err = s.ListAudit(10, AuditFilter{Client: "no-such-client"})
		if err != nil || len(got) != 0 {
			t.Fatalf("client unknown: %d entries, err %v", len(got), err)
		}
		if n, err := s.CountAudit(AuditFilter{Client: "no-such-client"}); err != nil || n != 0 {
			t.Fatalf("count client unknown: %d, err %v (want 0)", n, err)
		}
	})

	// AuditSourceFields (v0.14.3): the six request-source fields
	// round-trip through AppendAudit/ListAudit, and an entry written
	// without them reads back empty (old rows / non-HTTP writers).
	t.Run("AuditSourceFields", func(t *testing.T) {
		s := newStore(t)
		now := time.Now().Unix()
		src := AuditEntry{
			Ts: now, Action: "upload-intent", FileID: "c17-src", Name: "photos/src.jpg",
			Backend: "c17", Result: "ok",
			ClientIP: "203.0.113.7", UserAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64)",
			Client: "Web界面", Platform: "Windows", Endpoint: "POST /api/upload-intent", Actor: "admin",
		}
		if err := s.AppendAudit(src); err != nil {
			t.Fatalf("AppendAudit src: %v", err)
		}
		nosrc := AuditEntry{
			Ts: now, Action: "purge", FileID: "c17-nosrc", Name: "photos/nosrc.jpg",
			Backend: "c17", Result: "ok",
		}
		if err := s.AppendAudit(nosrc); err != nil {
			t.Fatalf("AppendAudit nosrc: %v", err)
		}
		got, err := s.ListAudit(10, AuditFilter{})
		if err != nil || len(got) != 2 {
			t.Fatalf("ListAudit: %d entries, err %v", len(got), err)
		}
		byID := map[string]AuditEntry{}
		for _, e := range got {
			byID[e.FileID] = e
		}
		back, ok := byID["c17-src"]
		if !ok {
			t.Fatalf("src entry missing from ListAudit: %+v", got)
		}
		for field, pair := range map[string][2]string{
			"ClientIP":  {src.ClientIP, back.ClientIP},
			"UserAgent": {src.UserAgent, back.UserAgent},
			"Client":    {src.Client, back.Client},
			"Platform":  {src.Platform, back.Platform},
			"Endpoint":  {src.Endpoint, back.Endpoint},
			"Actor":     {src.Actor, back.Actor},
		} {
			if pair[0] != pair[1] {
				t.Fatalf("src %s: got %q, want %q", field, pair[1], pair[0])
			}
		}
		plain, ok := byID["c17-nosrc"]
		if !ok {
			t.Fatalf("nosrc entry missing from ListAudit: %+v", got)
		}
		if plain.ClientIP != "" || plain.UserAgent != "" || plain.Client != "" ||
			plain.Platform != "" || plain.Endpoint != "" || plain.Actor != "" {
			t.Fatalf("nosrc source fields must read back empty: %+v", plain)
		}
	})

	t.Run("GetFileNotFound", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.GetFile("does-not-exist"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("GetFile missing should be ErrNotFound, got %v", err)
		}
	})

	t.Run("BackendPublicEndpoint", func(t *testing.T) {
		s := newStore(t)
		// public_endpoint must round-trip through SaveBackends and
		// come back from both BackendByName and ListBackends; a
		// backend without one reads back empty (old rows have NULL).
		saveBackends(t, s,
			Backend{Name: "c10-pub", Endpoint: "http://internal:3900", Bucket: "b", Region: "pool", CapacityBytes: 1000, PublicEndpoint: "http://localhost:3900"},
			Backend{Name: "c10-plain", Endpoint: "https://p.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
		b, err := s.BackendByName("c10-pub")
		if err != nil || b.PublicEndpoint != "http://localhost:3900" || b.Endpoint != "http://internal:3900" {
			t.Fatalf("BackendByName public endpoint: %+v err %v", b, err)
		}
		b, err = s.BackendByName("c10-plain")
		if err != nil || b.PublicEndpoint != "" {
			t.Fatalf("BackendByName without public endpoint: %+v err %v", b, err)
		}
		all, err := s.ListBackends()
		if err != nil || len(all) != 2 || all[0].PublicEndpoint != "http://localhost:3900" || all[1].PublicEndpoint != "" {
			t.Fatalf("ListBackends public endpoints: %+v err %v", all, err)
		}
	})

	// RepointFile (v0.8.0, migration): one conditional move of a
	// file row to another backend, guarded on the current backend
	// and on status in (completed, deleted).
	t.Run("RepointFile", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s,
			Backend{Name: "c12-a", Endpoint: "https://a.example", Bucket: "b", Region: "auto", CapacityBytes: 10000},
			Backend{Name: "c12-b", Endpoint: "https://b.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c12-f1", "c12-a", 100, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile f1: %v", err)
		}
		if err := s.CreateFile(newFile("c12-f2", "c12-a", 50, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile f2: %v", err)
		}
		if err := s.SoftDelete("c12-f2", now); err != nil {
			t.Fatalf("SoftDelete f2: %v", err)
		}
		if err := s.CreateFile(newFile("c12-f3", "c12-a", 25, "initiated", now, ptrInt64(now+900))); err != nil {
			t.Fatalf("CreateFile f3: %v", err)
		}
		// Live file moves, and usage follows it.
		applied, err := s.RepointFile("c12-f1", "c12-a", "c12-b", "b", "k/c12-f1")
		if err != nil || !applied {
			t.Fatalf("RepointFile f1: applied=%v err=%v", applied, err)
		}
		f, _ := s.GetFile("c12-f1")
		if f.Backend != "c12-b" || f.Bucket != "b" || f.ObjKey != "k/c12-f1" || f.Status != "completed" {
			t.Fatalf("repointed f1: %+v", f)
		}
		if used, _, _ := s.BackendUsage("c12-a"); used != 0 {
			t.Fatalf("source usage after repoint: %d (want 0)", used)
		}
		if used, _, _ := s.BackendUsage("c12-b"); used != 100 {
			t.Fatalf("dest usage after repoint: %d (want 100)", used)
		}
		// Second repoint from the old backend is a no-op, not an error.
		applied, err = s.RepointFile("c12-f1", "c12-a", "c12-b", "b", "k/c12-f1")
		if err != nil || applied {
			t.Fatalf("second repoint: applied=%v err=%v (want false, nil)", applied, err)
		}
		// Trash file moves with its deleted_at intact and no usage move.
		applied, err = s.RepointFile("c12-f2", "c12-a", "c12-b", "b", "k/c12-f2")
		if err != nil || !applied {
			t.Fatalf("RepointFile f2 (trash): applied=%v err=%v", applied, err)
		}
		f, _ = s.GetFile("c12-f2")
		if f.Backend != "c12-b" || f.Status != "deleted" || f.DeletedAt == nil {
			t.Fatalf("repointed f2: %+v (deleted_at must survive)", f)
		}
		if used, _, _ := s.BackendUsage("c12-b"); used != 100 {
			t.Fatalf("dest usage after trash repoint: %d (want 100)", used)
		}
		// An intent is not an object yet: not repointable.
		applied, err = s.RepointFile("c12-f3", "c12-a", "c12-b", "b", "k/c12-f3")
		if err != nil || applied {
			t.Fatalf("repoint intent: applied=%v err=%v (want false, nil)", applied, err)
		}
		// Missing row is ErrNotFound.
		if _, err := s.RepointFile("c12-missing", "c12-a", "c12-b", "b", "k"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("repoint missing: got %v, want ErrNotFound", err)
		}
	})

	// DeleteBackend (v0.8.0): removes one backend row, idempotent.
	t.Run("DeleteBackend", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s,
			Backend{Name: "c13-a", Endpoint: "https://a.example", Bucket: "b", Region: "auto", CapacityBytes: 100},
			Backend{Name: "c13-b", Endpoint: "https://b.example", Bucket: "b", Region: "auto", CapacityBytes: 100})
		if err := s.DeleteBackend("c13-a"); err != nil {
			t.Fatalf("DeleteBackend: %v", err)
		}
		if _, err := s.BackendByName("c13-a"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("deleted backend should be gone, got %v", err)
		}
		all, err := s.ListBackends()
		if err != nil || len(all) != 1 || all[0].Name != "c13-b" {
			t.Fatalf("list after delete: %+v err %v", all, err)
		}
		// Deleting a missing name is a no-op.
		if err := s.DeleteBackend("c13-missing"); err != nil {
			t.Fatalf("DeleteBackend missing: %v", err)
		}
	})

	// BackendFileCounts + DiscardBackendFiles (v0.8.0, force-delete):
	// counts by kind, then the whole backend's rows go away at once
	// while other backends are untouched.
	t.Run("DiscardBackendFiles", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s,
			Backend{Name: "c14-a", Endpoint: "https://a.example", Bucket: "b", Region: "auto", CapacityBytes: 10000},
			Backend{Name: "c14-b", Endpoint: "https://b.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		if err := s.CreateFile(newFile("c14-f1", "c14-a", 100, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile f1: %v", err)
		}
		if err := s.CreateFile(newFile("c14-f2", "c14-a", 50, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile f2: %v", err)
		}
		if err := s.SoftDelete("c14-f2", now); err != nil {
			t.Fatalf("SoftDelete f2: %v", err)
		}
		if err := s.CreateFile(newFile("c14-f3", "c14-a", 25, "initiated", now, ptrInt64(now+900))); err != nil {
			t.Fatalf("CreateFile f3: %v", err)
		}
		if err := s.CreateFile(newFile("c14-f4", "c14-b", 70, "completed", now, nil)); err != nil {
			t.Fatalf("CreateFile f4: %v", err)
		}
		live, trash, intents, err := s.BackendFileCounts("c14-a")
		if err != nil || live != 1 || trash != 1 || intents != 1 {
			t.Fatalf("counts: live=%d trash=%d intents=%d err=%v (want 1, 1, 1)", live, trash, intents, err)
		}
		live, trash, intents, err = s.DiscardBackendFiles("c14-a")
		if err != nil || live != 1 || trash != 1 || intents != 1 {
			t.Fatalf("discard: live=%d trash=%d intents=%d err=%v (want 1, 1, 1)", live, trash, intents, err)
		}
		for _, id := range []string{"c14-f1", "c14-f2", "c14-f3"} {
			if _, err := s.GetFile(id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("discarded %s should be gone, got %v", id, err)
			}
		}
		if f, err := s.GetFile("c14-f4"); err != nil || f.Backend != "c14-b" {
			t.Fatalf("other backend's file must survive: %+v err %v", f, err)
		}
		if used, _, _ := s.BackendUsage("c14-a"); used != 0 {
			t.Fatalf("usage after discard: %d (want 0)", used)
		}
		// Discarding again is a no-op.
		live, trash, intents, err = s.DiscardBackendFiles("c14-a")
		if err != nil || live != 0 || trash != 0 || intents != 0 {
			t.Fatalf("second discard: live=%d trash=%d intents=%d err=%v (want 0, 0, 0)", live, trash, intents, err)
		}
	})

	t.Run("LiveFileByPathAndOverwrite", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c15", Endpoint: "https://c15.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		if _, err := s.LiveFileByPath("", "a.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("empty path should be ErrNotFound, got %v", err)
		}
		if _, err := s.PendingFileByPath("", "a.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("empty pending path should be ErrNotFound, got %v", err)
		}
		f := newFile("c15-f1", "c15", 100, "completed", now, nil)
		f.Name = "a.txt"
		f.SHA256 = "oldsha"
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		live, err := s.LiveFileByPath("", "a.txt")
		if err != nil || live.ID != "c15-f1" {
			t.Fatalf("LiveFileByPath: got %+v err %v", live, err)
		}
		// A trashed file does not hold its path; neither does an
		// initiated one.
		if err := s.SoftDelete("c15-f1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
		if _, err := s.LiveFileByPath("", "a.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("trashed file should not be live, got %v", err)
		}
		if err := s.Restore("c15-f1"); err != nil {
			t.Fatalf("Restore: %v", err)
		}
		// BeginOverwrite flips the live row to initiated with the
		// new metadata and version+1; usage moves used -> reserved.
		if err := s.BeginOverwrite("c15-f1", "initiated", 150, "newsha", "text/plain", now+900); err != nil {
			t.Fatalf("BeginOverwrite: %v", err)
		}
		got, err := s.GetFile("c15-f1")
		if err != nil || got.Status != "initiated" || got.Size != 150 || got.SHA256 != "newsha" ||
			got.Version != 2 || got.ExpiresAt == nil || *got.ExpiresAt != now+900 {
			t.Fatalf("after BeginOverwrite: %+v err %v", got, err)
		}
		used, reserved, err := s.BackendUsage("c15")
		if err != nil || used != 0 || reserved != 150 {
			t.Fatalf("after BeginOverwrite: used=%d reserved=%d err=%v (want 0, 150)", used, reserved, err)
		}
		// While in flight the path has no live file, but the
		// pending row is visible — and a second overwrite is a
		// conflict, not a second row.
		if _, err := s.LiveFileByPath("", "a.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("in-flight row should not be live, got %v", err)
		}
		pend, err := s.PendingFileByPath("", "a.txt")
		if err != nil || pend.ID != "c15-f1" {
			t.Fatalf("PendingFileByPath: got %+v err %v", pend, err)
		}
		if err := s.BeginOverwrite("c15-f1", "initiated", 10, "", "text/plain", now+900); !errors.Is(err, ErrWrongState) {
			t.Fatalf("second BeginOverwrite should be ErrWrongState, got %v", err)
		}
		// Completing publishes the new version; dedup follows the
		// new hash, not the old one.
		if applied, err := s.CompleteFile("c15-f1"); err != nil || !applied {
			t.Fatalf("CompleteFile: applied=%v err=%v", applied, err)
		}
		used, reserved, err = s.BackendUsage("c15")
		if err != nil || used != 150 || reserved != 0 {
			t.Fatalf("after complete: used=%d reserved=%d err=%v (want 150, 0)", used, reserved, err)
		}
		if dup, err := s.FileByHash("newsha", 150); err != nil || dup.ID != "c15-f1" {
			t.Fatalf("new hash should dedup: %+v err %v", dup, err)
		}
		if _, err := s.FileByHash("oldsha", 100); !errors.Is(err, ErrNotFound) {
			t.Fatalf("old hash should not dedup, got %v", err)
		}
		if _, err := s.PendingFileByPath("", "a.txt"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("completed row should not be pending, got %v", err)
		}
		// Cancelling a completed overwrite is a no-op conflict.
		old, _ := s.GetFile("c15-f1")
		if err := s.CancelOverwrite("c15-f1", old); !errors.Is(err, ErrWrongState) {
			t.Fatalf("CancelOverwrite on completed should be ErrWrongState, got %v", err)
		}
		// A second overwrite, then a cancel, restores the old
		// metadata (size, hash, version) and the usage counters.
		if err := s.BeginOverwrite("c15-f1", "initiated", 200, "thirdsha", "text/plain", now+900); err != nil {
			t.Fatalf("second BeginOverwrite: %v", err)
		}
		if err := s.CancelOverwrite("c15-f1", old); err != nil {
			t.Fatalf("CancelOverwrite: %v", err)
		}
		got, err = s.GetFile("c15-f1")
		if err != nil || got.Status != "completed" || got.Size != 150 || got.SHA256 != "newsha" ||
			got.Version != 2 || got.ExpiresAt != nil {
			t.Fatalf("after CancelOverwrite: %+v err %v", got, err)
		}
		used, reserved, err = s.BackendUsage("c15")
		if err != nil || used != 150 || reserved != 0 {
			t.Fatalf("after cancel: used=%d reserved=%d err=%v (want 150, 0)", used, reserved, err)
		}
		if _, err := s.LiveFileByPath("", "a.txt"); err != nil {
			t.Fatalf("cancelled file should be live again: %v", err)
		}
		// BeginOverwrite on a missing row is ErrNotFound; on a
		// trashed row, ErrWrongState.
		if err := s.BeginOverwrite("c15-nope", "initiated", 10, "", "text/plain", now+900); !errors.Is(err, ErrNotFound) {
			t.Fatalf("BeginOverwrite missing should be ErrNotFound, got %v", err)
		}
		if err := s.SoftDelete("c15-f1", now); err != nil {
			t.Fatalf("SoftDelete: %v", err)
		}
		if err := s.BeginOverwrite("c15-f1", "initiated", 10, "", "text/plain", now+900); !errors.Is(err, ErrWrongState) {
			t.Fatalf("BeginOverwrite trashed should be ErrWrongState, got %v", err)
		}
	})

	t.Run("OverwriteAbandonRestoresOldFile", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c16", Endpoint: "https://c16.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		f := newFile("c16-f1", "c16", 100, "completed", now, nil)
		f.Name = "a.txt"
		f.SHA256 = "oldsha"
		f.ContentType = "text/plain"
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		assertOld := func(t *testing.T, where string) {
			t.Helper()
			got, err := s.GetFile("c16-f1")
			if err != nil || got.Status != "completed" || got.Size != 100 || got.SHA256 != "oldsha" ||
				got.ContentType != "text/plain" || got.Version != 1 || got.ExpiresAt != nil {
				t.Fatalf("%s: %+v err %v", where, got, err)
			}
			if got.OverwriteSnapshot != nil {
				t.Fatalf("%s: snapshot must be cleared, got %+v", where, got.OverwriteSnapshot)
			}
			if used, reserved, err := s.BackendUsage("c16"); err != nil || used != 100 || reserved != 0 {
				t.Fatalf("%s: used=%d reserved=%d err=%v (want 100, 0)", where, used, reserved, err)
			}
			if dup, err := s.FileByHash("oldsha", 100); err != nil || dup.ID != "c16-f1" {
				t.Fatalf("%s: old hash should dedup again: %+v err %v", where, dup, err)
			}
			if _, err := s.LiveFileByPath("", "a.txt"); err != nil {
				t.Fatalf("%s: file should be live again: %v", where, err)
			}
		}
		// Discarding a single-PUT overwrite intent restores the
		// previous file instead of expiring the row.
		if err := s.BeginOverwrite("c16-f1", "initiated", 150, "newsha", "text/html", now+900); err != nil {
			t.Fatalf("BeginOverwrite: %v", err)
		}
		if got, _ := s.GetFile("c16-f1"); got.OverwriteSnapshot == nil {
			t.Fatalf("BeginOverwrite must persist the snapshot, got %+v", got)
		}
		if err := s.ExpireFile("c16-f1"); err != nil {
			t.Fatalf("ExpireFile (discard): %v", err)
		}
		assertOld(t, "after discard")
		// Aborting a multipart overwrite intent does the same.
		if err := s.BeginOverwrite("c16-f1", "multipart", 200, "thirdsha", "text/html", now+900); err != nil {
			t.Fatalf("BeginOverwrite multipart: %v", err)
		}
		if err := s.ExpireFile("c16-f1"); err != nil {
			t.Fatalf("ExpireFile (abort): %v", err)
		}
		assertOld(t, "after abort")
		// A lease expiry sweep rolls the overwrite back too — it
		// must never turn the previous file into an expired row —
		// and counts the swept intent, exactly once.
		if err := s.BeginOverwrite("c16-f1", "initiated", 150, "newsha", "text/html", now+10); err != nil {
			t.Fatalf("BeginOverwrite expiring: %v", err)
		}
		if n, err := s.ExpireIntents(now + 20); err != nil || n != 1 {
			t.Fatalf("ExpireIntents: n=%d err=%v (want 1)", n, err)
		}
		assertOld(t, "after lease expiry")
		if n, _ := s.ExpireIntents(now + 20); n != 0 {
			t.Fatalf("second ExpireIntents: n=%d, want 0", n)
		}
		// A plain intent (no overwrite snapshot) still expires
		// as before — the rollback only applies to overwrites.
		if err := s.CreateFile(newFile("c16-f2", "c16", 50, "initiated", now, ptrInt64(now+10))); err != nil {
			t.Fatalf("CreateFile plain intent: %v", err)
		}
		if err := s.ExpireFile("c16-f2"); err != nil {
			t.Fatalf("ExpireFile plain: %v", err)
		}
		if got, _ := s.GetFile("c16-f2"); got.Status != "expired" {
			t.Fatalf("plain intent must expire, got %s", got.Status)
		}
		// Completing an overwrite clears the snapshot, so a
		// later expiry can never resurrect the old metadata.
		if err := s.BeginOverwrite("c16-f1", "initiated", 150, "newsha", "text/html", now+900); err != nil {
			t.Fatalf("BeginOverwrite for complete: %v", err)
		}
		if applied, err := s.CompleteFile("c16-f1"); err != nil || !applied {
			t.Fatalf("CompleteFile: applied=%v err=%v", applied, err)
		}
		if got, _ := s.GetFile("c16-f1"); got.OverwriteSnapshot != nil || got.Size != 150 || got.Version != 2 {
			t.Fatalf("after complete: %+v", got)
		}
		// A stale cancel must not clobber a newer overwrite
		// cycle: cancel with the first cycle's old record while
		// a second cycle is in flight is ErrWrongState, and the
		// second cycle's row is untouched.
		old, _ := s.GetFile("c16-f1") // completed v2
		if err := s.BeginOverwrite("c16-f1", "initiated", 300, "fourthsha", "text/html", now+900); err != nil {
			t.Fatalf("BeginOverwrite second cycle: %v", err)
		}
		stale := &fileRecord{FileRow: FileRow{Size: 100, SHA256: "oldsha", ContentType: "text/plain", Version: 1}}
		if err := s.CancelOverwrite("c16-f1", stale); !errors.Is(err, ErrWrongState) {
			t.Fatalf("stale cancel should be ErrWrongState, got %v", err)
		}
		if got, _ := s.GetFile("c16-f1"); got.Status != "initiated" || got.Size != 300 || got.Version != 3 {
			t.Fatalf("stale cancel must not touch the new cycle: %+v", got)
		}
		// Cancelling the current cycle with its own old record
		// restores the v2 file.
		if err := s.CancelOverwrite("c16-f1", old); err != nil {
			t.Fatalf("CancelOverwrite current cycle: %v", err)
		}
		if got, _ := s.GetFile("c16-f1"); got.Status != "completed" || got.Size != 150 || got.SHA256 != "newsha" || got.Version != 2 {
			t.Fatalf("after cancel: %+v", got)
		}
	})

	t.Run("UpdatedAtOnCreateAndOverwrite", func(t *testing.T) {
		s := newStore(t)
		saveBackends(t, s, Backend{Name: "c17", Endpoint: "https://c17.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
		now := time.Now().Unix()
		old := now - 3600
		// A live file created an hour ago: updated_at equals
		// created_at until the file is overwritten.
		f := newFile("c17-f1", "c17", 100, "completed", old, nil)
		f.Name = "a.txt"
		f.SHA256 = "oldsha"
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
		got, err := s.GetFile("c17-f1")
		if err != nil || got.UpdatedAt != old || got.CreatedAt != old {
			t.Fatalf("create must set updated_at=created_at=%d, got %+v err %v", old, got, err)
		}
		// Completing a NEW file leaves both times alone.
		g := newFile("c17-f2", "c17", 50, "initiated", old, ptrInt64(now+900))
		g.Name = "b.txt"
		if err := s.CreateFile(g); err != nil {
			t.Fatalf("CreateFile intent: %v", err)
		}
		if applied, err := s.CompleteFile("c17-f2"); err != nil || !applied {
			t.Fatalf("CompleteFile new: applied=%v err=%v", applied, err)
		}
		got, err = s.GetFile("c17-f2")
		if err != nil || got.UpdatedAt != old || got.CreatedAt != old {
			t.Fatalf("new-file complete must keep updated_at=created_at=%d, got %+v err %v", old, got, err)
		}
		// BeginOverwrite must NOT refresh updated_at: an
		// abandoned overwrite leaves the live file (and its
		// times) untouched.
		if err := s.BeginOverwrite("c17-f1", "initiated", 150, "newsha", "text/plain", now+900); err != nil {
			t.Fatalf("BeginOverwrite: %v", err)
		}
		got, err = s.GetFile("c17-f1")
		if err != nil || got.UpdatedAt != old || got.CreatedAt != old {
			t.Fatalf("BeginOverwrite must keep updated_at=created_at=%d, got %+v err %v", old, got, err)
		}
		// Completing the overwrite publishes the new version,
		// refreshes updated_at to the latest upload time, and
		// leaves created_at at the first upload time.
		before := time.Now().Unix()
		if applied, err := s.CompleteFile("c17-f1"); err != nil || !applied {
			t.Fatalf("CompleteFile overwrite: applied=%v err=%v", applied, err)
		}
		after := time.Now().Unix()
		got, err = s.GetFile("c17-f1")
		if err != nil || got.UpdatedAt < before || got.UpdatedAt > after {
			t.Fatalf("overwrite complete must set updated_at within [%d,%d], got %+v err %v", before, after, got, err)
		}
		if got.CreatedAt != old {
			t.Fatalf("overwrite complete must keep created_at=%d, got %+v", old, got)
		}
		if got.Version != 2 || got.Size != 150 || got.SHA256 != "newsha" || got.Status != "completed" {
			t.Fatalf("overwrite complete must publish new version: %+v", got)
		}
	})

	t.Run("AuditCount", func(t *testing.T) {
		s := newStore(t)
		now := time.Now().Unix()
		for _, action := range []string{"upload-intent", "purge", "purge", "login"} {
			if err := s.AppendAudit(AuditEntry{Ts: now, Action: action, Result: "ok"}); err != nil {
				t.Fatalf("AppendAudit: %v", err)
			}
		}
		if n, err := s.CountAudit(AuditFilter{}); err != nil || n != 4 {
			t.Fatalf("CountAudit unfiltered: %d, %v (want 4)", n, err)
		}
		if n, err := s.CountAudit(AuditFilter{Action: "purge"}); err != nil || n != 2 {
			t.Fatalf("CountAudit action=purge: %d, %v (want 2)", n, err)
		}
		if n, err := s.CountAudit(AuditFilter{Action: "nope"}); err != nil || n != 0 {
			t.Fatalf("CountAudit action=nope: %d, %v (want 0)", n, err)
		}
		if n, err := s.CountAudit(AuditFilter{Query: "purge"}); err != nil || n != 2 {
			t.Fatalf("CountAudit q=purge: %d, %v (want 2)", n, err)
		}
		// ListAudit is unchanged: the limit still caps the page.
		entries, err := s.ListAudit(2, AuditFilter{})
		if err != nil || len(entries) != 2 {
			t.Fatalf("ListAudit(2): %d entries, %v (want 2)", len(entries), err)
		}
		entries, err = s.ListAudit(10, AuditFilter{Action: "purge"})
		if err != nil || len(entries) != 2 {
			t.Fatalf("ListAudit action=purge: %d entries, %v (want 2)", len(entries), err)
		}
	})
}

func TestConformanceSQLite(t *testing.T) {
	runConformance(t, func(t *testing.T) Store { return testStore(t) })
}

func TestConformanceRedisMiniredis(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	defer mr.Close()
	runConformance(t, func(t *testing.T) Store {
		mr.FlushAll()
		s, err := openRedisStore(mr.Addr())
		if err != nil {
			t.Fatalf("openRedisStore: %v", err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

// TestRedisRecountSelfHeals corrupts a Redis counter directly, then
// checks RecountUsage restores the true value from the rows.
func TestRedisRecountSelfHeals(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	defer mr.Close()
	s, err := openRedisStore(mr.Addr())
	if err != nil {
		t.Fatalf("openRedisStore: %v", err)
	}
	defer s.Close()
	saveBackends(t, s, Backend{Name: "r1", Endpoint: "https://r1.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
	now := time.Now().Unix()
	if err := s.CreateFile(newFile("r1-f1", "r1", 100, "completed", now, nil)); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	if err := client.Set(t.Context(), "fp:used:r1", 999999, 0).Err(); err != nil {
		t.Fatalf("corrupt counter: %v", err)
	}
	if used, _, _ := s.BackendUsage("r1"); used != 999999 {
		t.Fatalf("corruption did not take: used=%d", used)
	}
	if err := s.RecountUsage(); err != nil {
		t.Fatalf("RecountUsage: %v", err)
	}
	if used, _, _ := s.BackendUsage("r1"); used != 100 {
		t.Fatalf("recount did not heal: used=%d, want 100", used)
	}
}

func TestConformanceRedisLive(t *testing.T) {
	addr := os.Getenv("FREEPOOL_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("set FREEPOOL_TEST_REDIS_ADDR to run against a real Redis (uses DB 15, flushed first)")
	}
	runConformance(t, func(t *testing.T) Store {
		s, err := openRedisStore("redis://" + addr + "/15")
		if err != nil {
			t.Fatalf("openRedisStore: %v", err)
		}
		t.Cleanup(func() { s.Close() })
		if err := s.client.FlushDB(t.Context()).Err(); err != nil {
			t.Fatalf("FlushDB: %v", err)
		}
		return s
	})
}

func TestConformanceMySQL(t *testing.T) {
	dsn := os.Getenv("FREEPOOL_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set FREEPOOL_TEST_MYSQL_DSN to run against a real MySQL (tables are dropped first)")
	}
	runConformance(t, func(t *testing.T) Store {
		dropSQLTables(t, "mysql", dsn)
		s, err := openSQLStore(dialectMySQL, dsn)
		if err != nil {
			t.Fatalf("openSQLStore mysql: %v", err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

func TestConformancePostgres(t *testing.T) {
	dsn := os.Getenv("FREEPOOL_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("set FREEPOOL_TEST_PG_DSN to run against a real PostgreSQL (tables are dropped first)")
	}
	runConformance(t, func(t *testing.T) Store {
		dropSQLTables(t, "postgres", dsn)
		s, err := openSQLStore(dialectPostgres, dsn)
		if err != nil {
			t.Fatalf("openSQLStore postgres: %v", err)
		}
		t.Cleanup(func() { s.Close() })
		return s
	})
}

func dropSQLTables(t *testing.T, driver, dsn string) {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	for _, stmt := range []string{"DROP TABLE IF EXISTS files", "DROP TABLE IF EXISTS folders", "DROP TABLE IF EXISTS backends"} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

// --- dialect unit tests (no server needed) ---

func TestDialectPlaceholders(t *testing.T) {
	q := "SELECT a FROM t WHERE x=? AND y=? AND z=?"
	if got := dialectSQLite.q(q); got != q {
		t.Fatalf("sqlite should pass through: %q", got)
	}
	if got := dialectMySQL.q(q); got != q {
		t.Fatalf("mysql should pass through: %q", got)
	}
	want := "SELECT a FROM t WHERE x=$1 AND y=$2 AND z=$3"
	if got := dialectPostgres.q(q); got != want {
		t.Fatalf("postgres: got %q, want %q", got, want)
	}
	if got := dialectPostgres.q("SELECT 1"); got != "SELECT 1" {
		t.Fatalf("postgres no-placeholder query changed: %q", got)
	}
}

func TestDialectDDLAndUpsert(t *testing.T) {
	for _, d := range []sqlDialect{dialectSQLite, dialectMySQL, dialectPostgres} {
		ddl := strings.Join(d.ddl(), "\n")
		if !strings.Contains(ddl, "backends") || !strings.Contains(ddl, "files") {
			t.Fatalf("%s DDL missing tables: %s", d, ddl)
		}
		if !strings.Contains(ddl, "expires_at") || !strings.Contains(ddl, "deleted_at") {
			t.Fatalf("%s DDL missing lease/trash columns", d)
		}
	}
	if !strings.Contains(dialectMySQL.ddl()[0], "ord") {
		t.Fatalf("mysql backends DDL should carry the ord column")
	}
	if !strings.Contains(dialectPostgres.ddl()[0], "ord") {
		t.Fatalf("postgres backends DDL should carry the ord column")
	}
	if !strings.Contains(dialectSQLite.upsertBackend(), "INSERT OR REPLACE") {
		t.Fatalf("sqlite upsert wrong: %q", dialectSQLite.upsertBackend())
	}
	if !strings.Contains(dialectMySQL.upsertBackend(), "ON DUPLICATE KEY UPDATE") {
		t.Fatalf("mysql upsert wrong: %q", dialectMySQL.upsertBackend())
	}
	if !strings.Contains(dialectPostgres.upsertBackend(), "ON CONFLICT") {
		t.Fatalf("postgres upsert wrong: %q", dialectPostgres.upsertBackend())
	}
	// Regression: the upsert statement itself must survive placeholder
	// translation — SaveBackends used to Exec the raw template, so
	// Postgres got literal `?` and failed (live run 2026-12-17).
	translated := dialectPostgres.q(dialectPostgres.upsertBackend())
	if strings.Contains(translated, "?") {
		t.Fatalf("postgres upsert still has raw placeholders: %q", translated)
	}
	for _, want := range []string{"$1", "$2", "$3", "$4", "$5", "$6"} {
		if !strings.Contains(translated, want) {
			t.Fatalf("postgres upsert missing %s: %q", want, translated)
		}
	}
	if dialectSQLite.orderBy() != "ORDER BY rowid" {
		t.Fatalf("sqlite should order by rowid, got %q", dialectSQLite.orderBy())
	}
	if dialectMySQL.orderBy() != "ORDER BY ord" || dialectPostgres.orderBy() != "ORDER BY ord" {
		t.Fatalf("mysql/postgres should order by ord")
	}
}
