// Package rediscache stores scheduler snapshots, request admission, and session
// routing state in Redis. Atomic scripts coordinate shared capacity and queue
// ownership across application instances, while snapshot readers expose the
// cached provider state used during selection.
//
// Start here:
//   - snapshot.go defines the snapshot cache and its storage responsibilities.
//   - concurrency_slots.go admits ordinary requests and reports shared load.
//   - concurrency_provider_wait.go maintains bounded FIFO ownership per provider.
//
// File groups:
//   - snapshot*.go and bucket_lock.go coordinate cached provider publication.
//   - concurrency*.go stores request slots, waiting owners, and renewable leases.
//   - sticky*.go and session_limit.go retain routing and session admission state.
//   - rpm_cache.go and user_rpm_cache.go record request rates for admission.
//   - user_msg_queue_cache.go coordinates provider message serialization.
package rediscache
