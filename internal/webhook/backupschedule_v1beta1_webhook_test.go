package webhook

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	backupv1beta1 "github.com/Satya-jit/k8s-operator-lab/api/v1beta1"
)

func validSpecV1Beta1() backupv1beta1.BackupScheduleSpec {
	return backupv1beta1.BackupScheduleSpec{
		Schedule:  "0 2 * * *",
		Target:    backupv1beta1.BackupTarget{Kind: "StatefulSet", Name: "app-db"},
		Backup:    backupv1beta1.BackupConfig{Image: "ghcr.io/example/backup-tool:v1.2.3", Args: []string{"--full"}},
		Retention: backupv1beta1.RetentionPolicy{KeepLast: 14},
	}
}

func scheduleV1Beta1(spec backupv1beta1.BackupScheduleSpec) *backupv1beta1.BackupSchedule {
	return &backupv1beta1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-app-backup", Namespace: "demo"},
		Spec:       spec,
	}
}

func testValidatorV1Beta1() *BackupScheduleValidatorV1Beta1 {
	return &BackupScheduleValidatorV1Beta1{Now: func() time.Time { return validationNow }}
}

// The point of a second validator is that v1beta1 is not a way
// around the rules, so the same broken spec that v1alpha1 rejects
// must be rejected here too — with v1beta1 field paths, because
// that's the manifest the user is looking at.
func TestValidateCreateV1Beta1(t *testing.T) {
	v := testValidatorV1Beta1()
	ctx := context.Background()

	if _, err := v.ValidateCreate(ctx, scheduleV1Beta1(validSpecV1Beta1())); err != nil {
		t.Fatalf("valid create rejected: %v", err)
	}

	bad := validSpecV1Beta1()
	bad.Schedule = "0 0 31 2 *"
	bad.Backup.Image = "not an image"
	bad.Backup.Args = []string{""}
	bad.Retention.KeepLast = 500
	_, err := v.ValidateCreate(ctx, scheduleV1Beta1(bad))
	if err == nil {
		t.Fatal("broken spec accepted on v1beta1 create")
	}
	for _, field := range []string{
		"spec.schedule",
		"spec.backup.image",
		"spec.backup.args[0]",
		"spec.retention.keepLast",
	} {
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error = %q, want it to name %s", err, field)
		}
	}
	// And not the v1alpha1 spellings. spec.image in a v1beta1 error
	// sends the user hunting for a field their manifest doesn't have.
	if strings.Contains(err.Error(), "spec.image") {
		t.Errorf("error = %q, want no v1alpha1 field paths", err)
	}
}

func TestValidateUpdateV1Beta1(t *testing.T) {
	v := testValidatorV1Beta1()
	ctx := context.Background()

	broken := validSpecV1Beta1()
	broken.Schedule = "whenever"

	// Metadata-only update on a broken object passes, same as
	// v1alpha1: never trap an object.
	old := scheduleV1Beta1(broken)
	updated := scheduleV1Beta1(broken)
	updated.Labels = map[string]string{"team": "platform"}
	if _, err := v.ValidateUpdate(ctx, old, updated); err != nil {
		t.Fatalf("metadata-only update blocked: %v", err)
	}

	// A spec change to another broken spec does not.
	changed := scheduleV1Beta1(validSpecV1Beta1())
	changed.Spec.Schedule = "whenever"
	if _, err := v.ValidateUpdate(ctx, scheduleV1Beta1(validSpecV1Beta1()), changed); err == nil {
		t.Fatal("bad cron accepted on v1beta1 update")
	}
}

func TestValidateDeleteV1Beta1NeverBlocks(t *testing.T) {
	broken := validSpecV1Beta1()
	broken.Schedule = "whenever"
	if _, err := testValidatorV1Beta1().ValidateDelete(context.Background(), scheduleV1Beta1(broken)); err != nil {
		t.Fatalf("delete blocked: %v", err)
	}
}
