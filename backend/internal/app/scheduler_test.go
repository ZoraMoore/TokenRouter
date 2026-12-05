package app

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	schedulerredis "github.com/TokenFlux/TokenRouter/internal/scheduler/rediscache"
)

// Scheduling consumers share runtime containment and feedback within one
// application instance. These scenarios compare the same recovery fence and
// counter data through multiple bindings, then exercise tracked
// completion/Codex tasks across a timed-out stop, later drain, and rejected
// late admission.

// TestProviderRuntimeBlockBindingSharesRecoveryFence installs a token-side
// block and reads it through response health. It checks matching generation,
// conditional clearing, removal of the block, and advancement of the recovery
// fence.
func TestProviderRuntimeBlockBindingSharesRecoveryFence(t *testing.T) {
	state := provider.NewRuntimeBlockState(time.Now)
	gateway := provideOpenAIResponseHealth(nil, state, nil, nil).Runtime
	tokens := provideOpenAITokens(nil, nil, nil, nil, state)
	value := &gatewayprovider.ExecutionProvider{Record: provider.Record{LoadLocation: time.LoadLocation, ID: 71, Platform: provider.PlatformOpenAI}}
	tokens.Block(gatewayprovider.ExecutionRecord(value), time.Now().Add(time.Minute), "装配合同")
	fence := state.ManagedRecoveryFence(value.Record.ID)
	require.NotZero(t, fence)
	require.Equal(t, fence, gateway.ManagedRecoveryFence(value.Record.ID))
	require.True(t, state.Blocked(value.Record.ID, func() string { return "" }))
	require.True(t, gateway.ClearProviderSchedulingBlockIfFence(value.Record.ID, fence))
	require.False(t, state.Blocked(value.Record.ID, func() string { return "" }))
	require.Greater(t, state.ManagedRecoveryFence(value.Record.ID), fence)
}

// TestSchedulerStartupPreservesPeerCapacity starts the scheduler while another
// process owns user and provider slots in Redis. The new process must keep
// counting those slots and preserve the peer's provider waiter.
func TestSchedulerStartupPreservesPeerCapacity(t *testing.T) {
	ctx := t.Context()
	redisServer := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: redisServer.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	cache := schedulerredis.NewConcurrencyCache(client, 10, 120)
	const providerID, userID = 51, 52

	acquired, err := cache.AcquireProviderSlot(ctx, providerID, 1, "peer-request")
	require.NoError(t, err)
	require.True(t, acquired)
	acquired, err = cache.AcquireUserSlot(ctx, userID, 1, "peer-request")
	require.NoError(t, err)
	require.True(t, acquired)
	waiting, err := cache.IncrementProviderWaitCount(ctx, providerID, 3)
	require.NoError(t, err)
	require.True(t, waiting)

	provideConcurrency(cache, nil)

	acquired, err = cache.AcquireProviderSlot(ctx, providerID, 1, "new-request")
	require.NoError(t, err)
	require.False(t, acquired)
	acquired, err = cache.AcquireUserSlot(ctx, userID, 1, "new-request")
	require.NoError(t, err)
	require.False(t, acquired)
	waitCount, err := cache.GetProviderWaitingCount(ctx, providerID)
	require.NoError(t, err)
	require.Equal(t, 1, waitCount)
}

// TestSchedulerSharedStateBindsLegacyConsumers constructs two isolated
// application states and reports through one selection binding. It checks
// settings/sticky objects differ, only the bound feedback changes, and the
// initial compatibility read count is zero.
func TestSchedulerSharedStateBindsLegacyConsumers(t *testing.T) {
	state := provideSchedulerSharedState(nil, nil)
	snapshot := gatewayCompatibilitySnapshot(state)
	require.Equal(t, int64(0), snapshot.ReadTotal)
	other := provideSchedulerSharedState(nil, nil)
	require.NotSame(t, state.Settings, other.Settings)
	require.NotSame(t, state.Sticky, other.Sticky)
	// Reports through the bound execution entry affect only that application instance.
	selection.NewGeneric(selection.GenericDependencies{Shared: provideSelectionShared(nil, nil, nil, nil, state)}, selection.DefaultOptions()).ReportAdvancedProviderScheduleResult(&gatewayprovider.SelectionResult{AdvancedScheduler: true}, 51, false, nil)
	observed, _, _ := state.Feedback.Snapshot(51)
	require.Greater(t, observed, 0.0)
	untouched, _, _ := other.Feedback.Snapshot(51)
	require.Zero(t, untouched)
}

// TestGatewayBackgroundTasksUseApplicationOwner blocks a Messages effect or
// OpenAI Codex task under the shared tracker. It checks timed-out stop reports
// that task, a later stop drains after release, and stopped admission rejects
// another callback.
func TestGatewayBackgroundTasksUseApplicationOwner(t *testing.T) {
	for _, name := range []string{"messages", "openai"} {
		t.Run(name, func(t *testing.T) {
			tasks := lifecycle.NewTasks()
			openai := provideOpenAITextExecutor(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, provideAnthropicPromptCache(), selection.NewCompatible(selection.CompatibleDependencies{}, selection.DefaultOptions()), nil, tasks)
			run := gatewayCommitEffects(nil, nil, nil, nil, tasks, nil).Funds.Background
			if name == "openai" {
				run = openai.CodexUsage.Go
			}
			// Coordinate one accepted task with started and release so Stop observes
			// outstanding work rather than racing task completion before its timeout assertion.
			started := make(chan struct{})
			release := make(chan struct{})
			require.True(t, run("contract", func() { close(started); <-release }))
			<-started
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()
			err := tasks.Stop(ctx)
			// The first stop budget expired while the task was blocked. Release
			// its callback before the later stop joins completion and tests sealed task admission.
			close(release)
			require.ErrorContains(t, err, "contract=1")
			finish, done := context.WithTimeout(context.Background(), time.Second)
			defer done()
			require.NoError(t, tasks.Stop(finish))
			require.False(t, run("late", func() { t.Error("停止后不得执行任务") }))
		})
	}
}
