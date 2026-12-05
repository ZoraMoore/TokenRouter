# One-second admission review snapshot

This snapshot was pushed for local review before integrated regression, race checks, static analysis and the production build completed. The production release recorded for that snapshot was `05da5aa85994495fc3678bf6fae58eefe32a31a4`. Subsequent local acceptance results appear below.

The full agreed design is recorded in [the idle-first and one-second fair-admission plan](one-second-fair-admission-plan-20261205.md).

## Changes to review

- Prefer eligible accounts with immediately available capacity before queueing.
- Share one second of admission time across selection, user/image/provider waits and active retry backoff. Upload and upstream model execution use their own lifetimes.
- Order provider waiters in Redis, including ordinary and Live acquisition, with owner-specific cleanup and expiry.
- The original snapshot switched replayable upstream 429 failures to an available account. The revised OpenAI policy retries the same account and permits migration only after local capacity refusal. See [current scheduling rules](../architecture/provider_scheduling_and_cache.md#session_lifecycle).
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

## Local acceptance on December 5, 2026

Validation used source baseline `d414af2f1` plus the uncommitted repairs in this checkout. Go followed `backend/go.mod`; PostgreSQL and Redis ran in isolated Docker fixtures.

| Check | Result |
| --- | --- |
| `CGO_ENABLED=0 make verify` | Passed: lint, tooling, backend, 488 frontend files with 3,963 tests, SDK, integration, build, embed, scripts and installer |
| `CGO_ENABLED=0 make security` | Passed: Go vulnerability checks and frontend/SDK production dependency policies |
| `make test-clientlab` | Passed in scripted mode with local upstream fixtures |
| Targeted admission and gateway race tests | Passed, including the complete Antigravity protocol matrix three times |
| Redis admission integration tests with `-race` | Passed: provider admission, provider waits and concurrency cache suite |
| `make fmt-check`, final `make fmt-go-check`, `make check-docs` | Passed |
| Standalone documentation site | `npm ci`, `npm run docs:build` and production dependency audit passed |

Antigravity project-configuration HTTP 400 errors switch providers in converted HTTP, error-only SSE and native Gemini paths. Outdated retry assertions, migration filenames and database seed assumptions were corrected. Coupon tests retain the gateway transaction identity and reject a conflicting identity; invalid recharge rates must leave the existing order count unchanged. Production payment rules and historical migration SQL remain intact.

The race fixture initializes the default OpenCode protocol table before measuring protocol interoperability. CPU profiling located first-use catalog parsing under race instrumentation inside selection; the one-second production budget remains unchanged. These checks cover targeted race paths rather than every backend package under race instrumentation.

The frontend production graph resolves DOMPurify 3.5.1 and ws 8.23.1. Comment checks pass after translation and overview repairs; stripping comments and formatting from the 104 affected frontend files reproduced their original code.

No live provider calls, payment transactions or production deployment were performed. Local command logs are stored outside the repository at `/tmp/tokenrouter-test-20261205/`; source repairs and this acceptance record have not been committed or pushed.

## Follow-up acceptance against the full plan

The checkout at `0bd59935b` includes the full plan. The following results apply to that baseline with local repairs.

| Scenario | Evidence |
| --- | --- |
| Three gateways contend for one slot | [Three-process HTTP test](../../backend/internal/app/gateway_fair_admission_scenario_integration_test.go) starts separate gateway processes, each with its own Redis connection. The upstream records peak occupancy and request order. |
| A gateway starts while a peer still owns capacity | The startup test in [scheduler_integration_test.go](../../backend/internal/app/scheduler_integration_test.go) checks provider and user slots, the existing user wait count, and admission after the original owner releases. |
| A Live call transfers an ordinary slot and retries upstream creation | [Redis transfer tests](../../backend/internal/scheduler/rediscache/concurrency_live_leases_integration_test.go) check the physical memberships. The [application test](../../backend/internal/app/live_transfer_scenario_integration_test.go) follows a failed first attempt and successful second provider through cleanup. |
| A sticky account fails group privacy requirements | Both routed and ordinary generic selection reject it before physical acquisition, and a qualifying peer remains eligible. |
| A WebSocket turn switches providers after using most of its time | The regression distinguishes a later turn with 200 ms left from a first turn with 900 ms left. Reacquisition uses the current turn. |
| An official Gemini provider returns a retryable 429 | Native and converted generation requests and count routes with failover send once to the first provider. Fixed-provider count calls retain their local estimate when the wait allowance runs out. |

Three runs of the HTTP test sent 63 synthetic streaming Responses requests through a local upstream. Each run included three first requests, three ordered waiters, twelve requests with available capacity and three simultaneous arrivals. All 63 completed with HTTP 200 and a terminal success event. The upstream observed 63 calls, a maximum concurrency of one and the expected FIFO order. With capacity released about 600 ms after the first enqueue, the nine queued calls reported 626–737 ms of provider wait across those runs. These measurements describe the local fixture.

The final local `CGO_ENABLED=0 make -k verify` exited successfully, including 3,963 frontend tests, PostgreSQL and Redis integration, the embedded server build and installer fixtures. The three-process HTTP scenario also passed under the race detector. `make security`, the scripted client lab, formatting and documentation checks passed. The full-suite log for this checkout is `/tmp/tr-admission-fix/final-suite.log`. The test environment used isolated containers; deployment image construction and public production rollout were outside this run.

Rolling-update and rollback considerations for shared Redis are recorded in [the upgrade notes](../operations/upgrade_notes.md#网关并发槽与滚动更新).
