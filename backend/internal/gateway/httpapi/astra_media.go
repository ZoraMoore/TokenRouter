package httpapi

import (
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// astra_media.go validates Astra media before admission and provider selection.
// Request codecs do not run on every passthrough route. Checking inline bytes
// at the HTTP boundary also protects native forwarding from conflicting sources
// and stops unsupported video shapes before conversion drops a content part.

// admitAstraMedia validates all message content in wire order. Only Astra
// audio requests require permission from the resolved group. A file identifier cannot
// cross providers without ownership and upstream visibility information.
func (h *OpenAITextHandler) admitAstraMedia(c *gin.Context, body []byte, group *routing.Group, model, field string) bool {
	if model != requeststate.AstraModel {
		return true
	}
	remaining := int64(protocol.MaxAudioBytes)
	var invalid error
	gjson.GetBytes(body, field).ForEach(func(_, message gjson.Result) bool {
		message.Get("content").ForEach(func(_, part gjson.Result) bool {
			switch part.Get("type").String() {
			case "input_video_reference":
				if field != "input" {
					invalid = errors.New("video references require Responses")
				}
			case "video_url", "input_video":
				invalid = errors.New("upload MP4 to /v1/files and use Responses input_video_reference")
			case "input_file", "file":
				if strings.HasSuffix(strings.ToLower(part.Get("filename").String()), ".mp4") || strings.HasPrefix(part.Get("file_data").String(), "data:video/mp4") || strings.HasPrefix(part.Get("file_id").String(), "file-astra-") {
					invalid = errors.New("MP4 requires input_video_reference")
				}
			case "input_audio":
				data := part.Get("input_audio.data").String()
				if part.Get("file_id").Exists() || part.Get("file_url").Exists() {
					invalid = errors.New("input_audio requires a single inline source")
					return false
				}
				if field == "messages" {
					format := part.Get("input_audio.format").String()
					if part.Get("audio_url").Exists() || (format != "wav" && format != "mp3") {
						invalid = errors.New("input_audio requires wav or mp3 and no audio_url")
						return false
					}
				} else {
					if part.Get("input_audio").Exists() {
						invalid = errors.New("Responses input_audio requires audio_url only")
						return false
					}
					_, data, invalid = protocol.SplitAudioURL(part.Get("audio_url").String())
					if invalid != nil {
						return false
					}
				}
				var n int64
				n, invalid = protocol.AudioBytes(data, remaining)
				remaining -= n
			}
			return invalid == nil
		})
		return invalid == nil
	})
	if invalid != nil {
		status := 400
		if errors.Is(invalid, protocol.ErrAudioLimit) {
			status = 413
		}
		h.errorResponse(c, status, "invalid_request_error", invalid.Error())
		return false
	}
	if remaining != protocol.MaxAudioBytes {
		if !requeststate.GroupAllowsAstra(group, requeststate.AudioCapability) {
			h.errorResponse(c, 403, "permission_error", "Astra audio is disabled")
			return false
		}
		c.Request = c.Request.WithContext(requeststate.WithAstraCapability(c.Request.Context(), requeststate.AudioCapability))
	}
	return true
}
