//go:build integration

package rediscache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// concurrency_admission_scenario_integration_test.go exercises scheduler
// concurrency.go, admission_budget.go, and wait_loop.go against the FIFO scripts
// in concurrency_provider_wait.go and concurrency_slots.go. Real Redis state
// verifies that service admission, polling, cancellation, and serial request
// stages retain the same queue owner and consume one shared allowance.

// TestProviderAdmissionServicePreservesFIFO queues independent request contexts
// through the service before releasing capacity. Polling must retain each
// request's original FIFO identity and leave execution ownership after admission.
func TestProviderAdmissionServicePreservesFIFO(t *testing.T) {
	cache, service := newProviderAdmissionTestService(t)
	ctx := context.Background()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "occupant")
	require.NoError(t, err)
	require.True(t, acquired)
	headContext := scheduler.WithAdmissionBudget(ctx)
	tailContext := scheduler.WithAdmissionBudget(ctx)
	head, err := service.EnterProviderWait(headContext, 10, 2)
	require.NoError(t, err)
	require.True(t, head.Allowed)
	t.Cleanup(head.Release)
	tail, err := service.EnterProviderWait(tailContext, 10, 2)
	require.NoError(t, err)
	require.True(t, tail.Allowed)
	t.Cleanup(tail.Release)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "occupant"))
	result, err := service.AcquireProviderSlot(tailContext, 10, 1)
	require.NoError(t, err)
	if result.ReleaseFunc != nil {
		// Retain cleanup even if the ordering assertion fails, so a regression
		// cannot leave runtime shutdown waiting for an unexpectedly acquired slot.
		t.Cleanup(result.ReleaseFunc)
	}
	require.False(t, result.Acquired)
	releaseHead, err := service.WaitForSlot(headContext, "provider", 10, 1, time.Minute, true, scheduler.WaitObserver{})
	require.NoError(t, err)
	require.NotNil(t, releaseHead)
	t.Cleanup(releaseHead)
	head.Release()
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	count, err = cache.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	releaseHead()
	releaseTail, err := service.WaitForSlot(tailContext, "provider", 10, 1, time.Minute, true, scheduler.WaitObserver{})
	require.NoError(t, err)
	require.NotNil(t, releaseTail)
	t.Cleanup(releaseTail)
	tail.Release()
	// Old admission cleanup and release handles can be invoked after the next
	// request owns capacity; neither may remove that request's independent member.
	head.Release()
	releaseHead()
	count, err = cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = cache.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

// TestProviderAdmissionServiceCancellation cancels the queued head while the
// provider is occupied. Releasing its wait owner must promptly unblock the next
// request without depending on the cancelled context for Redis cleanup.
func TestProviderAdmissionServiceCancellation(t *testing.T) {
	cache, service := newProviderAdmissionTestService(t)
	ctx := context.Background()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "occupant")
	require.NoError(t, err)
	require.True(t, acquired)
	request, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	headContext := scheduler.WithAdmissionBudget(request)
	tailContext := scheduler.WithAdmissionBudget(ctx)
	head, err := service.EnterProviderWait(headContext, 10, 2)
	require.NoError(t, err)
	require.True(t, head.Allowed)
	t.Cleanup(head.Release)
	tail, err := service.EnterProviderWait(tailContext, 10, 2)
	require.NoError(t, err)
	require.True(t, tail.Allowed)
	t.Cleanup(tail.Release)
	release, err := service.WaitForSlot(headContext, "provider", 10, 1, time.Minute, false, scheduler.WaitObserver{
		// Cancel only after the real wait loop starts, so this case exercises
		// polling cancellation rather than a rejected already-cancelled enqueue.
		Begin: func() error {
			cancel()
			return nil
		},
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, release)
	head.Release()
	head.Release()
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.NoError(t, cache.ReleaseProviderSlot(ctx, 10, "occupant"))
	release, err = service.WaitForSlot(tailContext, "provider", 10, 1, time.Minute, true, scheduler.WaitObserver{})
	require.NoError(t, err)
	require.NotNil(t, release)
	t.Cleanup(release)
	tail.Release()
	count, err = cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestProviderAdmissionServiceSharesPriorStageBudget consumes eight hundred
// milliseconds before provider admission. Redis FIFO expiry and the subsequent
// wait deadline must both account for the time spent in the first stage.
func TestProviderAdmissionServiceSharesPriorStageBudget(t *testing.T) {
	cache, service := newProviderAdmissionTestService(t)
	ctx := context.Background()
	acquired, err := cache.AcquireProviderSlot(ctx, 10, 1, "occupant")
	require.NoError(t, err)
	require.True(t, acquired)
	request := scheduler.WithAdmissionBudget(ctx)
	first, finishFirst := scheduler.BeginAdmission(request)
	// Real Redis I/O requires real time here; this first stage represents
	// earlier admission work whose duration must reduce all later waiting.
	time.Sleep(800 * time.Millisecond)
	finishFirst()
	require.ErrorIs(t, first.Err(), context.Canceled)
	remaining := scheduler.AdmissionRemaining(request)
	require.Positive(t, remaining)
	require.LessOrEqual(t, remaining, scheduler.AdmissionLimit-800*time.Millisecond)
	wait, err := service.EnterProviderWait(request, 10, 2)
	require.NoError(t, err)
	require.True(t, wait.Allowed)
	t.Cleanup(wait.Release)
	deadlines, err := cache.rdb.ZRangeWithScores(ctx, providerWaitExpiryKey(10), 0, -1).Result()
	require.NoError(t, err)
	require.Len(t, deadlines, 1)
	redisNow, err := cache.rdb.Time(ctx).Result()
	require.NoError(t, err)
	queueRemaining := time.UnixMilli(int64(deadlines[0].Score)).Sub(redisNow)
	require.Positive(t, queueRemaining)
	require.LessOrEqual(t, queueRemaining, remaining)
	second, finishSecond := scheduler.BeginAdmission(request)
	defer finishSecond()
	deadline, ok := second.Deadline()
	require.True(t, ok)
	require.LessOrEqual(t, time.Until(deadline), remaining)
	started := time.Now()
	release, err := service.WaitForSlot(second, "provider", 10, 1, 200*time.Millisecond, false, scheduler.WaitObserver{})
	elapsed := time.Since(started)
	require.Error(t, err)
	require.Nil(t, release)
	if timeout, ok := errors.AsType[*scheduler.ConcurrencyError](err); ok {
		require.True(t, timeout.IsTimeout)
	} else {
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
	// The deadline assertions enforce the budget exactly; this elapsed check
	// permits delayed CPU dispatch on the host after that deadline has fired.
	require.Less(t, elapsed, 350*time.Millisecond)
	wait.Release()
	count, err := cache.GetProviderWaitingCount(ctx, 10)
	require.NoError(t, err)
	require.Zero(t, count)
	count, err = cache.GetProviderConcurrency(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.NoError(t, request.Err())
}

// TestProviderAdmissionServiceRejectsAfterStop submits a budgeted FIFO request
// after service shutdown. Admission must reject the request before Redis gains
// a waiting owner that the stopped runtime cannot supervise.
func TestProviderAdmissionServiceRejectsAfterStop(t *testing.T) {
	cache, service := newProviderAdmissionTestService(t)
	service.Stop()
	wait, err := service.EnterProviderWait(scheduler.WithAdmissionBudget(context.Background()), 10, 2)
	t.Cleanup(wait.Release)
	require.ErrorIs(t, err, scheduler.ErrRuntimeStopped)
	require.False(t, wait.Allowed)
	count, err := cache.GetProviderWaitingCount(context.Background(), 10)
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestProviderAdmissionServiceTracksWaitDuringStop keeps one admitted FIFO owner
// open during shutdown. The runtime must report unfinished ownership until its
// release removes the Redis entry and completes the registered operation.
func TestProviderAdmissionServiceTracksWaitDuringStop(t *testing.T) {
	cache, service := newProviderAdmissionTestService(t)
	wait, err := service.EnterProviderWait(scheduler.WithAdmissionBudget(context.Background()), 10, 2)
	require.NoError(t, err)
	require.True(t, wait.Allowed)
	t.Cleanup(wait.Release)
	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	// A short shutdown budget observes ownership without waiting for its queue
	// TTL; only explicit release should complete this registered wait operation.
	err = service.StopContext(shutdown)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Contains(t, err.Error(), "EnterProviderWait")
	wait.Release()
	count, err := cache.GetProviderWaitingCount(context.Background(), 10)
	require.NoError(t, err)
	require.Zero(t, count)
}

// newProviderAdmissionTestService creates a real Redis cache and its scheduler
// service under the integration fixture's namespace. Tests release every wait
// and slot owner before cleanup stops the service and closes the Redis client.
func newProviderAdmissionTestService(t *testing.T) (*concurrencyCache, *scheduler.ConcurrencyService) {
	t.Helper()
	cache, ok := NewConcurrencyCache(testRedis(t), 2, 30).(*concurrencyCache)
	require.True(t, ok)
	service := scheduler.NewConcurrencyService(cache)
	t.Cleanup(service.Stop)
	return cache, service
}
