package video

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// hosted.go binds an admitted reference to a single provider's Files API.
// Local identifiers have no meaning upstream. Parsing retains the precise
// JSON path of the one permitted reference so replacement cannot affect a
// matching identifier mentioned in user text or in a previous tool result.
//
// The provider receives an ordinary multipart stream assembled from small
// framing buffers and a leased object reader. No video bytes pass through
// the JSON conversion layer. Cleanup uses the same endpoint and transport
// even after the inference request is canceled and cannot select another
// provider to delete the uploaded object.

// File identifiers returned by upstream must occupy exactly one URL path segment.
var (
	remoteID  = regexp.MustCompile(`^file[-_a-zA-Z0-9]{1,200}$`)
	ErrShape  = errors.New("expected one server input_video_reference and one server video_read tool on non-streaming Responses")
	ErrRemote = errors.New("video provider file operation failed")
)

// Reference identifies one server-side file and its location in a Responses message.
type Reference struct {
	ID   string // private staging identifier
	path string // exact file_id path
}

// Parse returns an empty reference for requests without video tools or parts.
// A tool without its matching file is invalid. Multiple references, mixed
// tools and client execution would require independent lifetime and billing
// rules, so they are rejected together before provider selection.
func Parse(body []byte) (Reference, error) {
	// Ordinary text can contain large histories. Avoid copying those request
	// bytes into the parser when no video marker or escaped key is present.
	if !bytes.Contains(body, []byte("video_")) && !bytes.Contains(body, []byte(`\u`)) {
		return Reference{}, nil
	}

	root := gjson.ParseBytes(body)
	var ref Reference
	count := 0
	root.Get("input").ForEach(func(i, item gjson.Result) bool {
		if item.Get("type").String() == "input_video_reference" {
			count += 2
		}
		item.Get("content").ForEach(func(j, part gjson.Result) bool {
			if part.Get("type").String() != "input_video_reference" {
				return true
			}
			count++
			if part.Get("execution").String() == "server" && item.Get("role").String() == "user" && len(part.Map()) == 3 {
				ref = Reference{ID: part.Get("file_id").String(), path: fmt.Sprintf("input.%d.content.%d.file_id", i.Int(), j.Int())}
			}
			return true
		})
		return true
	})
	tools := root.Get("tools")
	tool := tools.Get(`#(type=="video_read")`)
	if count == 0 && !tool.Exists() {
		return Reference{}, nil
	}
	if count != 1 || ref.ID == "" || !tools.IsArray() || len(tools.Array()) != 1 || tool.Get("execution").String() != "server" || root.Get("stream").Bool() || root.Get("background").Bool() {
		return Reference{}, ErrShape
	}
	if !validID.MatchString(ref.ID) {
		return Reference{}, ErrMissing
	}
	return ref, nil
}

// Hosted resolves the local reference, uploads it under a selected account,
// and returns replacement bytes and a mandatory cleanup function. Callers
// preserve the concrete transport and credential until cleanup returns.
//
// If replacement fails after upload, cleanup runs here. Once replacement
// succeeds, the caller defers cleanup across the complete Responses exchange
// and prevents further provider switches. The leased reader is released as
// soon as the Files exchange finishes.
func (s *Store) Hosted(ctx context.Context, owner Owner, body []byte, target *http.Request, send func(*http.Request) (*http.Response, error)) ([]byte, func(), error) {
	ref, err := Parse(body)
	if err != nil || ref.ID == "" || target == nil || target.URL == nil {
		return nil, nil, ErrShape
	}
	endpoint := *target.URL
	base, ok := strings.CutSuffix(strings.TrimSuffix(endpoint.Path, "/"), "/responses")
	if !ok {
		return nil, nil, ErrRemote
	}
	endpoint.Path = base + "/files"
	endpoint.RawPath = ""
	endpoint.RawQuery = ""
	var remote string
	err = s.Read(ctx, owner, ref.ID, func(readCtx context.Context, r io.Reader, size int64) error {
		var framing bytes.Buffer
		writer := multipart.NewWriter(&framing)
		if err := writer.WriteField("purpose", "user_data"); err != nil {
			return err
		}
		if _, err := writer.CreateFormFile("file", "video.mp4"); err != nil {
			return err
		}
		split := framing.Len()
		if err := writer.Close(); err != nil {
			return err
		}
		// Join the actual object between multipart headers and the closing
		// boundary. The exact length avoids buffering by chunk-intolerant relays.
		data := framing.Bytes()
		stream := io.MultiReader(bytes.NewReader(data[:split]), r, bytes.NewReader(data[split:]))
		req, err := http.NewRequestWithContext(readCtx, http.MethodPost, endpoint.String(), stream)
		if err != nil {
			return ErrRemote
		}
		req.ContentLength = int64(len(data)) + size
		req.Header = target.Header.Clone()
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Del("Content-Encoding")
		req.Header.Del("Content-Length")
		req.Header.Set("Accept", "application/json")
		resp, err := send(req)
		if err != nil {
			return ErrRemote
		}
		defer func() { _ = resp.Body.Close() }()
		payload, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil || resp.StatusCode/100 != 2 || !gjson.ValidBytes(payload) {
			return ErrRemote
		}
		remote = gjson.GetBytes(payload, "id").String()
		if !remoteID.MatchString(remote) {
			return ErrRemote
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		// A failed inference still owns its remote copy. Use a bounded independent
		// context and retry idempotent deletion on the same provider only.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for range 3 {
			req, err := http.NewRequestWithContext(cleanupCtx, http.MethodDelete, endpoint.String()+"/"+remote, nil)
			if err != nil {
				break
			}
			req.Header = target.Header.Clone()
			req.Header.Del("Content-Length")
			req.Header.Del("Content-Encoding")
			resp, err := send(req)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode/100 == 2 || resp.StatusCode == 404 {
					return
				}
			}
		}
		// A transport timeout can exhaust the deletion context. Keep the
		// marker write independent so the timed-out object can still be reconciled.
		markerCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = s.db.SAdd(markerCtx, prefix+"pending-remote:"+target.URL.Hostname(), remote).Err()
	}
	out, err := sjson.SetBytes(body, ref.path, remote)
	if err != nil {
		cleanup()
		return nil, nil, ErrShape
	}
	return out, cleanup, nil
}
