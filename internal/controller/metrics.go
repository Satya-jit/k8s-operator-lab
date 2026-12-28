package controller

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

// Metrics is what the reconciler reports about itself. An interface,
// not concrete counters, for two reasons: tests can assert "a Job was
// counted" without scraping a registry, and the reconciler stays
// ignorant of Prometheus — swapping the backend shouldn't touch
// reconcile logic.
//
// Deliberately no schedule name/namespace labels. Every label value
// is a new time series, and schedule names are unbounded user input;
// a few hundred schedules across namespaces turns into a cardinality
// bill. Per-schedule questions belong to status conditions and Events
// (Days 4-5). Metrics answer fleet questions: are backups being
// created at the usual rate, is pruning keeping up, did invalid specs
// spike after a deploy?
type Metrics interface {
	JobCreated()
	JobsPruned(count int)
	InvalidSchedule()
}

// noopMetrics is the default when nobody wires one in. Same pattern
// as the nil EventRecorder: observability must never be the reason a
// reconcile fails or a test needs boilerplate.
type noopMetrics struct{}

func (noopMetrics) JobCreated()      {}
func (noopMetrics) JobsPruned(int)   {}
func (noopMetrics) InvalidSchedule() {}

// prometheusMetrics holds the counters. Names follow the Prometheus
// convention: subsystem prefix, unit-free counter names ending in
// _total. Renaming one later breaks every dashboard and alert that
// references it, so treat these strings as API, same as condition
// reasons.
type prometheusMetrics struct {
	jobsCreated     prometheus.Counter
	jobsPruned      prometheus.Counter
	invalidSchedule prometheus.Counter
}

func (m *prometheusMetrics) JobCreated() { m.jobsCreated.Inc() }
func (m *prometheusMetrics) JobsPruned(n int) {
	if n > 0 {
		m.jobsPruned.Add(float64(n))
	}
}
func (m *prometheusMetrics) InvalidSchedule() { m.invalidSchedule.Inc() }

// NewPrometheusMetrics registers the counters on reg and returns the
// recorder. Registration is explicit, not an init() side effect, so
// tests get a fresh registry and main decides when metrics exist.
// Passing controller-runtime's registry (metrics.Registry) puts these
// on the same /metrics endpoint as the built-in reconcile metrics —
// one scrape target, not two.
func NewPrometheusMetrics(reg prometheus.Registerer) (Metrics, error) {
	m := &prometheusMetrics{
		jobsCreated: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "backupschedule_jobs_created_total",
			Help: "Backup Jobs created by the controller, across all schedules.",
		}),
		jobsPruned: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "backupschedule_jobs_pruned_total",
			Help: "Finished backup Jobs deleted by retention pruning.",
		}),
		invalidSchedule: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "backupschedule_invalid_schedule_total",
			Help: "Schedules that transitioned to an invalid cron expression.",
		}),
	}
	for _, c := range []prometheus.Collector{m.jobsCreated, m.jobsPruned, m.invalidSchedule} {
		if err := reg.Register(c); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// DefaultMetrics registers on controller-runtime's registry. main
// calls this once; a second call errors on duplicate registration,
// which is the correct outcome — two recorders would double-count.
func DefaultMetrics() (Metrics, error) {
	return NewPrometheusMetrics(metrics.Registry)
}
