// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package coop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"gopkg.in/yaml.v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"

	"github.com/tacplus-dev/coop/tacplus/chassis/token"
	pb "github.com/tacplus-dev/coop/tacplus/types/services/coop"
	kernel_pb "github.com/tacplus-dev/coop/tacplus/types/services/kernel"
	tokenrequest_pb "github.com/tacplus-dev/coop/tacplus/types/sys/tokenrequest"
)

// Labels on every pigeon Job and Secret; the run label is what reconciliation
// lists by. A tenant namespace is a path, which a label value cannot hold, so
// it rides an annotation.
const (
	labelRun         = "coop.tacplus.dev/run"
	labelKind        = "coop.tacplus.dev/kind"
	annotationTenant = "coop.tacplus.dev/tenant"
	// labelPigeon is on every pigeon pod: the pigeons Service selects by it.
	labelPigeon = "coop.tacplus.dev/pigeon"

	// pigeonsService is the headless Service, one per pigeons namespace, that
	// gives each pigeon pod a DNS name: <hostname>.pigeons.<ns>.svc.cluster.local
	// (the pod's hostname and subdomain). The coop does not create it.
	pigeonsService = "pigeons"

	// pigeonMount is where the Job finds its bootstrap token and config.
	pigeonMount = "/run/pigeon"
	// pigeonConfigDir is the platform's fixed bootstrap config directory: a
	// pigeon on tacplus 2.8 or later reads bootstrap.yaml there, not from
	// BOOTSTRAP_CONFIG (grpcconfig BootstrapConfigPath, tacplus#262).
	pigeonConfigDir = "/etc/tacplus"
	// bootstrapTokenMax is kernel's cap on a workload bootstrap token's life.
	bootstrapTokenMax = 300 * time.Second
	// mintAttempts bounds how often Start sends the pigeon's MintWorkload: a
	// kernel endpoint that is reconnecting (a kernel pod restarted) fails one
	// call, and the generated client makes only the one (tacplus#1169).
	mintAttempts = 4
	// mintAttemptTimeout is one attempt's own deadline, shorter than the
	// dog's, so a dial hung on a gone pod's address leaves time for another.
	mintAttemptTimeout = 10 * time.Second
	// mintMaxBackoff caps the wait between attempts, which starts at 250ms.
	mintMaxBackoff = 2 * time.Second
	// readyGrace is added to a Job's activeDeadlineSeconds past the run's
	// deadline: the coop ends the run at the deadline itself; this is the
	// backstop if the coop is not there to.
	readyGrace = 30 * time.Second
)

// Minter is the part of kernel's Mint client the runner uses.
type Minter interface {
	MintWorkload(ctx context.Context, req *tokenrequest_pb.WorkloadMintRequest, opts ...grpc.CallOption) (*tokenrequest_pb.WorkloadMintResponse, error)
	RevokeWorkload(ctx context.Context, req *kernel_pb.WorkloadRevokeRequest, opts ...grpc.CallOption) error
}

// JobRunner is MODE_JOBS: one Kubernetes Job per pigeon in its tenant's
// pigeons namespace, with an identity kernel mints for the run (A30 §3.2,
// §3.3).
type JobRunner struct {
	Client kubernetes.Interface
	Mint   Minter
	// Bootstrap is the coop's own bootstrap config (bootstrap.Path): the
	// same cluster, CAs and kernel endpoints a pigeon needs, copied into each
	// run's Secret.
	Bootstrap []byte
	// FleetNamespace is the namespace the fleet's services run in. The
	// bootstrap config and ServiceHealthState name them bare (kernel-0.kernel,
	// eventbus0), which resolve only from that namespace, so each pigeon pod
	// gets it as a DNS search domain.
	FleetNamespace string
	Now            func() time.Time
	// MintAttemptTimeout and MintBackoff replace mintAttemptTimeout and the
	// first backoff (250ms) when set; tests set them.
	MintAttemptTimeout time.Duration
	MintBackoff        time.Duration
}

func (r *JobRunner) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

func jobName(run *pb.LiveRun) string { return "pigeon-" + run.GetRunId() }

// pigeonHostname is the pod's hostname: its Job's name, which a run id (26
// chars of [0-9a-z]) keeps a DNS-1123 label. A run id that would not is
// hashed, so the hostname is still a label of its own (≤ 63 chars).
func pigeonHostname(run *pb.LiveRun) string {
	if name := jobName(run); len(validation.IsDNS1123Label(name)) == 0 {
		return name
	}
	sum := sha256.Sum256([]byte(run.GetRunId()))
	return "pigeon-" + hex.EncodeToString(sum[:16])
}

// pigeonAdvertiseHost is the FQDN the pigeon's pod resolves at, from any
// namespace: its hostname under the namespace's pigeons Service.
func pigeonAdvertiseHost(run *pb.LiveRun, ns string) string {
	return pigeonHostname(run) + "." + pigeonsService + "." + ns + ".svc.cluster.local"
}

// pigeonBootstrap is the coop's own bootstrap config with advertise_host set
// to the pigeon's (tacplus#1061: the chassis advertises its health endpoint
// at advertise_host and reads no environment variable for it). Every other
// key is the coop's; the coop's own advertise_host is replaced.
func pigeonBootstrap(base []byte, advertiseHost string) ([]byte, error) {
	var fields map[string]any
	if err := yaml.Unmarshal(base, &fields); err != nil {
		return nil, fmt.Errorf("reading the coop's bootstrap config: %w", err)
	}
	if fields == nil {
		fields = map[string]any{}
	}
	fields["advertise_host"] = advertiseHost
	return yaml.Marshal(fields)
}

// PigeonsNamespace is where a new run for tenant goes: its pigeons_namespaces
// entry, or, while that map is empty (the one-namespace layout),
// pigeons_namespace. Empty when the config names none for tenant.
func PigeonsNamespace(cfg *pb.Config, tenant string) string {
	if m := cfg.GetPigeonsNamespaces(); len(m) > 0 {
		return m[tenant]
	}
	return cfg.GetPigeonsNamespace()
}

// jobNamespace is where a started run's Job is: the namespace pinned on it at
// start, or pigeons_namespace for a run started before runs pinned one.
func jobNamespace(cfg *pb.Config, run *pb.LiveRun) string {
	if ns := run.GetJobNamespace(); ns != "" {
		return ns
	}
	return cfg.GetPigeonsNamespace()
}

// mintWorkload sends req to kernel until it is minted, it is refused, or
// mintAttempts are spent. Kernel's MintWorkload is stateless (it signs a new
// bootstrap token and writes nothing), so sending the same request again is
// safe, and every attempt carries the same trace_id. Only what did not reach
// a serving kernel is tried again: Unavailable, an attempt's own deadline, and
// an error that is no gRPC status at all, which is the chassis pool refusing
// the call before sending it (service "kernel": no healthy endpoints
// available). A refusal (PermissionDenied, Unauthenticated, ...) is final.
func (r *JobRunner) mintWorkload(ctx context.Context, req *tokenrequest_pb.WorkloadMintRequest) (*tokenrequest_pb.WorkloadMintResponse, error) {
	timeout := r.MintAttemptTimeout
	if timeout <= 0 {
		timeout = mintAttemptTimeout
	}
	backoff := min(r.MintBackoff, mintMaxBackoff)
	if backoff <= 0 {
		backoff = 250 * time.Millisecond
	}

	var lastErr error
	attempts := 0
	for {
		if err := ctx.Err(); err != nil {
			lastErr = err
			break
		}
		if attempts > 0 {
			zap.L().Warn("minting the pigeon's identity: retrying", zap.String("workload_name", req.GetWorkloadName()),
				zap.String("trace_id", req.GetTraceId()), zap.Int("attempt", attempts), zap.Error(lastErr))
		}
		attempts++
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		minted, err := r.Mint.MintWorkload(attemptCtx, req)
		cancel()
		if err == nil {
			return minted, nil
		}
		lastErr = err
		st, ok := status.FromError(err)
		if attempts == mintAttempts || ctx.Err() != nil || (ok && st.Code() != codes.Unavailable && st.Code() != codes.DeadlineExceeded) {
			break
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= backoff {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, mintMaxBackoff)
	}
	return nil, fmt.Errorf("minting the pigeon's identity (%d attempts): %w", attempts, lastErr)
}

// Start mints the pigeon's identity, under trace, writes the run's Secret and
// creates its Job. The pigeon's SPIFFE id is the minted token's subject.
func (r *JobRunner) Start(ctx context.Context, cfg *pb.Config, run *pb.LiveRun, kind *pb.Kind, _ []byte, trace string) (string, error) {
	ns := PigeonsNamespace(cfg, run.GetTenantNamespace())
	if ns == "" {
		return "", fmt.Errorf("coop config names no pigeons namespace for %s", run.GetTenantNamespace())
	}
	// Pinned before anything is created, so a start that fails part way is
	// stopped in the namespace it began in.
	run.JobNamespace = ns
	if r.FleetNamespace == "" {
		return "", errors.New("the runner knows no fleet namespace; pigeons could not resolve kernel or eventbus")
	}
	if kind.GetImage() == "" {
		return "", fmt.Errorf("kind %s has no image", kind.GetName())
	}
	limits, err := kindLimits(kind)
	if err != nil {
		return "", err
	}
	tolerations, nodeSelector, affinity, err := podScheduling(cfg.GetPigeonScheduling())
	if err != nil {
		return "", err
	}
	hostname := pigeonHostname(run)
	config, err := pigeonBootstrap(r.Bootstrap, pigeonAdvertiseHost(run, ns))
	if err != nil {
		return "", err
	}
	now := r.now()
	exp := now.Add(bootstrapTokenMax)
	if deadline := time.UnixMilli(run.GetDeadlineMs()); deadline.Before(exp) {
		exp = deadline
	}
	// The pigeon is minted under the dog that asked for it (the coop is the
	// fleet's workload broker, kernel Delegate.workload_broker), so its
	// identity is <dog>/workloads/pigeon-<run>, in the dog's tenant.
	minted, err := r.mintWorkload(ctx, &tokenrequest_pb.WorkloadMintRequest{
		WorkloadName: jobName(run), Terminal: true, Exp: exp.Unix(), ParentSpiffeId: run.GetCallerSpiffeId(), TraceId: trace,
	})
	if err != nil {
		return "", err
	}
	bootstrap := token.NewImmutableToken(minted.GetBootstrapToken())
	pigeonID := bootstrap.GetSubject()
	if pigeonID == "" || bootstrap.GetBase64() == "" {
		return "", errors.New("kernel minted a workload token with no subject or no encoded form")
	}

	name := jobName(run)
	labels := map[string]string{labelRun: run.GetRunId(), labelKind: run.GetKind()}
	podLabels := map[string]string{labelRun: run.GetRunId(), labelKind: run.GetKind(), labelPigeon: "true"}
	annotations := map[string]string{annotationTenant: run.GetTenantNamespace()}
	activeDeadline := int64(time.UnixMilli(run.GetDeadlineMs()).Sub(now)/time.Second) + int64(readyGrace/time.Second)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, Annotations: annotations},
		Spec: batchv1.JobSpec{
			BackoffLimit:            ptr.To(int32(0)),
			ActiveDeadlineSeconds:   ptr.To(activeDeadline),
			TTLSecondsAfterFinished: ptr.To(int32(60)),
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: podLabels, Annotations: annotations},
				Spec: corev1.PodSpec{
					// The name its bootstrap's advertise_host gives: not
					// setHostnameAsFQDN, which made the hostname too long. The
					// operator renders the pigeons Service with the pigeons
					// namespace (tacplus-dev/operator renders coop's pigeons
					// RBAC there, coop#25 option B); the coop creates none.
					Hostname:                     hostname,
					Subdomain:                    pigeonsService,
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptr.To(false),
					DNSConfig:                    &corev1.PodDNSConfig{Searches: []string{r.FleetNamespace + ".svc.cluster.local"}},
					// Where the tenant's workloads run (pigeon_scheduling, #35).
					Tolerations:  tolerations,
					NodeSelector: nodeSelector,
					Affinity:     affinity,
					SecurityContext: &corev1.PodSecurityContext{
						// The Secret's files are root's; fsGroup makes them the pod's
						// group's, which the 0440 mode lets the pigeon read.
						RunAsNonRoot: ptr.To(true), RunAsUser: ptr.To(int64(65532)), RunAsGroup: ptr.To(int64(65532)), FSGroup: ptr.To(int64(65532)),
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Volumes: []corev1.Volume{
						{Name: "pigeon", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: name, DefaultMode: ptr.To(int32(0o440))}}},
						{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
						// The same Secret's bootstrap config alone, at the fixed path.
						{Name: "config", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
							SecretName: name, DefaultMode: ptr.To(int32(0o440)),
							Items: []corev1.KeyToPath{{Key: "bootstrap.yaml", Path: "bootstrap.yaml"}},
						}}},
					},
					Containers: []corev1.Container{{
						Name:  "pigeon",
						Image: kind.GetImage(),
						// The fleet references images by mutable tag (operator local
						// mode, <registry>/schematic/<svc>:local) and pulls Always for
						// its own pods; a pigeon must not run a stale cached one.
						ImagePullPolicy: corev1.PullAlways,
						Env: []corev1.EnvVar{
							{Name: "KERNEL_BOOTSTRAP_TOKEN_FILE", Value: pigeonMount + "/bootstrap.token"},
							// A pigeon on a tacplus before 2.8 reads its bootstrap config here.
							{Name: "BOOTSTRAP_CONFIG", Value: pigeonMount + "/bootstrap.yaml"},
							{Name: "PIGEON_RUN_ID", Value: run.GetRunId()},
							{Name: "PIGEON_THREAD_ID", Value: run.GetThreadId()},
							{Name: "PIGEON_TENANT", Value: run.GetTenantNamespace()},
							{Name: "PIGEON_KIND", Value: run.GetKind()},
							{Name: "PIGEON_CALLER", Value: run.GetCallerSpiffeId()},
							// No SERVICE_ADVERTISE_HOST: the chassis reads its health
							// endpoint's host from the bootstrap's advertise_host
							// (tacplus#1061), which pigeonBootstrap sets.
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "pigeon", MountPath: pigeonMount, ReadOnly: true},
							{Name: "tmp", MountPath: "/tmp"},
							{Name: "config", MountPath: pigeonConfigDir, ReadOnly: true},
						},
						Resources: corev1.ResourceRequirements{Limits: limits, Requests: limits},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptr.To(false),
							ReadOnlyRootFilesystem:   ptr.To(true),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
	// trace: unrelated: the Kubernetes API carries no trace_id.
	created, err := r.Client.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("creating the run's job: %w", err)
	}
	// The Job first, then its Secret born owned by it, so it follows the Job
	// out and the coop never needs to update a Secret. The pod waits on the
	// mount until the Secret exists, which is a moment later.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, Annotations: annotations,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "Job", Name: created.Name, UID: created.UID, Controller: ptr.To(true),
			}}},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"bootstrap.token": []byte(bootstrap.GetBase64()),
			"bootstrap.yaml":  config,
		},
	}
	// trace: unrelated: the Kubernetes API carries no trace_id.
	if _, err := r.Client.CoreV1().Secrets(ns).Create(ctx, secret, metav1.CreateOptions{}); err != nil {
		policy := metav1.DeletePropagationForeground
		// trace: unrelated: the Kubernetes API carries no trace_id.
		_ = r.Client.BatchV1().Jobs(ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &policy})
		return "", fmt.Errorf("creating the run's secret: %w", err)
	}
	run.JobName = name
	return pigeonID, nil
}

// Stop deletes the run's Job (foreground, so its pod and Secret go with it)
// and revokes the pigeon's identity where kernel lets this coop, under trace.
func (r *JobRunner) Stop(ctx context.Context, cfg *pb.Config, run *pb.LiveRun, trace string) error {
	ns := jobNamespace(cfg, run)
	name := jobName(run)
	policy := metav1.DeletePropagationForeground
	// trace: unrelated: the Kubernetes API carries no trace_id.
	if err := r.Client.BatchV1().Jobs(ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &policy}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting job %s: %w", name, err)
	}
	// trace: unrelated: the Kubernetes API carries no trace_id.
	if err := r.Client.CoreV1().Secrets(ns).Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting secret %s: %w", name, err)
	}
	if id := run.GetPigeonSpiffeId(); id != "" {
		if err := r.Mint.RevokeWorkload(ctx, &kernel_pb.WorkloadRevokeRequest{SpiffeId: id, TraceId: trace}); err != nil {
			// Not fatal: the pod is gone and the token's TTL bounds the rest.
			return fmt.Errorf("revoking %s (pod deleted; token expires at its ttl): %w", id, err)
		}
	}
	return nil
}

// Check reports whether the run's Job has finished on its own: a failed Job
// (the pigeon crashed, or Kubernetes gave up on it) ends the run FAILED; a Job
// that completed ends it DONE, the pigeon having exited after its result.
func (r *JobRunner) Check(ctx context.Context, cfg *pb.Config, run *pb.LiveRun) (bool, pb.EndReason, string, error) {
	job, err := r.Client.BatchV1().Jobs(jobNamespace(cfg, run)).Get(ctx, jobName(run), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, pb.EndReason_END_REASON_FAILED, "job gone", nil
	}
	if err != nil {
		return false, pb.EndReason_END_REASON_UNSPECIFIED, "", err
	}
	for _, c := range job.Status.Conditions {
		if c.Status != corev1.ConditionTrue {
			continue
		}
		switch c.Type {
		case batchv1.JobFailed:
			return true, pb.EndReason_END_REASON_FAILED, "job failed: " + c.Reason, nil
		case batchv1.JobComplete:
			return true, pb.EndReason_END_REASON_DONE, "pigeon exited", nil
		}
	}
	return false, pb.EndReason_END_REASON_UNSPECIFIED, "", nil
}

// Reconcile is the coop's start: a Job with no live run is deleted, and the
// live runs with no Job are returned for the coop to end FAILED. It looks in
// every namespace a pigeon may be in: the config's and each live run's own. A
// Job is its run's only in the run's own namespace; elsewhere it is an orphan.
// A namespace the coop may not list (a tenant whose pigeons RBAC is gone) is
// skipped, and its runs are left as they are rather than ended.
func (r *JobRunner) Reconcile(ctx context.Context, cfg *pb.Config, live map[string]*pb.LiveRun) ([]*pb.LiveRun, error) {
	namespaces := map[string]bool{}
	if m := cfg.GetPigeonsNamespaces(); len(m) > 0 {
		for _, ns := range m {
			namespaces[ns] = true
		}
	} else {
		namespaces[cfg.GetPigeonsNamespace()] = true
	}
	for _, run := range live {
		if run.GetState() != pb.RunState_RUN_STATE_ENDED {
			namespaces[jobNamespace(cfg, run)] = true
		}
	}
	delete(namespaces, "")
	have, skipped := map[string]bool{}, map[string]bool{}
	for ns := range namespaces {
		jobs, err := r.Client.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{LabelSelector: labelRun})
		if apierrors.IsForbidden(err) || apierrors.IsNotFound(err) {
			zap.L().Warn("skipping a pigeons namespace the coop may not list", zap.String("namespace", ns), zap.Error(err))
			skipped[ns] = true
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("listing pigeon jobs in %s: %w", ns, err)
		}
		for _, j := range jobs.Items {
			id := j.Labels[labelRun]
			run, ok := live[id]
			if ok && run.GetState() != pb.RunState_RUN_STATE_ENDED && jobNamespace(cfg, run) == ns {
				have[id] = true
				continue
			}
			policy := metav1.DeletePropagationForeground
			if err := r.Client.BatchV1().Jobs(ns).Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &policy}); err != nil && !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("deleting orphan job %s/%s: %w", ns, j.Name, err)
			}
		}
	}
	var missing []*pb.LiveRun
	for id, run := range live {
		if run.GetState() == pb.RunState_RUN_STATE_ENDED || run.GetState() == pb.RunState_RUN_STATE_REQUESTED {
			continue
		}
		if !have[id] && !skipped[jobNamespace(cfg, run)] {
			missing = append(missing, run)
		}
	}
	return missing, nil
}

func kindLimits(kind *pb.Kind) (corev1.ResourceList, error) {
	limits := corev1.ResourceList{}
	if kind.GetCpu() != "" {
		q, err := resource.ParseQuantity(kind.GetCpu())
		if err != nil {
			return nil, fmt.Errorf("kind %s cpu %q: %w", kind.GetName(), kind.GetCpu(), err)
		}
		limits[corev1.ResourceCPU] = q
	}
	if kind.GetMemory() != "" {
		q, err := resource.ParseQuantity(kind.GetMemory())
		if err != nil {
			return nil, fmt.Errorf("kind %s memory %q: %w", kind.GetName(), kind.GetMemory(), err)
		}
		limits[corev1.ResourceMemory] = q
	}
	return limits, nil
}

// podScheduling is the pigeon pod's tolerations, nodeSelector and affinity
// from the config's pigeon_scheduling, copied exactly (#35); each is nil when
// its part of the field is empty, so an unset field leaves the pod as it was.
func podScheduling(s *pb.PigeonScheduling) ([]corev1.Toleration, map[string]string, *corev1.Affinity, error) {
	var tolerations []corev1.Toleration
	for _, t := range s.GetTolerations() {
		var op corev1.TolerationOperator
		switch t.GetOperator() {
		case pb.TolerationOperator_TOLERATION_OPERATOR_EQUAL:
			op = corev1.TolerationOpEqual
		case pb.TolerationOperator_TOLERATION_OPERATOR_EXISTS:
			op = corev1.TolerationOpExists
		default:
			return nil, nil, nil, fmt.Errorf("pigeon_scheduling toleration %q has operator %s", t.GetKey(), t.GetOperator())
		}
		var effect corev1.TaintEffect
		switch t.GetEffect() {
		case pb.TaintEffect_TAINT_EFFECT_NO_SCHEDULE:
			effect = corev1.TaintEffectNoSchedule
		case pb.TaintEffect_TAINT_EFFECT_PREFER_NO_SCHEDULE:
			effect = corev1.TaintEffectPreferNoSchedule
		case pb.TaintEffect_TAINT_EFFECT_NO_EXECUTE:
			effect = corev1.TaintEffectNoExecute
		default:
			return nil, nil, nil, fmt.Errorf("pigeon_scheduling toleration %q has effect %s", t.GetKey(), t.GetEffect())
		}
		toleration := corev1.Toleration{Key: t.GetKey(), Operator: op, Value: t.GetValue(), Effect: effect}
		if t.TolerationSeconds != nil {
			toleration.TolerationSeconds = ptr.To(t.GetTolerationSeconds())
		}
		tolerations = append(tolerations, toleration)
	}
	var selector map[string]string
	if len(s.GetNodeSelector()) > 0 {
		selector = make(map[string]string, len(s.GetNodeSelector()))
		for k, v := range s.GetNodeSelector() {
			selector[k] = v
		}
	}
	var affinity *corev1.Affinity
	if len(s.GetNodeAffinity()) > 0 {
		var term corev1.NodeSelectorTerm
		for _, req := range s.GetNodeAffinity() {
			var op corev1.NodeSelectorOperator
			switch req.GetOperator() {
			case pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_IN:
				op = corev1.NodeSelectorOpIn
			case pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_NOT_IN:
				op = corev1.NodeSelectorOpNotIn
			case pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_EXISTS:
				op = corev1.NodeSelectorOpExists
			case pb.NodeSelectorOperator_NODE_SELECTOR_OPERATOR_DOES_NOT_EXIST:
				op = corev1.NodeSelectorOpDoesNotExist
			default:
				return nil, nil, nil, fmt.Errorf("pigeon_scheduling node_affinity %q has operator %s", req.GetKey(), req.GetOperator())
			}
			term.MatchExpressions = append(term.MatchExpressions, corev1.NodeSelectorRequirement{
				Key: req.GetKey(), Operator: op, Values: append([]string(nil), req.GetValues()...),
			})
		}
		affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{term}},
		}}
	}
	return tolerations, selector, affinity, nil
}
