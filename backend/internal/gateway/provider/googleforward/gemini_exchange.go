package googleforward

import (
	"context"
	"net/http"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/ops"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	gemininative "github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
)

// gemini_exchange.go binds retry policy and native Google error presentation
// for native Gemini exchanges. Provider policy, status retry checks, and
// default health observation stay bound to the selected attempt while external
// relays delegate retry budgets to the outer gateway loop.

// geminiExchangeOptions binds retry, policy, health, and diagnostic callbacks
// for one native Gemini provider attempt. Missing-project build errors present
// HTTP 400 Google errors, while external relays return failover signals on
// final transport exhaustion. Generation requests with admission state return
// rate limits to outer selection and share active retry waiting with that
// allowance. Fixed token counts retain local fallback under the same waiting
// allowance, while count loops that can migrate return throttled accounts.
func (s *Gemini) geminiExchangeOptions(ctx context.Context, c *attempt, provider *gatewayprovider.ExecutionProvider, model string, fixedCount bool) gemininative.ExchangeOptions {
	requestRetryBudget := scheduler.HasAdmissionBudget(ctx)
	options := gemininative.ExchangeOptions{
		ProviderID:   provider.Record.ID,
		ProviderName: provider.Record.Name,
		Platform:     provider.Record.Platform,
		MaxRetries:   geminiMaxRetries,
		ReadError:    s.readUpstreamErrorBody,
		Sanitize:     logredact.SanitizeUpstreamQueries,
		Message:      upstream.ExtractErrorMessage,
		CheckPolicy: func(ctx context.Context, resp *http.Response) (bool, *http.Response) {
			return s.checkErrorPolicyInLoop(ctx, provider, resp, model)
		},
		ShouldRetry: func(code int) bool {
			// Migratable HTTP attempts return rate limits directly to selection. Fixed
			// counts retain local estimation when their bounded waiting allowance ends.
			if requestRetryBudget && !fixedCount && code == http.StatusTooManyRequests {
				return false
			}
			return s.shouldRetryGeminiUpstreamError(provider, code)
		},
		OnStatus: func(ctx context.Context, status int, header http.Header, body []byte) {
			s.observeHealth(ctx, provider, status, header, body)
		},
		Observe: func(value gemininative.ExchangeNotice) {
			c.Observe(ops.OpsUpstreamErrorEvent{
				Platform:           value.Platform,
				ProviderID:         value.ProviderID,
				ProviderName:       value.ProviderName,
				UpstreamStatusCode: value.UpstreamStatusCode,
				UpstreamRequestID:  value.UpstreamRequestID,
				Kind:               value.Kind,
				Message:            value.Message,
				Detail:             value.Detail,
			})
		},
		SetError: func(code int, message, detail string) { c.SetError(code, message, detail) },
		Detail:   s.upstreamErrorDetail,
	}
	// Retry waits consume any remaining admission allowance. Without one, the
	// wait uses the request's cancellation signal and the ordinary backoff timer.
	options.Wait = failover.SleepWithContext
	if usesExternalGeminiRetry(provider) {
		// The outer gateway owns a relay's ordinary attempts and retry budget,
		// including third-party Gemini API Keys.
		options.ExternalRetry = true
	}
	options.BuildError = func(err error) error {
		status := http.StatusBadGateway
		if strings.Contains(err.Error(), "missing project_id") {
			status = http.StatusBadRequest
		}
		return c.GoogleError(status, err.Error())
	}
	options.FinalError = func(message string) error {
		// A relay's final transport failure becomes a failover signal so the
		// outer gateway can choose another provider under its retry budget.
		if usesExternalGeminiRetry(provider) {
			return &forwardcore.UpstreamFailoverError{
				Platform:                provider.Record.Platform,
				StatusCode:              http.StatusBadGateway,
				RetryableOnSameProvider: provider.View().IsPoolMode() && provider.View().IsPoolModeRetryableStatus(http.StatusBadGateway),
			}
		}
		return c.GoogleError(http.StatusBadGateway, message)
	}
	return options
}
