// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package admission

import (
	"encoding/json"
	"reflect"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

const testPigeonImage = "registry.invalid/pigeon@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// Synthetic JobRunner.Start output, before API defaulting.
func pigeonJobFixture(t *testing.T) *batchv1.Job {
	t.Helper()
	const fixture = `{
	  "metadata": {
	    "name":"pigeon-01arz3ndektsv4rrffq69g5fav", "namespace":"birds",
	    "labels":{"coop.tacplus.dev/run":"01arz3ndektsv4rrffq69g5fav","coop.tacplus.dev/kind":"echo"},
	    "annotations":{"coop.tacplus.dev/tenant":"/example"}
	  },
	  "spec":{"backoffLimit":0,"activeDeadlineSeconds":90,"ttlSecondsAfterFinished":60,
	    "template":{
	      "metadata":{
	        "labels":{"coop.tacplus.dev/run":"01arz3ndektsv4rrffq69g5fav","coop.tacplus.dev/kind":"echo","coop.tacplus.dev/pigeon":"true"},
	        "annotations":{"coop.tacplus.dev/tenant":"/example"}
	      },
	      "spec":{
	        "hostname":"pigeon-01arz3ndektsv4rrffq69g5fav","subdomain":"pigeons",
	        "restartPolicy":"Never","automountServiceAccountToken":false,
	        "dnsConfig":{"searches":["fleet.svc.cluster.local"]},
	        "securityContext":{"runAsNonRoot":true,"runAsUser":65532,"runAsGroup":65532,"fsGroup":65532,"seccompProfile":{"type":"RuntimeDefault"}},
	        "volumes":[
	          {"name":"pigeon","secret":{"secretName":"pigeon-01arz3ndektsv4rrffq69g5fav","defaultMode":288}},
	          {"name":"tmp","emptyDir":{}},
	          {"name":"config","secret":{"secretName":"pigeon-01arz3ndektsv4rrffq69g5fav","defaultMode":288,"items":[{"key":"bootstrap.yaml","path":"bootstrap.yaml"}]}}
	        ],
	        "containers":[{
	          "name":"pigeon","image":"registry.invalid/pigeon@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","imagePullPolicy":"Always",
	          "env":[
	            {"name":"KERNEL_BOOTSTRAP_TOKEN_FILE","value":"/run/pigeon/bootstrap.token"},
	            {"name":"BOOTSTRAP_CONFIG","value":"/run/pigeon/bootstrap.yaml"},
	            {"name":"PIGEON_RUN_ID","value":"01arz3ndektsv4rrffq69g5fav"},
	            {"name":"PIGEON_THREAD_ID","value":"01arz3ndektsv4rrffq69g5fav"},
	            {"name":"PIGEON_TENANT","value":"/example"},
	            {"name":"PIGEON_KIND","value":"echo"},
	            {"name":"PIGEON_CALLER","value":"spiffe://example.invalid/dog"}
	          ],
	          "volumeMounts":[
	            {"name":"pigeon","mountPath":"/run/pigeon","readOnly":true},
	            {"name":"tmp","mountPath":"/tmp"},
	            {"name":"config","mountPath":"/etc/tacplus","readOnly":true}
	          ],
	          "securityContext":{"allowPrivilegeEscalation":false,"readOnlyRootFilesystem":true,"capabilities":{"drop":["ALL"]}}
	        }]
	      }
	    }
	  }
	}`
	var job batchv1.Job
	if err := json.Unmarshal([]byte(fixture), &job); err != nil {
		t.Fatal(err)
	}
	return &job
}

func TestValidJob(t *testing.T) {
	job := pigeonJobFixture(t)
	images := map[string]bool{testPigeonImage: true}
	if !validJob(job, images) {
		t.Fatal("rejected pigeon Job before defaulting")
	}
	if validJob(nil, images) || validJob(job, nil) || validJob(job, map[string]bool{testPigeonImage: false}) {
		t.Fatal("accepted missing Job or unapproved image")
	}

	s := &job.Spec
	s.Parallelism, s.Completions = ptr.To(int32(1)), ptr.To(int32(1))
	s.CompletionMode = ptr.To(batchv1.NonIndexedCompletion)
	s.Suspend, s.ManualSelector = ptr.To(false), ptr.To(false)
	s.PodReplacementPolicy = ptr.To(batchv1.TerminatingOrFailed)
	job.UID = "test-uid"
	s.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{batchv1.ControllerUidLabel: string(job.UID)}}
	for _, key := range []string{"job-name", batchv1.JobNameLabel} {
		s.Template.Labels[key] = job.Name
	}
	for _, key := range []string{"controller-uid", batchv1.ControllerUidLabel} {
		s.Template.Labels[key] = string(job.UID)
	}
	p := &s.Template.Spec
	p.DNSPolicy, p.SchedulerName = corev1.DNSClusterFirst, corev1.DefaultSchedulerName
	p.TerminationGracePeriodSeconds = ptr.To(int64(30))
	p.NodeSelector = map[string]string{"pool": "birds"}
	p.Tolerations = []corev1.Toleration{{Key: "birds", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}}
	p.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
		NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "birds", Operator: corev1.NodeSelectorOpExists}}}},
	}}}
	c := &p.Containers[0]
	c.Resources.Limits = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m"), corev1.ResourceMemory: resource.MustParse("128Mi")}
	c.Resources.Requests = c.Resources.Limits.DeepCopy()
	c.TerminationMessagePath, c.TerminationMessagePolicy = corev1.TerminationMessagePathDefault, corev1.TerminationMessageReadFile
	before := job.DeepCopy()
	if !validJob(job, images) {
		t.Fatal("rejected defaulted, scheduled pigeon Job")
	}
	if !reflect.DeepEqual(job, before) {
		t.Fatal("validator modified the Job")
	}
}

func TestInvalidPigeonJob(t *testing.T) {
	images := map[string]bool{testPigeonImage: true}
	for name, change := range map[string]func(*batchv1.Job){
		"job name":       func(j *batchv1.Job) { j.Name = "pigeon-other" },
		"missing run":    func(j *batchv1.Job) { delete(j.Labels, "coop.tacplus.dev/run") },
		"pod run":        func(j *batchv1.Job) { j.Spec.Template.Labels["coop.tacplus.dev/run"] = "other" },
		"kind":           func(j *batchv1.Job) { j.Labels["coop.tacplus.dev/kind"] = "other" },
		"pigeon label":   func(j *batchv1.Job) { delete(j.Spec.Template.Labels, "coop.tacplus.dev/pigeon") },
		"parallel":       func(j *batchv1.Job) { j.Spec.Parallelism = ptr.To(int32(2)) },
		"tenant":         func(j *batchv1.Job) { j.Spec.Template.Annotations["coop.tacplus.dev/tenant"] = "/other" },
		"pod annotation": func(j *batchv1.Job) { j.Spec.Template.Annotations["example.invalid/inject"] = "yes" },
	} {
		t.Run(name, func(t *testing.T) {
			j := pigeonJobFixture(t)
			change(j)
			if validJob(j, images) {
				t.Fatal("accepted changed Job")
			}
		})
	}
	for name, change := range map[string]func(*corev1.PodSpec, *corev1.Container){
		"image":            func(_ *corev1.PodSpec, c *corev1.Container) { c.Image = "other" },
		"command":          func(_ *corev1.PodSpec, c *corev1.Container) { c.Command = []string{"other"} },
		"arguments":        func(_ *corev1.PodSpec, c *corev1.Container) { c.Args = []string{"other"} },
		"short env":        func(_ *corev1.PodSpec, c *corev1.Container) { c.Env = nil },
		"dns override":     func(p *corev1.PodSpec, _ *corev1.Container) { p.DNSConfig.Nameservers = []string{"192.0.2.1"} },
		"missing dns":      func(p *corev1.PodSpec, _ *corev1.Container) { p.DNSConfig = nil },
		"lifecycle":        func(_ *corev1.PodSpec, c *corev1.Container) { c.Lifecycle = &corev1.Lifecycle{} },
		"termination path": func(_ *corev1.PodSpec, c *corev1.Container) { c.TerminationMessagePath = "/run/pigeon/bootstrap.token" },
		"envFrom": func(_ *corev1.PodSpec, c *corev1.Container) {
			c.EnvFrom = []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "other"}}}}
		},
		"valueFrom": func(_ *corev1.PodSpec, c *corev1.Container) {
			c.Env[6].ValueFrom = &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "other"}, Key: "key"}}
		},
		"extra env":     func(_ *corev1.PodSpec, c *corev1.Container) { c.Env = append(c.Env, c.Env[0]) },
		"run env":       func(_ *corev1.PodSpec, c *corev1.Container) { c.Env[2].Value = "other" },
		"privileged":    func(_ *corev1.PodSpec, c *corev1.Container) { c.SecurityContext.Privileged = ptr.To(true) },
		"account":       func(p *corev1.PodSpec, _ *corev1.Container) { p.ServiceAccountName = "other" },
		"account alias": func(p *corev1.PodSpec, _ *corev1.Container) { p.DeprecatedServiceAccount = "other" },
		"token default": func(p *corev1.PodSpec, _ *corev1.Container) { p.AutomountServiceAccountToken = nil },
		"token enabled": func(p *corev1.PodSpec, _ *corev1.Container) { p.AutomountServiceAccountToken = ptr.To(true) },
		"pull secret": func(p *corev1.PodSpec, _ *corev1.Container) {
			p.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "other"}}
		},
		"host":           func(p *corev1.PodSpec, _ *corev1.Container) { p.HostNetwork = true },
		"no container":   func(p *corev1.PodSpec, _ *corev1.Container) { p.Containers = nil },
		"sidecar":        func(p *corev1.PodSpec, c *corev1.Container) { p.Containers = append(p.Containers, *c) },
		"init":           func(p *corev1.PodSpec, c *corev1.Container) { p.InitContainers = []corev1.Container{*c} },
		"ephemeral":      func(p *corev1.PodSpec, _ *corev1.Container) { p.EphemeralContainers = []corev1.EphemeralContainer{{}} },
		"foreign token":  func(p *corev1.PodSpec, _ *corev1.Container) { p.Volumes[0].Secret.SecretName = "other" },
		"foreign config": func(p *corev1.PodSpec, _ *corev1.Container) { p.Volumes[2].Secret.SecretName = "other" },
		"mode":           func(p *corev1.PodSpec, _ *corev1.Container) { p.Volumes[0].Secret.DefaultMode = ptr.To(int32(0644)) },
		"config key":     func(p *corev1.PodSpec, _ *corev1.Container) { p.Volumes[2].Secret.Items[0].Key = "bootstrap.token" },
		"missing config": func(p *corev1.PodSpec, _ *corev1.Container) { p.Volumes = p.Volumes[:2] },
		"extra volume":   func(p *corev1.PodSpec, _ *corev1.Container) { p.Volumes = append(p.Volumes, p.Volumes[0]) },
		"mixed source": func(p *corev1.PodSpec, _ *corev1.Container) {
			p.Volumes[1].Secret = &corev1.SecretVolumeSource{SecretName: "other"}
		},
		"projected": func(p *corev1.PodSpec, _ *corev1.Container) {
			p.Volumes[1].VolumeSource = corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{}}
		},
		"token writable":  func(_ *corev1.PodSpec, c *corev1.Container) { c.VolumeMounts[0].ReadOnly = false },
		"config writable": func(_ *corev1.PodSpec, c *corev1.Container) { c.VolumeMounts[2].ReadOnly = false },
		"subpath":         func(_ *corev1.PodSpec, c *corev1.Container) { c.VolumeMounts[0].SubPath = "bootstrap.token" },
		"shadow mount":    func(_ *corev1.PodSpec, c *corev1.Container) { c.VolumeMounts[1].MountPath = "/etc/tacplus" },
	} {
		t.Run(name, func(t *testing.T) {
			j := pigeonJobFixture(t)
			p := &j.Spec.Template.Spec
			change(p, &p.Containers[0])
			if validJob(j, images) {
				t.Fatal("accepted changed pod")
			}
		})
	}
}
