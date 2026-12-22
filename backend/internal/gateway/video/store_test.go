package video

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestStoreLifecycle models two independent nodes with shared metadata and
// storage. It verifies failed upload rollback, ownership, lease-safe deletion,
// expiration without renewal and eventual quota recovery.
func TestStoreLifecycle(t *testing.T) {
	redisServer := miniredis.RunT(t)
	dir := t.TempDir()
	now := time.Now()
	node := func() *Store {
		db := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		return &Store{db: db, dir: dir, now: func() time.Time { return now }, slots: make(chan struct{}, 2)}
	}
	a, b := node(), node()
	ctx := t.Context()
	owner := Owner{User: 7, Identity: "team:7:key:4:v1"}
	_, _, err := a.Upload(ctx, owner, bytes.NewReader([]byte("invalid")))
	require.ErrorIs(t, err, ErrInvalid)
	require.Equal(t, "0", b.db.HGet(ctx, prefix+"usage", "bytes").Val())
	if os.Getenv("ASTRA_SAMPLE_DIR") == "" {
		t.Skip("set ASTRA_SAMPLE_DIR to include the MP4 lifecycle")
	}
	sample, err := os.ReadFile(os.Getenv("ASTRA_SAMPLE_DIR") + "/clip.mp4")
	require.NoError(t, err)
	id, n, err := a.Upload(ctx, owner, bytes.NewReader(sample))
	require.NoError(t, err)
	require.EqualValues(t, len(sample), n)
	require.ErrorIs(t, b.Read(ctx, Owner{User: 7, Identity: "another-key"}, id, nil), ErrMissing)
	require.ErrorIs(t, b.Delete(ctx, Owner{User: 8, Identity: "another-user"}, id), ErrMissing)
	err = b.Read(ctx, owner, id, func(_ context.Context, r io.Reader, size int64) error {
		require.NoError(t, a.Delete(ctx, owner, id))
		require.ErrorIs(t, a.Read(ctx, owner, id, nil), ErrMissing)
		data, err := io.ReadAll(r)
		require.Equal(t, sample, data)
		require.EqualValues(t, len(data), size)
		return err
	})
	require.NoError(t, err)
	require.Equal(t, "0", b.db.HGet(ctx, prefix+"usage", "bytes").Val())
	id, _, err = a.Upload(ctx, owner, bytes.NewReader(sample))
	require.NoError(t, err)
	now = now.Add(lifetime)
	require.ErrorIs(t, b.Read(ctx, owner, id, nil), ErrMissing)
	require.NoError(t, b.Sweep(ctx))
	require.Equal(t, "0", a.db.HGet(ctx, prefix+"usage", "count").Val())
	require.Zero(t, a.db.ZCard(ctx, prefix+"expiry").Val())
}

// TestReservationLimits models concurrent full-size transfers across keys.
// User and global ceilings include unfinished writes and expire after interruption.
func TestReservationLimits(t *testing.T) {
	server := miniredis.RunT(t)
	db := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = db.Close() }()
	now := time.Now()
	s := &Store{db: db, dir: t.TempDir(), now: func() time.Time { return now }}
	ctx := t.Context()
	for i, user := range []int64{1, 1, 1, 2, 2, 3} {
		id := fmt.Sprintf("file-astra-%032x", i)
		_, err := s.change(ctx, "reserve", id, Owner{User: user, Identity: id}, MaxBytes, time.Minute)
		switch i {
		case 2:
			require.ErrorIs(t, err, ErrQuota)
		case 5:
			require.ErrorIs(t, err, ErrCapacity)
		default:
			require.NoError(t, err)
		}
	}
	now = now.Add(2 * time.Minute)
	require.NoError(t, s.Sweep(ctx))
	require.Equal(t, "0", db.HGet(ctx, prefix+"usage", "bytes").Val())
	server.Close()
	_, err := s.change(ctx, "reserve", "file-astra-00000000000000000000000000000000", Owner{}, MaxBytes, time.Minute)
	require.ErrorIs(t, err, ErrCapacity)
}
