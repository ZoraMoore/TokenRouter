package scheduler

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

// TestAdmissionBudgetIsShared verifies that serial user and provider stages
// consume one allowance and nested helpers do not subtract time twice.
func TestAdmissionBudgetIsShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := WithAdmissionBudget(t.Context())
		first, finish := BeginAdmission(root)
		_, nested := BeginAdmission(first)
		time.Sleep(800 * time.Millisecond)
		nested()
		finish()
		require.Equal(t, 200*time.Millisecond, AdmissionRemaining(root))
		second, end := BeginAdmission(root)
		defer end()
		deadline, _ := second.Deadline()
		require.Equal(t, 200*time.Millisecond, time.Until(deadline))
		time.Sleep(200 * time.Millisecond)
		synctest.Wait()
		require.ErrorIs(t, second.Err(), context.DeadlineExceeded)
		require.NoError(t, root.Err())
	})
}

// TestAdmissionParentRetainsExecutionLifetime verifies that ending selection
// cannot release execution ownership while a model is still generating output.
func TestAdmissionParentRetainsExecutionLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		root := WithAdmissionBudget(t.Context())
		selected, finish := BeginAdmission(root)
		released := false
		lease := NewLease(AdmissionParent(selected), ReleaseOnCancel, func() { released = true })
		finish()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.False(t, released)
		lease.Release()
		require.True(t, released)
	})
}
