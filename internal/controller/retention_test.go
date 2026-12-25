package controller

import (
	"reflect"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

var retentionBase = time.Date(2026, 12, 25, 2, 0, 0, 0, time.UTC)

// finishedJob builds a Job that ended `hoursAgo` before the base time.
func finishedJob(name string, hoursAgo int, succeeded bool) batchv1.Job {
	at := metav1.NewTime(retentionBase.Add(-time.Duration(hoursAgo) * time.Hour))
	job := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: at}}
	if succeeded {
		job.Status.Succeeded = 1
		job.Status.CompletionTime = &at
		job.Status.Conditions = []batchv1.JobCondition{{
			Type: batchv1.JobComplete, Status: corev1.ConditionTrue, LastTransitionTime: at,
		}}
	} else {
		job.Status.Failed = 3
		job.Status.Conditions = []batchv1.JobCondition{{
			Type: batchv1.JobFailed, Status: corev1.ConditionTrue, LastTransitionTime: at,
		}}
	}
	return job
}

func TestJobsToPruneKeepsNewestRetention(t *testing.T) {
	jobs := []batchv1.Job{
		finishedJob("run-1h", 1, true),
		finishedJob("run-2h", 2, true),
		finishedJob("run-3h", 3, true),
		finishedJob("run-4h", 4, true),
	}
	got := jobsToPrune(jobs, 2)
	want := []string{"run-3h", "run-4h"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("jobsToPrune = %v, want %v", got, want)
	}
}

func TestJobsToPruneNeverTouchesRunningJobs(t *testing.T) {
	running := batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "run-now"}}
	jobs := []batchv1.Job{
		running,
		finishedJob("run-1h", 1, true),
		finishedJob("run-2h", 2, true),
	}
	got := jobsToPrune(jobs, 1)
	want := []string{"run-2h"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("jobsToPrune = %v, want %v (running Job must survive)", got, want)
	}
}

func TestJobsToPruneKeepsLastSuccessThroughFailureFlood(t *testing.T) {
	// Three failures after the last good run, retention 2. Keeping
	// only the newest two would delete the last success, and with it
	// the schedule's memory of ever having worked.
	jobs := []batchv1.Job{
		finishedJob("fail-1h", 1, false),
		finishedJob("fail-2h", 2, false),
		finishedJob("fail-3h", 3, false),
		finishedJob("good-4h", 4, true),
		finishedJob("good-5h", 5, true),
	}
	got := jobsToPrune(jobs, 2)
	want := []string{"fail-3h", "good-5h"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("jobsToPrune = %v, want %v (newest success kept past the budget)", got, want)
	}
}

func TestJobsToPruneUnderBudgetAndBadRetention(t *testing.T) {
	jobs := []batchv1.Job{finishedJob("run-1h", 1, true)}
	if got := jobsToPrune(jobs, 7); got != nil {
		t.Fatalf("under budget: jobsToPrune = %v, want nil", got)
	}
	// Retention 0 shouldn't mean "delete everything".
	jobs = append(jobs, finishedJob("run-2h", 2, true))
	got := jobsToPrune(jobs, 0)
	want := []string{"run-2h"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("retention 0: jobsToPrune = %v, want %v", got, want)
	}
}
