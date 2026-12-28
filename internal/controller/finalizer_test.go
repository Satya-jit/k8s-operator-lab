package controller

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

func fakeReconciler(t *testing.T, objects ...client.Object) (*BackupScheduleReconciler, client.Client) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := backupv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add backup scheme: %v", err)
	}
	if err := batchv1.AddToScheme(scheme); err != nil {
		t.Fatalf("add batch scheme: %v", err)
	}
	// WithStatusSubresource matters: without it the fake client treats
	// a status patch as a whole-object update and the reconciler's
	// patchStatus fails with NotFound. A real API server has the
	// subresource, so the fake should too.
	c := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&backupv1alpha1.BackupSchedule{}).
		WithObjects(objects...).Build()
	return &BackupScheduleReconciler{Client: c, Scheme: scheme}, c
}

func testSchedule() *backupv1alpha1.BackupSchedule {
	return &backupv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "demo", UID: types.UID("test-uid")},
		Spec: backupv1alpha1.BackupScheduleSpec{
			Schedule:  "0 2 * * *",
			Target:    backupv1alpha1.BackupTarget{Kind: "StatefulSet", Name: "app-db"},
			Image:     "example/backup-tool:v1",
			Retention: 7,
		},
	}
}

func TestReconcileAddsFinalizerFirst(t *testing.T) {
	r, c := fakeReconciler(t, testSchedule())
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "nightly", Namespace: "demo"}}

	result, err := r.Reconcile(context.Background(), req)
	if err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if !result.Requeue {
		t.Fatal("expected a requeue after adding the finalizer, not a full reconcile on a stale object")
	}
	var got backupv1alpha1.BackupSchedule
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if len(got.Finalizers) != 1 || got.Finalizers[0] != backupv1alpha1.FinalizerName {
		t.Fatalf("finalizers = %v, want [%s]", got.Finalizers, backupv1alpha1.FinalizerName)
	}
}

func TestDeletionWaitsForJobsThenReleasesFinalizer(t *testing.T) {
	schedule := testSchedule()
	now := metav1.NewTime(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	schedule.DeletionTimestamp = &now
	schedule.Finalizers = []string{backupv1alpha1.FinalizerName}
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "nightly-123", Namespace: "demo",
		Labels: map[string]string{scheduleUIDLabel: string(schedule.UID)},
	}}
	r, c := fakeReconciler(t, schedule, job)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "nightly", Namespace: "demo"}}

	// First pass deletes the Job but must keep the finalizer: in a
	// real cluster the Job would still be terminating.
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("first reconcile: %v", err)
	}
	var jobs batchv1.JobList
	if err := c.List(context.Background(), &jobs); err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	if len(jobs.Items) != 0 {
		t.Fatalf("expected the Job to be deleted, still have %d", len(jobs.Items))
	}
	var got backupv1alpha1.BackupSchedule
	if err := c.Get(context.Background(), req.NamespacedName, &got); err != nil {
		t.Fatalf("get schedule: %v", err)
	}
	if len(got.Finalizers) != 1 {
		t.Fatalf("finalizer released too early: %v", got.Finalizers)
	}

	// Second pass sees no Jobs left and lets the schedule go. The
	// fake client then deletes it for real, like the API server does
	// once the last finalizer comes off a terminating object.
	if _, err := r.Reconcile(context.Background(), req); err != nil {
		t.Fatalf("second reconcile: %v", err)
	}
	err := c.Get(context.Background(), req.NamespacedName, &got)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("get schedule after finalizer removal: err = %v, want NotFound", err)
	}
}
