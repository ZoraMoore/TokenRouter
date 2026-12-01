package httpapi

import (
	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
)

// routes_settings.go registers administrator routes for provider cooldown,
// stream-timeout, and OpenAI OAuth model policies. The routes inherit the
// authentication and auditing of the settings group. GET displays effective
// policies and PUT delegates validation and storage to the same HTTP handlers
// used by the settings page.

// ProviderSettingsEndpoints supplies paired read and update handlers for
// provider health and OpenAI OAuth model policies.
type ProviderSettingsEndpoints interface {
	// GetOpenAIOAuthModelWhitelist reads the configured OAuth model policy for
	// OpenAI OAuth providers. Before the first save, the response shows the
	// default model suggestions and marks them as unconfigured.
	GetOpenAIOAuthModelWhitelist(*gin.Context)
	// UpdateOpenAIOAuthModelWhitelist validates and replaces the model list
	// used for OpenAI OAuth providers across the site. The response contains
	// the effective list saved by the runtime settings service.
	UpdateOpenAIOAuthModelWhitelist(*gin.Context)
	GetStreamTimeoutSettings(*gin.Context)
	// UpdateStreamTimeoutSettings binds the timeout policy and validates it before
	// storage. The implementation then rereads effective settings; readback
	// failure can return an error after the stored update completes.
	UpdateStreamTimeoutSettings(*gin.Context)
	// GetOverloadCooldownSettings returns effective overload avoidance enablement
	// and its minute duration. The implementation obtains defaults through runtime
	// settings and maps read failures before sending the policy response.
	GetOverloadCooldownSettings(*gin.Context)
	// UpdateOverloadCooldownSettings binds overload enablement and minute duration
	// and requests validation and persistence. The implementation rereads
	// effective settings for its response, with a later read failure leaving
	// storage completed.
	UpdateOverloadCooldownSettings(*gin.Context)
	// GetOpenAI403CooldownSettings returns effective forbidden-response avoidance
	// and escalation thresholds. The implementation selects defaults through
	// runtime settings and maps read failures before sending the administrator
	// policy response.
	GetOpenAI403CooldownSettings(*gin.Context)
	// UpdateOpenAI403CooldownSettings binds cooldown and optional threshold
	// controls before validation and persistence. Omitted threshold pointers
	// choose compatibility defaults, and the implementation rereads effective
	// settings after its completed write.
	UpdateOpenAI403CooldownSettings(*gin.Context)
	// GetRateLimit429CooldownSettings returns effective default 429 avoidance
	// enablement and its second duration. Runtime settings owns default selection,
	// and the implementation maps read failures before policy response encoding.
	GetRateLimit429CooldownSettings(*gin.Context)
	// UpdateRateLimit429CooldownSettings binds default 429 avoidance controls and
	// saves them through validation. The implementation then reads the effective
	// stored policy, so readback errors occur after the update can complete.
	UpdateRateLimit429CooldownSettings(*gin.Context)
	// GetOpenAIImagesOAuthUnavailableCooldownSettings returns the effective OAuth
	// image-unavailability cooldown in minutes. The implementation selects runtime
	// defaults and maps read failures before sending the dedicated duration
	// response shape.
	GetOpenAIImagesOAuthUnavailableCooldownSettings(*gin.Context)
	// UpdateOpenAIImagesOAuthUnavailableCooldownSettings binds a minute duration
	// and saves it through runtime validation. The implementation returns the
	// validated settings object directly, while rejected input and writes map to
	// administrator errors.
	UpdateOpenAIImagesOAuthUnavailableCooldownSettings(*gin.Context)
}

// RegisterProviderSettingsRoutes mounts provider health and model policy
// reads and updates on the settings group. The caller installs authentication
// and auditing first and keeps the handlers available for mounted requests.
func RegisterProviderSettingsRoutes(adminSettings *gin.RouterGroup, endpoint ProviderSettingsEndpoints) {
	adminapi.Register(adminSettings, ManagementOperations["settings.stream_timeout.list"], endpoint.GetStreamTimeoutSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.stream_timeout.update"], endpoint.UpdateStreamTimeoutSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.overload_cooldown.list"], endpoint.GetOverloadCooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.overload_cooldown.update"], endpoint.UpdateOverloadCooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.openai_403_cooldown.list"], endpoint.GetOpenAI403CooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.openai_403_cooldown.update"], endpoint.UpdateOpenAI403CooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.rate_limit_429_cooldown.list"], endpoint.GetRateLimit429CooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.rate_limit_429_cooldown.update"], endpoint.UpdateRateLimit429CooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.openai_images_oauth_unavailable_cooldown.list"], endpoint.GetOpenAIImagesOAuthUnavailableCooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.openai_images_oauth_unavailable_cooldown.update"], endpoint.UpdateOpenAIImagesOAuthUnavailableCooldownSettings)
	adminapi.Register(adminSettings, ManagementOperations["settings.openai_oauth_model_whitelist.list"], endpoint.GetOpenAIOAuthModelWhitelist)
	adminapi.Register(adminSettings, ManagementOperations["settings.openai_oauth_model_whitelist.update"], endpoint.UpdateOpenAIOAuthModelWhitelist)
}
