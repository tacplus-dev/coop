// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func jobOwner(meta metav1.Object, job *batchv1.Job) bool {
	if job == nil || job.UID == "" || job.DeletionTimestamp != nil || meta.GetDeletionTimestamp() != nil ||
		meta.GetNamespace() == "" || meta.GetNamespace() != job.Namespace || len(meta.GetOwnerReferences()) != 1 {
		return false
	}
	owner := metav1.GetControllerOf(meta)
	return owner != nil && owner.APIVersion == "batch/v1" && owner.Kind == "Job" && owner.Name == job.Name && owner.UID == job.UID
}

func matchingRun(meta metav1.Object, job *batchv1.Job) bool {
	const run = "coop.tacplus.dev/run"
	const kind = "coop.tacplus.dev/kind"
	const tenant = "coop.tacplus.dev/tenant"
	return jobOwner(meta, job) && job.Labels[run] != "" && job.Name == "pigeon-"+job.Labels[run] &&
		meta.GetLabels()[run] == job.Labels[run] && job.Labels[kind] != "" && meta.GetLabels()[kind] == job.Labels[kind] &&
		job.Annotations[tenant] != "" && meta.GetAnnotations()[tenant] == job.Annotations[tenant]
}

func ownedBy(secret *corev1.Secret, job *batchv1.Job) bool {
	return secret != nil && secret.Immutable != nil && *secret.Immutable && matchingRun(secret, job) && secret.Name == job.Name && secret.Type == corev1.SecretTypeOpaque &&
		len(secret.StringData) == 0 && len(secret.Data) == 2 && len(secret.Data["bootstrap.token"]) != 0 && len(secret.Data["bootstrap.yaml"]) != 0
}
