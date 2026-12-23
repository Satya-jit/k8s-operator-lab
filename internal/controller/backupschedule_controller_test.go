package controller

import (
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

func mustParse(t *testing.T, expr string) cron.Schedule {
	t.Helper()
	parsed, err := cron.ParseStandard(expr)
	if err != nil {
		t.Fatalf("parse %q: %v", expr, err)
	}
	return parsed
}

func TestLastDueWithinGrace(t *testing.T) {
	// Controller was down at 02:00, reconciles at 02:40: the slot is
	// still inside the one-hour grace window and must fire.
	parsed := mustParse(t, "0 2 * * *")
	now := time.Date(2026, 12, 23, 2, 40, 0, 0, time.UTC)
	due, ok := lastDue(parsed, now, missedGrace)
	if !ok {
		t.Fatal("expected a due slot within grace")
	}
	want := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	if !due.Equal(want) {
		t.Fatalf("due = %v, want %v", due, want)
	}
}

func TestLastDueNoBackfill(t *testing.T) {
	// Reconciling at 15:00 for a 02:00 schedule: that slot is stale.
	// Backfilling it would run a backup nobody asked for, hours late,
	// possibly against peak load.
	parsed := mustParse(t, "0 2 * * *")
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	if due, ok := lastDue(parsed, now, missedGrace); ok {
		t.Fatalf("expected no due slot, got %v", due)
	}
}

func TestLastDueEveryMinute(t *testing.T) {
	// The densest schedule must still return the latest slot, and the
	// iteration stays bounded by the grace window.
	parsed := mustParse(t, "* * * * *")
	now := time.Date(2026, 12, 23, 2, 40, 30, 0, time.UTC)
	due, ok := lastDue(parsed, now, missedGrace)
	if !ok {
		t.Fatal("expected a due slot")
	}
	want := time.Date(2026, 12, 23, 2, 40, 0, 0, time.UTC)
	if !due.Equal(want) {
		t.Fatalf("due = %v, want %v", due, want)
	}
}

func TestJobNameDeterministicAndBounded(t *testing.T) {
	due := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	if a, b := jobName("nightly", due), jobName("nightly", due); a != b {
		t.Fatalf("same slot produced two names: %q, %q", a, b)
	}
	if got := jobName("nightly", due); !strings.HasPrefix(got, "nightly-") {
		t.Fatalf("unexpected job name %q", got)
	}

	long := strings.Repeat("a", 100)
	name := jobName(long, due)
	if len(name) > 63 {
		t.Fatalf("job name too long (%d chars): %q", len(name), name)
	}
	// Two different long names sharing a prefix must not collide.
	other := jobName(strings.Repeat("a", 99)+"b", due)
	if name == other {
		t.Fatalf("long names collided: %q", name)
	}
}

func TestDesiredJobOwnerAndShape(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := backupv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add to scheme: %v", err)
	}
	r := &BackupScheduleReconciler{Scheme: scheme}
	schedule := &backupv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly-app-backup",
			Namespace: "demo",
			UID:       types.UID("test-uid"),
		},
		Spec: backupv1alpha1.BackupScheduleSpec{
			Schedule: "0 2 * * *",
			Target:   backupv1alpha1.BackupTarget{Kind: "StatefulSet", Name: "app-db"},
			Image:    "example/backup-tool:v1",
		},
	}
	due := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)

	job, err := r.desiredJob(schedule, due)
	if err != nil {
		t.Fatalf("desiredJob: %v", err)
	}
	if job.Namespace != schedule.Namespace {
		t.Fatalf("job namespace %q, want %q (owner refs cannot cross namespaces)",
			job.Namespace, schedule.Namespace)
	}
	if len(job.OwnerReferences) != 1 {
		t.Fatalf("expected exactly one owner reference, got %d", len(job.OwnerReferences))
	}
	owner := job.OwnerReferences[0]
	if owner.UID != schedule.UID || owner.Controller == nil || !*owner.Controller {
		t.Fatalf("owner reference is not a controller reference to the schedule: %+v", owner)
	}
	if job.Labels[scheduleUIDLabel] != string(schedule.UID) {
		t.Fatalf("missing schedule-uid label: %v", job.Labels)
	}
	if got := job.Annotations[scheduledTimeAnnotation]; got != "2026-12-23T02:00:00Z" {
		t.Fatalf("scheduled-time annotation = %q", got)
	}
}
