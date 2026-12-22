package video

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// store.go coordinates temporary MP4 ownership and quotas across gateway nodes.
// Redis serializes reservations before upload and tracks expiry separately from
// object deletion. Every accepted upload reserves the maximum size. Publication
// returns unused capacity and starts a fixed lifetime without extending it on reads.
//
// A reader pins its object until release or a bounded deadline. Deletion hides
// the identifier immediately, but retains the charge until storage confirms
// removal. A sorted set tracks pending work independently of process lifetime.
// Repeated cleanup attempts may remove the same object, but only the first
// successful finalization can decrement quota counters.

// File and scheduling limits also bound disk staging on each accepting node.
const (
	MaxBytes   = 32 << 20
	prefix     = "tr:{astra-video}:"
	lifetime   = 15 * time.Minute
	leaseLimit = 2 * time.Minute
)

// Storage errors determine the public response without exposing owner identifiers or object paths.
var (
	ErrMissing  = errors.New("video file not found")
	ErrQuota    = errors.New("video file quota exceeded")
	ErrCapacity = errors.New("video storage unavailable")
	ErrLarge    = errors.New("MP4 exceeds 32 MiB")
	ErrInvalid  = errors.New("expected an MP4 with a video track")
	validID     = regexp.MustCompile(`^file-astra-[0-9a-f]{32}$`)

	// The index tracks uploads, live objects and deletion retries. Lease
	// deadlines stay separate so new reads cannot extend object visibility.
	transition = redis.NewScript(`
local meta,usage,index,leases=KEYS[1],KEYS[2],KEYS[3],KEYS[4]
local op,id,owner,user,now,arg,untilTime=unpack(ARGV)
now=tonumber(now)
local state=redis.call("HGET",meta,"state")
local function count(field) return tonumber(redis.call("HGET",usage,field) or 0) end
local function adjust(u,size,n)
 redis.call("HINCRBY",usage,"bytes",size)
 redis.call("HINCRBY",usage,"count",n)
 redis.call("HINCRBY",usage,u..":bytes",size)
 redis.call("HINCRBY",usage,u..":count",n)
 if count(u..":count")==0 then redis.call("HDEL",usage,u..":bytes",u..":count") end
end
if op=="reserve" then
 local size=tonumber(arg)
 if count(user..":bytes")+size>67108864 or count(user..":count")>=64 then return -429 end
 if state or count("bytes")+size>134217728 or count("count")>=1024 then return -503 end
 adjust(user,size,1)
 redis.call("HSET",meta,"owner",owner,"user",user,"size",size,"state","uploading","until",untilTime)
 redis.call("ZADD",index,untilTime,id)
 return 1
end
if not state then return -404 end
local expires=tonumber(redis.call("HGET",meta,"until"))
local size=tonumber(redis.call("HGET",meta,"size"))
if op=="gc" then
 if expires>now and state~="deleting" then return 0 end
 redis.call("HSET",meta,"state","deleting")
 redis.call("ZREMRANGEBYSCORE",leases,"-inf",now)
 if redis.call("ZCARD",leases)>0 then return 0 end
 return 1
end
if op=="finish" and state=="deleting" then
 adjust(redis.call("HGET",meta,"user"),-size,-1)
 redis.call("DEL",meta,leases)
 redis.call("ZREM",index,id)
 return 1
end
if redis.call("HGET",meta,"owner")~=owner then return -404 end
if op=="release" then redis.call("ZREM",leases,arg) return 1 end
if op=="delete" then
 redis.call("HSET",meta,"state","deleting")
 redis.call("ZADD",index,now,id)
 return 1
end
if expires<=now then return -404 end
if op=="publish" and state=="uploading" then
 adjust(user,tonumber(arg)-size,0)
 redis.call("HSET",meta,"size",arg,"state","ready","until",untilTime)
 redis.call("ZADD",index,untilTime,id)
 return 1
end
if op=="check" and state=="ready" then return size end
if op=="read" and state=="ready" then
 redis.call("ZADD",leases,untilTime,arg)
 return size
end
return -404
`)
)

// Owner binds a temporary object to the original authenticated credential.
type Owner struct {
	User     int64  // cross-key quota subject
	Identity string // team and versioned credential fingerprint
}

// Store binds one node's staging budget to a shared metadata namespace.
type Store struct {
	db      *redis.Client    // dedicated metadata connection
	dir     string           // private staging directory
	objects *bucket          // optional shared object storage
	slots   chan struct{}    // bounded node processing slots
	now     func() time.Time // clock for expiry tests
}

// change applies one metadata transition and maps negative status codes to
// stable errors. Metadata failure never grants access or returns a usable ID.
func (s *Store) change(ctx context.Context, op, id string, owner Owner, arg any, ttl time.Duration) (int64, error) {
	if !validID.MatchString(id) {
		return 0, ErrMissing
	}
	now := s.now()
	keys := []string{prefix + id, prefix + "usage", prefix + "expiry", prefix + id + ":leases"}
	n, err := transition.Run(ctx, s.db, keys, op, id, owner.Identity, owner.User, now.UnixMilli(), arg, now.Add(ttl).UnixMilli()).Int64()
	if err != nil {
		return 0, ErrCapacity
	}
	switch n {
	case -404:
		return 0, ErrMissing
	case -429:
		return 0, ErrQuota
	case -503:
		return 0, ErrCapacity
	}
	return n, nil
}

// Upload reserves capacity before consuming a multipart file. A failed copy,
// track check, object write or publication schedules removal and returns no ID.
// The caller owns the reader and validates multipart framing before exposing
// the resulting identifier to the client.
//
// The metadata reservation outlives the upload deadline so a disconnected
// writer has time to finish cleanup. The periodic collector resumes interrupted
// cleanup when Redis or the storage provider becomes available again.
func (s *Store) Upload(ctx context.Context, owner Owner, r io.Reader) (string, int64, error) {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return "", 0, ErrCapacity
	}
	ctx, cancel := context.WithTimeout(ctx, leaseLimit)
	defer cancel()
	id := fmt.Sprintf("file-astra-%x", randomID())
	if _, err := s.change(ctx, "reserve", id, owner, MaxBytes, 2*leaseLimit); err != nil {
		return "", 0, err
	}
	published := false
	// A failed request can have a canceled context. Compensate independently
	// so a disconnected upload does not retain a full quota reservation.
	defer func() {
		if !published {
			_ = s.Delete(context.Background(), owner, id)
		}
	}()
	path := filepath.Join(s.dir, id)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", 0, ErrCapacity
	}
	if s.objects != nil {
		defer func() { _ = os.Remove(path) }()
	}
	n, err := io.CopyBuffer(file, io.LimitReader(r, MaxBytes+1), make([]byte, 256<<10))
	closeErr := file.Close()
	if n > MaxBytes {
		return "", 0, ErrLarge
	}
	if err != nil || closeErr != nil || ctx.Err() != nil {
		return "", 0, ErrCapacity
	}
	if !validMP4(ctx, path) {
		return "", 0, ErrInvalid
	}
	if s.objects != nil {
		if err = s.objects.put(ctx, id, path); err != nil {
			return "", 0, ErrCapacity
		}
	}
	if _, err = s.change(ctx, "publish", id, owner, n, lifetime); err != nil {
		return "", 0, err
	}
	published = true
	return id, n, nil
}

// randomID generates an opaque identifier for an upload or read lease.
func randomID() []byte {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return id[:]
}

// Check verifies the owner and lifetime before scheduling. This operation
// grants no read lease, so deletion between admission and forwarding is
// enforced again when the provider actually needs the bytes.
func (s *Store) Check(ctx context.Context, owner Owner, id string) error {
	_, err := s.change(ctx, "check", id, owner, "", 0)
	return err
}

// Read holds a short lease and one node slot while consume reads the file.
// Callers must honor the supplied context and must not retain the reader.
// Deletion can hide a file concurrently without disrupting this callback.
//
// The lease is recorded before opening the object. A failure to open also
// releases the lease, and a crashed reader cannot block the collector beyond
// its original deadline.
func (s *Store) Read(ctx context.Context, owner Owner, id string, consume func(context.Context, io.Reader, int64) error) error {
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		return ErrCapacity
	}
	ctx, cancel := context.WithTimeout(ctx, leaseLimit)
	defer cancel()
	token := fmt.Sprintf("%x", randomID())
	size, err := s.change(ctx, "read", id, owner, token, leaseLimit)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_, _ = s.change(cleanup, "release", id, owner, token, 0)
		s.collect(cleanup, id)
	}()
	var reader io.ReadCloser
	if s.objects != nil {
		reader, err = s.objects.open(ctx, id)
	} else {
		reader, err = os.Open(filepath.Join(s.dir, id))
	}
	if err != nil {
		return ErrCapacity
	}
	defer func() { _ = reader.Close() }()
	return consume(ctx, io.LimitReader(reader, size), size)
}

// Delete hides the identifier from new readers before requesting physical
// removal. Existing readers release their leases separately. Storage failures
// remain indexed for a later retry.
func (s *Store) Delete(ctx context.Context, owner Owner, id string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := s.change(ctx, "delete", id, owner, "", 0); err != nil {
		return err
	}
	s.collect(ctx, id)
	return nil
}

// collect removes an expired or deleted object after its final lease ends.
// Only successful or already completed removals allow the atomic quota refund.
func (s *Store) collect(ctx context.Context, id string) {
	if ready, err := s.change(ctx, "gc", id, Owner{}, "", 0); err != nil || ready != 1 {
		return
	}
	var err error
	if s.objects != nil {
		err = s.objects.remove(ctx, id)
	} else {
		err = os.Remove(filepath.Join(s.dir, id))
	}
	if err == nil || errors.Is(err, os.ErrNotExist) {
		_, _ = s.change(ctx, "finish", id, Owner{}, "", 0)
	}
}

// Sweep revisits due records after crashes and transient storage failures.
// The cluster file limit bounds the index and repeated scans are idempotent.
func (s *Store) Sweep(ctx context.Context) error {
	ids, err := s.db.ZRangeByScore(ctx, prefix+"expiry", &redis.ZRangeBy{Min: "-inf", Max: strconv.FormatInt(s.now().UnixMilli(), 10)}).Result()
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.collect(ctx, id)
	}
	return nil
}
