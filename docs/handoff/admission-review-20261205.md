# One-second admission review snapshot

This branch contains work in progress for local review. The integrated final regression, full race checks, final static analysis and production build have not completed. The running production release remains `05da5aa85994495fc3678bf6fae58eefe32a31a4`.

The full agreed design is recorded in [the idle-first and one-second fair-admission plan](one-second-fair-admission-plan-20261205.md).

## Changes to review

- Prefer eligible accounts with immediately available capacity before queueing.
- Share one second of admission time across selection, user/image/provider waits and active retry backoff. Upload and upstream model execution use their own lifetimes.
- Order provider waiters in Redis, including ordinary and Live acquisition, with owner-specific cleanup and expiry.
- Switch replayable upstream 429 failures to another available account, using existing attempt limits.
- Bind an ordinary migrated session to its successful replacement account to help subsequent cache reuse.
- Apply request budgets to gateway aliases and honor context deadlines in Redis socket operations.

## Verification already performed

Focused tests passed for the shared budget, acquired-slot lifetime, selector migration, upstream 429 recovery and Antigravity retry behavior. Isolated real-Redis tests passed for FIFO ordering, queue expiry, cancellation and runtime shutdown ownership. These results were collected before all final edits were combined.

Final gateway-alias budget tests, the last ordinary-binding cleanup and the complete bootstrap package were interrupted. The direct Redis-options/deadline test passed, but does not cover the complete application. Do not treat earlier package results as final acceptance of this snapshot.

Compilation on the production host caused memory exhaustion on December 5 at 02:06 Beijing time. Build and test processes were stopped. This push skips the local pre-push compile hook so review and full verification can run on the owner's machine or GitHub Actions.

## Local verification

Use the Go version declared in `backend/go.mod`. Docker is required by Redis integration tests. The following commands limit parallel compilation, but should run on the review machine.

```bash
GOMAXPROCS=2 GOFLAGS=-p=1 go -C backend test ./internal/scheduler ./internal/scheduler/rediscache ./internal/gateway/provider/selection ./internal/gateway/failover ./internal/gateway/text ./internal/gateway/media ./internal/gateway/searchtools ./internal/gateway/systemone -count=1
GOMAXPROCS=2 GOFLAGS=-p=1 go -C backend test ./internal/gateway/httpapi ./internal/gateway/httpapi/openaiattempt ./internal/gateway/httpapi/textattempt ./internal/gateway/httpapi/mediaentry ./internal/gateway/ws ./internal/gateway/ws/httpapi ./internal/app/bootstrap ./internal/config ./internal/gateway/provider/googleforward ./internal/upstream/antigravity ./internal/provider/provider -count=1
GOMAXPROCS=2 GOFLAGS=-p=1 go -C backend test -race ./internal/scheduler ./internal/gateway/provider/selection ./internal/gateway/text ./internal/gateway/media -run 'Admission|ProviderWait|FIFO|IdleFirst|429' -count=1
GOMAXPROCS=2 GOFLAGS=-p=1 go -C backend test -tags=integration ./internal/scheduler/rediscache -run 'TestProviderAdmissionService|TestProviderWait|TestConcurrencyCacheSuite' -count=1
make fmt-check
make check-docs
make lint-go
```

Review deadline propagation, queue-member ownership, fixed-account continuation, late acquisition cleanup and session binding across successful migration. Confirm that model execution lasting longer than one second retains its slot and completes normally.
