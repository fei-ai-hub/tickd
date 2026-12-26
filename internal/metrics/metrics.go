package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"tickd/internal/store"
)

// Metrics owns the Prometheus registry for the process.
type Metrics struct {
	registry *prometheus.Registry

	RunsTotal          *prometheus.CounterVec
	RunDuration        *prometheus.HistogramVec
	SchedulerLag       prometheus.Gauge
	SchedulerTicks     prometheus.Counter
	WorkerBusy         prometheus.Gauge
	AlertDeliveries    *prometheus.CounterVec
	FailurePoolActions *prometheus.CounterVec
	FailureDigestTotal *prometheus.CounterVec
	HTTPRequests       *prometheus.CounterVec
	PurgedRuns         prometheus.Counter
}

// New creates and registers all tickd metrics.
func New(st *store.SQLiteStore, logger *slog.Logger) *Metrics {
	if logger == nil {
		logger = slog.Default()
	}
	reg := prometheus.NewRegistry()
	m := &Metrics{
		registry: reg,
		RunsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tickd_runs_total",
			Help: "Total number of runs by status and task type.",
		}, []string{"status", "type"}),
		RunDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "tickd_run_duration_seconds",
			Help:    "Run duration in seconds.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 10, 30, 60, 300, 600, 1800, 3600},
		}, []string{"type"}),
		SchedulerLag: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "tickd_scheduler_lag_seconds",
			Help: "Largest observed lag between a due time and the scheduler tick.",
		}),
		SchedulerTicks: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "tickd_scheduler_ticks_total",
			Help: "Number of scheduler ticks.",
		}),
		WorkerBusy: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "tickd_worker_busy",
			Help: "Number of busy workers.",
		}),
		AlertDeliveries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tickd_alert_deliveries_total",
			Help: "Alert delivery outcomes by target.",
		}, []string{"target", "result"}),
		FailurePoolActions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tickd_failure_pool_actions_total",
			Help: "Failure pool actions by action and source.",
		}, []string{"action", "source"}),
		FailureDigestTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tickd_failure_digest_total",
			Help: "Daily failure digest evaluations by result.",
		}, []string{"result"}),
		HTTPRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tickd_http_requests_total",
			Help: "HTTP API requests by method, route and status.",
		}, []string{"method", "path", "status"}),
		PurgedRuns: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "tickd_purged_runs_total",
			Help: "Terminal runs deleted by retention.",
		}),
	}
	reg.MustRegister(m.RunsTotal, m.RunDuration, m.SchedulerLag, m.SchedulerTicks,
		m.WorkerBusy, m.AlertDeliveries, m.FailurePoolActions, m.FailureDigestTotal,
		m.HTTPRequests, m.PurgedRuns)
	if st != nil {
		reg.MustRegister(&dbCollector{
			store:       st,
			logger:      logger,
			tasksDesc:   prometheus.NewDesc("tickd_tasks_total", "Active tasks by enabled state.", []string{"enabled"}, nil),
			queueDesc:   prometheus.NewDesc("tickd_queue_depth", "Queued runs.", nil, nil),
			runningDesc: prometheus.NewDesc("tickd_running", "Running runs.", nil, nil),
			openDesc:    prometheus.NewDesc("tickd_failure_pool_open", "Open failure pool items.", nil, nil),
		})
	}
	return m
}

// Handler returns the Prometheus scrape handler.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// ObserveRun records a completed run.
func (m *Metrics) ObserveRun(status, taskType string, duration time.Duration) {
	if m == nil {
		return
	}
	m.RunsTotal.WithLabelValues(status, taskType).Inc()
	m.RunDuration.WithLabelValues(taskType).Observe(duration.Seconds())
}

// ObserveFailurePoolAction records a failure pool state transition.
func (m *Metrics) ObserveFailurePoolAction(action, source string) {
	if m == nil {
		return
	}
	m.FailurePoolActions.WithLabelValues(action, source).Inc()
}

// ObserveFailureDigestResult records a daily digest evaluation result.
func (m *Metrics) ObserveFailureDigestResult(result string) {
	if m == nil {
		return
	}
	m.FailureDigestTotal.WithLabelValues(result).Inc()
}

type dbCollector struct {
	store  *store.SQLiteStore
	logger *slog.Logger

	tasksDesc   *prometheus.Desc
	queueDesc   *prometheus.Desc
	runningDesc *prometheus.Desc
	openDesc    *prometheus.Desc
}

func (c *dbCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.tasksDesc
	ch <- c.queueDesc
	ch <- c.runningDesc
	if c.openDesc != nil {
		ch <- c.openDesc
	}
}

func (c *dbCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, enabled := range []bool{true, false} {
		count, err := c.store.CountTasks(ctx, &enabled)
		if err != nil {
			c.logger.Warn("metrics: count tasks failed", "error", err)
			return
		}
		value := "false"
		if enabled {
			value = "true"
		}
		ch <- prometheus.MustNewConstMetric(c.tasksDesc, prometheus.GaugeValue, float64(count), value)
	}
	if count, err := c.store.CountQueued(ctx); err != nil {
		c.logger.Warn("metrics: count queued failed", "error", err)
	} else {
		ch <- prometheus.MustNewConstMetric(c.queueDesc, prometheus.GaugeValue, float64(count))
	}
	if count, err := c.store.CountRunning(ctx); err != nil {
		c.logger.Warn("metrics: count running failed", "error", err)
	} else {
		ch <- prometheus.MustNewConstMetric(c.runningDesc, prometheus.GaugeValue, float64(count))
	}
	if c.openDesc != nil {
		if count, err := c.store.CountOpenFailurePool(ctx); err != nil {
			c.logger.Warn("metrics: count open failure pool failed", "error", err)
		} else {
			ch <- prometheus.MustNewConstMetric(c.openDesc, prometheus.GaugeValue, float64(count))
		}
	}
}
