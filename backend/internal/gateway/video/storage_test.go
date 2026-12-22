package video

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestSharedBucket exercises two independent directories and SDK clients.
// A mock object server retains the sole copy and a failed deletion must
// keep its quota charged until the next successful sweep.
func TestSharedBucket(t *testing.T) {
	if os.Getenv("ASTRA_SAMPLE_DIR") == "" {
		t.Skip("set ASTRA_SAMPLE_DIR to include a real MP4")
	}
	sample, err := os.ReadFile(os.Getenv("ASTRA_SAMPLE_DIR") + "/clip.mp4")
	require.NoError(t, err)
	var lock sync.Mutex
	var object []byte
	var failDelete bool
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lock.Lock()
		defer lock.Unlock()
		if !strings.HasPrefix(r.URL.Path, "/fixture/astra/file-astra-") {
			w.WriteHeader(404)
			return
		}
		switch r.Method {
		case http.MethodPut:
			data, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				w.WriteHeader(400)
				return
			}
			object = data
		case http.MethodGet:
			_, _ = w.Write(object)
		case http.MethodDelete:
			if failDelete {
				w.WriteHeader(403)
				return
			}
			object = nil
			w.WriteHeader(204)
		default:
			w.WriteHeader(405)
		}
	}))
	defer endpoint.Close()
	meta := miniredis.RunT(t)
	node := func() *Store {
		db := redis.NewClient(&redis.Options{Addr: meta.Addr()})
		t.Cleanup(func() { require.NoError(t, db.Close()) })
		client := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(endpoint.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("test", "test", "")})
		return &Store{db: db, now: time.Now, slots: make(chan struct{}, 2), dir: t.TempDir(), objects: &bucket{client: client, name: "fixture"}}
	}
	a, b := node(), node()
	ctx := t.Context()
	owner := Owner{User: 2, Identity: "second"}
	id, _, err := a.Upload(ctx, owner, bytes.NewReader(sample))
	require.NoError(t, err)
	entries, err := os.ReadDir(a.dir)
	require.NoError(t, err)
	require.Empty(t, entries)
	err = b.Read(ctx, owner, id, func(_ context.Context, r io.Reader, _ int64) error {
		data, err := io.ReadAll(r)
		require.Equal(t, sample, data)
		return err
	})
	require.NoError(t, err)
	lock.Lock()
	failDelete = true
	lock.Unlock()
	require.NoError(t, b.Delete(ctx, owner, id))
	require.ErrorIs(t, a.Check(ctx, owner, id), ErrMissing)
	require.Equal(t, "1", a.db.HGet(ctx, prefix+"usage", "count").Val())
	lock.Lock()
	failDelete = false
	lock.Unlock()
	require.NoError(t, a.Sweep(ctx))
	require.Equal(t, "0", b.db.HGet(ctx, prefix+"usage", "count").Val())
	lock.Lock()
	defer lock.Unlock()
	require.Empty(t, object)
}
