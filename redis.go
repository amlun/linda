package linda

import redisdriver "github.com/amlun/linda/backend/redis"

// RedisBroker transports job IDs using Redis. The implementation lives in the
// backend/redis package; this alias preserves the original public API.
type RedisBroker = redisdriver.Broker

// RedisSaver persists job data using Redis.
type RedisSaver = redisdriver.Saver

// Redis key formats and Lua sources remain available for compatibility.
const (
	QueueName          = redisdriver.QueueName
	ReservedQueueName  = redisdriver.ReservedQueueName
	DelayedQueueName   = redisdriver.DelayedQueueName
	JobInfoPrefix      = redisdriver.JobInfoPrefix
	ReserveScript      = redisdriver.ReserveScript
	ReleaseScript      = redisdriver.ReleaseScript
	MigrateJobsScript  = redisdriver.MigrateJobsScript
	QueueStatsScript   = redisdriver.QueueStatsScript
	CancelScript       = redisdriver.CancelScript
	ReserveReadyScript = redisdriver.ReserveReadyScript
)
