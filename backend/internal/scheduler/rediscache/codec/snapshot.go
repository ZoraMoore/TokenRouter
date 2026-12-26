package codec

import (
	"fmt"
	"time"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// snapshot.go converts provider records between the scheduler's snapshot
// interface and Redis payloads. Full records and selection metadata travel
// separately, allowing the scheduler to evaluate candidates without fetching
// every credential-bearing field.
//
// Model policy readers belong to the running process. The decoder reconnects a
// provider to this instance's OAuth model whitelist after reading its data,
// keeping executable callbacks out of the cache. The wrapped record therefore
// supplies serialized account state and consults current policy when a later
// operation needs to evaluate an OAuth model.

// ProviderCodec 在读取调度快照时为账号绑定当前实例的模型规则。
type ProviderCodec struct {
	OpenAIOAuthModelWhitelist providercore.OpenAIOAuthModelPolicyReader
}

// Encode returns full and metadata JSON for a record wrapped by WrapRecord.
// Unsupported snapshot implementations and nil records return errors; the
// caller keeps the wrapped data stable until encoding finishes.
func (ProviderCodec) Encode(value scheduler.SnapshotProvider) ([]byte, []byte, error) {
	v, err := RecordValue(value)
	if err != nil {
		return nil, nil, err
	}
	if v == nil {
		return nil, nil, fmt.Errorf("nil scheduler provider")
	}
	return marshalSchedulerCacheProvider(*v)
}

func (c ProviderCodec) Decode(raw any) (scheduler.SnapshotProvider, error) {
	v, err := decodeCachedProvider(raw)
	if err == nil && v != nil {
		v.OpenAIOAuthModelWhitelist = c.OpenAIOAuthModelWhitelist
	}
	return WrapRecord(v), err
}

// LastUsedAt returns the wrapped record's shared last-used pointer for
// comparison with the Redis side key. Nil snapshots produce nil, while
// unsupported snapshot implementations return an error.
func (ProviderCodec) LastUsedAt(value scheduler.SnapshotProvider) (*time.Time, error) {
	v, err := RecordValue(value)
	if err != nil || v == nil {
		return nil, err
	}
	return v.LastUsedAt, nil
}

// SetLastUsedAt installs at directly on the wrapped record for a newer Redis
// side-key observation. Nil snapshots are ignored, and callers treat the
// installed time pointer as shared.
func (ProviderCodec) SetLastUsedAt(value scheduler.SnapshotProvider, at *time.Time) error {
	v, err := RecordValue(value)
	if err != nil {
		return err
	}
	if v != nil {
		v.LastUsedAt = at
	}
	return nil
}

// Metadata builds the provider data used for candidate filtering before full
// hydration. New outer maps and membership slices hold retained values;
// nested mutable values and scalar pointers remain shared with the input.
func (ProviderCodec) Metadata(value providercore.Record) providercore.Record {
	return buildSchedulerMetadataProvider(value)
}

// decodeCachedProvider accepts the string and byte-slice forms returned for
// Redis provider JSON. Other input types return an error; decoding then uses
// the complete storage wire representation.
func decodeCachedProvider(val any) (*providercore.Record, error) {
	var payload []byte
	switch raw := val.(type) {
	case string:
		payload = []byte(raw)
	case []byte:
		payload = raw
	default:
		return nil, fmt.Errorf("unexpected provider cache type: %T", val)
	}
	record, err := UnmarshalProviderRecord(payload)
	return record, err
}

// marshalSchedulerCacheProvider encodes the full record and its filtered
// metadata with the storage wire encoder. A failure in either encoding
// returns an error, so callers publish only successful payload pairs.
func marshalSchedulerCacheProvider(provider providercore.Record) ([]byte, []byte, error) {
	fullPayload, err := MarshalProviderRecord(&provider)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal provider: %w", err)
	}
	metadata := buildSchedulerMetadataProvider(provider)
	metaPayload, err := MarshalProviderRecord(&metadata)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal provider metadata: %w", err)
	}
	return fullPayload, metaPayload, nil
}

// buildSchedulerMetadataProvider selects the record fields needed by
// scheduler candidate checks before execution hydration. It retains selected
// credential and extra values from provider field policy, including api_key,
// precomputes catalog and usage-monitor identity hints, preserves ProxyID and
// clock/timezone hooks, and removes hydrated group graphs.
//
// Membership entries keep positive group IDs and scalar identities. The group
// ID list merges direct IDs with those memberships to keep routing
// association available when either source is incomplete. Filtering allocates
// outer maps and slices, but retained nested values and scalar pointers stay
// shared; consumers need their own recursive copy before mutating that data
// independently.
func buildSchedulerMetadataProvider(provider providercore.Record) providercore.Record {
	qoderIdentity := ""
	if provider.IsQoderCosy() {
		qoderIdentity = providercore.QoderCatalogIdentity(&provider)
	}
	usageMonitorIdentity := ""
	if provider.SupportsUsageMonitoring() {
		usageMonitorIdentity = providercore.UsageMonitorIdentityFingerprint(&provider)
	}
	return providercore.Record{
		QoderCatalogIdentityHint: qoderIdentity,
		UsageMonitorIdentityHint: usageMonitorIdentity,
		ID:                       provider.ID,
		Name:                     provider.Name,
		Platform:                 provider.Platform,
		Type:                     provider.Type,
		ProxyID:                  provider.ProxyID,
		Concurrency:              provider.Concurrency,
		LoadFactor:               provider.LoadFactor,
		Priority:                 provider.Priority,
		RateMultiplier:           provider.RateMultiplier,
		Status:                   provider.Status,
		LastUsedAt:               provider.LastUsedAt,
		ExpiresAt:                provider.ExpiresAt,
		AutoPauseOnExpired:       provider.AutoPauseOnExpired,
		Schedulable:              provider.Schedulable,
		RateLimitedAt:            provider.RateLimitedAt,
		RateLimitResetAt:         provider.RateLimitResetAt,
		OverloadUntil:            provider.OverloadUntil,
		TempUnschedulableUntil:   provider.TempUnschedulableUntil,
		TempUnschedulableReason:  provider.TempUnschedulableReason,
		SessionWindowStart:       provider.SessionWindowStart,
		SessionWindowEnd:         provider.SessionWindowEnd,
		SessionWindowStatus:      provider.SessionWindowStatus,
		ProviderGroups:           filterSchedulerProviderGroups(provider.ProviderGroups),
		GroupIDs:                 filterSchedulerGroupIDs(provider.GroupIDs, provider.ProviderGroups),
		Credentials:              filterSchedulerCredentials(provider.Credentials),
		Extra:                    filterSchedulerExtra(provider.Extra),
		Now:                      provider.Now,
		LoadLocation:             provider.LoadLocation,
	}
}

// filterSchedulerProviderGroups copies positive-ID memberships as scalar
// provider/group identities and creation times. Empty or wholly invalid input
// returns nil; hydrated provider and group records are omitted from the new
// entries.
func filterSchedulerProviderGroups(providerGroups []providercore.GroupMembership) []providercore.GroupMembership {
	if len(providerGroups) == 0 {
		return nil
	}

	filtered := make([]providercore.GroupMembership, 0, len(providerGroups))
	for _, ag := range providerGroups {
		if ag.GroupID <= 0 {
			continue
		}
		filtered = append(filtered, providercore.GroupMembership{
			ProviderID: ag.ProviderID,
			GroupID:    ag.GroupID,
			CreatedAt:  ag.CreatedAt,
		})
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// filterSchedulerGroupIDs combines direct group IDs and membership IDs into
// one positive, duplicate-free routing list. Empty input or a list with no
// positive identities returns nil.
//
// Direct IDs appear first in their supplied order; membership IDs append only
// when they were not already encountered. A single seen set spans both
// sources, keeping a provider's group association available when one
// representation lacks an ID. The output slice is independent of the inputs
// and preserves first-seen ordering for downstream bucket expansion.
func filterSchedulerGroupIDs(groupIDs []int64, providerGroups []providercore.GroupMembership) []int64 {
	if len(groupIDs) == 0 && len(providerGroups) == 0 {
		return nil
	}

	// Use one identity set across direct IDs and memberships so the scheduler
	// can expand groups without duplicate entries or losing membership-only
	// identities.
	seen := make(map[int64]struct{}, len(groupIDs)+len(providerGroups))
	filtered := make([]int64, 0, len(groupIDs)+len(providerGroups))
	for _, id := range groupIDs {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		filtered = append(filtered, id)
	}
	for _, ag := range providerGroups {
		if ag.GroupID <= 0 {
			continue
		}
		if _, ok := seen[ag.GroupID]; ok {
			continue
		}
		seen[ag.GroupID] = struct{}{}
		filtered = append(filtered, ag.GroupID)
	}
	if len(filtered) == 0 {
		return nil
	}
	return filtered
}

// filterSchedulerCredentials delegates pre-hydration credential selection to
// providercore.FilterSchedulerCredentials so snapshot filtering and provider
// field policy stay synchronized.
func filterSchedulerCredentials(credentials map[string]any) map[string]any {
	return providercore.FilterSchedulerCredentials(credentials)
}

// filterSchedulerExtra delegates pre-hydration Extra selection to
// providercore.FilterSchedulerExtra so snapshot filtering and provider field
// policy stay synchronized.
func filterSchedulerExtra(extra map[string]any) map[string]any {
	return providercore.FilterSchedulerExtra(extra)
}
