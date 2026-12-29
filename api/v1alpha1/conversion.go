package v1alpha1

import (
	"fmt"

	"sigs.k8s.io/controller-runtime/pkg/conversion"

	"github.com/Satya-jit/k8s-operator-lab/api/v1beta1"
)

// Conversion is lossless or it's a bug. Every field here has a home on
// the other side, including status and metadata. The day a field exists
// in one version only, it needs a stash (usually an annotation) and a
// test proving it survives the round trip — silently dropping user
// intent on a version bump is the worst failure mode an API has,
// because nothing errors and nobody notices until the backup is gone.

// ConvertTo converts this v1alpha1 object to the v1beta1 hub.
func (src *BackupSchedule) ConvertTo(dstRaw conversion.Hub) error {
	dst, ok := dstRaw.(*v1beta1.BackupSchedule)
	if !ok {
		return fmt.Errorf("ConvertTo: expected *v1beta1.BackupSchedule, got %T", dstRaw)
	}
	src.ObjectMeta.DeepCopyInto(&dst.ObjectMeta)
	dst.Spec = v1beta1.BackupScheduleSpec{
		Schedule: src.Spec.Schedule,
		Target: v1beta1.BackupTarget{
			Kind: src.Spec.Target.Kind,
			Name: src.Spec.Target.Name,
		},
		Backup: v1beta1.BackupConfig{
			Image: src.Spec.Image,
			Args:  append([]string(nil), src.Spec.Args...),
		},
		Retention: v1beta1.RetentionPolicy{KeepLast: src.Spec.Retention},
		Paused:    src.Spec.Suspend,
	}
	dst.Status = statusToHub(src.Status)
	return nil
}

// ConvertFrom converts the v1beta1 hub back to this v1alpha1 object.
func (dst *BackupSchedule) ConvertFrom(srcRaw conversion.Hub) error {
	src, ok := srcRaw.(*v1beta1.BackupSchedule)
	if !ok {
		return fmt.Errorf("ConvertFrom: expected *v1beta1.BackupSchedule, got %T", srcRaw)
	}
	src.ObjectMeta.DeepCopyInto(&dst.ObjectMeta)
	dst.Spec = BackupScheduleSpec{
		Schedule: src.Spec.Schedule,
		Target: BackupTarget{
			Kind: src.Spec.Target.Kind,
			Name: src.Spec.Target.Name,
		},
		Image:     src.Spec.Backup.Image,
		Args:      append([]string(nil), src.Spec.Backup.Args...),
		Retention: src.Spec.Retention.KeepLast,
		Suspend:   src.Spec.Paused,
	}
	dst.Status = statusFromHub(src.Status)
	return nil
}

func statusToHub(in BackupScheduleStatus) v1beta1.BackupScheduleStatus {
	out := v1beta1.BackupScheduleStatus{
		ActiveJobs: append([]string(nil), in.ActiveJobs...),
	}
	if in.LastSuccessfulTime != nil {
		t := in.LastSuccessfulTime.DeepCopy()
		out.LastSuccessfulTime = t
	}
	if in.NextScheduleTime != nil {
		t := in.NextScheduleTime.DeepCopy()
		out.NextScheduleTime = t
	}
	for i := range in.Conditions {
		out.Conditions = append(out.Conditions, *in.Conditions[i].DeepCopy())
	}
	return out
}

func statusFromHub(in v1beta1.BackupScheduleStatus) BackupScheduleStatus {
	out := BackupScheduleStatus{
		ActiveJobs: append([]string(nil), in.ActiveJobs...),
	}
	if in.LastSuccessfulTime != nil {
		t := in.LastSuccessfulTime.DeepCopy()
		out.LastSuccessfulTime = t
	}
	if in.NextScheduleTime != nil {
		t := in.NextScheduleTime.DeepCopy()
		out.NextScheduleTime = t
	}
	for i := range in.Conditions {
		out.Conditions = append(out.Conditions, *in.Conditions[i].DeepCopy())
	}
	return out
}
