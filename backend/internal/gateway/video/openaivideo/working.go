package openaivideo

import (
	"context"
	"strings"
	"sync"
	"unicode/utf8"
)

// working.go retains the working-memory lease from Sub2API files.go. The
// gateway owns file storage and expiry in Redis. These counters cover the
// live replay documents, decoded frames, outgoing requests and responses
// shared by Codex inference calls on one node.
//
// Each request acquires a slot before probing and releases all reservations
// after the final answer or error. A separate short reservation covers the
// file during transfer. The request releases that reservation before reading
// the first frame so large files do not reduce the remaining replay budget.

const (
	// TokenRouter limits each node to two concurrent readers and a shared
	// working set of sixty-four MiB, independent of staged file capacity.
	DefaultMaxWorkingBytes int64 = 64 << 20
	DefaultMaxActiveReads        = 2
	maxFilenameBytes             = 255
	defaultFilename              = "video.mp4"
)

// Store accounts for execution slots and working memory only.
type Store struct {
	mu             sync.Mutex // protects all counters
	workingUsed    int64      // reserved working bytes
	activeReads    int        // leased execution slots
	maxWorking     int64      // working byte ceiling
	maxActiveReads int        // concurrent read ceiling
}

type workingLeaseKey struct{}

// WorkingLease tracks shared working memory reserved by one in-flight
// video_read request across all concurrently live buffers: MCP response read
// buffers, decoded frame data URLs, mutable multi-turn replay document state,
// serialized turn/final payloads, outbound JSON transformation buffers, and
// inbound inference SSE response buffers. Overlapping buffers are reserved
// before allocation and released only after each buffer is no longer retained.
type WorkingLease struct {
	store           *Store
	mu              sync.Mutex
	slotHeld        bool
	readHeld        int64
	framesHeld      int64
	docHeld         int64
	turnPayloadHeld int64
	transformHeld   int64
	inferRespHeld   int64
}

// NewStore creates a shared budget without starting background storage workers.
func NewStore() *Store {
	return &Store{maxWorking: DefaultMaxWorkingBytes, maxActiveReads: DefaultMaxActiveReads}
}

// NewWorkingLease creates a per-request working-memory lease backed by s.
func (s *Store) NewWorkingLease() *WorkingLease {
	if s == nil {
		return nil
	}
	return &WorkingLease{store: s}
}

// AcquireWorkingLease reserves one active concurrent video_read execution slot
// and returns a WorkingLease backed by s.
func (s *Store) AcquireWorkingLease() (*WorkingLease, error) {
	if s == nil {
		return nil, NewMemoryLimitError()
	}
	s.mu.Lock()
	limit := s.maxActiveReads
	if limit <= 0 {
		limit = DefaultMaxActiveReads
	}
	if s.activeReads >= limit {
		s.mu.Unlock()
		return nil, NewMemoryLimitError()
	}
	s.activeReads++
	s.mu.Unlock()
	return &WorkingLease{store: s, slotHeld: true}, nil
}

// WorkingUsed returns the current shared working-memory bytes reserved across
// active video_read requests.
func (s *Store) WorkingUsed() int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workingUsed
}

// WithWorkingLease attaches a shared working-memory lease to ctx.
func WithWorkingLease(ctx context.Context, lease *WorkingLease) context.Context {
	if lease == nil {
		return ctx
	}
	return context.WithValue(ctx, workingLeaseKey{}, lease)
}

// WorkingLeaseFromContext returns the request's WorkingLease, if any.
func WorkingLeaseFromContext(ctx context.Context) *WorkingLease {
	if ctx == nil {
		return nil
	}
	lease, _ := ctx.Value(workingLeaseKey{}).(*WorkingLease)
	return lease
}

// AddReadBytes reserves delta bytes for an in-flight MCP response buffer.
func (l *WorkingLease) AddReadBytes(delta int64) error {
	if l == nil || l.store == nil || delta <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.store.reserveWorking(delta) {
		return NewMemoryLimitError()
	}
	l.readHeld += delta
	return nil
}

// ReleaseReadBytes refunds delta bytes from an replaced MCP response buffer
// once its contents have been copied into the new backing array.
func (l *WorkingLease) ReleaseReadBytes(delta int64) {
	if l == nil || l.store == nil || delta <= 0 {
		return
	}
	l.mu.Lock()
	refund := min(delta, l.readHeld)
	l.readHeld -= refund
	l.mu.Unlock()
	if refund > 0 {
		l.store.releaseWorking(refund)
	}
}

// ClearReadBytes refunds the MCP response buffer reservation once the raw MCP
// payload slice is no longer live.
func (l *WorkingLease) ClearReadBytes() {
	if l == nil || l.store == nil {
		return
	}
	l.mu.Lock()
	refund := l.readHeld
	l.readHeld = 0
	l.mu.Unlock()
	if refund > 0 {
		l.store.releaseWorking(refund)
	}
}

// AddFrameBytes reserves delta bytes for decoded frame data-URL strings before
// allocating them (independent of any still-live MCP read buffer).
func (l *WorkingLease) AddFrameBytes(delta int64) error {
	if l == nil || l.store == nil || delta <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.store.reserveWorking(delta) {
		return NewMemoryLimitError()
	}
	l.framesHeld += delta
	return nil
}

// ReleaseFrameBytes refunds delta bytes from a frame batch that failed before
// being retained on the turn.
func (l *WorkingLease) ReleaseFrameBytes(delta int64) {
	if l == nil || l.store == nil || delta <= 0 {
		return
	}
	l.mu.Lock()
	refund := min(delta, l.framesHeld)
	l.framesHeld -= refund
	l.mu.Unlock()
	if refund > 0 {
		l.store.releaseWorking(refund)
	}
}

// EnsureFramesRetained ensures at least totalBytes are reserved for retained
// frame slices (covering custom Viewer implementations in tests).
func (l *WorkingLease) EnsureFramesRetained(totalBytes int64) error {
	if l == nil || l.store == nil || totalBytes <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := totalBytes - l.framesHeld
	if diff <= 0 {
		return nil
	}
	if !l.store.reserveWorking(diff) {
		return NewMemoryLimitError()
	}
	l.framesHeld = totalBytes
	return nil
}

// SetDocBytes updates the working-memory reservation for the live multi-turn
// JSON document before initial parsing or compaction.
func (l *WorkingLease) SetDocBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.docHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.docHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.docHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// AddDocBytes reserves additional bytes before appending replay items and
// extracted frames into the live multi-turn JSON document.
func (l *WorkingLease) AddDocBytes(delta int64) error {
	if l == nil || l.store == nil || delta <= 0 {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.store.reserveWorking(delta) {
		return NewMemoryLimitError()
	}
	l.docHeld += delta
	return nil
}

// SetTurnPayloadBytes updates the temporary reservation for a serialized turn
// or final response payload while the source JSON document is still live.
func (l *WorkingLease) SetTurnPayloadBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.turnPayloadHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.turnPayloadHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.turnPayloadHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// SetTransformBytes updates the working-memory reservation for outbound turn
// payload transformation and prepared request buffers.
func (l *WorkingLease) SetTransformBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.transformHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.transformHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.transformHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// SetInferResponseBytes updates the working-memory reservation for the active
// upstream inference turn response buffer.
func (l *WorkingLease) SetInferResponseBytes(n int64) error {
	if l == nil || l.store == nil {
		return nil
	}
	if n < 0 {
		n = 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	diff := n - l.inferRespHeld
	if diff > 0 {
		if !l.store.reserveWorking(diff) {
			return NewMemoryLimitError()
		}
		l.inferRespHeld = n
		return nil
	}
	if diff < 0 {
		refund := -diff
		l.inferRespHeld = n
		l.store.releaseWorking(refund)
	}
	return nil
}

// ReleaseAll refunds all remaining working bytes and any active-read slot held
// by this lease.
func (l *WorkingLease) ReleaseAll() {
	if l == nil || l.store == nil {
		return
	}
	l.mu.Lock()
	refund := l.readHeld + l.framesHeld + l.docHeld + l.turnPayloadHeld + l.transformHeld + l.inferRespHeld
	releaseSlot := l.slotHeld
	l.slotHeld = false
	l.readHeld = 0
	l.framesHeld = 0
	l.docHeld = 0
	l.turnPayloadHeld = 0
	l.transformHeld = 0
	l.inferRespHeld = 0
	l.mu.Unlock()
	if refund > 0 || releaseSlot {
		l.store.releaseWorkingAndSlot(refund, releaseSlot)
	}
}

func (s *Store) reserveWorking(n int64) bool {
	if s == nil || n <= 0 {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.maxWorking
	if limit <= 0 {
		limit = DefaultMaxWorkingBytes
	}
	if n > limit-s.workingUsed {
		return false
	}
	s.workingUsed += n
	return true
}

func (s *Store) releaseWorking(n int64) {
	s.releaseWorkingAndSlot(n, false)
}

func (s *Store) releaseWorkingAndSlot(n int64, releaseSlot bool) {
	if s == nil || (n <= 0 && !releaseSlot) {
		return
	}
	s.mu.Lock()
	if n > 0 {
		s.workingUsed -= n
		if s.workingUsed < 0 {
			s.workingUsed = 0
		}
	}
	if releaseSlot && s.activeReads > 0 {
		s.activeReads--
	}
	s.mu.Unlock()
}

// ActiveReads returns the number of currently held video_read execution slots.
func (s *Store) ActiveReads() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activeReads
}

func sanitizeFilename(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, name)
	for len(name) > maxFilenameBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." {
		return defaultFilename
	}
	// Detach from any larger multipart header backing allocation.
	return strings.Clone(name)
}
