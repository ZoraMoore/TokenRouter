package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// provider_openai_tokens_test.go exercises quota assembly with unavailable dependencies.

// TestOpenAIQuotaWithoutAdmin calls the quota entry points without a provider
// administrator. Both must report a configuration error before dereferencing an
// absent dependency.
func TestOpenAIQuotaWithoutAdmin(t *testing.T) {
	proxies := struct{ egress.ProxyRepository }{}
	service := provideOpenAIQuota(nil, nil, proxies, nil, nil, nil, nil, nil, nil)

	_, err := service.QueryUsage(t.Context(), 42)
	require.Equal(t, "OPENAI_QUOTA_NOT_CONFIGURED", apperror.Reason(err))
	_, err = service.ResetCredit(t.Context(), 42)
	require.Equal(t, "OPENAI_QUOTA_NOT_CONFIGURED", apperror.Reason(err))
}
