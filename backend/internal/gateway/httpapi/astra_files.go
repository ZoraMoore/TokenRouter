package httpapi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/video"
)

// astra_files.go receives one temporary MP4 per authenticated multipart upload.
// Files belong to the credential that uploaded them, even when a later model
// prefix selects a different effective group. A credential fingerprint binds
// access to the original key material without retaining the secret in Redis.
//
// Multipart parts arrive in either order. A successful file part stays private
// until the parser confirms the purpose and reaches the final boundary.
// Invalid framing or extra parts trigger deletion. File names never become
// object keys and errors expose neither storage paths nor owner information.

// videoOwner derives stable scope from the team, creator and original key.
// Credential rotation invalidates the association while usage counter updates
// on the same API key leave it intact.
func videoOwner(key *apikey.APIKey) video.Owner {
	var team int64
	if key.TeamID != nil {
		team = *key.TeamID
	}
	return video.Owner{User: key.UserID, Identity: fmt.Sprintf("%d:%d:%d:%x", team, key.UserID, key.ID, sha256.Sum256([]byte(key.Key)))}
}

// videoFileDelete identifies only the single-object DELETE route. Authentication
// remains mandatory even when the original holder has exhausted their spending
// limit and only wants to reclaim storage.
func videoFileDelete(method, path string) bool {
	id, ok := strings.CutPrefix(path, "/v1/files/")
	return method == http.MethodDelete && ok && strings.HasPrefix(id, "file-astra-") && !strings.Contains(id, "/")
}

// videoFailure translates staging failures to OpenAI-compatible errors. Storage
// details stay local and absent objects share a response with unauthorized reads.
func videoFailure(c *gin.Context, err error) {
	status, kind := 503, "server_error"
	switch {
	case errors.Is(err, video.ErrMissing):
		status, kind = 404, "not_found_error"
	case errors.Is(err, video.ErrLarge):
		status, kind = 413, "invalid_request_error"
	case errors.Is(err, video.ErrRemote):
		status, kind = 502, "server_error"
	case errors.Is(err, video.ErrShape):
		status, kind = 400, "invalid_request_error"
	case errors.Is(err, video.ErrInvalid):
		status, kind = 400, "invalid_request_error"
	case errors.Is(err, video.ErrQuota):
		status, kind = 429, "rate_limit_error"
	default:
		err = video.ErrCapacity
	}
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"type": kind, "message": err.Error()}})
}

// astraFile handles uploads and owner deletion after API key authentication.
// Disabling new work leaves deletion available. A composite key has no model
// prefix until inference, so the group check applies at inference time.
func astraFile(c *gin.Context) {
	key, ok := EffectiveAPIKey(c)
	if !ok || key == nil || key.ID <= 0 || key.Key == "" {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	deleting := c.Request.Method == http.MethodDelete
	if !deleting && !video.Enabled() {
		videoFailure(c, video.ErrCapacity)
		return
	}
	store, err := video.Current()
	if err != nil {
		videoFailure(c, err)
		return
	}
	owner := videoOwner(key)
	ctx := c.Request.Context()
	if deleting {
		id := c.Param("file_id")
		if err := store.Delete(ctx, owner, id); err != nil {
			videoFailure(c, err)
			return
		}
		c.JSON(200, gin.H{"id": id, "object": "file", "deleted": true})
		return
	}
	// Bound framing separately from the actual MP4 bytes. The store meters
	// the file stream even when Content-Length is missing or inaccurate.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, video.MaxBytes+(1<<20))
	reader, err := c.Request.MultipartReader()
	if err != nil {
		videoFailure(c, video.ErrInvalid)
		return
	}
	id, size, err := receiveVideo(ctx, reader, store, owner)
	if err != nil {
		videoFailure(c, err)
		return
	}
	c.JSON(200, gin.H{"id": id, "object": "file", "purpose": "user_data", "bytes": size})
}

// receiveVideo validates the complete multipart envelope before returning a
// stored identifier. The file can precede purpose, which means the storage
// operation may complete before the request is known to be valid.
//
// The deferred removal uses an independent context so failure to read the
// final boundary or a duplicate part cannot leave a live object visible.
// The caller never receives an identifier for an invalid envelope.
func receiveVideo(ctx context.Context, r *multipart.Reader, store *video.Store, owner video.Owner) (string, int64, error) {
	var id string
	var size int64
	purpose, accepted := false, false
	defer func() {
		if id != "" && !accepted {
			_ = store.Delete(context.Background(), owner, id)
		}
	}()
	for {
		part, err := r.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", 0, video.ErrInvalid
		}
		switch part.FormName() {
		case "purpose":
			data, err := io.ReadAll(io.LimitReader(part, 10))
			if err != nil || purpose || string(data) != "user_data" || part.FileName() != "" {
				return "", 0, video.ErrInvalid
			}
			purpose = true
		case "file":
			if id != "" || part.FileName() == "" {
				return "", 0, video.ErrInvalid
			}
			id, size, err = store.Upload(ctx, owner, part)
			if err != nil {
				return "", 0, err
			}
		default:
			return "", 0, video.ErrInvalid
		}
	}
	if !purpose || id == "" {
		return "", 0, video.ErrInvalid
	}
	accepted = true
	return id, size, nil
}
