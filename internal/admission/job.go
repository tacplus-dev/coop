// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"regexp"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
)

// NewRunID emits a lower-case Crockford ULID.
var pigeonRunID = regexp.MustCompile(`^[0-7][0-9a-hjkmnp-tv-z]{25}$`)

func validJob(job *batchv1.Job, images map[string]bool) bool {
	if job == nil {
		return false
	}
	const (
		runLabel         = "coop.tacplus.dev/run"
		kindLabel        = "coop.tacplus.dev/kind"
		tenantAnnotation = "coop.tacplus.dev/tenant"
	)
	run, kind := job.Labels[runLabel], job.Labels[kindLabel]
	tenant := job.Annotations[tenantAnnotation]
	s := &job.Spec
	t := &s.Template
	if !pigeonRunID.MatchString(run) || job.Name != "pigeon-"+run ||
		kind == "" || t.Labels[runLabel] != run || t.Labels[kindLabel] != kind ||
		t.Labels["coop.tacplus.dev/pigeon"] != "true" ||
		tenant == "" || t.Annotations[tenantAnnotation] != tenant || len(t.Annotations) != 1 {
		return false
	}
	// The Job strategy adds controller labels and a selector before validation.
	for key, value := range t.Labels {
		switch key {
		case runLabel, kindLabel, "coop.tacplus.dev/pigeon":
		case "job-name", batchv1.JobNameLabel:
			if value != job.Name {
				return false
			}
		case "controller-uid", batchv1.ControllerUidLabel:
			if value != string(job.UID) {
				return false
			}
		default:
			return false
		}
	}
	if ptr.Deref(s.Parallelism, 1) != 1 || ptr.Deref(s.Completions, 1) != 1 ||
		ptr.Deref(s.BackoffLimit, -1) != 0 || ptr.Deref(s.ActiveDeadlineSeconds, 0) <= 0 ||
		ptr.Deref(s.TTLSecondsAfterFinished, 0) != 60 || ptr.Deref(s.ManualSelector, false) ||
		ptr.Deref(s.Suspend, false) || ptr.Deref(s.CompletionMode, batchv1.NonIndexedCompletion) != batchv1.NonIndexedCompletion ||
		ptr.Deref(s.PodReplacementPolicy, batchv1.TerminatingOrFailed) != batchv1.TerminatingOrFailed ||
		s.ManagedBy != nil || s.PodFailurePolicy != nil || s.SuccessPolicy != nil ||
		s.BackoffLimitPerIndex != nil || s.MaxFailedIndexes != nil {
		return false
	}

	p := &t.Spec
	if len(p.Containers) != 1 || p.DNSConfig == nil || len(p.DNSConfig.Searches) != 1 {
		return false
	}
	fleet, ok := strings.CutSuffix(p.DNSConfig.Searches[0], ".svc.cluster.local")
	if !ok || len(validation.IsDNS1123Label(fleet)) != 0 {
		return false
	}
	c := &p.Containers[0]
	if c.Image == "" || !images[c.Image] || len(c.Env) != 7 || c.Env[6].Value == "" {
		return false
	}
	for key := range c.Resources.Limits {
		if key != corev1.ResourceCPU && key != corev1.ResourceMemory {
			return false
		}
	}

	// Accept omitted fields and their API defaults. Only carry checked values
	// into the expected spec so new credential-bearing fields fail closed.
	if p.DNSPolicy != "" && p.DNSPolicy != corev1.DNSClusterFirst ||
		p.SchedulerName != "" && p.SchedulerName != corev1.DefaultSchedulerName ||
		ptr.Deref(p.TerminationGracePeriodSeconds, 30) != 30 ||
		c.TerminationMessagePath != "" && c.TerminationMessagePath != corev1.TerminationMessagePathDefault ||
		c.TerminationMessagePolicy != "" && c.TerminationMessagePolicy != corev1.TerminationMessageReadFile {
		return false
	}
	want := corev1.PodSpec{
		Hostname: job.Name, Subdomain: "pigeons",
		RestartPolicy:                corev1.RestartPolicyNever,
		AutomountServiceAccountToken: ptr.To(false),
		DNSConfig:                    &corev1.PodDNSConfig{Searches: p.DNSConfig.Searches},
		DNSPolicy:                    p.DNSPolicy, SchedulerName: p.SchedulerName,
		TerminationGracePeriodSeconds: p.TerminationGracePeriodSeconds,
		NodeSelector:                  p.NodeSelector, Tolerations: p.Tolerations, Affinity: p.Affinity,
		SecurityContext: &corev1.PodSecurityContext{
			RunAsNonRoot: ptr.To(true), RunAsUser: ptr.To(int64(65532)), RunAsGroup: ptr.To(int64(65532)), FSGroup: ptr.To(int64(65532)),
			SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		},
		Volumes: []corev1.Volume{
			{Name: "pigeon", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: job.Name, DefaultMode: ptr.To(int32(0o440))}}},
			{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			{Name: "config", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: job.Name, DefaultMode: ptr.To(int32(0o440)),
				Items: []corev1.KeyToPath{{Key: "bootstrap.yaml", Path: "bootstrap.yaml"}},
			}}},
		},
		Containers: []corev1.Container{{
			Name: "pigeon", Image: c.Image, ImagePullPolicy: corev1.PullAlways,
			TerminationMessagePath: c.TerminationMessagePath, TerminationMessagePolicy: c.TerminationMessagePolicy,
			Resources: corev1.ResourceRequirements{Limits: c.Resources.Limits, Requests: c.Resources.Limits},
			Env: []corev1.EnvVar{
				{Name: "KERNEL_BOOTSTRAP_TOKEN_FILE", Value: "/run/pigeon/bootstrap.token"},
				{Name: "BOOTSTRAP_CONFIG", Value: "/run/pigeon/bootstrap.yaml"},
				{Name: "PIGEON_RUN_ID", Value: run},
				{Name: "PIGEON_THREAD_ID", Value: run},
				{Name: "PIGEON_TENANT", Value: tenant},
				{Name: "PIGEON_KIND", Value: kind},
				{Name: "PIGEON_CALLER", Value: c.Env[6].Value},
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "pigeon", MountPath: "/run/pigeon", ReadOnly: true},
				{Name: "tmp", MountPath: "/tmp"},
				{Name: "config", MountPath: "/etc/tacplus", ReadOnly: true},
			},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true),
				Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
		}},
	}
	return equality.Semantic.DeepEqual(*p, want)
}
