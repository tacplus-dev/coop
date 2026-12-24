// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"testing"
)

func TestJobOwner(t *testing.T) {
	meta := metav1.ObjectMeta{Name: "pigeon-run1", Namespace: "tenant-a", UID: "live", Labels: map[string]string{"coop.tacplus.dev/run": "run1", "coop.tacplus.dev/kind": "sample"}, Annotations: map[string]string{"coop.tacplus.dev/tenant": "/tenants/sample"}}
	job := &batchv1.Job{ObjectMeta: meta}
	s := &corev1.Secret{ObjectMeta: *meta.DeepCopy(), Immutable: ptr.To(true), Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"bootstrap.yaml": []byte("test"), "bootstrap.token": []byte("test")}}
	s.UID = ""
	s.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: meta.Name, UID: meta.UID, Controller: ptr.To(true)}}
	if !ownedBy(s, job) {
		t.Fatal("matching job refused")
	}
	if ownedBy(s, nil) {
		t.Fatal("missing job accepted")
	}
	now := metav1.Now()
	for name, mutate := range map[string]func(*corev1.Secret, *batchv1.Job){
		"recreated":        func(_ *corev1.Secret, j *batchv1.Job) { j.UID = "replacement" },
		"deleted":          func(_ *corev1.Secret, j *batchv1.Job) { j.DeletionTimestamp = &now },
		"foreign":          func(_ *corev1.Secret, j *batchv1.Job) { j.Namespace = "tenant-b" },
		"different run":    func(s *corev1.Secret, _ *batchv1.Job) { s.Labels["coop.tacplus.dev/run"] = "other" },
		"different tenant": func(s *corev1.Secret, _ *batchv1.Job) { s.Annotations["coop.tacplus.dev/tenant"] = "/tenants/other" },
		"extra key":        func(s *corev1.Secret, _ *batchv1.Job) { s.Data["extra"] = []byte("test") },
		"no owner":         func(s *corev1.Secret, _ *batchv1.Job) { s.OwnerReferences = nil },
		"mutable":          func(s *corev1.Secret, _ *batchv1.Job) { s.Immutable = nil },
		"wrong type":       func(s *corev1.Secret, _ *batchv1.Job) { s.Type = corev1.SecretTypeTLS },
	} {
		t.Run(name, func(t *testing.T) {
			copy, j := s.DeepCopy(), job.DeepCopy()
			mutate(copy, j)
			if ownedBy(copy, j) {
				t.Fatal("invalid owner accepted")
			}
		})
	}
}
