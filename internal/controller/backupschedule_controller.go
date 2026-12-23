package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

// BackupScheduleReconciler reconciles a BackupSchedule object.
//
// Day 2 scope: prove the loop end to end without side effects. The reconciler
// reads the desired schedule, computes the next fire time, publishes it in
// status, and requeues itself for that moment. Creating backup Jobs is the
// next layer; keeping this step side-effect free makes the level-triggered
// contract easy to test: same spec in, same status out, however often we run.
type BackupScheduleReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Now is injectable so tests can pin the clock instead of sleeping.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules,verbs=get;list;watch
// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules/finalizers,verbs=update

func (r *BackupScheduleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var schedule backupv1alpha1.BackupSchedule
	if err := r.Get(ctx, req.NamespacedName, &schedule); err != nil {
		// Deleted between enqueue and reconcile is normal, not an error:
		// owner references garbage-collect children, nothing to clean up yet.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}

	if schedule.Spec.Suspend {
		// Suspended means "keep the invite, cancel the reminders": clear the
		// next run so `kubectl get` never promises a backup that won't happen.
		return ctrl.Result{}, r.patchStatus(ctx, &schedule, nil)
	}

	next, err := nextRun(schedule.Spec.Schedule, now)
	if err != nil {
		// A bad cron string is a user error, not a transient failure.
		// Returning the error would hot-loop with exponential backoff and
		// bury the real problem; instead surface it in status (conditions
		// land in a later layer) and wait for the spec to change, which
		// re-triggers reconcile via the watch.
		logger.Error(err, "invalid schedule, waiting for spec change", "schedule", schedule.Spec.Schedule)
		return ctrl.Result{}, r.patchStatus(ctx, &schedule, nil)
	}

	if err := r.patchStatus(ctx, &schedule, &next); err != nil {
		return ctrl.Result{}, err
	}

	// Requeue exactly when the next backup is due, but cap the wait: a
	// monthly schedule would otherwise sleep through clock skew, missed
	// watches and controller upgrades. Level-triggered + periodic resync
	// is the safety net; the cap is how often we check the net.
	wait := time.Until(next)
	if r.Now != nil {
		wait = next.Sub(now)
	}
	const maxWait = time.Hour
	if wait > maxWait {
		wait = maxWait
	}
	if wait < 0 {
		wait = 0
	}
	return ctrl.Result{RequeueAfter: wait}, nil
}

// nextRun parses a standard 5-field cron expression and returns the first
// fire time strictly after now, in UTC. UTC everywhere is deliberate: cron
// in local time breaks twice a year at DST transitions, and a backup that
// runs twice (or never) on those nights is a classic production incident.
func nextRun(expr string, now time.Time) (time.Time, error) {
	parsed, err := cron.ParseStandard(expr)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse schedule %q: %w", expr, err)
	}
	return parsed.Next(now.UTC()), nil
}

// patchStatus writes NextScheduleTime via the status subresource only when
// it actually changed. Unconditional status writes on every reconcile would
// bump resourceVersion, re-trigger the watch, and self-sustain a hot loop —
// the operator equivalent of a thermostat that heats the room it measures.
func (r *BackupScheduleReconciler) patchStatus(ctx context.Context, schedule *backupv1alpha1.BackupSchedule, next *time.Time) error {
	var desired *metav1.Time
	if next != nil {
		t := metav1.NewTime(*next)
		desired = &t
	}
	current := schedule.Status.NextScheduleTime
	if (current == nil && desired == nil) ||
		(current != nil && desired != nil && current.Time.Equal(desired.Time)) {
		return nil
	}
	patch := client.MergeFrom(schedule.DeepCopy())
	schedule.Status.NextScheduleTime = desired
	return r.Status().Patch(ctx, schedule, patch)
}

// SetupWithManager registers the controller with the manager. Watching only
// BackupSchedule for now; the Jobs layer will add Owns(&batchv1.Job{}).
func (r *BackupScheduleReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&backupv1alpha1.BackupSchedule{}).
		Named("backupschedule").
		Complete(r)
}
