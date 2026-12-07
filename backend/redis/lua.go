package redis

import "github.com/gomodule/redigo/redis"

// redisMigrationBatchSize bounds each atomic migration, including the number of
// sorted-set members read and returned. Keep the LIMIT in MigrateJobsScript equal.
const redisMigrationBatchSize = 100

const (
	// ReserveScript reserves the first ready job. KEYS are the ready and reserved
	// queues; ARGV[1] is the UNIX expiry time. Check the destination before popping
	// so a wrong-type key cannot lose the job (Redis does not roll back Lua errors).
	ReserveScript = `local job = redis.call('lindex', KEYS[1], 0)
		if job ~= false then
			if job ~= '' then
				redis.call('zadd', KEYS[2], ARGV[1], job)
			end
			redis.call('lpop', KEYS[1])
		end
		return job`

	// ReleaseScript moves a reserved job to the delayed queue. KEYS are delayed
	// and reserved; ARGV are job ID and UNIX availability time. Validate the source
	// type before adding to the destination, and add before removing the source.
	ReleaseScript = `redis.call('zscore', KEYS[2], ARGV[1])
		redis.call('zadd', KEYS[1], ARGV[2], ARGV[1])
		redis.call('zrem', KEYS[2], ARGV[1])
		return true`

	// MigrateJobsScript moves at most 100 expired jobs per invocation. KEYS are
	// source sorted set and destination ready list; ARGV[1] is the current UNIX
	// time. Append before removing so an invalid destination cannot lose jobs.
	MigrateJobsScript = `local jobs = redis.call('zrangebyscore', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, 100)
		if #jobs > 0 then
			redis.call('rpush', KEYS[2], unpack(jobs))
			redis.call('zrem', KEYS[1], unpack(jobs))
		end
		return jobs`

	// QueueStatsScript reports logical queue depth without changing keys.
	// KEYS are delayed, reserved and ready. ARGV[1] is the current UNIX time.
	// Due delayed IDs and expired reservations count as ready. A score equal
	// to now is ready, matching MigrateJobsScript's inclusive upper bound.
	QueueStatsScript = `local now = ARGV[1]
		local exclusive = '(' .. now
		local ready = redis.call('llen', KEYS[3])
		ready = ready + redis.call('zcount', KEYS[1], '-inf', now)
		ready = ready + redis.call('zcount', KEYS[2], '-inf', now)
		local reserved = redis.call('zcount', KEYS[2], exclusive, '+inf')
		local delayed = redis.call('zcount', KEYS[1], exclusive, '+inf')
		return {ready, reserved, delayed}`

	// CancelScript removes every ready copy and the delayed member of one ID.
	// KEYS are the ready list and delayed sorted set; ARGV[1] is the job ID.
	// The reserved sorted set is intentionally untouched.
	CancelScript = `local removed = redis.call('lrem', KEYS[1], 0, ARGV[1])
		removed = removed + redis.call('zrem', KEYS[2], ARGV[1])
		return removed`

	// ReserveReadyScript migrates due delayed and expired reserved IDs, then
	// reserves the ready head. KEYS are delayed, reserved and ready. ARGV is
	// the current UNIX time, "1" when a reservation must be recorded, the
	// reservation expiry, and the migration batch size. Each source moves at
	// most that many IDs, appended after existing ready IDs. Append before
	// removing, and record a reservation before popping, so a wrong-type key
	// cannot drop an ID. Redis does not roll back earlier successful calls in
	// the same script.
	ReserveReadyScript = `local now = ARGV[1]
		local limit = tonumber(ARGV[4])
		local function migrate(source)
			local jobs = redis.call('zrangebyscore', source, '-inf', now, 'LIMIT', 0, limit)
			if #jobs > 0 then
				redis.call('rpush', KEYS[3], unpack(jobs))
				redis.call('zrem', source, unpack(jobs))
			end
		end
		migrate(KEYS[1])
		migrate(KEYS[2])
		local job = redis.call('lindex', KEYS[3], 0)
		if job ~= false then
			if job ~= '' and ARGV[2] == '1' then
				redis.call('zadd', KEYS[2], ARGV[3], job)
			end
			redis.call('lpop', KEYS[3])
		end
		return job`
)

// Script objects hold immutable source and hashes and can be shared across
// connections. Do uses EVALSHA and falls back to EVAL after SCRIPT FLUSH/restart.
var (
	reserveJobScript   = redis.NewScript(2, ReserveScript)
	releaseJobScript   = redis.NewScript(2, ReleaseScript)
	migrateJobsScript  = redis.NewScript(2, MigrateJobsScript)
	queueStatsScript   = redis.NewScript(3, QueueStatsScript)
	cancelScript       = redis.NewScript(2, CancelScript)
	reserveReadyScript = redis.NewScript(3, ReserveReadyScript)
)
