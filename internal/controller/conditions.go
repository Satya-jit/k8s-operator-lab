package controller

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

// conditionInput is everything the condition logic is allowed to look at.
// Keeping it a plain struct means the rules below can be tested without a
// cluster, a fake client, or a clock that moves while the test runs.
type conditionInput struct {
	Generation   int64
	Suspended    bool
	ScheduleErr  error
	ActiveJobs   int
	LastFailed   string // name of the most recent failed Job, "" if none
	NextSchedule *time.Time
}

// evaluateConditions folds one reconcile's facts into Ready and Degraded.
//
// The two answer different questions, and mixing them up is how dashboards
// end up lying. Ready asks "will the next backup happen on its own?"
// Degraded asks "is something already wrong that a human should see?"
// A suspended schedule is not ready, but it is not degraded either —
// somebody asked for that. A schedule whose last Job failed is degraded,
// yet still ready: the next slot will fire without anyone touching it.
func evaluateConditions(existing []metav1.Condition, in conditionInput) []metav1.Condition {
	conditions := make([]metav1.Condition, len(existing))
	copy(conditions, existing)

	ready := metav1.Condition{
		Type:               backupv1alpha1.ConditionReady,
		ObservedGeneration: in.Generation,
	}
	degraded := metav1.Condition{
		Type:               backupv1alpha1.ConditionDegraded,
		ObservedGeneration: in.Generation,
	}

	switch {
	case in.ScheduleErr != nil:
		// The one case that needs a human edit before anything else can
		// happen, so it wins over every other signal.
		ready.Status = metav1.ConditionFalse
		ready.Reason = backupv1alpha1.ReasonInvalidSchedule
		ready.Message = fmt.Sprintf("schedule is not a valid cron expression: %v", in.ScheduleErr)
		degraded.Status = metav1.ConditionTrue
		degraded.Reason = backupv1alpha1.ReasonInvalidSchedule
		degraded.Message = ready.Message
	case in.Suspended:
		ready.Status = metav1.ConditionFalse
		ready.Reason = backupv1alpha1.ReasonSuspended
		ready.Message = "scheduling is suspended; existing Jobs are left to finish"
		degraded.Status = metav1.ConditionFalse
		degraded.Reason = backupv1alpha1.ReasonSuspended
		degraded.Message = "suspended by request, not by failure"
	case in.LastFailed != "":
		ready.Status = metav1.ConditionTrue
		ready.Reason = backupv1alpha1.ReasonScheduleActive
		ready.Message = readyMessage(in)
		degraded.Status = metav1.ConditionTrue
		degraded.Reason = backupv1alpha1.ReasonBackupFailed
		degraded.Message = fmt.Sprintf("most recent backup Job %s failed; the next slot will still run", in.LastFailed)
	default:
		ready.Status = metav1.ConditionTrue
		ready.Reason = backupv1alpha1.ReasonScheduleActive
		ready.Message = readyMessage(in)
		degraded.Status = metav1.ConditionFalse
		degraded.Reason = backupv1alpha1.ReasonScheduleActive
		degraded.Message = "no failures observed"
	}

	// SetStatusCondition only moves LastTransitionTime when Status flips.
	// Writing it by hand on every reconcile would make the condition look
	// freshly changed forever and break anything alerting on its age.
	meta.SetStatusCondition(&conditions, ready)
	meta.SetStatusCondition(&conditions, degraded)
	return conditions
}

func readyMessage(in conditionInput) string {
	if in.ActiveJobs > 0 {
		return fmt.Sprintf("%d backup Job(s) running", in.ActiveJobs)
	}
	if in.NextSchedule != nil {
		return fmt.Sprintf("next backup at %s", in.NextSchedule.UTC().Format(time.RFC3339))
	}
	return "schedule is active"
}

// conditionChanged reports whether a condition's status/reason pair is new,
// which is the moment an Event is worth emitting. Events on every
// reconcile just inflate the count on a deduplicated Event object and
// teach people to ignore `kubectl describe`.
func conditionChanged(existing []metav1.Condition, condType, reason string) bool {
	current := meta.FindStatusCondition(existing, condType)
	return current == nil || current.Reason != reason
}
