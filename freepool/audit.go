package main

// Audit log, second copy: every audit entry is written to the store
// (audit_log table / Redis list, queryable via GET /api/audit) and to
// a JSON-lines file on disk, so the trail survives even if the
// metadata store is lost. Entries carry key names / object keys only
// — never credential values.
//
// Writes are best-effort: a failure is logged to stderr and never
// fails the request that produced the entry. The one exception is
// FinishPurge, where the database audit row is part of the same
// transaction as the row delete (see store_sql.go / store_redis.go).

import (
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"
)

var (
	auditFileMu sync.Mutex
	auditFile   *os.File
)

func openAuditFile() {
	path := os.Getenv("FREEPOOL_AUDIT_FILE")
	if path == "" {
		path = "/srv/freepool/audit.log"
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		log.Printf("audit file: cannot open %s: %v", path, err)
		return
	}
	auditFile = f
}

func writeAuditFile(e AuditEntry) {
	auditFileMu.Lock()
	defer auditFileMu.Unlock()
	if auditFile == nil {
		openAuditFile()
		if auditFile == nil {
			return
		}
	}
	body, err := json.Marshal(e)
	if err != nil {
		return
	}
	body = append(body, '\n')
	if _, err := auditFile.Write(body); err != nil {
		log.Printf("audit file: write failed: %v", err)
	}
}

// recordAudit writes an entry to the store and to the audit file.
// A store failure is logged, not returned: auditing must never break
// the operation it records.
func recordAudit(e AuditEntry) {
	if e.Ts == 0 {
		e.Ts = time.Now().Unix()
	}
	if e.Result == "" {
		e.Result = "ok"
	}
	if err := store.AppendAudit(e); err != nil {
		log.Printf("audit store: append %s failed: %v", e.Action, err)
	}
	writeAuditFile(e)
}
