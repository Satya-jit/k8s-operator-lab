package webhook

import (
	"context"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

func testValidator() *BackupScheduleValidator {
	return &BackupScheduleValidator{Now: func() time.Time { return validationNow }}
}

func scheduleWith(spec backupv1alpha1.BackupScheduleSpec) *backupv1alpha1.BackupSchedule {
	return &backupv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-app-backup", Namespace: "demo"},
		Spec:       spec,
	}
}

func TestValidateCreate(t *testing.T) {
	v := testValidator()
	ctx := context.Background()

	if _, err := v.ValidateCreate(ctx, scheduleWith(validSpec())); err != nil {
		t.Fatalf("valid create rejected: %v", err)
	}

	bad := validSpec()
	bad.Schedule = "0 0 31 2 *"
	_, err := v.ValidateCreate(ctx, scheduleWith(bad))
	if err == nil {
		t.Fatal("never-firing schedule accepted on create")
	}
	// The error has to come back as a proper Invalid status with the
	// field path in it, or kubectl shows the user a blob.
	if !apierrors.IsInvalid(err) {
		t.Errorf("error = %v, want an Invalid API status", err)
	}
	if !strings.Contains(err.Error(), "spec.schedule") {
		t.Errorf("error = %q, want it to name spec.schedule", err)
	}
}

func TestValidateUpdate(t *testing.T) {
	v := testValidator()
	ctx := context.Background()

	t.Run("spec change to a bad cron is rejected", func(t *testing.T) {
		old := scheduleWith(validSpec())
		updated := scheduleWith(validSpec())
		updated.Spec.Schedule = "whenever"
		if _, err := v.ValidateUpdate(ctx, old, updated); err == nil {
			t.Fatal("bad cron accepted on update")
		}
	})

	t.Run("spec change fixing a bad cron is accepted", func(t *testing.T) {
		broken := validSpec()
		broken.Schedule = "whenever"
		old := scheduleWith(broken)
		if _, err := v.ValidateUpdate(ctx, old, scheduleWith(validSpec())); err != nil {
			t.Fatalf("fix rejected: %v", err)
		}
	})

	t.Run("metadata-only update on a broken object is not blocked", func(t *testing.T) {
		// The object predates the webhook and its spec is broken.
		// Adding a label or the finalizer must still work — trapping
		// it helps nobody, and finalizer removal is how deletion
		// completes.
		broken := validSpec()
		broken.Schedule = "whenever"
		old := scheduleWith(broken)
		updated := scheduleWith(broken)
		updated.Labels = map[string]string{"team": "platform"}
		updated.Finalizers = []string{backupv1alpha1.FinalizerName}
		if _, err := v.ValidateUpdate(ctx, old, updated); err != nil {
			t.Fatalf("metadata-only update blocked: %v", err)
		}
	})

	t.Run("status-only change is not blocked", func(t *testing.T) {
		// Status normally goes through the status subresource, which
		// the webhook configuration doesn't even match. This covers
		// the main-resource path anyway: spec unchanged, no opinion.
		old := scheduleWith(validSpec())
		updated := scheduleWith(validSpec())
		updated.Status.ActiveJobs = []string{"nightly-app-backup-123"}
		if _, err := v.ValidateUpdate(ctx, old, updated); err != nil {
			t.Fatalf("status-only update blocked: %v", err)
		}
	})
}

func TestValidateDeleteNeverBlocks(t *testing.T) {
	broken := validSpec()
	broken.Schedule = "whenever"
	broken.Retention = -5
	if _, err := testValidator().ValidateDelete(context.Background(), scheduleWith(broken)); err != nil {
		t.Fatalf("delete blocked: %v", err)
	}
}

func TestValidateCreateWarningPassesThrough(t *testing.T) {
	frequent := validSpec()
	frequent.Schedule = "* * * * *"
	warnings, err := testValidator().ValidateCreate(context.Background(), scheduleWith(frequent))
	if err != nil {
		t.Fatalf("frequent schedule rejected, want warning only: %v", err)
	}
	if len(warnings) != 1 {
		t.Fatalf("warnings = %v, want exactly one", warnings)
	}
}
