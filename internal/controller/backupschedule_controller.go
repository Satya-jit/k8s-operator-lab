package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

const (
	// scheduleUIDLabel ties a Job to its BackupSchedule. UID, not name:
	// label values cap at 63 chars and names can be reused after deletion,
	// UIDs cannot — a recreated schedule must never adopt stale Jobs.
	scheduleUIDLabel = "backup.platform.dev/schedule-uid"
	// scheduledTimeAnnotation records which cron slot a Job belongs to,
	// as opposed to when it actually started (they differ after downtime).
	scheduledTimeAnnotation = "backup.platform.dev/scheduled-time"

	// missedGrace is how late a slot may still fire. Controller down at
	// 02:00, back at 02:40: run the backup. Back next Tuesday: do not
	// backfill a week of stale slots — CronJob calls this
	// startingDeadlineSeconds, same idea.
	missedGrace = time.Hour
)

// BackupScheduleReconciler reconciles a BackupSchedule object.
//
// Day 5 scope: clean up after yourself. A finalizer holds the schedule
// until its Jobs are deleted in order, and retention pruning (see
// retention.go) stops finished Jobs piling up forever. Conditions and
// Events from Day 4 still say how it's going.
type BackupScheduleReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Recorder emits Events on transitions (Job created, schedule broken).
	// Optional: nil in tests that don't care, guarded at every use.
	Recorder record.EventRecorder
	// Metrics counts fleet-level facts (Jobs created/pruned, invalid
	// specs). Optional: nil means noop, same deal as Recorder.
	Metrics Metrics
	// Now is injectable so tests can pin the clock instead of sleeping.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

func (r *BackupScheduleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var schedule backupv1alpha1.BackupSchedule
	if err := r.Get(ctx, req.NamespacedName, &schedule); err != nil {
		// Gone between enqueue and reconcile is normal, not an error.
		// If it had our finalizer, handleDeletion already ran before
		// the object could actually disappear.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	now = now.UTC()

	if !schedule.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, r.handleDeletion(ctx, &schedule)
	}
	if controllerutil.AddFinalizer(&schedule, backupv1alpha1.FinalizerName) {
		// First sight of this schedule: register the finalizer before
		// creating anything, then requeue. Doing the rest of the
		// reconcile on a stale resourceVersion invites conflicts for
		// no benefit — the watch fires again straight away.
		if err := r.Update(ctx, &schedule); err != nil {
			return ctrl.Result{}, fmt.Errorf("add finalizer: %w", err)
		}
		return ctrl.Result{Requeue: true}, nil
	}

	jobs, err := r.listJobs(ctx, &schedule)
	if err != nil {
		return ctrl.Result{}, err
	}
	// Housekeeping runs on every path, suspended and broken-cron
	// included: pausing a schedule shouldn't freeze its old Jobs in
	// place forever. Prune before summarising so status never points
	// at a Job we just deleted.
	jobs, err = r.pruneJobs(ctx, &schedule, jobs)
	if err != nil {
		return ctrl.Result{}, err
	}
	summary := summariseJobs(jobs)

	if schedule.Spec.Suspend {
		// Suspended means "keep the invite, cancel the reminders": clear
		// the next run so `kubectl get` never promises a backup that
		// won't happen. Running Jobs are left to finish.
		conditions := evaluateConditions(schedule.Status.Conditions, conditionInput{
			Generation: schedule.Generation, Suspended: true, ActiveJobs: len(summary.active),
			LastFailed: summary.lastFailed,
		})
		return ctrl.Result{}, r.patchStatus(ctx, &schedule, nil, summary, conditions)
	}

	parsed, err := cron.ParseStandard(schedule.Spec.Schedule)
	if err != nil {
		// A bad cron string is a user error, not a transient failure.
		// Returning the error would hot-loop with exponential backoff and
		// bury the real problem; instead wait for the spec to change,
		// which re-triggers reconcile via the watch. It still surfaces
		// as Ready=False / Degraded=True below, so nobody has to guess.
		logger.Error(err, "invalid schedule, waiting for spec change", "schedule", schedule.Spec.Schedule)
		if conditionChanged(schedule.Status.Conditions, backupv1alpha1.ConditionDegraded, backupv1alpha1.ReasonInvalidSchedule) {
			// Count transitions, not reconciles. A broken schedule
			// reconciles on every resync; counting those would make
			// the metric mean "how long has it been broken", which
			// the condition's transition time already says.
			r.metrics().InvalidSchedule()
			r.event(&schedule, corev1.EventTypeWarning, backupv1alpha1.ReasonInvalidSchedule,
				"schedule %q is not a valid cron expression: %v", schedule.Spec.Schedule, err)
		}
		conditions := evaluateConditions(schedule.Status.Conditions, conditionInput{
			Generation: schedule.Generation, ScheduleErr: err, ActiveJobs: len(summary.active),
			LastFailed: summary.lastFailed,
		})
		return ctrl.Result{}, r.patchStatus(ctx, &schedule, nil, summary, conditions)
	}

	next := parsed.Next(now)

	if due, ok := lastDue(parsed, now, missedGrace); ok &&
		!due.Before(schedule.CreationTimestamp.Time) &&
		len(summary.active) == 0 {
		// Concurrency policy: Forbid, like CronJob. A backup still
		// running when the next slot fires means the previous run is
		// slow or stuck; piling a second one onto the same target
		// makes both slower and the artefacts ambiguous. Skip the
		// slot, the next one retries. The creation-time guard stops a
		// schedule applied at 02:05 from instantly "catching up" the
		// 02:00 slot it never existed for.
		created, err := r.ensureJob(ctx, &schedule, due)
		if err != nil {
			return ctrl.Result{}, err
		}
		if created {
			r.metrics().JobCreated()
			summary.active = append(summary.active, jobName(schedule.Name, due))
			sort.Strings(summary.active)
			r.event(&schedule, corev1.EventTypeNormal, "BackupJobCreated",
				"created backup Job %s for slot %s", jobName(schedule.Name, due), due.UTC().Format(time.RFC3339))
		}
	}

	conditions := evaluateConditions(schedule.Status.Conditions, conditionInput{
		Generation: schedule.Generation, ActiveJobs: len(summary.active),
		LastFailed: summary.lastFailed, NextSchedule: &next,
	})
	if err := r.patchStatus(ctx, &schedule, &next, summary, conditions); err != nil {
		return ctrl.Result{}, err
	}

	// Requeue exactly when the next backup is due, but cap the wait: a
	// monthly schedule would otherwise sleep through clock skew, missed
	// watches and controller upgrades. Level-triggered + periodic resync
	// is the safety net; the cap is how often we check the net.
	wait := next.Sub(now)
	const maxWait = time.Hour
	if wait > maxWait {
		wait = maxWait
	}
	if wait < 0 {
		wait = 0
	}
	return ctrl.Result{RequeueAfter: wait}, nil
}

// handleDeletion runs while the schedule is terminating. The owner
// reference would garbage-collect the Jobs anyway, so be honest about
// what the finalizer buys: order and proof. Jobs (and their pods) go
// first, while the schedule still exists to be looked at, and the
// finalizer only comes off once they're actually gone. The day an
// external artefact needs cleaning up — a snapshot, a bucket prefix —
// this is the hook it hangs off, and by then the pattern is proven.
//
// The cost is real too: if this controller is down, deletion stalls
// until it's back. A finalizer is a promise that someone is home.
func (r *BackupScheduleReconciler) handleDeletion(ctx context.Context, schedule *backupv1alpha1.BackupSchedule) error {
	if !controllerutil.ContainsFinalizer(schedule, backupv1alpha1.FinalizerName) {
		return nil // not ours to hold up
	}
	jobs, err := r.listJobs(ctx, schedule)
	if err != nil {
		return err
	}
	for i := range jobs {
		if err := r.deleteJob(ctx, &jobs[i]); err != nil {
			return err
		}
	}
	// Jobs deleted above may still be terminating (pods shutting
	// down). Removing the finalizer now would let the schedule vanish
	// while its Jobs linger — exactly what the finalizer exists to
	// prevent. Wait for the list to come back empty; Owns() requeues
	// us as each Job disappears.
	if len(jobs) > 0 {
		return nil
	}
	controllerutil.RemoveFinalizer(schedule, backupv1alpha1.FinalizerName)
	if err := r.Update(ctx, schedule); err != nil {
		return fmt.Errorf("remove finalizer: %w", err)
	}
	return nil
}

// pruneJobs deletes finished Jobs beyond spec.retention and returns
// the survivors. Which Jobs go is retention.go's decision; this is
// just the doing, plus one Event so `kubectl describe` shows the
// housekeeping happened.
func (r *BackupScheduleReconciler) pruneJobs(ctx context.Context, schedule *backupv1alpha1.BackupSchedule, jobs []batchv1.Job) ([]batchv1.Job, error) {
	prune := jobsToPrune(jobs, schedule.Spec.Retention)
	if len(prune) == 0 {
		return jobs, nil
	}
	doomed := make(map[string]bool, len(prune))
	for _, name := range prune {
		doomed[name] = true
	}
	kept := make([]batchv1.Job, 0, len(jobs)-len(prune))
	for i := range jobs {
		if !doomed[jobs[i].Name] {
			kept = append(kept, jobs[i])
			continue
		}
		if err := r.deleteJob(ctx, &jobs[i]); err != nil {
			return nil, err
		}
	}
	r.metrics().JobsPruned(len(prune))
	r.event(schedule, corev1.EventTypeNormal, "BackupJobsPruned",
		"pruned %d finished backup Job(s), keeping the newest %d", len(prune), schedule.Spec.Retention)
	return kept, nil
}

// deleteJob deletes one Job with background propagation, so its pods
// go with it. The API default is orphaning for some object types,
// which would leave backup pods running with no Job to own them —
// the exact mess cleanup is supposed to prevent. Already-gone is
// success: reconcile is level-triggered and may repeat itself.
func (r *BackupScheduleReconciler) deleteJob(ctx context.Context, job *batchv1.Job) error {
	propagation := metav1.DeletePropagationBackground
	if err := r.Delete(ctx, job, &client.DeleteOptions{PropagationPolicy: &propagation}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("delete backup job %s: %w", job.Name, err)
	}
	return nil
}

// lastDue returns the most recent cron fire time in (now-grace, now], if
// any. Iterating Next() from the start of the window is bounded by the
// grace period: an every-minute schedule with a one-hour grace is ~60
// steps, and sparser schedules are fewer.
func lastDue(parsed cron.Schedule, now time.Time, grace time.Duration) (time.Time, bool) {
	windowStart := now.Add(-grace)
	candidate := parsed.Next(windowStart.Add(-time.Second))
	if candidate.After(now) {
		return time.Time{}, false
	}
	for {
		next := parsed.Next(candidate)
		if next.After(now) {
			return candidate, true
		}
		candidate = next
	}
}

// jobName is deterministic per (schedule, slot): reconcile can run any
// number of times, on any replica, and always converges on the same Job
// name. That, plus AlreadyExists being success, is the idempotency story
// — no lock, no "did I already run this?" state to keep in sync.
func jobName(scheduleName string, due time.Time) string {
	suffix := fmt.Sprintf("-%d", due.Unix())
	name := scheduleName + suffix
	if len(name) <= 63 {
		return name
	}
	// Long schedule names: keep a readable prefix, disambiguate with a
	// hash of the full name, keep the slot suffix intact.
	sum := sha256.Sum256([]byte(scheduleName))
	return scheduleName[:40] + "-" + hex.EncodeToString(sum[:4]) + suffix
}

// desiredJob builds the backup Job for one slot. Pure function of the
// schedule and slot time, so it is unit-testable without a cluster.
func (r *BackupScheduleReconciler) desiredJob(schedule *backupv1alpha1.BackupSchedule, due time.Time) (*batchv1.Job, error) {
	labels := map[string]string{
		"app.kubernetes.io/managed-by": "backupschedule-operator",
		scheduleUIDLabel:               string(schedule.UID),
	}
	backoffLimit := int32(2)
	completions := int32(1)
	parallelism := int32(1)

	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName(schedule.Name, due),
			Namespace: schedule.Namespace,
			Labels:    labels,
			Annotations: map[string]string{
				scheduledTimeAnnotation: due.UTC().Format(time.RFC3339),
			},
		},
		Spec: batchv1.JobSpec{
			// A backup that fails twice in a row is telling you
			// something (credentials, storage, target gone); retrying
			// forever just delays the alert. Fail, surface, move on.
			BackoffLimit: &backoffLimit,
			Completions:  &completions,
			Parallelism:  &parallelism,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{{
						Name:  "backup",
						Image: schedule.Spec.Image,
						Args:  schedule.Spec.Args,
						Env: []corev1.EnvVar{
							{Name: "TARGET_KIND", Value: schedule.Spec.Target.Kind},
							{Name: "TARGET_NAME", Value: schedule.Spec.Target.Name},
							{Name: "SCHEDULED_TIME", Value: due.UTC().Format(time.RFC3339)},
						},
						// Requests, not limits: the scheduler must place
						// this somewhere sane, but a backup compressing
						// a large dump should burst, not OOMKill.
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("100m"),
								corev1.ResourceMemory: resource.MustParse("128Mi"),
							},
						},
					}},
				},
			},
		},
	}

	// Owner reference = free lifecycle: deleting the BackupSchedule
	// garbage-collects its Jobs, and Owns() below routes Job changes
	// back to this reconciler. Same namespace only — cross-namespace
	// owners are silently ignored by the garbage collector.
	if err := ctrl.SetControllerReference(schedule, job, r.Scheme); err != nil {
		return nil, fmt.Errorf("set owner reference: %w", err)
	}
	return job, nil
}

// ensureJob creates the slot's Job if it does not exist yet. Reports
// whether this call created it.
func (r *BackupScheduleReconciler) ensureJob(ctx context.Context, schedule *backupv1alpha1.BackupSchedule, due time.Time) (bool, error) {
	job, err := r.desiredJob(schedule, due)
	if err != nil {
		return false, err
	}
	if err := r.Create(ctx, job); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Another reconcile (or a previous life of this one)
			// already created it. Deterministic name doing its job.
			return false, nil
		}
		return false, fmt.Errorf("create backup job %s: %w", job.Name, err)
	}
	return true, nil
}

func (r *BackupScheduleReconciler) listJobs(ctx context.Context, schedule *backupv1alpha1.BackupSchedule) ([]batchv1.Job, error) {
	var jobs batchv1.JobList
	if err := r.List(ctx, &jobs,
		client.InNamespace(schedule.Namespace),
		client.MatchingLabels{scheduleUIDLabel: string(schedule.UID)},
	); err != nil {
		return nil, fmt.Errorf("list backup jobs: %w", err)
	}
	return jobs.Items, nil
}

// jobSummary is the slice of Job state status actually mirrors.
type jobSummary struct {
	active      []string
	lastSuccess *metav1.Time
	// lastFailed is the newest failed Job's name, but only while it is
	// newer than the last success. An old failure followed by a good run
	// is history, not a current problem, so it must not keep Degraded on.
	lastFailed string
}

// summariseJobs folds Job state into what users ask about: what is running
// now, when did a backup last succeed, and is the latest word a failure?
func summariseJobs(jobs []batchv1.Job) jobSummary {
	var summary jobSummary
	var lastFailure *metav1.Time
	for i := range jobs {
		job := &jobs[i]
		if job.Status.Succeeded > 0 && job.Status.CompletionTime != nil {
			if summary.lastSuccess == nil || job.Status.CompletionTime.After(summary.lastSuccess.Time) {
				t := *job.Status.CompletionTime
				summary.lastSuccess = &t
			}
			continue
		}
		if jobFinished(job) {
			// Failed Jobs carry no completion time guarantee across
			// versions, so fall back to creation time for ordering.
			failedAt := job.CreationTimestamp
			for _, c := range job.Status.Conditions {
				if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
					failedAt = c.LastTransitionTime
				}
			}
			if lastFailure == nil || failedAt.After(lastFailure.Time) {
				t := failedAt
				lastFailure = &t
				summary.lastFailed = job.Name
			}
			continue
		}
		summary.active = append(summary.active, job.Name)
	}
	if summary.lastSuccess != nil && lastFailure != nil &&
		!lastFailure.After(summary.lastSuccess.Time) {
		summary.lastFailed = ""
	}
	sort.Strings(summary.active)
	return summary
}

func jobFinished(job *batchv1.Job) bool {
	for _, c := range job.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) &&
			c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// patchStatus writes status via the status subresource only when it
// actually changed. Unconditional status writes on every reconcile would
// bump resourceVersion, re-trigger the watch, and self-sustain a hot
// loop — the operator equivalent of a thermostat that heats the room it
// measures. Conditions take part in the comparison; evaluateConditions
// keeps their transition times stable, so an unchanged verdict compares
// equal and stays unwritten.
func (r *BackupScheduleReconciler) patchStatus(ctx context.Context, schedule *backupv1alpha1.BackupSchedule, next *time.Time, summary jobSummary, conditions []metav1.Condition) error {
	var desiredNext *metav1.Time
	if next != nil {
		t := metav1.NewTime(*next)
		desiredNext = &t
	}
	active := summary.active
	if len(active) == 0 {
		active = nil
	}
	if timesEqual(schedule.Status.NextScheduleTime, desiredNext) &&
		timesEqual(schedule.Status.LastSuccessfulTime, summary.lastSuccess) &&
		slices.Equal(schedule.Status.ActiveJobs, active) &&
		conditionsEqual(schedule.Status.Conditions, conditions) {
		return nil
	}
	patch := client.MergeFrom(schedule.DeepCopy())
	schedule.Status.NextScheduleTime = desiredNext
	schedule.Status.LastSuccessfulTime = summary.lastSuccess
	schedule.Status.ActiveJobs = active
	schedule.Status.Conditions = conditions
	return r.Status().Patch(ctx, schedule, patch)
}

func conditionsEqual(a, b []metav1.Condition) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Status != b[i].Status ||
			a[i].Reason != b[i].Reason || a[i].Message != b[i].Message ||
			a[i].ObservedGeneration != b[i].ObservedGeneration ||
			!a[i].LastTransitionTime.Equal(&b[i].LastTransitionTime) {
			return false
		}
	}
	return true
}

// metrics returns the wired recorder, or a noop. Callers never
// nil-check; observability shouldn't sprinkle conditionals through
// the reconcile path.
func (r *BackupScheduleReconciler) metrics() Metrics {
	if r.Metrics == nil {
		return noopMetrics{}
	}
	return r.Metrics
}

// event is a nil-safe wrapper: tests construct the reconciler without a
// recorder, and an Event must never be the reason a reconcile fails.
func (r *BackupScheduleReconciler) event(schedule *backupv1alpha1.BackupSchedule, eventType, reason, format string, args ...any) {
	if r.Recorder == nil {
		return
	}
	r.Recorder.Eventf(schedule, eventType, reason, format, args...)
}

func timesEqual(a, b *metav1.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Time.Equal(b.Time)
}

// SetupWithManager registers the controller with the manager. Owns()
// means a Job finishing (or failing) requeues its BackupSchedule, so
// status.lastSuccessfulTime updates within seconds, not at the next
// hourly resync.
func (r *BackupScheduleReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&backupv1alpha1.BackupSchedule{}).
		Owns(&batchv1.Job{}).
		Named("backupschedule").
		Complete(r)
}
