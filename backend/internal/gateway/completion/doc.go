// Package completion prices gateway usage, submits billing commands and
// records the resulting allocations. Request handlers capture mutable state
// before handing work to a recorder. A partial response can contain billable
// usage, while the presence of a usage log alone does not establish payment.
//
// Reading entry points:
//   - record_types.go defines captured inputs and selects the usage representation.
//   - record.go reconciles token buckets and prepares a single parent charge.
//   - settlement.go applies financial commands and reflects funding in usage logs.
//
// File groups:
//   - snapshot.go and log_snapshot.go separate queued data from request mutations.
//   - context.go and request_identity.go preserve execution and billing identities.
//   - normalize.go and record_helpers.go resolve observed tiers and pricing inputs.
//   - pricing.go and video_pricing.go price ordinary requests and video rounds.
//   - submission.go and worker.go manage deferred execution of usage recording.
//   - effects.go and usage_writer.go handle settlement effects and analysis records.
package completion
