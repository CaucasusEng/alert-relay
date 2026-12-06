// Package redisq is the Redis dispatch transport of queue.driver=redis.
//
// Redis carries only "which delivery id is due when": one sorted set, scored by
// due time in unix milliseconds, under <key_prefix>due. The SQL store remains
// the source of truth for every row, lease, attempt and status, and every id
// taken from Redis is still claimed in the store by id (fenced), so duplicates
// and races are harmless and a flushed or lost Redis loses nothing: the engine's
// reconciler announces the due rows again.
//
// The package has two layers. Client is the narrow set of operations on that one
// sorted set; GoRedis implements it with go-redis and Memory implements it in
// process (fast tests, fault injection). Dispatcher turns a Client into a
// queue.Dispatcher with the health state machine: after a failure it reports
// queue.ErrBackendUnavailable immediately (so ingest and workers never wait on a
// dead network) and probes again after a short interval.
package redisq
