package runtime

import (
	"context"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// A service owns its collector and its queue pool. Never register the
// collector globally or put a user-controlled identifier into a metric label.
type interruptionCollector struct {
	svc                                     *Service
	up, interrupted, held, consecutive, age *prometheus.Desc
}

func (s *Service) metricsHandler() http.Handler {
	if s.queue == nil {
		return promhttp.Handler()
	}
	local := prometheus.NewRegistry()
	desc := func(name, help string) *prometheus.Desc {
		return prometheus.NewDesc("protoflow_postgres_"+name, help, nil, nil)
	}
	local.MustRegister(&interruptionCollector{
		svc:         s,
		up:          desc("interruption_query_success", "Whether this service could read the shared interruption counts."),
		interrupted: desc("interrupted_deliveries", "Unsettled deliveries with at least one lost claim across the registered inputs."),
		held:        desc("held_deliveries", "Unsettled deliveries currently held for review across the registered inputs."),
		consecutive: desc("max_consecutive_interruptions", "Largest current streak of interrupted claims across the registered inputs."),
		age:         desc("oldest_interrupted_seconds", "Age in seconds since publication of the oldest unsettled interrupted delivery."),
	})
	return promhttp.HandlerFor(prometheus.Gatherers{prometheus.DefaultGatherer, local}, promhttp.HandlerOpts{})
}

func (c *interruptionCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.up, c.interrupted, c.held, c.consecutive, c.age} {
		ch <- d
	}
}

func (c *interruptionCollector) Collect(ch chan<- prometheus.Metric) {
	c.svc.lifecycleMu.Lock()
	topics := make([]string, 0, len(c.svc.subscriptions))
	for _, sub := range c.svc.subscriptions {
		if _, ok := sub.source.(ownedSubscriber); ok {
			topics = append(topics, sub.topic)
		}
	}
	c.svc.lifecycleMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stats, err := c.svc.queue.InterruptionStats(ctx, topics)
	emit := func(d *prometheus.Desc, val float64) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, val)
	}
	if err != nil {
		emit(c.up, 0)
		return
	}
	emit(c.up, 1)
	emit(c.interrupted, float64(stats.Interrupted))
	emit(c.held, float64(stats.Held))
	emit(c.consecutive, float64(stats.MaxConsecutive))
	emit(c.age, stats.OldestSeconds)
}
