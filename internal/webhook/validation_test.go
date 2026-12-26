package webhook

import (
	"strings"
	"testing"
	"time"

	backupv1alpha1 "github.com/Satya-jit/k8s-operator-lab/api/v1alpha1"
)

var validationNow = time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)

func validSpec() backupv1alpha1.BackupScheduleSpec {
	return backupv1alpha1.BackupScheduleSpec{
		Schedule:  "0 2 * * *",
		Target:    backupv1alpha1.BackupTarget{Kind: "StatefulSet", Name: "app-db"},
		Image:     "ghcr.io/example/backup-tool:v1.2.3",
		Args:      []string{"--full"},
		Retention: 14,
	}
}

func TestValidateSpec(t *testing.T) {
	tests := []struct {
		name       string
		mutate     func(*backupv1alpha1.BackupScheduleSpec)
		wantFields []string // field paths that must appear in the errors
		wantWarn   bool
	}{
		{name: "valid spec passes"},
		{
			name:       "descriptor schedule passes, same as the reconciler",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Schedule = "@daily" },
			wantFields: nil,
		},
		{
			name:       "empty schedule",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Schedule = "" },
			wantFields: []string{"spec.schedule"},
		},
		{
			name:       "garbage cron",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Schedule = "every night-ish" },
			wantFields: []string{"spec.schedule"},
		},
		{
			name:       "out of range cron field",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Schedule = "61 2 * * *" },
			wantFields: []string{"spec.schedule"},
		},
		{
			// Parses, never fires. The whole point of checking Next().
			name:       "february 31st never fires",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Schedule = "0 0 31 2 *" },
			wantFields: []string{"spec.schedule"},
		},
		{
			name:     "every minute warns but passes",
			mutate:   func(s *backupv1alpha1.BackupScheduleSpec) { s.Schedule = "* * * * *" },
			wantWarn: true,
		},
		{
			name:       "retention zero",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Retention = 0 },
			wantFields: []string{"spec.retention"},
		},
		{
			name:       "retention above max",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Retention = backupv1alpha1.MaxRetention + 1 },
			wantFields: []string{"spec.retention"},
		},
		{
			name:   "retention at both bounds passes",
			mutate: func(s *backupv1alpha1.BackupScheduleSpec) { s.Retention = backupv1alpha1.MaxRetention },
		},
		{
			name:       "empty image",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Image = "  " },
			wantFields: []string{"spec.image"},
		},
		{
			name:       "image with a space",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Image = "backup tool:latest" },
			wantFields: []string{"spec.image"},
		},
		{
			name:       "empty target kind and name",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Target = backupv1alpha1.BackupTarget{} },
			wantFields: []string{"spec.target.kind", "spec.target.name"},
		},
		{
			name:       "empty arg",
			mutate:     func(s *backupv1alpha1.BackupScheduleSpec) { s.Args = []string{"--full", ""} },
			wantFields: []string{"spec.args[1]"},
		},
		{
			// Suspended isn't a free pass: the cron gets fixed now,
			// not whenever someone unsuspends it.
			name: "suspended with broken cron still rejected",
			mutate: func(s *backupv1alpha1.BackupScheduleSpec) {
				s.Suspend = true
				s.Schedule = "nope"
			},
			wantFields: []string{"spec.schedule"},
		},
		{
			name: "everything wrong reports everything at once",
			mutate: func(s *backupv1alpha1.BackupScheduleSpec) {
				s.Schedule = "nope"
				s.Retention = -1
				s.Image = ""
			},
			wantFields: []string{"spec.schedule", "spec.retention", "spec.image"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := validSpec()
			if tt.mutate != nil {
				tt.mutate(&spec)
			}
			errs, warnings := ValidateSpec(spec, validationNow)

			if len(tt.wantFields) == 0 && len(errs) > 0 {
				t.Fatalf("ValidateSpec errors = %v, want none", errs)
			}
			for _, field := range tt.wantFields {
				found := false
				for _, err := range errs {
					if err.Field == field {
						found = true
					}
				}
				if !found {
					t.Errorf("no error for %s in %v", field, errs)
				}
			}
			if tt.wantWarn && len(warnings) == 0 {
				t.Errorf("warnings = none, want one")
			}
			if !tt.wantWarn && len(warnings) > 0 {
				t.Errorf("warnings = %v, want none", warnings)
			}
		})
	}
}

func TestValidateSpecWarningNamesTheSchedule(t *testing.T) {
	spec := validSpec()
	spec.Schedule = "*/5 * * * *"
	_, warnings := ValidateSpec(spec, validationNow)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "spec.schedule") {
		t.Fatalf("warnings = %v, want one naming spec.schedule", warnings)
	}
}
