package app

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
	"github.com/TokenFlux/TokenRouter/internal/server/middleware"
)

// newGatewayAuthorization 为网关认证绑定共享的 Key 和订阅实例。
func newGatewayAuthorization(keys *apikey.APIKeyService, subscriptions *billing.SubscriptionService, cfg *config.Config, google bool, activities ...*identity.APIActivityTracker) gin.HandlerFunc {
	options := gatewayhttp.APIKeyAuthorizationOptions{
		Authentication: keyhttp.AuthenticationOptions{
			Google: google, Context: func(c *gin.Context) context.Context { return c.Request.Context() },
			ClientIP: func(c *gin.Context) string {
				return clientip.GetSecurityClientIP(c, cfg.TrustForwardedIPForAPIKeyACL())
			},
			AbuseClientKey: middleware.InvalidAuthClientKey, NonConsuming: func(c *gin.Context) bool {
				return gatewayhttp.IsAPIKeyNonConsumingRequest(c.Request.Method, c.Request.URL.Path)
			},
			Rejected: func(c *gin.Context, reason string) {
				middleware.MarkIngressRejected(c, middleware.IngressRejectReason(reason))
			},
			BusinessLimited: func(c *gin.Context, reason string) {
				gatewayhttp.MarkOpsClientBusinessLimited(c, reason)
			},
			Loaded: func(c *gin.Context, key *apikey.APIKey) {
				// Save a diagnostic key view when authentication supplies loaded data,
				// even if group or funding admission rejects this request later.
				keyhttp.SetOpsFallbackAPIKey(c, apikey.CopyAPIKey(key))
			},
		},
		BindLegacyKey: func(c *gin.Context, key *apikey.APIKey) {
			// After funding admission, populate the Gin key expected by keyhttp
			// readers and bind its group for typed request consumers.
			legacy := apikey.CopyAPIKey(key)
			c.Set(string(keyhttp.ContextKeyAPIKey), legacy)
			bindLegacyAuthorizationGroup(c, legacy.Group)
		},
	}
	if len(activities) > 0 && activities[0] != nil {
		options.Activity = activities[0].Track
	}
	var reader gatewayhttp.AuthorizationSubscriptions
	if subscriptions != nil {
		reader = subscriptions
	}
	nativeKeys := keys
	if google {
		return gatewayhttp.NewGoogleAPIKeyAuthorization(nativeKeys, reader, options)
	}
	return gatewayhttp.NewAPIKeyAuthorization(nativeKeys, reader, options)
}

// provideAPIKeyAuth 构造共享的 Key 认证中间件，并在适配回调中转换数据。
func provideAPIKeyAuth(keys *apikey.APIKeyService, subscriptions *billing.SubscriptionService, cfg *config.Config, activity *identity.APIActivityTracker) keyhttp.APIKeyAuthMiddleware {
	return keyhttp.APIKeyAuthMiddleware(newGatewayAuthorization(keys, subscriptions, cfg, false, activity))
}

// bindLegacyAuthorizationGroup makes a hydrated authorization group available
// to typed request consumers. Nil groups, nonpositive IDs, missing hydration,
// or empty status text leave the request untouched.
//
// A request may already carry the hydrated group selected by an earlier
// authorization step. Matching IDs retain that existing object, so rebinding
// the legacy key does not replace the request's group data. A different ID or
// invalid current group receives the supplied group through a derived context.
func bindLegacyAuthorizationGroup(c *gin.Context, group *routing.Group) {
	if !routing.IsGroupContextValid(group) {
		return
	}
	// The legacy key supplies its own group clone. Keep the typed context's
	// existing object when compatibility binding brings the same hydrated group ID.
	if current, ok := requeststate.GroupFromContext(c.Request.Context()); ok && current != nil && current.ID == group.ID && routing.IsGroupContextValid(current) {
		return
	}
	c.Request = c.Request.WithContext(requeststate.WithGroup(c.Request.Context(), group))
}
