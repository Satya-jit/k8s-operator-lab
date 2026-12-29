package v1alpha1

import (
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Satya-jit/k8s-operator-lab/api/v1beta1"
)

func fullSchedule() *BackupSchedule {
	last := metav1.NewTime(time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC))
	next := metav1.NewTime(time.Date(2026, 12, 29, 2, 0, 0, 0, time.UTC))
	return &BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly",
			Namespace: "prod",
			Labels:    map[string]string{"app": "checkout"},
		},
		Spec: BackupScheduleSpec{
			Schedule:  "0 2 * * *",
			Target:    BackupTarget{Kind: "StatefulSet", Name: "db"},
			Image:     "backup-tool:v1",
			Args:      []string{"--full"},
			Retention: 14,
			Suspend:   true,
		},
		Status: BackupScheduleStatus{
			LastSuccessfulTime: &last,
			NextScheduleTime:   &next,
			ActiveJobs:         []string{"nightly-1"},
			Conditions: []metav1.Condition{{
				Type:   ConditionReady,
				Status: metav1.ConditionFalse,
				Reason: ReasonSuspended,
			}},
		},
	}
}

func TestConversionRoundTripIsLossless(t *testing.T) {
	original := fullSchedule()

	hub := &v1beta1.BackupSchedule{}
	if err := original.ConvertTo(hub); err != nil {
		t.Fatalf("ConvertTo: %v", err)
	}
	if !hub.Spec.Paused {
		t.Error("suspend=true should land as paused=true")
	}
	if hub.Spec.Retention.KeepLast != 14 || hub.Spec.Backup.Image != "backup-tool:v1" {
		t.Errorf("grouped fields wrong: %+v", hub.Spec)
	}

	back := &BackupSchedule{}
	if err := back.ConvertFrom(hub); err != nil {
		t.Fatalf("ConvertFrom: %v", err)
	}
	if !reflect.DeepEqual(original.Spec, back.Spec) {
		t.Errorf("spec changed in round trip:\n got %+v\nwant %+v", back.Spec, original.Spec)
	}
	if !reflect.DeepEqual(original.Status, back.Status) {
		t.Errorf("status changed in round trip:\n got %+v\nwant %+v", back.Status, original.Status)
	}
	if !reflect.DeepEqual(original.ObjectMeta, back.ObjectMeta) {
		t.Errorf("metadata changed in round trip:\n got %+v\nwant %+v", back.ObjectMeta, original.ObjectMeta)
	}
}

func TestConversionDoesNotAliasSlicesOrMaps(t *testing.T) {
	original := fullSchedule()
	hub := &v1beta1.BackupSchedule{}
	if err := original.ConvertTo(hub); err != nil {
		t.Fatalf("ConvertTo: %v", err)
	}

	// Mutating the converted copy must not reach back into the original.
	// Conversion runs inside the API server request path; shared backing
	// arrays there are a data race waiting for a busy day.
	hub.Spec.Backup.Args[0] = "--mutated"
	hub.Status.ActiveJobs[0] = "mutated"
	hub.Labels["app"] = "mutated"
	if original.Spec.Args[0] != "--full" || original.Status.ActiveJobs[0] != "nightly-1" || original.Labels["app"] != "checkout" {
		t.Error("converted object shares memory with the original")
	}
}

func TestConversionEmptyObject(t *testing.T) {
	hub := &v1beta1.BackupSchedule{}
	if err := (&BackupSchedule{}).ConvertTo(hub); err != nil {
		t.Fatalf("ConvertTo empty: %v", err)
	}
	back := &BackupSchedule{}
	if err := back.ConvertFrom(hub); err != nil {
		t.Fatalf("ConvertFrom empty: %v", err)
	}
	if back.Status.LastSuccessfulTime != nil || back.Spec.Args != nil {
		t.Errorf("empty object grew fields: %+v", back)
	}
}
