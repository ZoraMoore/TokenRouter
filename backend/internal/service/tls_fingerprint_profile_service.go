package service

import (
	"context"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/model"
	"github.com/TokenFlux/TokenRouter/internal/pkg/logger"
	"github.com/TokenFlux/TokenRouter/internal/pkg/tlsfingerprint"
)

const tlsFingerprintProfileForcedRefreshInterval = 30 * time.Second

// TLSFingerprintProfileRepository 定义 TLS 指纹模板的数据访问接口
type TLSFingerprintProfileRepository interface {
	List(ctx context.Context) ([]*model.TLSFingerprintProfile, error)
	GetByID(ctx context.Context, id int64) (*model.TLSFingerprintProfile, error)
	Create(ctx context.Context, profile *model.TLSFingerprintProfile) (*model.TLSFingerprintProfile, error)
	Update(ctx context.Context, profile *model.TLSFingerprintProfile) (*model.TLSFingerprintProfile, error)
	Delete(ctx context.Context, id int64) error
}

// TLSFingerprintProfileCache 定义 TLS 指纹模板的缓存接口
type TLSFingerprintProfileCache interface {
	Get(ctx context.Context) ([]*model.TLSFingerprintProfile, bool)
	Set(ctx context.Context, profiles []*model.TLSFingerprintProfile) error
	Invalidate(ctx context.Context) error
	NotifyUpdate(ctx context.Context) error
	SubscribeUpdates(ctx context.Context, handler func())
}

// TLSFingerprintProfileService TLS 指纹模板管理服务
type TLSFingerprintProfileService struct {
	repo  TLSFingerprintProfileRepository
	cache TLSFingerprintProfileCache

	// 本地 ID→Profile 映射缓存，用于 DoWithTLS 热路径快速查找
	localCache  map[int64]*model.TLSFingerprintProfile
	localMu     sync.RWMutex
	refreshStop chan struct{}
	refreshDone chan struct{}
	stopOnce    sync.Once
}

// NewTLSFingerprintProfileService 创建 TLS 指纹模板服务
func NewTLSFingerprintProfileService(
	repo TLSFingerprintProfileRepository,
	cache TLSFingerprintProfileCache,
) *TLSFingerprintProfileService {
	svc := &TLSFingerprintProfileService{
		repo:        repo,
		cache:       cache,
		localCache:  make(map[int64]*model.TLSFingerprintProfile),
		refreshStop: make(chan struct{}),
		refreshDone: make(chan struct{}),
	}

	ctx := context.Background()
	if err := svc.reloadFromDB(ctx); err != nil {
		logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to load profiles from DB on startup: %v", err)
		if fallbackErr := svc.refreshLocalCache(ctx); fallbackErr != nil {
			logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to load profiles from cache fallback on startup: %v", fallbackErr)
		}
	}

	if cache != nil {
		cache.SubscribeUpdates(ctx, func() {
			if err := svc.refreshLocalCache(context.Background()); err != nil {
				logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to refresh cache on notification: %v", err)
			}
		})
	}
	go svc.runForcedRefresh()

	return svc
}

// Stop 停止缓存订阅，确保 Redis 关闭前订阅协程已经退出。
func (s *TLSFingerprintProfileService) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() {
		if s.refreshStop != nil {
			close(s.refreshStop)
			if s.refreshDone != nil {
				<-s.refreshDone
			}
		}
		if stopper, ok := s.cache.(interface{ StopSubscription() }); ok {
			stopper.StopSubscription()
		}
	})
}

func (s *TLSFingerprintProfileService) runForcedRefresh() {
	defer close(s.refreshDone)
	ticker := time.NewTicker(tlsFingerprintProfileForcedRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.refreshStop:
			return
		case <-ticker.C:
			ctx, cancel := s.newCacheRefreshContext()
			err := s.reloadFromDB(ctx)
			cancel()
			if err != nil {
				// 发布/撤回状态无法确认时只关闭自定义模板，不影响内置 ID=0 模板。
				s.setLocalCache(nil)
				logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Forced DB refresh failed; custom profiles fail closed: %v", err)
			}
		}
	}
}

// --- CRUD ---

// List 获取所有模板
func (s *TLSFingerprintProfileService) List(ctx context.Context) ([]*model.TLSFingerprintProfile, error) {
	return s.repo.List(ctx)
}

// ListBindable 只返回已经通过受控采集、回放和目标握手验证的自定义模板。
func (s *TLSFingerprintProfileService) ListBindable(ctx context.Context, target ...string) ([]*model.TLSFingerprintProfile, error) {
	profiles, err := s.repo.List(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]*model.TLSFingerprintProfile, 0, len(profiles))
	expectedTarget := ""
	if len(target) > 0 {
		expectedTarget = strings.TrimSpace(target[0])
	}
	for _, profile := range profiles {
		ready := profile != nil && profile.IsOutboundReady()
		if ready && expectedTarget != "" {
			ready = profile.IsOutboundReadyForTarget(expectedTarget)
		}
		if ready {
			result = append(result, profile)
		}
	}
	return result, nil
}

// GetByID 根据 ID 获取模板
func (s *TLSFingerprintProfileService) GetByID(ctx context.Context, id int64) (*model.TLSFingerprintProfile, error) {
	return s.repo.GetByID(ctx, id)
}

// Create 创建模板
func (s *TLSFingerprintProfileService) Create(ctx context.Context, profile *model.TLSFingerprintProfile) (*model.TLSFingerprintProfile, error) {
	if profile == nil {
		return nil, &model.ValidationError{Field: "profile", Message: "profile is required"}
	}
	profile.Verification = model.NormalizeTLSFingerprintProfileVerification(profile.Verification, true)
	if err := profile.Validate(); err != nil {
		return nil, err
	}

	created, err := s.repo.Create(ctx, profile)
	if err != nil {
		return nil, err
	}

	refreshCtx, cancel := s.newCacheRefreshContext()
	defer cancel()
	s.invalidateAndNotify(refreshCtx)

	return created, nil
}

// Update 更新模板
func (s *TLSFingerprintProfileService) Update(ctx context.Context, profile *model.TLSFingerprintProfile) (*model.TLSFingerprintProfile, error) {
	if profile == nil {
		return nil, &model.ValidationError{Field: "profile", Message: "profile is required"}
	}
	existing, err := s.repo.GetByID(ctx, profile.ID)
	if err != nil {
		return nil, err
	}
	if existing == nil {
		return nil, &model.ValidationError{Field: "id", Message: "profile not found"}
	}
	if strings.TrimSpace(profile.Verification.SourceKind) == "" && strings.TrimSpace(profile.Verification.ValidationStatus) == "" {
		profile.Verification = existing.Verification
	}
	profile.Verification = model.NormalizeTLSFingerprintProfileVerification(profile.Verification, true)
	if tlsFingerprintProfileFieldsChanged(existing, profile) {
		profile.MarkTLSFieldsChanged()
	}
	if err := profile.Validate(); err != nil {
		return nil, err
	}

	updated, err := s.repo.Update(ctx, profile)
	if err != nil {
		return nil, err
	}

	refreshCtx, cancel := s.newCacheRefreshContext()
	defer cancel()
	s.invalidateAndNotify(refreshCtx)

	return updated, nil
}

// Delete 删除模板
func (s *TLSFingerprintProfileService) Delete(ctx context.Context, id int64) error {
	if err := s.repo.Delete(ctx, id); err != nil {
		return err
	}

	refreshCtx, cancel := s.newCacheRefreshContext()
	defer cancel()
	s.invalidateAndNotify(refreshCtx)

	return nil
}

// SetApproval 由管理员显式发布或撤回已验证模板，并独立控制随机池资格。
func (s *TLSFingerprintProfileService) SetApproval(ctx context.Context, id int64, approved, randomPoolEligible bool) (*model.TLSFingerprintProfile, error) {
	profile, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if profile == nil {
		return nil, &model.ValidationError{Field: "id", Message: "profile not found"}
	}
	if !profile.IsVerified() {
		return nil, &model.ValidationError{Field: "verification", Message: "only a verified profile can be approved"}
	}
	if randomPoolEligible && !approved {
		return nil, &model.ValidationError{Field: "random_pool_eligible", Message: "random pool eligibility requires approval"}
	}
	profile.Verification.ApprovedForUse = approved
	profile.Verification.RandomPoolEligible = approved && randomPoolEligible
	return s.Update(ctx, profile)
}

// --- 热路径：运行时 Profile 查找 ---

// GetProfileByID 根据 ID 从本地缓存获取 Profile（用于 DoWithTLS 热路径）
// 返回 nil 表示未找到或尚未验证；正数模板 ID 不允许静默回退到其它指纹。
func (s *TLSFingerprintProfileService) GetProfileByID(id int64) *tlsfingerprint.Profile {
	s.localMu.RLock()
	p, ok := s.localCache[id]
	s.localMu.RUnlock()

	if ok && p != nil && p.IsOutboundReady() {
		return p.ToTLSProfile()
	}
	return nil
}

func (s *TLSFingerprintProfileService) getProfileByIDForTarget(id int64, target string) *tlsfingerprint.Profile {
	s.localMu.RLock()
	p := s.localCache[id]
	s.localMu.RUnlock()
	if p == nil || !p.IsOutboundReadyForTarget(target) {
		return nil
	}
	return p.ToTLSProfile()
}

// getRandomProfile 从本地缓存中随机选择一个 Profile
func (s *TLSFingerprintProfileService) getRandomProfile(target ...string) *tlsfingerprint.Profile {
	s.localMu.RLock()
	defer s.localMu.RUnlock()

	if len(s.localCache) == 0 {
		return nil
	}

	// 收集所有 profile
	profiles := make([]*model.TLSFingerprintProfile, 0, len(s.localCache))
	expectedTarget := ""
	if len(target) > 0 {
		expectedTarget = strings.TrimSpace(target[0])
	}
	for _, p := range s.localCache {
		// 自动入站模板必须由管理员显式绑定，不能因账号或 Router 选择随机模式而自动生效。
		ready := p != nil && p.Verification.RandomPoolEligible && p.IsOutboundReady()
		if ready && expectedTarget != "" {
			ready = p.IsOutboundReadyForTarget(expectedTarget)
		}
		if ready {
			profiles = append(profiles, p)
		}
	}
	if len(profiles) == 0 {
		return nil
	}

	return profiles[rand.IntN(len(profiles))].ToTLSProfile()
}

// ResolveTLSProfile 根据 Account 的配置解析出运行时 TLS Profile
//
// 逻辑：
//  1. 未启用 TLS 指纹 → 返回 nil（不伪装）
//  2. 启用 + 绑定了 profile_id → 从缓存查找对应 profile
//  3. 启用 + ID=0 → 使用代码内置默认模板；正数模板未验证时拒绝解析
func (s *TLSFingerprintProfileService) ResolveTLSProfile(account *Account) *tlsfingerprint.Profile {
	if account == nil || !account.IsTLSFingerprintEnabled() {
		return nil
	}
	return s.ResolveTLSProfileByID(account, account.GetTLSFingerprintProfileID())
}

// ResolveTLSProfileByID 根据指定 profile ID 解析运行时 TLS Profile。
// 调用方仍需传入账号，用于校验 TLS 指纹能力和启用开关。
func (s *TLSFingerprintProfileService) ResolveTLSProfileByID(account *Account, id int64) *tlsfingerprint.Profile {
	if account == nil || !account.IsTLSFingerprintEnabled() {
		return nil
	}
	if id > 0 {
		if p := s.getProfileByIDForTarget(id, tlsFingerprintProfileTargetForAccount(account)); p != nil {
			return p
		}
		return nil
	}
	if id == -1 {
		// 随机选择一个 profile
		if p := s.getRandomProfile(tlsFingerprintProfileTargetForAccount(account)); p != nil {
			return p
		}
		return nil
	}
	// 仅显式 ID=0 使用内置默认模板。
	return &tlsfingerprint.Profile{Name: "Built-in Default (Node.js 24.x)"}
}

// ResolveRoutableTLSProfileByID 解析 TLS 路由器规则指向的 Profile。
// 与账号固定模板不同，正数 ID 不存在时返回 ok=false，让调用方回退账号固定模板。
func (s *TLSFingerprintProfileService) ResolveRoutableTLSProfileByID(account *Account, id int64) (*tlsfingerprint.Profile, bool) {
	if account == nil || !account.IsTLSFingerprintEnabled() {
		return nil, false
	}
	if id > 0 {
		if p := s.getProfileByIDForTarget(id, tlsFingerprintProfileTargetForAccount(account)); p != nil {
			return p, true
		}
		return nil, false
	}
	if id == -1 {
		if p := s.getRandomProfile(tlsFingerprintProfileTargetForAccount(account)); p != nil {
			return p, true
		}
		return nil, false
	}
	// 规则显式选择 0 时使用内置默认指纹，仍属于一次有效路由命中。
	return &tlsfingerprint.Profile{Name: "Built-in Default (Node.js 24.x)"}, true
}

// ResolveTokenTLSProfileByID 解析 ChatGPT OAuth token 请求专用的 TLS 模板。
// 该路径可能发生在账号创建前，因此不依赖账号上的 TLS 开关。
func (s *TLSFingerprintProfileService) ResolveTokenTLSProfileByID(id int64) (*tlsfingerprint.Profile, bool) {
	if s == nil {
		return nil, false
	}
	if id > 0 {
		if p := s.getProfileByIDForTarget(id, "chatgpt.com"); p != nil {
			return p, true
		}
		return nil, false
	}
	if id == -1 {
		if p := s.getRandomProfile("chatgpt.com"); p != nil {
			return p, true
		}
		return nil, false
	}
	// 0 表示使用内置默认指纹模板。
	return &tlsfingerprint.Profile{Name: "Built-in Default (Node.js 24.x)"}, true
}

func tlsFingerprintProfileTargetForAccount(account *Account) string {
	if account == nil {
		return ""
	}
	if account.Platform == PlatformOpenAI && account.IsOpenAIOAuthLike() {
		return "chatgpt.com"
	}
	// 其它平台或自定义 base URL 尚未接入受控目标验证，正数自定义模板 fail-close。
	return ""
}

// --- 缓存管理 ---

func (s *TLSFingerprintProfileService) refreshLocalCache(ctx context.Context) error {
	if s.cache != nil {
		if profiles, ok := s.cache.Get(ctx); ok {
			s.setLocalCache(profiles)
			return nil
		}
	}
	return s.reloadFromDB(ctx)
}

func (s *TLSFingerprintProfileService) reloadFromDB(ctx context.Context) error {
	profiles, err := s.repo.List(ctx)
	if err != nil {
		return err
	}

	if s.cache != nil {
		if err := s.cache.Set(ctx, profiles); err != nil {
			logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to set cache: %v", err)
		}
	}

	s.setLocalCache(profiles)
	return nil
}

func (s *TLSFingerprintProfileService) setLocalCache(profiles []*model.TLSFingerprintProfile) {
	m := make(map[int64]*model.TLSFingerprintProfile, len(profiles))
	for _, p := range profiles {
		m[p.ID] = p
	}

	s.localMu.Lock()
	s.localCache = m
	s.localMu.Unlock()
}

func (s *TLSFingerprintProfileService) newCacheRefreshContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 3*time.Second)
}

func (s *TLSFingerprintProfileService) invalidateAndNotify(ctx context.Context) {
	if s.cache != nil {
		if err := s.cache.Invalidate(ctx); err != nil {
			logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to invalidate cache: %v", err)
		}
	}

	if err := s.reloadFromDB(ctx); err != nil {
		logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to refresh local cache: %v", err)
		s.localMu.Lock()
		s.localCache = make(map[int64]*model.TLSFingerprintProfile)
		s.localMu.Unlock()
	}

	if s.cache != nil {
		if err := s.cache.NotifyUpdate(ctx); err != nil {
			logger.LegacyPrintf("service.tls_fp_profile", "[TLSFPProfileService] Failed to notify cache update: %v", err)
		}
	}
}

func tlsFingerprintProfileFieldsChanged(a, b *model.TLSFingerprintProfile) bool {
	if a == nil || b == nil {
		return true
	}
	return a.EnableGREASE != b.EnableGREASE ||
		!slices.Equal(a.CipherSuites, b.CipherSuites) ||
		!slices.Equal(a.Curves, b.Curves) ||
		!slices.Equal(a.PointFormats, b.PointFormats) ||
		!slices.Equal(a.SignatureAlgorithms, b.SignatureAlgorithms) ||
		!slices.Equal(a.SignatureAlgorithmsCert, b.SignatureAlgorithmsCert) ||
		!slices.Equal(a.ALPNProtocols, b.ALPNProtocols) ||
		!slices.Equal(a.SupportedVersions, b.SupportedVersions) ||
		!slices.Equal(a.KeyShareGroups, b.KeyShareGroups) ||
		!slices.Equal(a.PSKModes, b.PSKModes) ||
		!slices.Equal(a.Extensions, b.Extensions)
}
