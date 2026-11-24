package provider

import (
	"context"
	"errors"
	"time"
)

// create_record.go constructs validated provider records with normalized
// credentials, quota windows, and scheduling defaults.
// Returned new-provider records are active and schedulable after configuration
// validation and protocol migration. Creation removes imported monitor/session observations
// and fingerprint seeds before generating any required account seed. Credentials
// can be mutated during normalization, so failed construction can leave supplied
// maps changed even though no provider is returned or persisted.
//
// Quota reset configuration is validated before dates and fixed-window usage are
// reconciled. Expiration seconds become a new time value, while accepted rate
// multiplier and load-factor pointers remain borrowed from the input. Defaults
// and comparisons differ: expiration pauses default on, negative multipliers
// fail, and nonpositive load factors remain unset. Administrative persistence and
// group binding occur after this constructor returns its validated record.

// CreationOptions supplies time and fingerprint dependencies used to normalize
// provider configuration before administrative creation or duplication.
type CreationOptions struct {
	Now                   func() time.Time
	LoadLocation          func(string) (*time.Location, error)
	NewSeed               func() string
	ReadOpenAIOAuthModels OpenAIOAuthModelPolicyReader
}

func BuildProviderForCreate(ctx context.Context, input *CreateProviderInput, providerExtra map[string]any, options CreationOptions) (*Record, error) {
	// 受管会话状态由系统维护，废弃字段不得通过通用提供商接口写入。
	DiscardDeprecatedProviderExtra(providerExtra)
	if err := NormalizeUpstreamUsageExtra(providerExtra); err != nil {
		return nil, err
	}
	delete(providerExtra, OllamaCloudUsageSessionExtraKey)
	delete(providerExtra, OllamaCloudUsageAutoRefreshExtraKey)
	delete(providerExtra, OllamaCloudUsageSnapshotExtraKey)
	delete(providerExtra, UsageMonitorSnapshotExtraKey)
	// Fingerprint preparation strips caller-supplied seeds and creates a seed only
	// for modes requiring one, so its value comes from the creation factory rather
	// than an imported seed entry.
	providerExtra = PrepareCodexFingerprintExtraForCreate(input.Platform, input.Type, providerExtra, options.NewSeed)
	provider := &Record{
		Now: options.Now, LoadLocation: options.LoadLocation,
		Name:        input.Name,
		Notes:       NormalizeProviderNotes(input.Notes),
		Platform:    input.Platform,
		Type:        input.Type,
		Credentials: input.Credentials,
		Extra:       providerExtra,
		ProxyID:     input.ProxyID,
		Concurrency: NormalizeProviderConcurrency(input.Platform, input.Type, input.Concurrency),
		Priority:    input.Priority,
		Status:      StatusActive,
		Schedulable: true,
	}
	if err := ApplyOpenAICreationModels(ctx, provider, options.ReadOpenAIOAuthModels); err != nil {
		return nil, err
	}
	if err := NormalizeTextEndpointCredentials(provider, true); err != nil {
		return nil, err
	}
	if err := NormalizeOpenAIAPIKeyConfiguration(provider); err != nil {
		return nil, err
	}
	if err := NormalizeProviderProtocols(provider); err != nil {
		return nil, err
	}
	// Validate reset mode, time, and zone before calculating dates or resetting
	// fixed-window usage, so rejected configuration cannot publish derived quota values.
	if provider.Extra != nil {
		if err := ValidateQuotaResetConfig(provider.Extra, options.LoadLocation); err != nil {
			return nil, err
		}
		ComputeQuotaResetAt(provider.Extra, options.Now(), options.LoadLocation)
		NormalizeFixedQuotaWindows(provider.Extra, options.Now(), options.LoadLocation)
	}
	if input.ExpiresAt != nil && *input.ExpiresAt > 0 {
		// Positive Unix seconds become a separate expiration time value.
		expiresAt := time.Unix(*input.ExpiresAt, 0)
		provider.ExpiresAt = &expiresAt
	}
	if input.AutoPauseOnExpired != nil {
		provider.AutoPauseOnExpired = *input.AutoPauseOnExpired
	} else {
		provider.AutoPauseOnExpired = true
	}
	if input.RateMultiplier != nil {
		// Zero multipliers are accepted; negative values reject construction.
		if *input.RateMultiplier < 0 {
			return nil, errors.New("rate_multiplier must be >= 0")
		}
		provider.RateMultiplier = input.RateMultiplier
	}
	if input.LoadFactor != nil && *input.LoadFactor > 0 {
		// Reject load denominators above ten thousand before retaining their pointer.
		if *input.LoadFactor > 10000 {
			return nil, errors.New("load_factor must be <= 10000")
		}
		provider.LoadFactor = input.LoadFactor
	}
	if err := ValidateGeminiThirdPartyBaseURL(provider); err != nil {
		return nil, err
	}
	if _, err := BalanceAlertConfiguration(provider); err != nil {
		return nil, err
	}
	return provider, nil
}
