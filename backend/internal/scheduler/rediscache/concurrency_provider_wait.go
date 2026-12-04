package rediscache

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// concurrency_provider_wait.go maintains owner-specific provider FIFO queues
// with a maximum one-second lifetime. Queue order follows atomic Redis enqueue
// execution, including requests received during the same clock tick. Separate
// sorted sets retain arrival order and individual expiry deadlines because
// callers can have different remaining wait budgets. Legacy numeric counters
// retain their original keys and represent a separate population of waiters.
//
// Ordinary and Live acquisition scripts share the pruning routine below and
// compare the oldest surviving owner before creating provider occupancy.
// Successful acquisition removes that owner's queue entries in the same script.
// Cancellation removes only its owner, while retrying an existing enqueue keeps
// its original position and deadline. Queue keys expire independently of the
// ordinary-slot discovery index so abandoned one-second waits need no sweeper.

// Provider FIFO namespaces keep ordered ownership separate from legacy numeric
// counters; the shared Lua routine removes deadlines before any queue decision.
const (
	providerWaitOrderKeyPrefix  = "concurrency:provider_wait:order:"
	providerWaitExpiryKeyPrefix = "concurrency:provider_wait:expiry:"
	providerWaitMaxTTL          = time.Second
	// pruneProviderWaitLua defines the queue invariant for each atomic caller.
	// Expiry is inclusive so a request cannot retain priority at its deadline.
	pruneProviderWaitLua = `
		local function pruneProviderWait(orderKey, expiryKey, nowMilliseconds)
			local expired = redis.call('ZRANGEBYSCORE', expiryKey, '-inf', nowMilliseconds)
			for _, owner in ipairs(expired) do
				redis.call('ZREM', orderKey, owner)
				redis.call('ZREM', expiryKey, owner)
			end
			return redis.call('ZRANGE', orderKey, 0, 0)[1]
		end
	`
)

// Provider FIFO scripts serialize admission and owner cleanup without changing
// the representation or lifecycle of the legacy provider waiting-count key.
var (
	// enqueueProviderWaitScript assigns each new owner the next order score and
	// keeps duplicates unchanged. Numeric legacy waits also consume queue room.
	enqueueProviderWaitScript = redis.NewScript(pruneProviderWaitLua + `
		redis.replicate_commands()
		local orderKey = KEYS[1]
		local expiryKey = KEYS[2]
		local owner = ARGV[1]
		local maxWait = tonumber(ARGV[2])
		local ttlMilliseconds = tonumber(ARGV[3])
		local keyTTLMilliseconds = tonumber(ARGV[4])
		local clock = redis.call('TIME')
		local nowMilliseconds = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
		pruneProviderWait(orderKey, expiryKey, nowMilliseconds)
		if redis.call('ZSCORE', orderKey, owner) ~= false then return 1 end
		local legacyCount = math.max(0, tonumber(redis.call('GET', KEYS[3])) or 0)
		if redis.call('ZCARD', orderKey) + legacyCount >= maxWait then return 0 end
		local tail = redis.call('ZREVRANGE', orderKey, 0, 0, 'WITHSCORES')
		local nextOrder = 1
		if #tail > 0 then nextOrder = tonumber(tail[2]) + 1 end
		-- Both memberships become visible together, so cancellation and admission
		-- cannot observe an owner without its order or its individual deadline.
		redis.call('ZADD', orderKey, nextOrder, owner)
		redis.call('ZADD', expiryKey, nowMilliseconds + ttlMilliseconds, owner)
		-- Use the maximum lifetime for both keys because a newly appended owner
		-- can have a shorter budget than a predecessor that still needs its key.
		redis.call('PEXPIRE', orderKey, keyTTLMilliseconds)
		redis.call('PEXPIRE', expiryKey, keyTTLMilliseconds)
		return 1
	`)
	// removeProviderWaitScript removes only the named owner's two memberships,
	// making cancellation and post-admission cleanup safe to repeat independently.
	removeProviderWaitScript = redis.NewScript(`
		redis.call('ZREM', KEYS[1], ARGV[1])
		redis.call('ZREM', KEYS[2], ARGV[1])
		return 1
	`)
)

// EnqueueProviderWait admits a uniquely identified request to this provider's
// queue, bounded by maxWait and the smaller of ttl or one second. Empty owners,
// invalid providers, nonpositive caps, and submillisecond lifetimes are rejected.
//
// Callers retain the same request ID for acquisition and cleanup. A duplicate
// enqueue preserves its existing order and deadline, and successful acquisition
// removes membership atomically with the slot write. Independent legacy counter
// waiters consume capacity without receiving an invented FIFO order; new owners
// are recorded only in the FIFO keys so observations do not count them twice.
func (c *concurrencyCache) EnqueueProviderWait(ctx context.Context, providerID int64, requestID string, maxWait int, ttl time.Duration) (bool, error) {
	if c == nil || c.rdb == nil || providerID <= 0 || requestID == "" || maxWait <= 0 || ttl < time.Millisecond {
		return false, nil
	}
	// Clamp before converting units so queued priority cannot outlive the
	// request's one-second budget even when a caller supplies a longer duration.
	ttl = min(ttl, providerWaitMaxTTL)
	result, err := enqueueProviderWaitScript.Run(ctx, c.rdb, []string{
		providerWaitOrderKey(providerID),
		providerWaitExpiryKey(providerID),
		providerWaitKey(providerID),
	}, requestID, maxWait, ttl.Milliseconds(), providerWaitMaxTTL.Milliseconds()).Int()
	return result == 1, err
}

// RemoveProviderWait cancels the supplied owner's remaining queue membership.
// Repeated removal, removal after successful acquisition, invalid IDs, and empty
// owners are harmless; callers use independent cleanup contexts after cancellation.
func (c *concurrencyCache) RemoveProviderWait(ctx context.Context, providerID int64, requestID string) error {
	if c == nil || c.rdb == nil || providerID <= 0 || requestID == "" {
		return nil
	}
	_, err := removeProviderWaitScript.Run(ctx, c.rdb, []string{
		providerWaitOrderKey(providerID),
		providerWaitExpiryKey(providerID),
	}, requestID).Result()
	return err
}

// providerWaitOrderKey returns the FIFO arrival-order key for one provider.
func providerWaitOrderKey(providerID int64) string {
	return providerWaitOrderKeyPrefix + strconv.FormatInt(providerID, 10)
}

// providerWaitExpiryKey returns the per-owner wait deadline key for one provider.
func providerWaitExpiryKey(providerID int64) string {
	return providerWaitExpiryKeyPrefix + strconv.FormatInt(providerID, 10)
}
