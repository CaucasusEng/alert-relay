// Package queuetest holds the shared test harness of the queue backends: the
// Redis container harness, the contract suite of redisq.Client and the
// engine-level backend contract that runs against both queue.driver=local and
// queue.driver=redis (in-process fake client, real Redis, chaos variants).
package queuetest
