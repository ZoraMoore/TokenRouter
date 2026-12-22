package video

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestHostedReference checks malformed video combinations and native requests.
// Ordinary text stays outside the video path even when it mentions tool names.
func TestHostedReference(t *testing.T) {
	for _, body := range []string{
		`{"tools":[{"type":"video_read","execution":"client"}]}`,
		`{"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-other"}]}],"stream":true}`,
		`{"tools":[{"type":"video_read","execution":"server"},{"type":"clock"}]}`,
	} {
		_, err := Parse([]byte(body))
		require.ErrorIs(t, err, ErrShape)
	}
	ref, err := Parse([]byte(`{"input":"video_read"}`))
	require.NoError(t, err)
	require.Empty(t, ref.ID)
}

// TestHostedUpload verifies the selected provider receives identical video
// bytes. Only the actual reference changes and cancellation still permits cleanup.
func TestHostedUpload(t *testing.T) {
	if os.Getenv("ASTRA_SAMPLE_DIR") == "" {
		t.Skip("set ASTRA_SAMPLE_DIR for hosted video")
	}
	db := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})
	defer func() { _ = db.Close() }()
	s := &Store{db: db, dir: t.TempDir(), now: time.Now, slots: make(chan struct{}, 2)}
	owner := Owner{User: 1, Identity: "one"}
	sample, err := os.ReadFile(os.Getenv("ASTRA_SAMPLE_DIR") + "/clip.mp4")
	require.NoError(t, err)
	id, _, err := s.Upload(t.Context(), owner, bytes.NewReader(sample))
	require.NoError(t, err)
	var deleted atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(401)
			return
		}
		if r.Method == http.MethodDelete && r.URL.Path == "/v1/files/file-hosted" {
			deleted.Store(true)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/files" {
			w.WriteHeader(404)
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			w.WriteHeader(400)
			return
		}
		defer func() { _ = f.Close() }()
		data, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(data, sample) || r.FormValue("purpose") != "user_data" {
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, `{"id":"file-hosted"}`)
	}))
	defer upstream.Close()
	req, err := http.NewRequest(http.MethodPost, upstream.URL+"/v1/responses", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer fixture")
	body := []byte(strings.ReplaceAll(`{"tools":[{"type":"video_read","execution":"server"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"ID"},{"type":"input_text","text":"ID"}]}]}`, "ID", id))
	out, cleanup, err := s.Hosted(t.Context(), owner, body, req, upstream.Client().Do)
	require.NoError(t, err)
	require.Equal(t, "file-hosted", gjson.GetBytes(out, "input.0.content.0.file_id").String())
	require.Equal(t, id, gjson.GetBytes(out, "input.0.content.1.text").String())
	cleanup()
	require.True(t, deleted.Load())
}
