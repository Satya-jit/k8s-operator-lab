package webhook

import (
	"context"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
	backupv1beta1 "github.com/Satya-jit/k8s-operator-lab/api/v1beta1"
)

// BackupScheduleValidator is the admission adapter. It owns no rules —
// those live in validation.go — it just translates between the API
// server's questions (create? update? delete?) and ValidateSpec.
type BackupScheduleValidator struct {
	// Now is injectable so tests can pin the clock, same as the
	// reconciler. Nil means time.Now.
	Now func() time.Time
}

// Compile-time proof we still satisfy controller-runtime's typed
// validator interface. If a future bump changes the signatures, this
// line breaks the build instead of the webhook quietly unregistering.
var _ admission.Validator[*backupv1alpha1.BackupSchedule] = (*BackupScheduleValidator)(nil)

// +kubebuilder:webhook:path=/validate-backup-platform-dev-v1alpha1-backupschedule,mutating=false,failurePolicy=fail,sideEffects=None,groups=backup.platform.dev,resources=backupschedules,verbs=create;update,versions=v1alpha1,name=vbackupschedule.kb.io,admissionReviewVersions=v1

func (v *BackupScheduleValidator) ValidateCreate(_ context.Context, schedule *backupv1alpha1.BackupSchedule) (admission.Warnings, error) {
	return v.validate(schedule)
}

func (v *BackupScheduleValidator) ValidateUpdate(_ context.Context, old, schedule *backupv1alpha1.BackupSchedule) (admission.Warnings, error) {
	if equality.Semantic.DeepEqual(old.Spec, schedule.Spec) {
		// Spec didn't change, so this update is metadata, the
		// finalizer, or a status write that came through the main
		// resource. Never block those. If an object with a bad spec
		// somehow already exists — created before this webhook, or
		// while it was down — trapping it so it can't even be
		// finalised or labelled helps nobody. The moment someone
		// edits the spec, full validation applies again.
		return nil, nil
	}
	return v.validate(schedule)
}

// ValidateDelete never blocks. Deleting a broken schedule is the fix,
// not a problem; a webhook that can wedge deletion is a webhook
// someone eventually has to rip out under pressure.
func (v *BackupScheduleValidator) ValidateDelete(_ context.Context, _ *backupv1alpha1.BackupSchedule) (admission.Warnings, error) {
	return nil, nil
}

func (v *BackupScheduleValidator) validate(schedule *backupv1alpha1.BackupSchedule) (admission.Warnings, error) {
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	errs, warnings := ValidateSpec(schedule.Spec, now.UTC())
	if len(errs) > 0 {
		// NewInvalid renders the field errors the way kubectl users
		// expect: one line per bad field, with the path. A plain
		// fmt.Errorf would flatten that into a blob.
		return admission.Warnings(warnings), apierrors.NewInvalid(
			schema.GroupKind{Group: backupv1alpha1.GroupVersion.Group, Kind: "BackupSchedule"},
			schedule.Name, errs)
	}
	return admission.Warnings(warnings), nil
}

// SetupWithManager registers the validator on the manager's webhook
// server. The path comes from the type, and the kubebuilder marker
// above must agree with it — controller-gen turns the marker into the
// ValidatingWebhookConfiguration that points the API server here.
func (v *BackupScheduleValidator) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &backupv1alpha1.BackupSchedule{}).
		WithValidator(v).
		Complete()
}

// BackupScheduleValidatorV1Beta1 is the same adapter for the hub
// version. It has to exist: the moment v1beta1 is served, a
// v1alpha1-only webhook is a locked front door with the side door
// open. Rules still live in one place (ValidateSpecV1Beta1 maps
// onto them); this type only speaks admission.
type BackupScheduleValidatorV1Beta1 struct {
	Now func() time.Time
}

var _ admission.Validator[*backupv1beta1.BackupSchedule] = (*BackupScheduleValidatorV1Beta1)(nil)

// +kubebuilder:webhook:path=/validate-backup-platform-dev-v1beta1-backupschedule,mutating=false,failurePolicy=fail,sideEffects=None,groups=backup.platform.dev,resources=backupschedules,verbs=create;update,versions=v1beta1,name=vbackupschedule-v1beta1.kb.io,admissionReviewVersions=v1

func (v *BackupScheduleValidatorV1Beta1) ValidateCreate(_ context.Context, schedule *backupv1beta1.BackupSchedule) (admission.Warnings, error) {
	return v.validate(schedule)
}

func (v *BackupScheduleValidatorV1Beta1) ValidateUpdate(_ context.Context, old, schedule *backupv1beta1.BackupSchedule) (admission.Warnings, error) {
	if equality.Semantic.DeepEqual(old.Spec, schedule.Spec) {
		// Same rule as v1alpha1: never trap an object. Metadata,
		// finalizer and status writes pass untouched.
		return nil, nil
	}
	return v.validate(schedule)
}

func (v *BackupScheduleValidatorV1Beta1) ValidateDelete(_ context.Context, _ *backupv1beta1.BackupSchedule) (admission.Warnings, error) {
	return nil, nil
}

func (v *BackupScheduleValidatorV1Beta1) validate(schedule *backupv1beta1.BackupSchedule) (admission.Warnings, error) {
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	errs, warnings := ValidateSpecV1Beta1(schedule.Spec, now.UTC())
	if len(errs) > 0 {
		return admission.Warnings(warnings), apierrors.NewInvalid(
			schema.GroupKind{Group: backupv1beta1.GroupVersion.Group, Kind: "BackupSchedule"},
			schedule.Name, errs)
	}
	return admission.Warnings(warnings), nil
}

func (v *BackupScheduleValidatorV1Beta1) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, &backupv1beta1.BackupSchedule{}).
		WithValidator(v).
		Complete()
}
