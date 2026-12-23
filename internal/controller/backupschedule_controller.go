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
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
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
// Day 3 scope: the first side effect. When a cron slot falls due, create
// exactly one backup Job for that slot — deterministic name, owner
// reference, no duplicates however often reconcile runs — and mirror the
// Jobs' state back into status. Retention/pruning is a later layer, so
// finished Jobs accumulate for now (bounded by spec.retention later).
type BackupScheduleReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Now is injectable so tests can pin the clock instead of sleeping.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules,verbs=get;list;watch
// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=backup.platform.dev,resources=backupschedules/finalizers,verbs=update
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create

func (r *BackupScheduleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	var schedule backupv1alpha1.BackupSchedule
	if err := r.Get(ctx, req.NamespacedName, &schedule); err != nil {
		// Deleted between enqueue and reconcile is normal, not an error:
		// the owner reference garbage-collects the Jobs for us.
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	now = now.UTC()

	jobs, err := r.listJobs(ctx, &schedule)
	if err != nil {
		return ctrl.Result{}, err
	}
	active, lastSuccess := summariseJobs(jobs)

	if schedule.Spec.Suspend {
		// Suspended means "keep the invite, cancel the reminders": clear
		// the next run so `kubectl get` never promises a backup that
		// won't happen. Running Jobs are left to finish.
		return ctrl.Result{}, r.patchStatus(ctx, &schedule, nil, active, lastSuccess)
	}

	parsed, err := cron.ParseStandard(schedule.Spec.Schedule)
	if err != nil {
		// A bad cron string is a user error, not a transient failure.
		// Returning the error would hot-loop with exponential backoff and
		// bury the real problem; instead wait for the spec to change,
		// which re-triggers reconcile via the watch. (Surfacing it as a
		// Degraded condition is a later layer.)
		logger.Error(err, "invalid schedule, waiting for spec change", "schedule", schedule.Spec.Schedule)
		return ctrl.Result{}, r.patchStatus(ctx, &schedule, nil, active, lastSuccess)
	}

	next := parsed.Next(now)

	if due, ok := lastDue(parsed, now, missedGrace); ok &&
		!due.Before(schedule.CreationTimestamp.Time) &&
		len(active) == 0 {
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
			active = append(active, jobName(schedule.Name, due))
			sort.Strings(active)
		}
	}

	if err := r.patchStatus(ctx, &schedule, &next, active, lastSuccess); err != nil {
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

// summariseJobs folds Job state into the two status facts users ask
// about: what is running now, and when did a backup last succeed.
func summariseJobs(jobs []batchv1.Job) (active []string, lastSuccess *metav1.Time) {
	for i := range jobs {
		job := &jobs[i]
		if job.Status.Succeeded > 0 && job.Status.CompletionTime != nil {
			if lastSuccess == nil || job.Status.CompletionTime.After(lastSuccess.Time) {
				t := *job.Status.CompletionTime
				lastSuccess = &t
			}
			continue
		}
		if jobFinished(job) {
			continue
		}
		active = append(active, job.Name)
	}
	sort.Strings(active)
	return active, lastSuccess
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
// measures.
func (r *BackupScheduleReconciler) patchStatus(ctx context.Context, schedule *backupv1alpha1.BackupSchedule, next *time.Time, active []string, lastSuccess *metav1.Time) error {
	var desiredNext *metav1.Time
	if next != nil {
		t := metav1.NewTime(*next)
		desiredNext = &t
	}
	if len(active) == 0 {
		active = nil
	}
	if timesEqual(schedule.Status.NextScheduleTime, desiredNext) &&
		timesEqual(schedule.Status.LastSuccessfulTime, lastSuccess) &&
		slices.Equal(schedule.Status.ActiveJobs, active) {
		return nil
	}
	patch := client.MergeFrom(schedule.DeepCopy())
	schedule.Status.NextScheduleTime = desiredNext
	schedule.Status.LastSuccessfulTime = lastSuccess
	schedule.Status.ActiveJobs = active
	return r.Status().Patch(ctx, schedule, patch)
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
