package controller

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"

	"github.com/prometheus/client_golang/prometheus"
)

func counterValue(t *testing.T, reg *prometheus.Registry, name string) float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, f := range families {
		if f.GetName() == name {
			var total float64
			for _, m := range f.GetMetric() {
				total += m.GetCounter().GetValue()
			}
			return total
		}
	}
	t.Fatalf("metric %s not registered", name)
	return 0
}

func TestPrometheusMetricsCounts(t *testing.T) {
	reg := prometheus.NewRegistry()
	m, err := NewPrometheusMetrics(reg)
	if err != nil {
		t.Fatalf("register: %v", err)
	}

	m.JobCreated()
	m.JobCreated()
	m.JobsPruned(3)
	m.JobsPruned(0) // pruning nothing must not move the counter
	m.InvalidSchedule()

	if got := counterValue(t, reg, "backupschedule_jobs_created_total"); got != 2 {
		t.Errorf("jobs_created = %v, want 2", got)
	}
	if got := counterValue(t, reg, "backupschedule_jobs_pruned_total"); got != 3 {
		t.Errorf("jobs_pruned = %v, want 3", got)
	}
	if got := counterValue(t, reg, "backupschedule_invalid_schedule_total"); got != 1 {
		t.Errorf("invalid_schedule = %v, want 1", got)
	}
}

func TestPrometheusMetricsDuplicateRegistrationFails(t *testing.T) {
	reg := prometheus.NewRegistry()
	if _, err := NewPrometheusMetrics(reg); err != nil {
		t.Fatalf("first register: %v", err)
	}
	// A second recorder on the same registry would double-count.
	// Failing loudly at startup beats quietly wrong dashboards.
	if _, err := NewPrometheusMetrics(reg); err == nil {
		t.Fatal("second registration should error, got nil")
	}
}

func TestNoopMetricsIsSafe(t *testing.T) {
	var m Metrics = noopMetrics{}
	m.JobCreated()
	m.JobsPruned(5)
	m.InvalidSchedule()
}

type countingMetrics struct {
	created, pruned, invalid int
}

func (c *countingMetrics) JobCreated()      { c.created++ }
func (c *countingMetrics) JobsPruned(n int) { c.pruned += n }
func (c *countingMetrics) InvalidSchedule() { c.invalid++ }

// A broken schedule reconciles on every resync. The counter must
// record the transition into broken, not every look at it —
// otherwise the metric measures resync frequency, not breakage.
func TestInvalidScheduleCountedOncePerTransition(t *testing.T) {
	schedule := testSchedule()
	schedule.Spec.Schedule = "not a cron"
	schedule.Finalizers = []string{"backup.platform.dev/finalizer"}

	r, _ := fakeReconciler(t, schedule)
	counts := &countingMetrics{}
	r.Metrics = counts
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "nightly", Namespace: "demo"}}

	for i := 0; i < 2; i++ {
		if _, err := r.Reconcile(context.Background(), req); err != nil {
			t.Fatalf("reconcile %d: %v", i, err)
		}
	}
	if counts.invalid != 1 {
		t.Fatalf("invalid counted %d times across 2 reconciles, want 1", counts.invalid)
	}
}
