package provider

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// quotaWindowStore shares one provider's persisted reset across two simulated
// nodes. The test controls write completion to interleave a later observation.
type quotaWindowStore struct {
	HealthStore         // unused health store methods
	row         *Record // shared provider state
	onWrite     func()  // optional concurrent observation
	err         error   // simulated persistence failure
}

// SetRateLimited runs the observation hook while a write is outstanding.
// A failed write leaves the stored deadline untouched so the test must rely
// on the originating node's runtime protection.
func (s *quotaWindowStore) SetRateLimited(_ context.Context, _ int64, until time.Time) error {
	if s.onWrite != nil {
		s.onWrite()
	}
	if s.err != nil {
		return s.err
	}
	s.row.RateLimitResetAt = &until
	return nil
}

// TestOpenAIQuotaClearedOnPeer models a weekly reset written on one node and
// cleared on another. The shared window excludes the provider until recovery,
// after which the original node must also admit requests.
func TestOpenAIQuotaClearedOnPeer(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	state := NewRuntimeBlockState(clock)
	row := &Record{
		ID: 58, Platform: PlatformOpenAI, Type: ProviderTypeOAuth,
		Status: StatusActive, Schedulable: true, Now: clock,
	}
	store := &quotaWindowStore{row: row}
	health := NewHealthService(store, nil, HealthOptions{Now: clock, Block: state.BlockProviderScheduling, OpenAIQuota: state})
	canRoute := func() bool {
		return row.IsSchedulable() && !state.Blocked(row.ID, func() string { return RefreshCredentialIdentity(row) })
	}
	// The gateway observes a 429 before the health writer parses the same
	// relative reset again with a slightly later clock.
	reset := now.Add(7 * 24 * time.Hour)
	state.BlockProviderScheduling(row, reset, "429")
	require.True(t, health.ApplyObservedRateLimit(t.Context(), row, reset.Add(time.Millisecond)))
	require.True(t, state.Blocked(row.ID, nil))
	require.False(t, canRoute())
	now = now.Add(time.Minute)
	require.False(t, canRoute(), "the persisted reset still excludes this account")
	// Recovery on another node updates the authoritative record without
	// calling the first node's in-memory clear function.
	row.RateLimitResetAt = nil
	require.True(t, canRoute(), "a remote recovery must release the original node")
}

// TestOpenAIQuotaFailedWriteKeepsLocalDeadline simulates a failed weekly
// quota write. Without a shared reset the local protection must remain in
// force for the full upstream window.
func TestOpenAIQuotaFailedWriteKeepsLocalDeadline(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	state := NewRuntimeBlockState(clock)
	row := &Record{ID: 17, Platform: PlatformOpenAI, Type: ProviderTypeOAuth}
	store := &quotaWindowStore{row: row, err: errors.New("failed to store reset")}
	health := NewHealthService(store, nil, HealthOptions{Now: clock, Block: state.BlockProviderScheduling, OpenAIQuota: state})
	reset := now.Add(7 * 24 * time.Hour)
	require.False(t, health.ApplyObservedRateLimit(t.Context(), row, reset))
	now = reset.Add(-time.Second)
	require.True(t, state.Blocked(row.ID, nil))
	now = reset
	require.False(t, state.Blocked(row.ID, nil))
}

// TestOpenAIQuotaConcurrentRecovery verifies that the first writer cannot
// shorten a later quota guard, undo a clear, or remove an independent
// scheduling restriction while the database write is in progress.
func TestOpenAIQuotaConcurrentRecovery(t *testing.T) {
	for _, action := range []string{"same reset", "new reset", "transport", "credential", "manual clear"} {
		t.Run(action, func(t *testing.T) {
			now := time.Now()
			clock := func() time.Time { return now }
			state := NewRuntimeBlockState(clock)
			row := &Record{
				ID: 78, Platform: PlatformOpenAI, Type: ProviderTypeOAuth,
				Credentials: map[string]any{"access_token": "fixture"},
			}
			store := &quotaWindowStore{row: row}
			health := NewHealthService(store, nil, HealthOptions{Now: clock, Block: state.BlockProviderScheduling, OpenAIQuota: state})
			reset := now.Add(time.Hour)
			// Mutate the same provider between installing and acknowledging the
			// quota observation. Each mutation must survive the writer's return.
			store.onWrite = func() {
				switch action {
				case "same reset":
					state.BlockProviderScheduling(row, reset, "429")
				case "new reset":
					state.BlockProviderScheduling(row, reset.Add(time.Hour), "429")
				case "transport":
					state.BlockProviderScheduling(row, now.Add(10*time.Minute), "transport_error")
				case "credential":
					state.BlockProviderScheduling(row, reset, "oauth_401")
				case "manual clear":
					state.ClearProviderSchedulingBlock(row.ID)
				}
			}
			require.True(t, health.ApplyObservedRateLimit(t.Context(), row, reset))
			identity := func() string { return RefreshCredentialIdentity(row) }
			if action == "manual clear" {
				require.False(t, state.Blocked(row.ID, identity))
				return
			}
			now = now.Add(time.Minute)
			require.True(t, state.Blocked(row.ID, identity))
			state.ClearProviderSchedulingBlock(row.ID)
			require.False(t, state.Blocked(row.ID, identity))
		})
	}
}

// TestOpenAIQuotaShortWindowsAndFallback checks both sides of the publication
// grace. A short reset must expire on time, and an acknowledged long
// fallback must leave subsequent eligibility to the shared record.
func TestOpenAIQuotaShortWindowsAndFallback(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }
	state := NewRuntimeBlockState(clock)
	row := &Record{ID: 42, Platform: PlatformOpenAI, Type: ProviderTypeOAuth}
	store := &quotaWindowStore{row: row}
	health := NewHealthService(store, nil, HealthOptions{
		Now: clock, Block: state.BlockProviderScheduling, OpenAIQuota: state,
		RateLimit429Settings: func(context.Context) (*RateLimit429CooldownSettings, error) {
			return &RateLimit429CooldownSettings{Enabled: true, CooldownSeconds: 300}, nil
		},
	})
	require.True(t, health.ApplyObservedRateLimit(t.Context(), row, now.Add(time.Second)))
	now = now.Add(time.Second)
	require.False(t, state.Blocked(row.ID, nil))
	health.Apply429Fallback(t.Context(), row, "no_reset")
	require.Equal(t, now.Add(5*time.Minute), *row.RateLimitResetAt)
	now = now.Add(openAIQuotaPublishGrace - time.Nanosecond)
	require.True(t, state.Blocked(row.ID, nil))
	now = now.Add(time.Nanosecond)
	require.False(t, state.Blocked(row.ID, nil))
}
