package video

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/gateway/video/openaivideo"
)

// codex.go binds a Redis-owned video to the selected OAuth connector. The
// preflight cache contains only a capability bit. Its key separates providers,
// workspace identities, credential generations and the connector revision.
// A short Redis lock merges simultaneous misses across gateway instances.
//
// Only a successful capability probe permits the first upload. The upstream
// turn engine calls the lazy loader after checking the transformed request.
// That loader takes a fresh read lease, so a file deleted during scheduling
// cannot be sent. The file reservation ends after transfer while the bounded
// inference lease remains active across all reads and the final answer.

// Capability TTLs distinguish confirmed absence from temporary failures. The
// lock outlives the upstream probe timeout and can recover after a crash.
const (
	supportedTTL = 30 * time.Minute
	missingTTL   = 15 * time.Minute
	probeLockTTL = 40 * time.Second
)

// The working budget is shared by all node requests. The release script
// prevents a late owner from removing another node's replacement lock.
var (
	working     = openaivideo.NewStore()
	unlockProbe = redis.NewScript(`if redis.call('GET',KEYS[1])==ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0`)
	ErrProbe    = errors.New("OAuth video preflight unavailable")
)

// Connector binds a verified provider identity to one request-scoped transport.
type Connector struct {
	ProviderID int64              // selected provider identifier
	Revision   int64              // provider modification timestamp in nanoseconds
	Remote     openaivideo.Remote // selected account transport
}

// cacheKey scopes tool visibility to one connector and authorization generation.
// Redis receives a digest instead of a bearer value or raw workspace identifier.
func (v Connector) cacheKey() string {
	digest := sha256.Sum256([]byte(v.Remote.AccountID + "\x00" + v.Remote.Token))
	return fmt.Sprintf("%sview:v1:%d:%d:%t:%x", prefix, v.ProviderID, v.Revision, v.Remote.FedRAMP, digest)
}

// probe checks a shared capability decision before starting a remote probe.
// A miss elects one worker. Waiters honor cancellation and recheck the cache
// after acquiring the lock to close the gap between GET and SET NX.
//
// A timeout, malformed response or authorization error has no negative TTL.
// A provider without the tool can be skipped before any video bytes leave
// storage. Redis failures prevent uploads and never imply a positive result.
// @project-doc docs/architecture/provider_scheduling_and_cache.md#astra_video_probe
func (s *Store) probe(ctx context.Context, key string, check func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	lock := key + ":probe"
	owner := fmt.Sprintf("%x", randomID())
	for {
		result, err := s.db.Get(ctx, key).Result()
		switch {
		case err == nil && result == "1":
			return nil
		case err == nil && result == "0":
			return openaivideo.ErrVideoToolUnsupported
		case !errors.Is(err, redis.Nil):
			return ErrProbe
		}
		won, err := s.db.SetNX(ctx, lock, owner, probeLockTTL).Result()
		if err != nil {
			return ErrProbe
		}
		if won {
			break
		}
		select {
		case <-ctx.Done():
			return ErrProbe
		case <-time.After(100 * time.Millisecond):
		}
	}
	// A disconnected caller cannot release its lock with a cancelled context.
	// The expiration remains a fallback if metadata storage itself is unavailable.
	defer func() {
		release, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		_ = unlockProbe.Run(release, s.db, []string{lock}, owner).Err()
	}()
	if cached, err := s.db.Get(ctx, key).Result(); err == nil {
		if cached == "1" {
			return nil
		}
		return openaivideo.ErrVideoToolUnsupported
	} else if !errors.Is(err, redis.Nil) {
		return ErrProbe
	}
	ok, err := check(ctx)
	if err != nil {
		return ErrProbe
	}
	value, ttl := "1", supportedTTL
	if !ok {
		value, ttl = "0", missingTTL
	}
	if err := s.db.Set(ctx, key, value, ttl).Err(); err != nil {
		return ErrProbe
	}
	if !ok {
		return openaivideo.ErrVideoToolUnsupported
	}
	return nil
}

// RunCodex runs the server video protocol with a single account. The caller
// supplies per-turn request preparation and inference, and must call Prepare
// on the final serialized request before sending it. The returned payload is
// ready for non-streaming delivery.
//
// The input is validated before probing. Probe failures are distinct from
// failures after upload so the gateway can choose another provider only while
// no account owns the video. A later missing-tool result invalidates positive
// evidence without retrying a paid turn.
func (s *Store) RunCodex(ctx context.Context, owner Owner, body []byte, v Connector, infer func(context.Context, []byte, *openaivideo.Turn) ([]byte, error)) ([]byte, error) {
	id, matched, err := openaivideo.Reference(body)
	if err != nil || !matched {
		return nil, ErrShape
	}
	if err = s.Check(ctx, owner, id); err != nil {
		return nil, err
	}
	lease, err := working.AcquireWorkingLease()
	if err != nil {
		return nil, ErrCapacity
	}
	defer lease.ReleaseAll()
	ctx = openaivideo.WithWorkingLease(ctx, lease)
	key := v.cacheKey()
	if err = s.probe(ctx, key, v.Remote.ProbeVideoTool); err != nil {
		return nil, err
	}
	ctx = openaivideo.WithUpload(ctx, id, func(uploadCtx context.Context, model string) (string, error) {
		var remoteID string
		err := s.Read(uploadCtx, owner, id, func(readCtx context.Context, r io.Reader, size int64) error {
			if size <= 0 || size > MaxBytes {
				return ErrLarge
			}
			// The upstream blob client retries from the same immutable bytes.
			// Release its reservation before the first frame or inference reply.
			buffer := working.NewWorkingLease()
			if err := buffer.AddReadBytes(size); err != nil {
				return err
			}
			defer buffer.ReleaseAll()
			data := make([]byte, size)
			if _, err := io.ReadFull(r, data); err != nil {
				return err
			}
			var uploadErr error
			remoteID, uploadErr = v.Remote.Upload(readCtx, data, model)
			return uploadErr
		})
		return remoteID, err
	})
	output, err := openaivideo.Run(ctx, body, v.Remote, func(turnBody []byte, turn *openaivideo.Turn) ([]byte, error) {
		return infer(ctx, turnBody, turn)
	})
	if errors.Is(err, openaivideo.ErrVideoToolUnsupported) {
		_ = s.db.Set(ctx, key, "0", missingTTL).Err()
		return nil, ErrRemote
	}
	return output, err
}
