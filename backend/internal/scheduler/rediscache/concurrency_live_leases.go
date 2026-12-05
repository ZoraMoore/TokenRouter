package rediscache

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// concurrency_live_leases.go reserves, renews, and releases Live session leases
// across provider, user, and API-key sorted sets. New capacity respects the
// provider FIFO queue, while a transfer retains priority already granted to
// its ordinary provider member. Transfer requires the exact ordinary provider
// and user identities for enabled limits and consumes those members when
// creating the Live memberships, so the same proof cannot fund another lease.
//
// Admission and renewal use Redis TIME inside atomic scripts. Both ordinary
// and Live members are pruned before ownership and capacity checks, and all
// three Live memberships must exist before duplicate acquisition succeeds.
// Callers release an uncertain or late grant using its unique lease ID; failed
// upstream creation obtains fresh user capacity before retrying instead of
// restoring an ordinary member whose original cleanup may already have run.

// Released Live identities remain fenced for one lease lifetime so cleanup can
// precede an uncertain, delayed acquisition without creating an orphan afterward.
const liveLeaseReleasedKeyPrefix = "concurrency:live:released:"

// Live lease Lua scripts coordinate multi-key pruning, capacity checks against
// ordinary sets, and all-or-nothing renewal across provider, user, and API-key
// Live sorted sets.
var (
	// acquireLiveLeaseScript validates ordinary ownership before consuming it
	// with the three Live writes. Fresh admission honors FIFO, while duplicate
	// acquisition requires the entire provider/user/API-key membership triple.
	acquireLiveLeaseScript = redis.NewScript(pruneProviderWaitLua + `
		redis.replicate_commands()
		local providerRegular = KEYS[1]
		local providerLive = KEYS[2]
		local userRegular = KEYS[3]
		local userLive = KEYS[4]
		local apiLive = KEYS[5]
		local orderKey = KEYS[6]
		local expiryKey = KEYS[7]
		local releasedKey = KEYS[8]
		local providerMax = tonumber(ARGV[1])
		local userMax = tonumber(ARGV[2])
		local ttl = tonumber(ARGV[3])
		local leaseID = ARGV[4]
		local providerOwner = ARGV[5]
		local userOwner = ARGV[6]
		local ordinaryTTL = tonumber(ARGV[7])
		-- A cleanup arriving before an uncertain acquisition fences this unique
		-- identity so the delayed command cannot recreate a released session.
		if redis.call('EXISTS', releasedKey) == 1 then return 0 end
		local clock = redis.call('TIME')
		local now = tonumber(clock[1])
		local liveExpireBefore = now - ttl
		redis.call('ZREMRANGEBYSCORE', providerLive, '-inf', liveExpireBefore)
		redis.call('ZREMRANGEBYSCORE', userLive, '-inf', liveExpireBefore)
		redis.call('ZREMRANGEBYSCORE', apiLive, '-inf', liveExpireBefore)
		local providerExists = redis.call('ZSCORE', providerLive, leaseID) ~= false
		local userExists = redis.call('ZSCORE', userLive, leaseID) ~= false
		local apiExists = redis.call('ZSCORE', apiLive, leaseID) ~= false
		if providerExists or userExists or apiExists then
			if providerExists and userExists and apiExists then
				return 1
			end
			return 0
		end
		redis.call('ZREMRANGEBYSCORE', providerRegular, '-inf', now - ordinaryTTL)
		redis.call('ZREMRANGEBYSCORE', userRegular, '-inf', now - ordinaryTTL)
		local providerOwned = providerOwner ~= '' and redis.call('ZSCORE', providerRegular, providerOwner) ~= false
		local userOwned = userOwner ~= '' and redis.call('ZSCORE', userRegular, userOwner) ~= false
		local transferring = providerOwner ~= '' or userOwner ~= ''
		if providerOwner ~= '' and not providerOwned then return 0 end
		if userOwner ~= '' and not userOwned then return 0 end
		if transferring and providerMax > 0 and not providerOwned then return 0 end
		if transferring and userMax > 0 and not userOwned then return 0 end
		-- Only a proven ordinary provider owner can retain earlier admission
		-- priority; a user-only proof does not authorize bypassing provider FIFO.
		local nowMilliseconds = now * 1000 + math.floor(tonumber(clock[2]) / 1000)
		local head = pruneProviderWait(orderKey, expiryKey, nowMilliseconds)
		if head and head ~= leaseID and not providerOwned then return 0 end
		local providerCount = redis.call('ZCARD', providerRegular) + redis.call('ZCARD', providerLive)
		local userCount = redis.call('ZCARD', userRegular) + redis.call('ZCARD', userLive)
		if providerOwned then providerCount = providerCount - 1 end
		if userOwned then userCount = userCount - 1 end
		if providerMax > 0 and providerCount >= providerMax then return 0 end
		if userMax > 0 and userCount >= userMax then return 0 end
		-- Consume proven ordinary ownership in the same atomic admission as
		-- the Live writes, preventing reuse by a second transfer or request.
		if providerOwned then redis.call('ZREM', providerRegular, providerOwner) end
		if userOwned then redis.call('ZREM', userRegular, userOwner) end
		redis.call('ZADD', providerLive, now, leaseID)
		redis.call('ZADD', userLive, now, leaseID)
		redis.call('ZADD', apiLive, now, leaseID)
		redis.call('EXPIRE', providerLive, ttl)
		redis.call('EXPIRE', userLive, ttl)
		redis.call('EXPIRE', apiLive, ttl)
		redis.call('ZREM', orderKey, leaseID)
		redis.call('ZREM', expiryKey, leaseID)
		return 1
	`)

	// refreshLiveLeaseScript visits provider, user and API-key Live sets in order,
	// pruning and checking each membership. A missing member stops before later
	// sets are visited; renewal starts after all three checks succeed.
	refreshLiveLeaseScript = redis.NewScript(`
		redis.replicate_commands()
		local ttl = tonumber(ARGV[1])
		local leaseID = ARGV[2]
		local now = tonumber(redis.call('TIME')[1])
		local expireBefore = now - ttl
		for _, key in ipairs(KEYS) do
			redis.call('ZREMRANGEBYSCORE', key, '-inf', expireBefore)
			if redis.call('ZSCORE', key, leaseID) == false then return 0 end
		end
		for _, key in ipairs(KEYS) do
			redis.call('ZADD', key, now, leaseID)
			redis.call('EXPIRE', key, ttl)
		end
		return 1
	`)
)

// AcquireLiveLease reserves provider, user and API-key Live memberships with
// the short lease lifetime. Invalid clients, IDs or empty lease identity
// return false; nonpositive provider/user limits bypass their capacity gates.
//
// Transfer atomically consumes the named ordinary members and replaces their
// capacity with Live memberships. Every supplied member must still exist, and
// enabled limits require both proofs when a transfer is requested. Fresh
// admission honors FIFO; a proven provider owner retains its admitted priority.
// Duplicate acquisition checks all three Live memberships without extending
// them, so callers use RefreshLiveLease for renewal. Missing or spent proofs
// return false before any ordinary member is consumed.
func (c *concurrencyCache) AcquireLiveLease(
	ctx context.Context,
	providerID int64,
	providerMax int,
	userID int64,
	userMax int,
	apiKeyID int64,
	leaseID string,
	transfer scheduler.LiveSlotTransfer,
) (bool, error) {
	if c == nil || c.rdb == nil || providerID <= 0 || userID <= 0 || apiKeyID <= 0 || leaseID == "" {
		return false, nil
	}
	result, err := acquireLiveLeaseScript.Run(ctx, c.rdb, []string{
		providerSlotKey(providerID),
		liveProviderSlotKey(providerID),
		userSlotKey(userID),
		liveUserSlotKey(userID),
		liveAPIKeySlotKey(apiKeyID),
		providerWaitOrderKey(providerID),
		providerWaitExpiryKey(providerID),
		liveLeaseReleasedKeyPrefix + leaseID,
	}, providerMax, userMax, liveLeaseTTLSeconds, leaseID, transfer.ProviderRequestID, transfer.UserRequestID, c.slotTTLSeconds).Int()
	return result == 1, err
}

// RefreshLiveLease checks memberships in provider, user and API-key order,
// pruning each visited Live set before checking. Use the acquisition IDs for
// renewal; nil caches, nil clients or empty lease IDs return false.
//
// A missing member stops the checks and reports lease loss, leaving later
// sets unvisited. Scores and TTLs renew after every membership check succeeds.
func (c *concurrencyCache) RefreshLiveLease(ctx context.Context, providerID, userID, apiKeyID int64, leaseID string) (bool, error) {
	if c == nil || c.rdb == nil || leaseID == "" {
		return false, nil
	}
	result, err := refreshLiveLeaseScript.Run(ctx, c.rdb, []string{
		liveProviderSlotKey(providerID),
		liveUserSlotKey(userID),
		liveAPIKeySlotKey(apiKeyID),
	}, liveLeaseTTLSeconds, leaseID).Int()
	return result == 1, err
}

// ReleaseLiveLease removes this identity from the provider, user and API-key
// Live sets in one transaction. Nil caches or empty IDs are ignored, and
// repeated removal succeeds for already absent memberships. The transaction
// also fences this unique identity for one lease lifetime, rejecting acquisition
// commands that arrive after timeout cleanup has removed their reservation.
// Callers treat command errors as unconfirmed cleanup; retained memberships
// still expire if the datastore cannot acknowledge the release operation.
func (c *concurrencyCache) ReleaseLiveLease(ctx context.Context, providerID, userID, apiKeyID int64, leaseID string) error {
	if c == nil || c.rdb == nil || leaseID == "" {
		return nil
	}
	// Queue removal from all three lease sets before EXEC so a successful
	// release applies the provider, user and API-key membership cleanup
	// together.
	pipe := c.rdb.TxPipeline()
	// Persist cancellation in the same transaction as removal. If cleanup wins
	// network ordering, the later acquisition observes this lease-lifetime fence.
	pipe.Set(ctx, liveLeaseReleasedKeyPrefix+leaseID, "1", time.Duration(liveLeaseTTLSeconds)*time.Second)
	pipe.ZRem(ctx, liveProviderSlotKey(providerID), leaseID)
	pipe.ZRem(ctx, liveUserSlotKey(userID), leaseID)
	pipe.ZRem(ctx, liveAPIKeySlotKey(apiKeyID), leaseID)
	_, err := pipe.Exec(ctx)
	return err
}
