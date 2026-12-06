package linda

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
)

// Script objects hold immutable source and hashes and can be shared across
// connections. Do uses EVALSHA and falls back to EVAL after SCRIPT FLUSH/restart.
var (
	reserveJobScript  = redis.NewScript(2, ReserveScript)
	releaseJobScript  = redis.NewScript(2, ReleaseScript)
	migrateJobsScript = redis.NewScript(2, MigrateJobsScript)
)
