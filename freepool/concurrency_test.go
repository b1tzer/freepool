package main

// Concurrency: the store-level races the purge feature introduces.
// Each scenario runs against SQLite and miniredis with the same
// assertions, so a backend swap cannot silently change the
// atomicity of a status transition.

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

// testStores returns one fresh store per implementation. Each
// scenario gets its own store (and backend names), so scenarios
// cannot see each other's rows.
func testStores(t *testing.T) []struct {
	name string
	s    Store
} {
	t.Helper()
	sqlite := testStore(t)
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatalf("miniredis: %v", err)
	}
	t.Cleanup(mr.Close)
	redisStore, err := openRedisStore(mr.Addr())
	if err != nil {
		t.Fatalf("openRedisStore: %v", err)
	}
	t.Cleanup(func() { redisStore.Close() })
	return []struct {
		name string
		s    Store
	}{
		{"sqlite", sqlite},
		{"redis", redisStore},
	}
}

// TestConcurrentPurgeClaim: 10 goroutines claim the same trashed
// file; exactly one wins, the rest get ErrWrongState.
func TestConcurrentPurgeClaim(t *testing.T) {
	for _, tc := range testStores(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.s
			saveBackends(t, s, Backend{Name: "cc1", Endpoint: "https://cc1.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
			now := time.Now().Unix()
			if err := s.CreateFile(newFile("cc1-f1", "cc1", 100, "completed", now, nil)); err != nil {
				t.Fatalf("CreateFile: %v", err)
			}
			if err := s.SoftDelete("cc1-f1", now); err != nil {
				t.Fatalf("SoftDelete: %v", err)
			}
			var wg sync.WaitGroup
			wins := make(chan error, 10)
			for i := 0; i < 10; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := s.ClaimForPurge("cc1-f1")
					wins <- err
				}()
			}
			wg.Wait()
			close(wins)
			var ok, wrong int
			for err := range wins {
				if err == nil {
					ok++
				} else if errors.Is(err, ErrWrongState) {
					wrong++
				} else {
					t.Fatalf("unexpected claim error: %v", err)
				}
			}
			if ok != 1 || wrong != 9 {
				t.Fatalf("claims: %d won, %d wrong-state (want 1, 9)", ok, wrong)
			}
		})
	}
}

// TestConcurrentPurgeVsRestore: a purge claim and a restore race
// each other; exactly one wins, the loser gets ErrWrongState, and
// the row ends in exactly one terminal state.
func TestConcurrentPurgeVsRestore(t *testing.T) {
	for _, tc := range testStores(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.s
			saveBackends(t, s, Backend{Name: "cc2", Endpoint: "https://cc2.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
			now := time.Now().Unix()
			if err := s.CreateFile(newFile("cc2-f1", "cc2", 100, "completed", now, nil)); err != nil {
				t.Fatalf("CreateFile: %v", err)
			}
			if err := s.SoftDelete("cc2-f1", now); err != nil {
				t.Fatalf("SoftDelete: %v", err)
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			var purgeErr, restoreErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				_, purgeErr = s.ClaimForPurge("cc2-f1")
			}()
			go func() {
				defer wg.Done()
				<-start
				restoreErr = s.Restore("cc2-f1")
			}()
			close(start)
			wg.Wait()
			won := 0
			if purgeErr == nil {
				won++
			} else if !errors.Is(purgeErr, ErrWrongState) {
				t.Fatalf("purge error: %v", purgeErr)
			}
			if restoreErr == nil {
				won++
			} else if !errors.Is(restoreErr, ErrWrongState) {
				t.Fatalf("restore error: %v", restoreErr)
			}
			if won != 1 {
				t.Fatalf("exactly one of purge/restore must win, got %d (purge=%v restore=%v)", won, purgeErr, restoreErr)
			}
			f, err := s.GetFile("cc2-f1")
			if err != nil {
				t.Fatalf("GetFile: %v", err)
			}
			if purgeErr == nil && f.Status != "purging" {
				t.Fatalf("purge won but status=%s", f.Status)
			}
			if restoreErr == nil && f.Status != "completed" {
				t.Fatalf("restore won but status=%s", f.Status)
			}
		})
	}
}

// TestConcurrentCompleteVsSoftDelete: completing an intent and
// soft-deleting it race. A soft-delete can only land on a completed
// file, so the end state is exactly one of completed / initiated,
// and the usage counters always match the end state (no double
// counting, no lost bytes).
func TestConcurrentCompleteVsSoftDelete(t *testing.T) {
	for _, tc := range testStores(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.s
			saveBackends(t, s, Backend{Name: "cc3", Endpoint: "https://cc3.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
			now := time.Now().Unix()
			if err := s.CreateFile(newFile("cc3-f1", "cc3", 100, "initiated", now, ptrInt64(now+900))); err != nil {
				t.Fatalf("CreateFile: %v", err)
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				s.CompleteFile("cc3-f1")
			}()
			go func() {
				defer wg.Done()
				<-start
				s.SoftDelete("cc3-f1", now)
			}()
			close(start)
			wg.Wait()
			f, err := s.GetFile("cc3-f1")
			if err != nil {
				t.Fatalf("GetFile: %v", err)
			}
			used, reserved, err := s.BackendUsage("cc3")
			if err != nil {
				t.Fatalf("BackendUsage: %v", err)
			}
			switch f.Status {
			case "completed":
				if used != 100 || reserved != 0 {
					t.Fatalf("completed but usage used=%d reserved=%d (want 100, 0)", used, reserved)
				}
			case "initiated":
				if used != 0 || reserved != 100 {
					t.Fatalf("initiated but usage used=%d reserved=%d (want 0, 100)", used, reserved)
				}
			case "deleted":
				// Complete landed first, then the soft-delete (which
				// only applies to completed files) landed second.
				if used != 0 || reserved != 0 {
					t.Fatalf("deleted but usage used=%d reserved=%d (want 0, 0)", used, reserved)
				}
			default:
				t.Fatalf("unexpected end state %q", f.Status)
			}
		})
	}
}

// TestSoftDeleteInitiatedReturnsWrongState: deleting an intent is
// not a delete at all — it must be a 409 at the handler, which
// starts with ErrWrongState here.
func TestSoftDeleteInitiatedReturnsWrongState(t *testing.T) {
	for _, tc := range testStores(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.s
			saveBackends(t, s, Backend{Name: "cc4", Endpoint: "https://cc4.example", Bucket: "b", Region: "auto", CapacityBytes: 1000})
			now := time.Now().Unix()
			if err := s.CreateFile(newFile("cc4-f1", "cc4", 100, "initiated", now, ptrInt64(now+900))); err != nil {
				t.Fatalf("CreateFile: %v", err)
			}
			if err := s.SoftDelete("cc4-f1", now); !errors.Is(err, ErrWrongState) {
				t.Fatalf("SoftDelete initiated: got %v, want ErrWrongState", err)
			}
			if _, err := s.GetFile("cc4-f1"); err != nil {
				t.Fatalf("row must survive a rejected delete: %v", err)
			}
		})
	}
}
