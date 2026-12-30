// Package webhook holds the validating admission webhook for
// BackupSchedule, split in two on purpose: this file is the rules,
// plain functions over the spec, and backupschedule_webhook.go is the
// thin adapter that speaks admission to the API server. Rules you can
// table-test without faking an AdmissionReview are rules that stay
// tested.
package webhook

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"k8s.io/apimachinery/pkg/util/validation/field"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
	backupv1beta1 "github.com/Satya-jit/k8s-operator-lab/api/v1beta1"
)

// frequentThreshold is where a schedule stops looking like a backup
// and starts looking like a typo. Below it we warn, not reject:
// someone may genuinely want a 5-minute backup of something tiny, and
// admission shouldn't be the place that argues about it.
const frequentThreshold = 15 * time.Minute

// ValidateSpec checks a BackupSchedule spec and reports every problem
// it finds, not just the first. Fixing one field per kubectl apply
// round-trip gets old fast.
//
// `now` is a parameter, not time.Now() buried inside, because one rule
// depends on it: a schedule that never fires again. Tests pin it.
//
// The CRD's OpenAPI schema already covers some of this (retention
// bounds, image length). Checking again here isn't waste — the schema
// can't parse cron, and the webhook is the one place that sees the
// whole spec at once. If the two ever disagree, the stricter one wins
// and the error still names the field.
func ValidateSpec(spec backupv1alpha1.BackupScheduleSpec, now time.Time) (field.ErrorList, []string) {
	var errs field.ErrorList
	var warnings []string
	specPath := field.NewPath("spec")

	if scheduleErrs, scheduleWarnings := validateSchedule(spec.Schedule, specPath.Child("schedule"), now); len(scheduleErrs) > 0 {
		errs = append(errs, scheduleErrs...)
	} else {
		warnings = append(warnings, scheduleWarnings...)
	}

	if spec.Retention < backupv1alpha1.MinRetention || spec.Retention > backupv1alpha1.MaxRetention {
		errs = append(errs, field.Invalid(specPath.Child("retention"), spec.Retention,
			fmt.Sprintf("must be between %d and %d", backupv1alpha1.MinRetention, backupv1alpha1.MaxRetention)))
	}

	switch image := strings.TrimSpace(spec.Image); {
	case image == "":
		errs = append(errs, field.Required(specPath.Child("image"), "backup image must not be empty"))
	case strings.ContainsAny(image, " \t"):
		// Not full reference parsing — the kubelet will have the
		// final say on that. A space is never part of an image
		// name though, and catching it here beats an ImagePullBackOff
		// three layers later.
		errs = append(errs, field.Invalid(specPath.Child("image"), spec.Image,
			"must be a single image reference, without spaces"))
	}

	if strings.TrimSpace(spec.Target.Kind) == "" {
		errs = append(errs, field.Required(specPath.Child("target", "kind"), "target kind must not be empty"))
	}
	if strings.TrimSpace(spec.Target.Name) == "" {
		errs = append(errs, field.Required(specPath.Child("target", "name"), "target name must not be empty"))
	}

	for i, arg := range spec.Args {
		if arg == "" {
			// Almost always a templating bug: a Helm value that
			// rendered empty. A backup tool that truly wants an
			// empty argument can have one the day someone shows up
			// with that use case.
			errs = append(errs, field.Invalid(specPath.Child("args").Index(i), arg,
				"argument must not be empty"))
		}
	}

	// Nothing to check on spec.suspend: it's a bool, both values are
	// fine, and a suspended schedule with a broken cron still gets
	// rejected above. Better to fix it now than at 2am when someone
	// unsuspends it.

	return errs, warnings
}

func validateSchedule(schedule string, path *field.Path, now time.Time) (field.ErrorList, []string) {
	if strings.TrimSpace(schedule) == "" {
		return field.ErrorList{field.Required(path, "cron expression must not be empty")}, nil
	}

	// Same parser the reconciler uses, on purpose. If admission and
	// the controller disagreed on what a valid expression is, you'd
	// get objects that apply cleanly and then sit Degraded forever —
	// or worse, valid schedules nobody can create. One parser, one
	// meaning. That also means descriptors like "@daily" work,
	// because ParseStandard accepts them and the reconciler would
	// happily run them.
	parsed, err := cron.ParseStandard(schedule)
	if err != nil {
		return field.ErrorList{field.Invalid(path, schedule,
			fmt.Sprintf("not a valid cron expression: %v", err))}, nil
	}

	next := parsed.Next(now)
	if next.IsZero() {
		// Parses fine, never fires: "0 0 31 2 *" is February 31st.
		// Without this check it applies, shows a next run of never,
		// and the backup silently doesn't exist.
		return field.ErrorList{field.Invalid(path, schedule,
			"cron expression never fires (check day-of-month against the month)")}, nil
	}

	if gap := parsed.Next(next).Sub(next); gap < frequentThreshold {
		return nil, []string{fmt.Sprintf(
			"spec.schedule fires every %s; that's a lot for a backup — typo?", gap)}
	}
	return nil, nil
}

// ValidateSpecV1Beta1 runs the same rules against the v1beta1 shape.
// It maps the spec onto the v1alpha1 shape the rules already speak,
// then rewrites the field paths back, so the error names the field
// the user actually typed (spec.backup.image, not spec.image).
// One rule set, two spellings — a second copy of the rules would
// drift, and the version with the weaker copy becomes the bypass.
func ValidateSpecV1Beta1(spec backupv1beta1.BackupScheduleSpec, now time.Time) (field.ErrorList, []string) {
	errs, warnings := ValidateSpec(backupv1alpha1.BackupScheduleSpec{
		Schedule:  spec.Schedule,
		Target:    backupv1alpha1.BackupTarget{Kind: spec.Target.Kind, Name: spec.Target.Name},
		Image:     spec.Backup.Image,
		Args:      spec.Backup.Args,
		Retention: spec.Retention.KeepLast,
		Suspend:   spec.Paused,
	}, now)
	for _, err := range errs {
		err.Field = betaFieldPath(err.Field)
	}
	return errs, warnings
}

func betaFieldPath(path string) string {
	switch {
	case path == "spec.retention":
		return "spec.retention.keepLast"
	case path == "spec.image":
		return "spec.backup.image"
	case strings.HasPrefix(path, "spec.args"):
		return "spec.backup.args" + strings.TrimPrefix(path, "spec.args")
	default:
		return path
	}
}
