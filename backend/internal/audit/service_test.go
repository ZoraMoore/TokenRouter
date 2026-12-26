package audit

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockingAudit pauses batch insertion so concurrent writer launches become observable.
type blockingAudit struct {
	// AuditLogRepository supplies unused methods by embedding a nil interface. This
	// scenario invokes only the overridden batch insertion while cleanup is disabled.
	AuditLogRepository
	calls atomic.Int64 // observed batch insertion count
	// entered signals each blocked insert; release frees all waiting inserts after
	// the test has checked that duplicate Start calls did not launch concurrent writers.
	entered chan struct{} // batch arrival notification
	release chan struct{} // blocked writer release signal
}

// fallbackAuditRepo fails BatchInsert and delegates each record to Insert,
// rejecting entries whose RequestID matches poisonID.
type fallbackAuditRepo struct {
	AuditLogRepository
	poisonID string     // request rejected on individual insert
	mu       sync.Mutex // guards the recorded identifiers
	inserted []string   // successfully stored identifiers
}

// BatchInsert signals that the audit writer reached persistence and waits for the
// test's shared release channel. It returns a fixed batch-size count so the
// service can finish its normal successful flush path after the wait ends.
//
// Signalling before blocking makes an extra writer observable independently of
// the first writer's progress. The test closes release after observing the second
// arrival window, allowing every blocked call to complete before service shutdown
// waits for the writer.
func (r *blockingAudit) BatchInsert(context.Context, []*AuditLog) (int64, error) {
	// Notify the test before waiting for release, so an independently launched
	// duplicate writer would produce its own notification while this call stays blocked.
	r.calls.Add(1)
	r.entered <- struct{}{}
	<-r.release
	return 100, nil
}

// TestRegressionAuditDuplicateStart calls Start twice before filling two audit
// batches. A blocked first insert must not overlap another writer, and releasing
// it must let service shutdown finish.
func TestRegressionAuditDuplicateStart(t *testing.T) {
	r := &blockingAudit{entered: make(chan struct{}, 4), release: make(chan struct{})}
	s := NewAuditLogService(r, nil)
	s.Start()
	s.Start()
	for range 200 {
		s.Record(&AuditLog{})
	}
	// Wait for the first blocked insert before checking for another arrival, making
	// a duplicate worker observable while the queue holds enough records for both.
	<-r.entered
	select {
	case <-r.entered:
		t.Error("duplicate Start created two concurrent audit writers")
	case <-time.After(100 * time.Millisecond):
	}
	// Release every blocked insertion before Stop waits for worker completion;
	// leaving release unclosed would make shutdown depend on an unfinished test gate.
	close(r.release)
	s.Stop()
}

// BatchInsert rejects the entire batch to exercise individual recovery.
func (r *fallbackAuditRepo) BatchInsert(context.Context, []*AuditLog) (int64, error) {
	return 0, errors.New("pq: invalid byte sequence for encoding UTF8")
}

// Insert stores valid request identifiers and rejects only the configured
// malformed entry.
func (r *fallbackAuditRepo) Insert(_ context.Context, entry *AuditLog) error {
	if entry.RequestID == r.poisonID {
		return errors.New("pq: invalid byte sequence for encoding UTF8")
	}
	r.mu.Lock()
	r.inserted = append(r.inserted, entry.RequestID)
	r.mu.Unlock()
	return nil
}

// TestAuditBatchFallbackToSingleInsert rejects the entire batch and one
// individual insert. The writer must retain both valid entries and count only
// the rejected record as a write failure.
func TestAuditBatchFallbackToSingleInsert(t *testing.T) {
	var nilSvc *AuditLogService
	if got := nilSvc.Stats(); got != (AuditLogStats{}) {
		t.Fatalf("nil Stats() = %+v, want zero", got)
	}

	repo := &fallbackAuditRepo{poisonID: "req-bad"}
	svc := NewAuditLogService(repo, nil)
	svc.Start()
	svc.Record(&AuditLog{RequestID: "req-1", Action: "a"})
	svc.Record(&AuditLog{RequestID: "req-bad", Action: "b"})
	svc.Record(&AuditLog{RequestID: "req-2", Action: "c"})
	svc.Stop()

	stats := svc.Stats()
	if stats.WrittenCount != 2 || stats.WriteFailed != 1 || stats.DroppedCount != 0 {
		t.Fatalf("Stats() = %+v, want written=2 failed=1 dropped=0", stats)
	}
	if len(repo.inserted) != 2 || repo.inserted[0] != "req-1" || repo.inserted[1] != "req-2" {
		t.Fatalf("inserted = %v, want [req-1 req-2]", repo.inserted)
	}
}

// TestAuditStatsCountsDroppedWhenQueueFull fills a queue without starting its
// consumer. Three excess submissions must return immediately and each
// increment the dropped counter once.
func TestAuditStatsCountsDroppedWhenQueueFull(t *testing.T) {
	svc := NewAuditLogService(nil, nil)
	for range auditLogQueueCapacity + 3 {
		svc.Record(&AuditLog{})
	}
	if got := svc.Stats().DroppedCount; got != 3 {
		t.Fatalf("DroppedCount = %d, want 3", got)
	}
	svc.Stop()
}
