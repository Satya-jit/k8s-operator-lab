package controller

import (
	"sort"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
)

// jobsToPrune picks which finished Jobs retention should delete.
//
// The rule, in plain terms: keep the newest `retention` finished Jobs,
// never touch a running one, and never delete the newest successful run
// even if a flood of failures has pushed it out of the newest N. That
// last clause matters because status.lastSuccessfulTime is derived from
// the Jobs themselves — prune the last success and the schedule forgets
// it ever worked, which flips Degraded on for no real reason. So in a
// failure flood we keep retention+1 Jobs. Slightly over budget beats
// amnesia.
//
// Pure function: same input, same answer, no client. The reconciler
// does the deleting; this only decides.
func jobsToPrune(jobs []batchv1.Job, retention int32) []string {
	if retention < 1 {
		// The CRD validation says minimum 1, but a defaulted zero from
		// an old object shouldn't turn into "delete everything".
		retention = 1
	}

	type finished struct {
		name      string
		at        time.Time
		succeeded bool
	}
	var done []finished
	for i := range jobs {
		job := &jobs[i]
		at, ok := jobFinishedAt(job)
		if !ok {
			continue // still running; retention is not its problem
		}
		done = append(done, finished{
			name:      job.Name,
			at:        at,
			succeeded: job.Status.Succeeded > 0,
		})
	}
	if int32(len(done)) <= retention {
		return nil
	}

	// Newest first. Name as tie-breaker so equal timestamps (fast
	// failures in the same second) still give a stable answer instead
	// of depending on list order from the cache.
	sort.Slice(done, func(i, j int) bool {
		if !done[i].at.Equal(done[j].at) {
			return done[i].at.After(done[j].at)
		}
		return done[i].name > done[j].name
	})

	keep := make(map[string]bool, retention+1)
	for _, job := range done[:retention] {
		keep[job.name] = true
	}
	for _, job := range done {
		if job.succeeded {
			keep[job.name] = true // the newest success always survives
			break
		}
	}

	var prune []string
	for _, job := range done {
		if !keep[job.name] {
			prune = append(prune, job.name)
		}
	}
	sort.Strings(prune)
	return prune
}

// jobFinishedAt reports when a Job reached a terminal state. Succeeded
// Jobs have a completion time; failed ones don't guarantee one across
// versions, so fall back to the Failed condition's transition time,
// then to creation time. Ordering only needs to be roughly right —
// this is housekeeping, not billing.
func jobFinishedAt(job *batchv1.Job) (time.Time, bool) {
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobComplete:
			if job.Status.CompletionTime != nil {
				return job.Status.CompletionTime.Time, true
			}
			return c.LastTransitionTime.Time, true
		case batchv1.JobFailed:
			return c.LastTransitionTime.Time, true
		}
	}
	// A Job can report Succeeded > 0 before the Complete condition
	// lands in the cache. Treat it as finished rather than immortal.
	if job.Status.Succeeded > 0 && job.Status.CompletionTime != nil {
		return job.Status.CompletionTime.Time, true
	}
	return time.Time{}, false
}
