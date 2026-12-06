package app

import (
	"context"
	"crypto/tls"
	"fmt"
	"time"

	"github.com/NoobforAl/alert-relay/internal/queue"
	"github.com/NoobforAl/alert-relay/internal/queue/redisq"
)

// newDispatcher builds the dispatch transport of queue.driver=redis, or returns
// nil for queue.driver=local. An unreachable Redis is not a start-up error: the
// dispatcher starts "down", the queue polls the database and the state shows in
// the admin status, the metrics and the log.
func (w *wiring) newDispatcher(ctx context.Context) (queue.Dispatcher, error) {
	cfg := w.r.cfg
	if cfg.Queue.Driver != queue.DriverRedis {
		return nil, nil //nolint:nilnil // no dispatcher is the local backend
	}
	rc := cfg.Queue.Redis
	var tlsCfg *tls.Config
	if rc.TLS.Enabled {
		var err error
		if tlsCfg, err = redisq.TLSConfig(rc.TLS.CAFile, rc.TLS.ServerName); err != nil {
			return nil, fmt.Errorf("queue.redis.tls: %w", err)
		}
	}
	client, err := redisq.NewGoRedis(redisq.Options{
		Addr:         rc.Addr,
		Username:     rc.Username,
		Password:     rc.Password.Reveal(),
		DB:           rc.DB,
		TLS:          tlsCfg,
		KeyPrefix:    rc.KeyPrefix,
		DialTimeout:  rc.DialTimeout,
		ReadTimeout:  rc.ReadTimeout,
		WriteTimeout: rc.WriteTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("build redis client: %w", err)
	}
	opts := redisq.DispatcherOptions{
		Client:       client,
		LeaseTimeout: rc.LeaseTimeout,
		Logger:       w.r.log,
		Redact:       []string{rc.Password.Reveal()},
	}
	if bm, ok := w.r.metrics.(queue.BackendMetrics); ok {
		opts.Metrics = bm
	}
	pctx, cancel := context.WithTimeout(ctx, rc.DialTimeout+rc.ReadTimeout+time.Second)
	defer cancel()
	d, err := redisq.NewDispatcher(pctx, opts)
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("build redis dispatcher: %w", err)
	}
	w.r.log.Info("queue backend: redis", "addr", rc.Addr, "db", rc.DB, "key_prefix", rc.KeyPrefix,
		"tls", rc.TLS.Enabled, "up", d.Status().Up)
	return d, nil
}
