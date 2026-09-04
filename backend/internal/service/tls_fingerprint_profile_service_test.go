package service

import (
	"context"
	"testing"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/model"
	"github.com/stretchr/testify/require"
)

func TestTLSFingerprintProfileService_ResolveTLSProfileOpenAI(t *testing.T) {
	svc := &TLSFingerprintProfileService{}

	openAIOAuth := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
	require.NotNil(t, svc.ResolveTLSProfile(openAIOAuth), "OpenAI OAuth 开启后应返回内置默认 profile")

	openAIAPIKey := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
	require.Nil(t, svc.ResolveTLSProfile(openAIAPIKey), "OpenAI API Key 不应启用 TLS 指纹伪装")
}

func TestTLSFingerprintProfileService_ResolveTLSProfileQoderCosy(t *testing.T) {
	svc := &TLSFingerprintProfileService{}

	qoderCosy := &Account{
		Platform: PlatformQoder,
		Type:     AccountTypeCosy,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
	require.NotNil(t, svc.ResolveTLSProfile(qoderCosy), "Qoder COSY 开启后应返回内置默认 profile")

	qoderOtherType := &Account{
		Platform: PlatformQoder,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"enable_tls_fingerprint": true},
	}
	require.Nil(t, svc.ResolveTLSProfile(qoderOtherType), "非 COSY Qoder 账号不应启用 TLS 指纹伪装")
}

func TestOpenAIGatewayService_ResolveTLSProfileRouterFallback(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": int64(10),
		},
	}
	profileSvc := &TLSFingerprintProfileService{
		localCache: map[int64]*model.TLSFingerprintProfile{
			10: verifiedTLSFingerprintProfile(10, "fixed"),
			20: verifiedTLSFingerprintProfile(20, "router"),
		},
	}
	svc := &OpenAIGatewayService{tlsFPProfileService: profileSvc}

	// 路由器命中优先使用规则目标模板。
	routerProfile := svc.resolveOpenAITLSProfile(account, TLSFingerprintRouterMatchResult{
		Matched:                 true,
		TLSFingerprintProfileID: 20,
	})
	require.NotNil(t, routerProfile)
	require.Equal(t, "router", routerProfile.Name)

	// 规则目标模板不可用时安全回退账号固定模板。
	fallbackProfile := svc.resolveOpenAITLSProfile(account, TLSFingerprintRouterMatchResult{
		Matched:                 true,
		TLSFingerprintProfileID: 404,
	})
	require.NotNil(t, fallbackProfile)
	require.Equal(t, "fixed", fallbackProfile.Name)
}

func TestTLSFingerprintProfileServiceRejectsUnverifiedCustomProfiles(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": int64(10),
		},
	}
	svc := &TLSFingerprintProfileService{localCache: map[int64]*model.TLSFingerprintProfile{
		10: {ID: 10, Name: "draft"},
	}}
	require.Nil(t, svc.GetProfileByID(10))
	require.Nil(t, svc.ResolveTLSProfile(account), "未验证模板不得静默进入出站链路")
	require.Nil(t, svc.getRandomProfile(), "随机模板池不得包含未验证模板")
}

func TestTLSFingerprintProfileServiceRejectsProfileValidatedForDifferentTarget(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeOAuth,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": int64(10),
		},
	}
	profile := verifiedTLSFingerprintProfile(10, "api-only")
	profile.Verification.CaptureTarget = "api.openai.com"
	profile.Verification.ValidatedTargets[0].Host = "api.openai.com"
	svc := &TLSFingerprintProfileService{localCache: map[int64]*model.TLSFingerprintProfile{10: profile}}
	require.Nil(t, svc.ResolveTLSProfile(account), "ChatGPT OAuth 不得使用仅在 api.openai.com 验证的模板")
}

func TestTLSFingerprintProfileServiceListBindableFiltersTarget(t *testing.T) {
	chatgpt := verifiedTLSFingerprintProfile(10, "chatgpt")
	api := verifiedTLSFingerprintProfile(20, "api")
	api.Verification.CaptureTarget = "api.openai.com"
	api.Verification.ValidatedTargets[0].Host = "api.openai.com"
	draft := &model.TLSFingerprintProfile{ID: 30, Name: "draft"}
	svc := &TLSFingerprintProfileService{repo: &tlsFingerprintProfileRepositoryStub{
		profiles: []*model.TLSFingerprintProfile{chatgpt, api, draft},
	}}

	profiles, err := svc.ListBindable(context.Background(), "chatgpt.com")
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	require.Equal(t, int64(10), profiles[0].ID)
}

func TestTLSFingerprintProfileServiceUpdatePreservesOrInvalidatesVerification(t *testing.T) {
	existing := verifiedTLSFingerprintProfile(10, "before")
	existing.CipherSuites = []uint16{0x1301}
	existing.Verification.FingerprintSHA256 = existing.FingerprintSHA256()
	repo := &tlsFingerprintProfileRepositoryStub{profiles: []*model.TLSFingerprintProfile{existing}}
	svc := &TLSFingerprintProfileService{repo: repo}

	renameOnly := *existing
	renameOnly.Name = "after"
	renameOnly.Verification = model.TLSFingerprintProfileVerification{}
	updated, err := svc.Update(context.Background(), &renameOnly)
	require.NoError(t, err)
	require.Equal(t, model.TLSFingerprintProfileValidationVerified, updated.Verification.ValidationStatus)

	changed := *existing
	changed.CipherSuites = []uint16{0x1301, 0x1302}
	changed.Verification = existing.Verification
	updated, err = svc.Update(context.Background(), &changed)
	require.NoError(t, err)
	require.Equal(t, model.TLSFingerprintProfileValidationStale, updated.Verification.ValidationStatus)
	require.False(t, updated.IsOutboundReady())
}

func TestTLSFingerprintProfileServiceSetApprovalControlsRuntimeAndRandomPool(t *testing.T) {
	profile := verifiedTLSFingerprintProfile(10, "automatic")
	profile.Verification.SourceKind = model.TLSFingerprintProfileSourceAuthenticatedIngress
	profile.Verification.ClientKind = "codex"
	profile.Verification.ClientVersion = "0.200.1"
	profile.Verification.ObservedHost = "api.scienceedu.me"
	profile.Verification.IndependentConnections = 3
	profile.Verification.ApprovedForUse = false
	profile.Verification.RandomPoolEligible = false
	repo := &tlsFingerprintProfileRepositoryStub{profiles: []*model.TLSFingerprintProfile{profile}}
	svc := &TLSFingerprintProfileService{repo: repo, localCache: map[int64]*model.TLSFingerprintProfile{10: profile}}

	updated, err := svc.SetApproval(context.Background(), 10, true, false)
	require.NoError(t, err)
	require.True(t, updated.Verification.ApprovedForUse)
	require.False(t, updated.Verification.RandomPoolEligible)
	require.True(t, updated.IsOutboundReadyForTarget("chatgpt.com"))
	require.Nil(t, svc.getRandomProfile("chatgpt.com"))

	_, err = svc.SetApproval(context.Background(), 10, false, true)
	require.ErrorContains(t, err, "requires approval")
}

func verifiedTLSFingerprintProfile(id int64, name string) *model.TLSFingerprintProfile {
	now := time.Now()
	profile := &model.TLSFingerprintProfile{ID: id, Name: name}
	profile.Verification = model.TLSFingerprintProfileVerification{
		SourceKind:         model.TLSFingerprintProfileSourceControlledConnect,
		CaptureTarget:      "chatgpt.com",
		ValidationStatus:   model.TLSFingerprintProfileValidationVerified,
		ValidatorVersion:   model.TLSFingerprintProfileValidatorVersion,
		ObservedJA3Hash:    "same",
		ReplayedJA3Hash:    "same",
		ApprovedForUse:     true,
		RandomPoolEligible: true,
		ValidatedAt:        &now,
		ValidatedTargets: []model.TLSFingerprintTargetValidation{{
			Host:        "chatgpt.com",
			Success:     true,
			ValidatedAt: now,
		}},
	}
	profile.Verification.FingerprintSHA256 = profile.FingerprintSHA256()
	return profile
}

type tlsFingerprintProfileRepositoryStub struct {
	profiles []*model.TLSFingerprintProfile
}

func (s *tlsFingerprintProfileRepositoryStub) List(context.Context) ([]*model.TLSFingerprintProfile, error) {
	return s.profiles, nil
}

func (s *tlsFingerprintProfileRepositoryStub) GetByID(_ context.Context, id int64) (*model.TLSFingerprintProfile, error) {
	for _, profile := range s.profiles {
		if profile != nil && profile.ID == id {
			return profile, nil
		}
	}
	return nil, nil
}

func (s *tlsFingerprintProfileRepositoryStub) Create(_ context.Context, profile *model.TLSFingerprintProfile) (*model.TLSFingerprintProfile, error) {
	return profile, nil
}

func (s *tlsFingerprintProfileRepositoryStub) Update(_ context.Context, profile *model.TLSFingerprintProfile) (*model.TLSFingerprintProfile, error) {
	return profile, nil
}

func (s *tlsFingerprintProfileRepositoryStub) Delete(context.Context, int64) error {
	return nil
}
