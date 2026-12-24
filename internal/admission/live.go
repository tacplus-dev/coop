// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"context"
	"encoding/json"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

type verifier struct {
	client kubernetes.Interface
	images map[string]bool
}

func (v verifier) liveJob(ctx context.Context, ns, name string) *batchv1.Job {
	run, ok := strings.CutPrefix(name, "pigeon-")
	if ns == "" || !ok || !pigeonRunID.MatchString(run) {
		return nil
	}
	j, err := v.client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil || j.Namespace != ns || j.Name != name || !validJob(j, v.images) {
		return nil
	}
	return j
}

func (v verifier) allowSecret(ctx context.Context, s *corev1.Secret) bool {
	return ownedBy(s, v.liveJob(ctx, s.Namespace, s.Name))
}

func (v verifier) allowPod(ctx context.Context, p *corev1.Pod) bool {
	owner := metav1.GetControllerOf(p)
	if owner == nil || owner.Kind != "Job" || owner.APIVersion != "batch/v1" {
		return false
	}
	j := v.liveJob(ctx, p.Namespace, owner.Name)
	if !matchingRun(p, j) || p.Labels["coop.tacplus.dev/pigeon"] != "true" {
		return false
	}

	// Compare the effective Pod with the approved template, accounting for
	// defaults applied only on Pod creation by the API server.
	want := j.Spec.Template.Spec.DeepCopy()
	actual := &p.Spec
	if actual.ServiceAccountName != "default" || (actual.DeprecatedServiceAccount != "" && actual.DeprecatedServiceAccount != "default") {
		return false
	}
	want.ServiceAccountName = actual.ServiceAccountName
	want.DeprecatedServiceAccount = actual.DeprecatedServiceAccount
	want.Priority = actual.Priority
	want.PreemptionPolicy = actual.PreemptionPolicy
	want.EnableServiceLinks = actual.EnableServiceLinks
	want.Tolerations = actual.Tolerations
	if !equality.Semantic.DeepEqual(*want, *actual) {
		return false
	}

	// Request only ownership metadata. Never retry with a full Secret read.
	raw, err := v.client.CoreV1().RESTClient().Get().Namespace(j.Namespace).Resource("secrets").Name(j.Name).
		SetHeader("Accept", "application/json;as=PartialObjectMetadata;g=meta.k8s.io;v=v1").Do(ctx).Raw()
	var meta metav1.PartialObjectMetadata
	return err == nil && json.Unmarshal(raw, &meta) == nil && meta.APIVersion == "meta.k8s.io/v1" &&
		meta.Kind == "PartialObjectMetadata" && meta.Name == j.Name && meta.UID != "" && matchingRun(&meta, j)
}
