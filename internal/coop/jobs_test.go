// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package coop

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gopkg.in/yaml.v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/utils/ptr"

	"github.com/tacplus-dev/coop/tacplus/chassis/token"
	pb "github.com/tacplus-dev/coop/tacplus/types/services/coop"
	kernel_pb "github.com/tacplus-dev/coop/tacplus/types/services/kernel"
	token_pb "github.com/tacplus-dev/coop/tacplus/types/sys/token"
	tokenrequest_pb "github.com/tacplus-dev/coop/tacplus/types/sys/tokenrequest"
)

// fakeMint mints a workload token under the coop and remembers what it did.
type fakeMint struct {
	minted    []*tokenrequest_pb.WorkloadMintRequest
	mintError func(context.Context, int) error
	revoked   []string
	// revokeTraces is the trace_id each revoke carried.
	revokeTraces []string
}

func (m *fakeMint) MintWorkload(ctx context.Context, req *tokenrequest_pb.WorkloadMintRequest, _ ...grpc.CallOption) (*tokenrequest_pb.WorkloadMintResponse, error) {
	m.minted = append(m.minted, req)
	if m.mintError != nil {
		if err := m.mintError(ctx, len(m.minted)); err != nil {
			return nil, err
		}
	}
	parent := req.GetParentSpiffeId()
	if parent == "" {
		parent = coopID
	}
	tok := token.NewImmutableToken(&token_pb.Token{Payload: map[string]string{}}).SetSubject(parent + "/workloads/" + req.GetWorkloadName())
	tok.Proto().Base64 = "hdr.payload.sig" // kernel returns the signed, encoded token
	return &tokenrequest_pb.WorkloadMintResponse{BootstrapToken: tok.Proto()}, nil
}
func (m *fakeMint) RevokeWorkload(_ context.Context, req *kernel_pb.WorkloadRevokeRequest, _ ...grpc.CallOption) error {
	m.revoked = append(m.revoked, req.GetSpiffeId())
	m.revokeTraces = append(m.revokeTraces, req.GetTraceId())
	return nil
}

func jobsCfg() *pb.Config {
	return &pb.Config{Mode: pb.Mode_MODE_JOBS, PigeonsNamespace: "schematic-pigeons", Kinds: []*pb.Kind{{
		Name: "echo.ping", Image: "example.test/pigeon:1", Cpu: "250m", Memory: "256Mi",
	}}}
}

func liveRun(id string, state pb.RunState) *pb.LiveRun {
	return &pb.LiveRun{RunId: id, ThreadId: id, TenantNamespace: acme, CallerSpiffeId: dogAcme, Kind: "echo.ping",
		State: state, DeadlineMs: time.Unix(1_700_000_000, 0).Add(10 * time.Minute).UnixMilli()}
}

func startMintRun(ctx context.Context, r *JobRunner) error {
	cfg := jobsCfg()
	_, err := r.Start(ctx, cfg, liveRun("01abc", pb.RunState_RUN_STATE_REQUESTED), cfg.Kinds[0], nil, "trace-mint")
	return err
}

func TestJobRunnerMintRetriesTransientErrors(t *testing.T) {
	for name, first := range map[string]error{
		"unavailable": status.Error(codes.Unavailable, "connection lost"),
		"pool":        errors.New(`service "kernel": no healthy endpoints available`),
	} {
		t.Run(name, func(t *testing.T) {
			mint := &fakeMint{mintError: func(_ context.Context, attempt int) error {
				if attempt == 1 {
					return first
				}
				return nil
			}}
			r := &JobRunner{Client: fake.NewClientset(), Mint: mint, FleetNamespace: "schematic", MintBackoff: time.Millisecond}
			if err := startMintRun(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			if len(mint.minted) != 2 || mint.minted[0] != mint.minted[1] || mint.minted[0].GetTraceId() != "trace-mint" {
				t.Fatalf("want two calls with the same traced request, got %v", mint.minted)
			}
		})
	}
}

func TestJobRunnerMintFailure(t *testing.T) {
	for _, tc := range []struct {
		code     codes.Code
		attempts int
	}{
		{codes.PermissionDenied, 1}, {codes.InvalidArgument, 1}, {codes.Unauthenticated, 1},
		{codes.FailedPrecondition, 1}, {codes.Internal, 1}, {codes.Unknown, 1}, {codes.Unavailable, 4},
	} {
		t.Run(tc.code.String(), func(t *testing.T) {
			var last error
			mint := &fakeMint{mintError: func(_ context.Context, attempt int) error {
				last = status.Errorf(tc.code, "mint failure %d", attempt)
				return last
			}}
			client := fake.NewClientset()
			r := &JobRunner{Client: client, Mint: mint, FleetNamespace: "schematic", MintBackoff: time.Millisecond}
			err := startMintRun(t.Context(), r)
			if len(mint.minted) != tc.attempts {
				t.Errorf("mint calls = %d, want %d", len(mint.minted), tc.attempts)
			}
			prefix := fmt.Sprintf("minting the pigeon's identity (%d attempts): ", tc.attempts)
			if err == nil || !errors.Is(err, last) || err.Error() != prefix+last.Error() {
				t.Errorf("Start error = %v, want mint context and wrapped %v", err, last)
			}
			if actions := client.Actions(); len(actions) != 0 {
				t.Fatalf("mint failure reached Kubernetes: %v", actions)
			}
		})
	}
}

func TestJobRunnerMintCancelDuringBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		mint := &fakeMint{mintError: func(_ context.Context, _ int) error {
			return status.Error(codes.Unavailable, "connection lost")
		}}
		r := &JobRunner{Client: fake.NewClientset(), Mint: mint, FleetNamespace: "schematic"}
		start := time.Now()
		timer := time.AfterFunc(25*time.Millisecond, cancel)
		defer timer.Stop()
		err := startMintRun(ctx, r)
		if err == nil || len(mint.minted) != 1 || time.Since(start) != 25*time.Millisecond {
			t.Fatalf("Start returned %v after %v and %d calls", err, time.Since(start), len(mint.minted))
		}
	})
}

func TestJobRunnerMintAttemptTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		mint := &fakeMint{mintError: func(ctx context.Context, attempt int) error {
			if attempt == 1 {
				<-ctx.Done()
				return status.FromContextError(ctx.Err()).Err()
			}
			return ctx.Err()
		}}
		r := &JobRunner{Client: fake.NewClientset(), Mint: mint, FleetNamespace: "schematic", MintAttemptTimeout: 10 * time.Millisecond}
		if err := startMintRun(ctx, r); err != nil || len(mint.minted) != 2 {
			t.Fatalf("Start returned %v after %d calls", err, len(mint.minted))
		}
	})
}

func TestJobRunnerMintDeadlineBeforeBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		last := status.Error(codes.Unavailable, "connection lost")
		mint := &fakeMint{mintError: func(context.Context, int) error { return last }}
		r := &JobRunner{Client: fake.NewClientset(), Mint: mint, FleetNamespace: "schematic"}
		start := time.Now()
		err := startMintRun(ctx, r)
		if !errors.Is(err, last) || len(mint.minted) != 1 || time.Since(start) != 0 {
			t.Fatalf("Start returned %v after %v and %d calls", err, time.Since(start), len(mint.minted))
		}
	})
}

func TestJobRunnerStartCreatesSecretAndJob(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	// The fake client doesn't assign a UID like the API server does.
	client.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		a.(k8stesting.CreateAction).GetObject().(*batchv1.Job).UID = "job-uid"
		return false, nil, nil
	})
	mint := &fakeMint{}
	r := &JobRunner{Client: client, Mint: mint, Bootstrap: []byte("endpoints: []\n"), FleetNamespace: "schematic", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := jobsCfg()
	run := liveRun("01abc", pb.RunState_RUN_STATE_REQUESTED)

	id, err := r.Start(ctx, cfg, run, cfg.Kinds[0], []byte("task"), "trace-start")
	if err != nil {
		t.Fatal(err)
	}
	// The pigeon is the dog's: minted under the caller, in the caller's tenant.
	if id != dogAcme+"/workloads/pigeon-01abc" || run.GetJobName() != "pigeon-01abc" {
		t.Fatalf("pigeon id %q job %q", id, run.GetJobName())
	}
	// The identity is terminal and lives no longer than the bootstrap cap.
	if m := mint.minted[0]; !m.GetTerminal() || m.GetWorkloadName() != "pigeon-01abc" || m.GetExp() != 1_700_000_000+300 || m.GetParentSpiffeId() != dogAcme {
		t.Fatalf("mint request %v", m)
	}
	// The mint is caused by the request that started the pigeon: it carries its trace.
	if m := mint.minted[0]; m.GetTraceId() != "trace-start" {
		t.Fatalf("mint request carries trace_id %q, want %q", m.GetTraceId(), "trace-start")
	}
	for _, a := range client.Actions() {
		if a.GetResource().Resource == "secrets" && a.GetVerb() != "create" {
			t.Fatalf("Start called %s on secrets", a.GetVerb())
		}
	}
	secret, err := client.CoreV1().Secrets("schematic-pigeons").Get(ctx, "pigeon-01abc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(secret.Data["bootstrap.token"]) != "hdr.payload.sig" {
		t.Fatalf("secret data %v", secret.Data)
	}
	if secret.Immutable == nil || !*secret.Immutable {
		t.Error("bootstrap secret must be immutable")
	}
	if got := bootstrapFields(t, secret.Data["bootstrap.yaml"]); !reflect.DeepEqual(got, map[string]any{
		"endpoints": []any{}, "advertise_host": "pigeon-01abc.pigeons.schematic-pigeons.svc.cluster.local",
	}) {
		t.Fatalf("secret bootstrap.yaml %v", got)
	}
	job, err := client.BatchV1().Jobs("schematic-pigeons").Get(ctx, "pigeon-01abc", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if owners := secret.OwnerReferences; len(owners) != 1 || owners[0].Kind != "Job" ||
		owners[0].Name != job.Name || job.UID == "" || owners[0].UID != job.UID {
		t.Fatalf("secret owners %v, want Job %s with UID %q", owners, job.Name, job.UID)
	}
	pod := job.Spec.Template.Spec
	c := pod.Containers[0]
	if c.ImagePullPolicy != corev1.PullAlways {
		t.Fatalf("a pigeon must pull its image every time: %v", c.ImagePullPolicy)
	}
	if c.Image != "example.test/pigeon:1" || *job.Spec.BackoffLimit != 0 || pod.RestartPolicy != corev1.RestartPolicyNever ||
		*job.Spec.ActiveDeadlineSeconds != 600+30 || *job.Spec.TTLSecondsAfterFinished != 60 {
		t.Fatalf("job spec %+v", job.Spec)
	}
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Fatal("a pigeon must hold no Kubernetes identity")
	}
	// The advertised host is the bootstrap's advertise_host
	// (TestJobRunnerPigeonAdvertisesItsHost), never the environment.
	for _, e := range c.Env {
		if e.Name == "SERVICE_ADVERTISE_HOST" {
			t.Fatalf("the pigeon's env carries SERVICE_ADVERTISE_HOST: %+v", e)
		}
	}
	if pod.DNSConfig == nil || len(pod.DNSConfig.Searches) != 1 || pod.DNSConfig.Searches[0] != "schematic.svc.cluster.local" {
		t.Fatalf("the fleet's bare service names must resolve from the pigeons namespace: %v", pod.DNSConfig)
	}
	if *pod.SecurityContext.FSGroup != 65532 || *pod.Volumes[0].Secret.DefaultMode != 0o440 {
		t.Fatalf("the pigeon (uid 65532) must be able to read its Secret: fsGroup %v mode %o", pod.SecurityContext.FSGroup, *pod.Volumes[0].Secret.DefaultMode)
	}
	if !*c.SecurityContext.ReadOnlyRootFilesystem || *c.SecurityContext.AllowPrivilegeEscalation || !*pod.SecurityContext.RunAsNonRoot {
		t.Fatalf("pigeon container is not locked down: %+v", c.SecurityContext)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	for k, want := range map[string]string{
		"KERNEL_BOOTSTRAP_TOKEN_FILE": "/run/pigeon/bootstrap.token", "BOOTSTRAP_CONFIG": "/run/pigeon/bootstrap.yaml",
		"PIGEON_RUN_ID": "01abc", "PIGEON_THREAD_ID": "01abc", "PIGEON_TENANT": acme, "PIGEON_KIND": "echo.ping", "PIGEON_CALLER": dogAcme,
	} {
		if env[k] != want {
			t.Errorf("env %s = %q, want %q", k, env[k], want)
		}
	}
	// A pigeon on tacplus 2.8 or later reads its bootstrap config from the
	// platform's fixed path, not BOOTSTRAP_CONFIG (tacplus#262).
	fixed := false
	for _, m := range c.VolumeMounts {
		if m.MountPath != "/etc/tacplus" || !m.ReadOnly {
			continue
		}
		for _, v := range pod.Volumes {
			if v.Name == m.Name && v.Secret != nil && v.Secret.SecretName == "pigeon-01abc" &&
				len(v.Secret.Items) == 1 && v.Secret.Items[0].Key == "bootstrap.yaml" && v.Secret.Items[0].Path == "bootstrap.yaml" {
				fixed = true
			}
		}
	}
	if !fixed {
		t.Fatalf("the pigeon's bootstrap config must be at /etc/tacplus/bootstrap.yaml, and only it: %+v %+v", c.VolumeMounts, pod.Volumes)
	}
	if c.Resources.Limits.Cpu().String() != "250m" || c.Resources.Limits.Memory().String() != "256Mi" {
		t.Errorf("limits %v", c.Resources.Limits)
	}
	if job.Labels[labelRun] != "01abc" || job.Annotations[annotationTenant] != acme {
		t.Errorf("labels %v annotations %v", job.Labels, job.Annotations)
	}
	// No pigeon_scheduling: the pod has no tolerations, nodeSelector or affinity.
	if pod.Tolerations != nil || pod.NodeSelector != nil || pod.Affinity != nil {
		t.Fatalf("an empty pigeon_scheduling changed the pod: tolerations %v nodeSelector %v affinity %v", pod.Tolerations, pod.NodeSelector, pod.Affinity)
	}

	// A kind with a bad quantity or no image never reaches the cluster.
	bad := &pb.Kind{Name: "bad", Image: "x", Cpu: "lots"}
	if _, err := r.Start(ctx, cfg, liveRun("01bad", pb.RunState_RUN_STATE_REQUESTED), bad, nil, ""); err == nil || !strings.Contains(err.Error(), "cpu") {
		t.Fatalf("bad cpu: %v", err)
	}
	if _, err := r.Start(ctx, cfg, liveRun("01img", pb.RunState_RUN_STATE_REQUESTED), &pb.Kind{Name: "noimg"}, nil, ""); err == nil || !strings.Contains(err.Error(), "no image") {
		t.Fatalf("no image: %v", err)
	}
	if len(mint.minted) != 1 {
		t.Fatalf("validation must come before minting; minted %d", len(mint.minted))
	}

	// pigeon_scheduling lands on the pod exactly: the tolerations in order,
	// the selector, and one required node affinity term (#35).
	cfg.PigeonScheduling = &pb.PigeonScheduling{
		Tolerations: []*pb.Toleration{
			{Key: "kubernetes.io/arch", Operator: pb.TolerationOperator_TOLERATION_OPERATOR_EQUAL, Value: "arm64", Effect: pb.TaintEffect_TAINT_EFFECT_NO_SCHEDULE},
			{Key: "tacplus.dev/pool", Operator: pb.TolerationOperator_TOLERATION_OPERATOR_EQUAL, Value: "tenant", Effect: pb.TaintEffect_TAINT_EFFECT_NO_SCHEDULE},
			{Key: "node.kubernetes.io/unreachable", Operator: pb.TolerationOperator_TOLERATION_OPERATOR_EXISTS, Effect: pb.TaintEffect_TAINT_EFFECT_NO_EXECUTE, TolerationSeconds: ptr.To(int64(30))},
		},
		NodeSelector: map[string]string{"tacplus.dev/pool": "tenant"},
		NodeAffinity: []*pb.NodeSelectorRequirement{
			{Key: "kubernetes.io/arch", Operator: pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_IN, Values: []string{"arm64", "amd64"}},
			{Key: "tacplus.dev/drain", Operator: pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_DOES_NOT_EXIST},
		},
	}
	if _, err := r.Start(ctx, cfg, liveRun("01sched", pb.RunState_RUN_STATE_REQUESTED), cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	scheduled, err := client.BatchV1().Jobs("schematic-pigeons").Get(ctx, "pigeon-01sched", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spod := scheduled.Spec.Template.Spec
	if want := []corev1.Toleration{
		{Key: "kubernetes.io/arch", Operator: corev1.TolerationOpEqual, Value: "arm64", Effect: corev1.TaintEffectNoSchedule},
		{Key: "tacplus.dev/pool", Operator: corev1.TolerationOpEqual, Value: "tenant", Effect: corev1.TaintEffectNoSchedule},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: ptr.To(int64(30))},
	}; !reflect.DeepEqual(spod.Tolerations, want) {
		t.Fatalf("tolerations %+v, want %+v", spod.Tolerations, want)
	}
	if want := map[string]string{"tacplus.dev/pool": "tenant"}; !reflect.DeepEqual(spod.NodeSelector, want) {
		t.Fatalf("nodeSelector %v, want %v", spod.NodeSelector, want)
	}
	if want := (&corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{
			{Key: "kubernetes.io/arch", Operator: corev1.NodeSelectorOpIn, Values: []string{"arm64", "amd64"}},
			{Key: "tacplus.dev/drain", Operator: corev1.NodeSelectorOpDoesNotExist},
		}}}},
	}}); !reflect.DeepEqual(spod.Affinity, want) {
		t.Fatalf("affinity %+v, want %+v", spod.Affinity, want)
	}
	// Nothing else about the pod changes: the same run started without it
	// has the same pod but for those three.
	plainClient := fake.NewClientset()
	plainRunner := &JobRunner{Client: plainClient, Mint: &fakeMint{}, Bootstrap: r.Bootstrap, FleetNamespace: r.FleetNamespace, Now: r.Now}
	if _, err := plainRunner.Start(ctx, jobsCfg(), liveRun("01sched", pb.RunState_RUN_STATE_REQUESTED), cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	plain, err := plainClient.BatchV1().Jobs("schematic-pigeons").Get(ctx, "pigeon-01sched", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	scheduled.Spec.Template.Spec.Tolerations, scheduled.Spec.Template.Spec.NodeSelector, scheduled.Spec.Template.Spec.Affinity = nil, nil, nil
	if !reflect.DeepEqual(scheduled.Spec, plain.Spec) {
		t.Fatalf("pigeon_scheduling changed more than the pod's scheduling:\n%+v\n%+v", scheduled.Spec, plain.Spec)
	}
}

// A pigeon_scheduling the Kubernetes API has no word for is refused when the
// config is validated, before any Job is built (#35).
func TestConfigRefusesBadPigeonScheduling(t *testing.T) {
	good := func() *pb.Config {
		cfg := jobsCfg()
		cfg.PigeonScheduling = &pb.PigeonScheduling{
			Tolerations:  []*pb.Toleration{{Key: "tacplus.dev/pool", Operator: pb.TolerationOperator_TOLERATION_OPERATOR_EQUAL, Value: "tenant", Effect: pb.TaintEffect_TAINT_EFFECT_NO_SCHEDULE}},
			NodeSelector: map[string]string{"tacplus.dev/pool": "tenant"},
			NodeAffinity: []*pb.NodeSelectorRequirement{{Key: "kubernetes.io/arch", Operator: pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_IN, Values: []string{"arm64"}}},
		}
		return cfg
	}
	if err := pb.ValidateConfig(good()); err != nil {
		t.Fatalf("a good pigeon_scheduling is refused: %v", err)
	}
	for name, spoil := range map[string]func(*pb.PigeonScheduling){
		"no toleration operator": func(s *pb.PigeonScheduling) {
			s.Tolerations[0].Operator = pb.TolerationOperator_TOLERATION_OPERATOR_UNSPECIFIED
		},
		"unknown toleration operator": func(s *pb.PigeonScheduling) { s.Tolerations[0].Operator = 99 },
		"no toleration effect":        func(s *pb.PigeonScheduling) { s.Tolerations[0].Effect = pb.TaintEffect_TAINT_EFFECT_UNSPECIFIED },
		"unknown toleration effect":   func(s *pb.PigeonScheduling) { s.Tolerations[0].Effect = 99 },
		"no node affinity operator": func(s *pb.PigeonScheduling) {
			s.NodeAffinity[0].Operator = pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_UNSPECIFIED
		},
		"unknown node affinity operator": func(s *pb.PigeonScheduling) { s.NodeAffinity[0].Operator = 99 },
		"no node affinity key":           func(s *pb.PigeonScheduling) { s.NodeAffinity[0].Key = "" },
		"too many tolerations": func(s *pb.PigeonScheduling) {
			for len(s.Tolerations) <= 32 {
				s.Tolerations = append(s.Tolerations, s.Tolerations[0])
			}
		},
	} {
		cfg := good()
		spoil(cfg.PigeonScheduling)
		if err := pb.ValidateConfig(cfg); err == nil {
			t.Errorf("%s: config accepted", name)
		}
	}
}

func TestCreatePigeonStartupCollision(t *testing.T) {
	for _, collision := range []string{"job", "secret"} {
		t.Run(collision, func(t *testing.T) {
			ctx := context.Background()
			client := fake.NewClientset()
			h := newBareHarness()
			h.s.Jobs = &JobRunner{Client: client, Mint: &fakeMint{}, FleetNamespace: "schematic", Now: h.s.Now}
			cfg := jobsCfg()
			cfg.Kinds[0].MaxDeadlineMs = 600_000
			if err := h.s.CoopConfig(cfg); err != nil {
				t.Fatal(err)
			}
			client.ClearActions()
			// Seed the incumbent once the generated Job name is known.
			var incumbent batchv1.Job
			var secret corev1.Secret
			client.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
				job := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
				job.UID = "created"
				incumbent.ObjectMeta = metav1.ObjectMeta{Name: job.Name, Namespace: job.Namespace, UID: "incumbent"}
				if collision == "job" {
					if err := client.Tracker().Add(&incumbent); err != nil {
						t.Fatal(err)
					}
				}
				secret.ObjectMeta = metav1.ObjectMeta{Name: job.Name, Namespace: job.Namespace, UID: "old-secret",
					OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: job.Name, UID: incumbent.UID}}}
				secret.Data = map[string][]byte{"bootstrap.token": []byte("original")}
				if err := client.Tracker().Add(&secret); err != nil {
					t.Fatal(err)
				}
				return false, nil, nil
			})

			_, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), h.request("echo.ping"))
			wantCode(t, err, codes.Unavailable, "already exists")
			if len(h.records) != 2 || h.records[0].GetState() != pb.RunState_RUN_STATE_REQUESTED ||
				h.records[1].GetState() != pb.RunState_RUN_STATE_ENDED || h.records[1].GetEndReason() != pb.EndReason_END_REASON_FAILED {
				t.Fatalf("unexpected startup records: %v", h.records)
			}
			actions := client.Actions()
			if collision == "job" {
				if len(actions) != 1 || !actions[0].Matches("create", "jobs") {
					t.Errorf("expected only Job creation, got %v", actions)
				}
				got, err := client.BatchV1().Jobs(incumbent.Namespace).Get(ctx, incumbent.Name, metav1.GetOptions{})
				if err != nil || !reflect.DeepEqual(got, &incumbent) {
					t.Errorf("incumbent Job changed: %v, %v", got, err)
				}
			} else {
				if len(actions) != 3 || !actions[1].Matches("create", "secrets") {
					t.Fatalf("expected one rollback after Secret creation failed, got %v", actions)
				}
				wantJobDelete(t, actions[2], incumbent.Namespace, incumbent.Name, "created")
			}
			got, err := client.CoreV1().Secrets(secret.Namespace).Get(ctx, secret.Name, metav1.GetOptions{})
			if err != nil || !reflect.DeepEqual(got, &secret) {
				t.Errorf("incumbent Secret changed: %v, %v", got, err)
			}
		})
	}
}

func wantJobDelete(t *testing.T, action k8stesting.Action, ns, name, uid string) {
	t.Helper()
	del, ok := action.(k8stesting.DeleteAction)
	if !ok || !action.Matches("delete", "jobs") || del.GetNamespace() != ns || del.GetName() != name {
		t.Fatalf("want deletion of Job %s/%s, got %v", ns, name, action)
	}
	opts := del.GetDeleteOptions()
	if ptr.Deref(opts.PropagationPolicy, "") != metav1.DeletePropagationForeground ||
		opts.Preconditions == nil || string(ptr.Deref(opts.Preconditions.UID, "")) != uid {
		t.Fatalf("want foreground delete with UID %q, got %v", uid, opts)
	}
}

func TestJobRunnerStopCheckReconcile(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	mint := &fakeMint{}
	r := &JobRunner{Client: client, Mint: mint, FleetNamespace: "schematic", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := jobsCfg()
	run := liveRun("01abc", pb.RunState_RUN_STATE_REQUESTED)
	id, err := r.Start(ctx, cfg, run, cfg.Kinds[0], nil, "")
	if err != nil {
		t.Fatal(err)
	}
	run.PigeonSpiffeId = id
	run.State = pb.RunState_RUN_STATE_RUNNING

	// Running: not ended.
	if ended, _, _, err := r.Check(ctx, cfg, run); err != nil || ended {
		t.Fatalf("running job: ended=%v err=%v", ended, err)
	}
	// Failed condition ends the run FAILED.
	job, _ := client.BatchV1().Jobs(cfg.PigeonsNamespace).Get(ctx, "pigeon-01abc", metav1.GetOptions{})
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded"}}
	if _, err := client.BatchV1().Jobs(cfg.PigeonsNamespace).UpdateStatus(ctx, job, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	ended, reason, detail, err := r.Check(ctx, cfg, run)
	if err != nil || !ended || reason != pb.EndReason_END_REASON_FAILED || !strings.Contains(detail, "BackoffLimitExceeded") {
		t.Fatalf("failed job: %v %v %q %v", ended, reason, detail, err)
	}

	// The fake client doesn't garbage collect owned Secrets. Check the
	// foreground Job deletion on both the first stop and the missing Job retry.
	for i, trace := range []string{"trace-stop", "trace-retry"} {
		client.ClearActions()
		if err := r.Stop(ctx, cfg, run, trace); err != nil {
			t.Fatalf("Stop %d: %v", i+1, err)
		}
		actions := client.Actions()
		if len(actions) != 1 || !actions[0].Matches("delete", "jobs") {
			t.Fatalf("Stop %d: want only a Job delete, got %v", i+1, actions)
		}
		del := actions[0].(k8stesting.DeleteAction)
		if del.GetNamespace() != job.Namespace || del.GetName() != job.Name ||
			ptr.Deref(del.GetDeleteOptions().PropagationPolicy, "") != metav1.DeletePropagationForeground {
			t.Fatalf("want foreground deletion of %s/%s, got %v", job.Namespace, job.Name, del)
		}
		if _, err := client.BatchV1().Jobs(job.Namespace).Get(ctx, job.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected missing Job after Stop, got %v", err)
		}
		if len(mint.revoked) != i+1 || mint.revoked[i] != id || mint.revokeTraces[i] != trace {
			t.Fatalf("revoked %v, trace_ids %q", mint.revoked, mint.revokeTraces)
		}
	}
	if ended, reason, _, _ := r.Check(ctx, cfg, run); !ended || reason != pb.EndReason_END_REASON_FAILED {
		t.Fatalf("gone job: %v %v", ended, reason)
	}

	// Reconcile: an orphan Job is deleted; a live run without a Job is returned.
	client.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		job := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
		job.UID = "uid-" + types.UID(job.Name)
		return false, nil, nil
	})
	orphan := liveRun("01orphan", pb.RunState_RUN_STATE_REQUESTED)
	if _, err := r.Start(ctx, cfg, orphan, cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	kept := liveRun("01kept", pb.RunState_RUN_STATE_REQUESTED)
	if _, err := r.Start(ctx, cfg, kept, cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	kept.State = pb.RunState_RUN_STATE_RUNNING
	lost := liveRun("01lost", pb.RunState_RUN_STATE_STARTING)
	client.ClearActions()
	missing, err := r.Reconcile(ctx, cfg, map[string]*pb.LiveRun{"01kept": kept, "01lost": lost, "01ended": liveRun("01ended", pb.RunState_RUN_STATE_ENDED)})
	if err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	if len(actions) != 2 {
		t.Fatalf("expected list and orphan delete, got %v", actions)
	}
	wantJobDelete(t, actions[1], cfg.PigeonsNamespace, "pigeon-01orphan", "uid-pigeon-01orphan")
	if len(missing) != 1 || missing[0].GetRunId() != "01lost" {
		t.Fatalf("missing %v", missing)
	}
	if _, err := client.BatchV1().Jobs(cfg.PigeonsNamespace).Get(ctx, "pigeon-01orphan", metav1.GetOptions{}); err == nil {
		t.Fatal("orphan job survived reconcile")
	}
	if _, err := client.BatchV1().Jobs(cfg.PigeonsNamespace).Get(ctx, "pigeon-01kept", metav1.GetOptions{}); err != nil {
		t.Fatalf("live run's job was deleted: %v", err)
	}
}

// A shared coop serves two tenants, each with its own pigeons namespace.
const (
	globex    = "/tenants/globex"
	dogGlobex = "spiffe://local.dev/tenants/globex01/services/tenantecho"
)

func twoTenantCfg() *pb.Config {
	cfg := jobsCfg()
	cfg.PigeonsNamespace = "schematic-pigeons"
	cfg.PigeonsNamespaces = map[string]string{acme: "tac-seatrials-acme0001", globex: "tac-seatrials-globex01"}
	return cfg
}

func globexRun(id string, state pb.RunState) *pb.LiveRun {
	r := liveRun(id, state)
	r.TenantNamespace, r.CallerSpiffeId = globex, dogGlobex
	return r
}

// jobsIn lists the pigeon Jobs and Secrets in ns by name.
func jobsIn(t *testing.T, client *fake.Clientset, ns string) (jobs, secrets []string) {
	t.Helper()
	ctx := context.Background()
	jl, err := client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jl.Items {
		jobs = append(jobs, j.Name)
	}
	sl, err := client.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sl.Items {
		secrets = append(secrets, s.Name)
	}
	return jobs, secrets
}

func TestJobRunnerRunsEachTenantInItsOwnNamespace(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	mint := &fakeMint{}
	r := &JobRunner{Client: client, Mint: mint, FleetNamespace: "tac-seatrials", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := twoTenantCfg()

	a := liveRun("01aaa", pb.RunState_RUN_STATE_REQUESTED)
	idA, err := r.Start(ctx, cfg, a, cfg.Kinds[0], nil, "")
	if err != nil {
		t.Fatal(err)
	}
	b := globexRun("01bbb", pb.RunState_RUN_STATE_REQUESTED)
	idB, err := r.Start(ctx, cfg, b, cfg.Kinds[0], nil, "")
	if err != nil {
		t.Fatal(err)
	}
	// Each run's Job and Secret are in its own tenant's namespace, and only
	// there; its identity is its own dog's.
	for _, c := range []struct {
		run        *pb.LiveRun
		id, dog    string
		own, other string
	}{
		{a, idA, dogAcme, "tac-seatrials-acme0001", "tac-seatrials-globex01"},
		{b, idB, dogGlobex, "tac-seatrials-globex01", "tac-seatrials-acme0001"},
	} {
		name := "pigeon-" + c.run.GetRunId()
		if c.run.GetJobNamespace() != c.own || c.id != c.dog+"/workloads/"+name {
			t.Fatalf("run %s: job namespace %q, pigeon %q", c.run.GetRunId(), c.run.GetJobNamespace(), c.id)
		}
		if _, err := client.BatchV1().Jobs(c.own).Get(ctx, name, metav1.GetOptions{}); err != nil {
			t.Fatalf("run %s's job is not in %s: %v", c.run.GetRunId(), c.own, err)
		}
		if _, err := client.CoreV1().Secrets(c.own).Get(ctx, name, metav1.GetOptions{}); err != nil {
			t.Fatalf("run %s's secret is not in %s: %v", c.run.GetRunId(), c.own, err)
		}
		if _, err := client.BatchV1().Jobs(c.other).Get(ctx, name, metav1.GetOptions{}); err == nil {
			t.Fatalf("run %s's job is in the other tenant's %s", c.run.GetRunId(), c.other)
		}
		if _, err := client.CoreV1().Secrets(c.other).Get(ctx, name, metav1.GetOptions{}); err == nil {
			t.Fatalf("run %s's secret is in the other tenant's %s", c.run.GetRunId(), c.other)
		}
	}
	if jobs, secrets := jobsIn(t, client, "schematic-pigeons"); len(jobs)+len(secrets) != 0 {
		t.Fatalf("the one-namespace layout's namespace is used beside the map: %v %v", jobs, secrets)
	}
	// A tenant with no entry is refused before its identity is minted.
	other := liveRun("01ccc", pb.RunState_RUN_STATE_REQUESTED)
	other.TenantNamespace = "/tenants/initech"
	if _, err := r.Start(ctx, cfg, other, cfg.Kinds[0], nil, ""); err == nil || !strings.Contains(err.Error(), "/tenants/initech") {
		t.Fatalf("unmapped tenant: %v", err)
	}
	if len(mint.minted) != 2 {
		t.Fatalf("an unmapped tenant's pigeon was minted: %d mints", len(mint.minted))
	}

	// A config change after start moves no live run: Check and Stop go to the
	// namespace the run started in.
	moved := twoTenantCfg()
	moved.PigeonsNamespaces = map[string]string{acme: "tac-seatrials-elsewhere", globex: "tac-seatrials-acme0001"}
	a.State, b.State = pb.RunState_RUN_STATE_RUNNING, pb.RunState_RUN_STATE_RUNNING
	if ended, _, detail, err := r.Check(ctx, moved, a); err != nil || ended {
		t.Fatalf("a's job is not found where it started: ended=%v %q %v", ended, detail, err)
	}
	if err := r.Stop(ctx, moved, b, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := client.BatchV1().Jobs("tac-seatrials-globex01").Get(ctx, "pigeon-01bbb", metav1.GetOptions{}); err == nil {
		t.Fatal("stop did not delete b's job in its own namespace")
	}
	if _, err := client.BatchV1().Jobs("tac-seatrials-acme0001").Get(ctx, "pigeon-01aaa", metav1.GetOptions{}); err != nil {
		t.Fatalf("stopping b touched a's namespace: %v", err)
	}
}

func TestJobRunnerReconcilesEveryTenantNamespace(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	r := &JobRunner{Client: client, Mint: &fakeMint{}, FleetNamespace: "tac-seatrials", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := twoTenantCfg()

	kept := liveRun("01kept", pb.RunState_RUN_STATE_REQUESTED)
	if _, err := r.Start(ctx, cfg, kept, cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	kept.State = pb.RunState_RUN_STATE_RUNNING
	orphan := globexRun("01orphan", pb.RunState_RUN_STATE_REQUESTED)
	if _, err := r.Start(ctx, cfg, orphan, cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	// A Job with a live run's label in a namespace that is not the run's is
	// not that run's pigeon: it is deleted, and the run is missing.
	stray := globexRun("01stray", pb.RunState_RUN_STATE_REQUESTED)
	if _, err := r.Start(ctx, cfg, stray, cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	stray.State, stray.JobNamespace = pb.RunState_RUN_STATE_RUNNING, "tac-seatrials-acme0001"
	lost := globexRun("01lost", pb.RunState_RUN_STATE_STARTING)
	lost.JobNamespace = "tac-seatrials-globex01"

	client.ClearActions()
	missing, err := r.Reconcile(ctx, cfg, map[string]*pb.LiveRun{"01kept": kept, "01lost": lost, "01stray": stray})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range missing {
		ids = append(ids, m.GetRunId())
	}
	sort.Strings(ids)
	if strings.Join(ids, ",") != "01lost,01stray" {
		t.Fatalf("missing %v", ids)
	}
	if jobs, _ := jobsIn(t, client, "tac-seatrials-globex01"); len(jobs) != 0 {
		t.Fatalf("orphans survived in globex's namespace: %v", jobs)
	}
	if jobs, _ := jobsIn(t, client, "tac-seatrials-acme0001"); len(jobs) != 1 || jobs[0] != "pigeon-01kept" {
		t.Fatalf("acme's namespace after reconcile: %v", jobs)
	}

	// A namespace the coop may not list (its tenant's RBAC is gone) is
	// skipped, and its runs are left alone rather than ended.
	client.PrependReactor("list", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "tac-seatrials-globex01" {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "jobs"}, "", errors.New("no role"))
		}
		return false, nil, nil
	})
	missing, err = r.Reconcile(ctx, cfg, map[string]*pb.LiveRun{"01kept": kept, "01lost": lost})
	if err != nil {
		t.Fatalf("a forbidden namespace failed the coop's start: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("runs in an unlistable namespace were ended: %v", missing)
	}
}

func TestJobRunnerOneNamespaceLayout(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	r := &JobRunner{Client: client, Mint: &fakeMint{}, FleetNamespace: "schematic", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := jobsCfg()
	run := globexRun("01one", pb.RunState_RUN_STATE_REQUESTED)
	if _, err := r.Start(ctx, cfg, run, cfg.Kinds[0], nil, ""); err != nil {
		t.Fatal(err)
	}
	if run.GetJobNamespace() != "schematic-pigeons" {
		t.Fatalf("job namespace %q", run.GetJobNamespace())
	}
	// A run started before job_namespace existed is in pigeons_namespace.
	run.JobNamespace, run.State = "", pb.RunState_RUN_STATE_RUNNING
	if ended, _, _, err := r.Check(ctx, cfg, run); err != nil || ended {
		t.Fatalf("pre-#17 run: ended=%v %v", ended, err)
	}
	if missing, err := r.Reconcile(ctx, cfg, map[string]*pb.LiveRun{"01one": run}); err != nil || len(missing) != 0 {
		t.Fatalf("pre-#17 run reconciled: %v %v", missing, err)
	}
	cfg.PigeonsNamespace = ""
	if _, err := r.Start(ctx, cfg, globexRun("01none", pb.RunState_RUN_STATE_REQUESTED), cfg.Kinds[0], nil, ""); err == nil || !strings.Contains(err.Error(), "no pigeons namespace") {
		t.Fatalf("no namespace at all: %v", err)
	}
}

// A shared coop, end to end: each tenant's CreatePigeon puts its Job, its
// Secret and its stored run in its own namespace, never the other's; a tenant
// with no namespace is refused before anything is recorded or minted.
func TestSharedCoopCreatesEachRunInItsTenantNamespace(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	mint := &fakeMint{}
	h := newBareHarness()
	h.s.Jobs = &JobRunner{Client: client, Mint: mint, FleetNamespace: "tac-seatrials", Now: func() time.Time { return h.now }}
	cfg := twoTenantCfg()
	cfg.Kinds[0].MaxDeadlineMs = 600_000
	if err := h.s.CoopConfig(cfg); err != nil {
		t.Fatal(err)
	}

	ta, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	tb, err := h.s.CreatePigeon(ctx, as(dogGlobex, globex), h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	if ta.GetPigeonSpiffeId() != dogAcme+"/workloads/pigeon-"+ta.GetRunId() || tb.GetPigeonSpiffeId() != dogGlobex+"/workloads/pigeon-"+tb.GetRunId() {
		t.Fatalf("identities %q %q", ta.GetPigeonSpiffeId(), tb.GetPigeonSpiffeId())
	}
	for ns, want := range map[string]string{"tac-seatrials-acme0001": "pigeon-" + ta.GetRunId(), "tac-seatrials-globex01": "pigeon-" + tb.GetRunId()} {
		jobs, secrets := jobsIn(t, client, ns)
		if len(jobs) != 1 || jobs[0] != want || len(secrets) != 1 || secrets[0] != want {
			t.Fatalf("%s holds jobs %v secrets %v, want only %s", ns, jobs, secrets, want)
		}
	}
	if h.runs.runs[ta.GetRunId()].GetJobNamespace() != "tac-seatrials-acme0001" || h.runs.runs[tb.GetRunId()].GetJobNamespace() != "tac-seatrials-globex01" {
		t.Fatalf("stored runs do not pin their namespaces: %v %v", h.runs.runs[ta.GetRunId()], h.runs.runs[tb.GetRunId()])
	}

	before := len(h.runs.runs)
	_, err = h.s.CreatePigeon(ctx, as("spiffe://local.dev/tenants/initech1/services/tenantecho", "/tenants/initech"), h.request("echo.ping"))
	wantCode(t, err, codes.FailedPrecondition, "no pigeons namespace for /tenants/initech")
	if len(h.runs.runs) != before || len(mint.minted) != 2 {
		t.Fatalf("a refused tenant left a run (%d, was %d) or a mint (%d)", len(h.runs.runs), before, len(mint.minted))
	}
}

// bootstrapFields is a bootstrap config's top-level keys, decoded.
func bootstrapFields(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var fields map[string]any
	if err := yaml.Unmarshal(data, &fields); err != nil {
		t.Fatalf("bootstrap.yaml is not YAML: %v\n%s", err, data)
	}
	return fields
}

// coopBootstrap is a bootstrap as the operator renders the coop's
// (tacplus-dev/operator#87): its own advertise_host among the keys a pigeon
// shares with it.
const coopBootstrap = `advertise_host: coop0.tac-seatrials.svc.cluster.local
spiffe_trust_domain: local.dev
listen_address:
  host: 0.0.0.0
  port: 8443
kernel_endpoints:
  - host: kernel-0.kernel
    port: 8443
trusted_cas:
  - |
    -----BEGIN CERTIFICATE-----
    MIIB
    -----END CERTIFICATE-----
max_request_size: 10485760
logger:
  format: format-json
  level: level-debug
  output_paths: [stdout]
`

// A pigeon advertises <hostname>.pigeons.<ns>.svc.cluster.local, through its
// bootstrap's advertise_host (tacplus#1061: no chassis reads
// SERVICE_ADVERTISE_HOST any more), and the pod has that name: its hostname
// under the namespace's headless pigeons Service, which the operator renders.
func TestJobRunnerPigeonAdvertisesItsHost(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	mint := &fakeMint{}
	r := &JobRunner{Client: client, Mint: mint, Bootstrap: []byte(coopBootstrap), FleetNamespace: "tac-seatrials", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := twoTenantCfg()
	base := bootstrapFields(t, []byte(coopBootstrap))

	runs := []*pb.LiveRun{
		liveRun("01aaa", pb.RunState_RUN_STATE_REQUESTED),
		liveRun("01bbb", pb.RunState_RUN_STATE_REQUESTED),
		globexRun("01ccc", pb.RunState_RUN_STATE_REQUESTED),
	}
	hosts := map[string]bool{}
	for _, run := range runs {
		if _, err := r.Start(ctx, cfg, run, cfg.Kinds[0], nil, ""); err != nil {
			t.Fatalf("run %s: %v", run.GetRunId(), err)
		}
		ns, name := run.GetJobNamespace(), "pigeon-"+run.GetRunId()
		job, err := client.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		pod := job.Spec.Template.Spec
		if pod.Hostname != name || pod.Subdomain != "pigeons" {
			t.Errorf("run %s: pod hostname %q subdomain %q, want %q under pigeons", run.GetRunId(), pod.Hostname, pod.Subdomain, name)
		}
		if pod.SetHostnameAsFQDN != nil && *pod.SetHostnameAsFQDN {
			t.Errorf("run %s: setHostnameAsFQDN makes the hostname too long for one", run.GetRunId())
		}
		if job.Spec.Template.Labels["coop.tacplus.dev/pigeon"] != "true" {
			t.Errorf("run %s: the pigeons Service selects no pod of it: %v", run.GetRunId(), job.Spec.Template.Labels)
		}
		for _, e := range pod.Containers[0].Env {
			if e.Name == "SERVICE_ADVERTISE_HOST" {
				t.Errorf("run %s: env carries SERVICE_ADVERTISE_HOST: %+v", run.GetRunId(), e)
			}
		}
		secret, err := client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if secret.Immutable == nil || !*secret.Immutable {
			t.Error("bootstrap secret must be immutable")
		}
		got := bootstrapFields(t, secret.Data["bootstrap.yaml"])
		want := pod.Hostname + ".pigeons." + ns + ".svc.cluster.local"
		if got["advertise_host"] != want {
			t.Errorf("run %s: advertise_host %v, want %q", run.GetRunId(), got["advertise_host"], want)
		}
		hosts[want] = true
		// Every other key is the coop's own, as it was.
		for k, v := range base {
			if k != "advertise_host" && !reflect.DeepEqual(got[k], v) {
				t.Errorf("run %s: bootstrap key %s = %v, want the coop's %v", run.GetRunId(), k, got[k], v)
			}
		}
		if len(got) != len(base) {
			t.Errorf("run %s: bootstrap keys %v, want the coop's %v", run.GetRunId(), got, base)
		}
	}
	if len(hosts) != len(runs) {
		t.Errorf("two pigeons advertise one host: %v", hosts)
	}

	// The operator renders the pigeons Service (coop#25 option B): the coop
	// makes no Service call at all, and so needs no RBAC on Services.
	for _, a := range client.Actions() {
		if a.GetResource().Resource == "services" {
			t.Errorf("the coop called %s on services in %s: the operator renders the pigeons Service", a.GetVerb(), a.GetNamespace())
		}
	}
}

// A pod's hostname is a DNS-1123 label of at most 63 chars, unique per run,
// for a run id as the coop makes it and for one far longer.
func TestJobRunnerPigeonHostnameIsALabel(t *testing.T) {
	ctx := context.Background()
	client := fake.NewClientset()
	r := &JobRunner{Client: client, Mint: &fakeMint{}, FleetNamespace: "tac-seatrials", Now: func() time.Time { return time.Unix(1_700_000_000, 0) }}
	cfg := twoTenantCfg()
	long := strings.Repeat("z", 200)
	seen := map[string]string{}
	for _, id := range []string{NewRunID(), strings.Repeat("7", 26), long, long + "y", "01ABC_def"} {
		run := liveRun(id, pb.RunState_RUN_STATE_REQUESTED)
		if _, err := r.Start(ctx, cfg, run, cfg.Kinds[0], nil, ""); err != nil {
			t.Fatal(err)
		}
		job, err := client.BatchV1().Jobs(run.GetJobNamespace()).Get(ctx, "pigeon-"+id, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h := job.Spec.Template.Spec.Hostname
		if errs := validation.IsDNS1123Label(h); len(errs) != 0 || len(h) > 63 {
			t.Errorf("run id %.30s...: hostname %q is not a label: %v", id, h, errs)
		}
		if other, dup := seen[h]; dup {
			t.Errorf("runs %.30s and %.30s share hostname %q", other, id, h)
		}
		seen[h] = id
	}
}
