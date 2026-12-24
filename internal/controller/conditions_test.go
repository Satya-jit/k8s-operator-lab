package controller

import (
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

func condition(t *testing.T, conditions []metav1.Condition, condType string) *metav1.Condition {
	t.Helper()
	found := meta.FindStatusCondition(conditions, condType)
	if found == nil {
		t.Fatalf("condition %s missing from %v", condType, conditions)
	}
	return found
}

func TestConditionsInvalidScheduleWins(t *testing.T) {
	// Even suspended with a failed Job behind it, a broken cron string is
	// the thing a human has to fix first, so it owns both conditions.
	got := evaluateConditions(nil, conditionInput{
		Generation:  3,
		Suspended:   true,
		ScheduleErr: errors.New("expected exactly 5 fields"),
		LastFailed:  "nightly-123",
	})
	ready := condition(t, got, backupv1alpha1.ConditionReady)
	degraded := condition(t, got, backupv1alpha1.ConditionDegraded)
	if ready.Status != metav1.ConditionFalse || ready.Reason != backupv1alpha1.ReasonInvalidSchedule {
		t.Fatalf("ready = %+v", ready)
	}
	if degraded.Status != metav1.ConditionTrue || degraded.Reason != backupv1alpha1.ReasonInvalidSchedule {
		t.Fatalf("degraded = %+v", degraded)
	}
	if ready.ObservedGeneration != 3 {
		t.Fatalf("observedGeneration = %d, want 3", ready.ObservedGeneration)
	}
}

func TestConditionsSuspendedIsNotDegraded(t *testing.T) {
	got := evaluateConditions(nil, conditionInput{Suspended: true})
	if c := condition(t, got, backupv1alpha1.ConditionReady); c.Status != metav1.ConditionFalse {
		t.Fatalf("suspended schedule must not be Ready: %+v", c)
	}
	if c := condition(t, got, backupv1alpha1.ConditionDegraded); c.Status != metav1.ConditionFalse {
		t.Fatalf("suspension is a choice, not a failure: %+v", c)
	}
}

func TestConditionsFailedJobDegradesButStaysReady(t *testing.T) {
	next := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	got := evaluateConditions(nil, conditionInput{LastFailed: "nightly-123", NextSchedule: &next})
	if c := condition(t, got, backupv1alpha1.ConditionReady); c.Status != metav1.ConditionTrue {
		t.Fatalf("next slot still fires, so Ready should hold: %+v", c)
	}
	degraded := condition(t, got, backupv1alpha1.ConditionDegraded)
	if degraded.Status != metav1.ConditionTrue || degraded.Reason != backupv1alpha1.ReasonBackupFailed {
		t.Fatalf("degraded = %+v", degraded)
	}
}

func TestConditionsKeepTransitionTimeWhenStatusHolds(t *testing.T) {
	first := evaluateConditions(nil, conditionInput{})
	stamp := condition(t, first, backupv1alpha1.ConditionReady).LastTransitionTime

	// Same status, different message: the transition time must not move,
	// or "Ready for 3 days" style alerts can never work.
	next := time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)
	second := evaluateConditions(first, conditionInput{NextSchedule: &next})
	if got := condition(t, second, backupv1alpha1.ConditionReady).LastTransitionTime; !got.Equal(&stamp) {
		t.Fatalf("transition time moved from %v to %v without a status flip", stamp, got)
	}

	flipped := evaluateConditions(second, conditionInput{Suspended: true})
	if got := condition(t, flipped, backupv1alpha1.ConditionReady); got.Status != metav1.ConditionFalse {
		t.Fatalf("expected Ready=False after suspend: %+v", got)
	}
}
