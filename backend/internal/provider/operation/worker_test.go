package operation

import (
	"errors"
	"testing"
	"time"
)

// TestOperationOutcome exercises terminal failures, actionable errors and
// deferred polling. Only explicitly public messages may reach operation
// history, and only retries may carry a delay.
func TestOperationOutcome(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		state   State
		message string
		delay   time.Duration
	}{
		{name: "completed", state: Succeeded},
		{name: "classified failure", err: Failure("SUPERSEDED"), state: Failed, message: "SUPERSEDED"},
		{name: "upstream wants an operator", err: NeedsAction("需要人工授权"), state: RequiresAction, message: "需要人工授权"},
		{name: "accepted can be polled later", err: RetryAfter("等待授权", 12*time.Second), state: Queued, message: "等待授权", delay: 12 * time.Second},
		{name: "retry at deadline", err: LimitRetry(RetryAfter("等待授权", 2*time.Hour), 5*time.Second), state: Queued, message: "等待授权", delay: 5 * time.Second},
		{name: "terminal errors stay terminal", err: LimitRetry(Failure("SUPERSEDED"), 0), state: Failed, message: "SUPERSEDED"},
		{name: "internal errors stay private", err: errors.New("credential from upstream"), state: Failed, message: "操作失败，请查看服务端日志"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			state, message, delay := outcome(tt.err)
			if state != tt.state || message != tt.message || delay != tt.delay {
				t.Fatalf("got %q, %q, %s", state, message, delay)
			}
		})
	}
}
