// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

// coop is the fleet's one door to pigeons: tenant services ask it for a
// pigeon, talk to the pigeon on a thread of the PigeonMessage topic, and the
// coop keeps the run's lifecycle in kernel state and on the PigeonRun record,
// in the run's tenant's stratum.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.uber.org/zap"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/tacplus-dev/coop/internal/admission"
	"github.com/tacplus-dev/coop/internal/bootstrap"
	"github.com/tacplus-dev/coop/internal/coop"
	loggerchassis "github.com/tacplus-dev/coop/tacplus/chassis/logger"
	"github.com/tacplus-dev/coop/tacplus/chassis/token"
	sm "github.com/tacplus-dev/coop/tacplus/s2sm"
	coop_state "github.com/tacplus-dev/coop/tacplus/s2sm/state/services/coop_state"
	pb "github.com/tacplus-dev/coop/tacplus/types/services/coop"
	grpcconfig_pb "github.com/tacplus-dev/coop/tacplus/types/sys/grpcconfig"
)

// tickEvery is how often the coop looks for runs past their deadline or
// ready timeout; both are measured in seconds, so this is fine enough.
const tickEvery = 5 * time.Second

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) > 1 && os.Args[1] == "admission" {
		return admission.Serve(os.Args[2:])
	}
	logger, err := loggerchassis.InstallFromConfig(nil)
	if err != nil {
		return fmt.Errorf("init logger: %w", err)
	}
	zap.ReplaceGlobals(logger)
	defer logger.Sync() //nolint:errcheck

	s, err := sm.New()
	if err != nil {
		return fmt.Errorf("servicemanager: %w", err)
	}
	defer s.Close()

	// The coop's own identity, from the token the fleet minted for it: the
	// sender of every FROM_COOP message and, in MOCK mode, the pigeon.
	raw, err := s.GetToken()
	if err != nil {
		return fmt.Errorf("own token: %w", err)
	}
	own, err := token.ParseToken(raw)
	if err != nil {
		return fmt.Errorf("own token: %w", err)
	}
	if own.GetSubject() == "" {
		return errors.New("own token has no subject")
	}

	server := &coop.Server{
		Publish: s.CreateCoopPigeonMessageBusStreamPublisher(),
		// PigeonRun rows go to the run's tenant's stratum through its record
		// write surface, never onto the bus (#5).
		Records: s.Grpc().Clients().Vservices().RecordMapClient(),
		Runs:    runState{s.StateClients().Services().CoopState()},
		Self:    own.GetSubject(),
		Now:     time.Now,
		Jobs:    jobRunner(s),
	}
	// The coop reads its own topic: it answers for pigeons that are gone and,
	// in MOCK mode, it is the pigeon.
	s.SetOnStreamCoopPigeonMessageBusStreamFunc(server.OnMessage)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		t := time.NewTicker(tickEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				server.Tick(ctx)
			}
		}
	}()
	zap.L().Info("coop", zap.String("self", own.GetSubject()))
	return s.Run(server)
}

// runState is coop.RunState over the generated CoopState client: the live
// runs live in kernel state under the run id. Each call takes the helper's
// traced form, which puts trace on the request and none on the stored value.
type runState struct{ c *coop_state.StateClient }

func (r runState) Fetch(ctx context.Context, runID, trace string) (*pb.LiveRun, error) {
	return r.c.FetchRunsTraced(ctx, runID, trace)
}
func (r runState) Put(ctx context.Context, run *pb.LiveRun, trace string) error {
	_, err := r.c.PutRunsTraced(ctx, run.GetRunId(), run, trace)
	return err
}
func (r runState) All(ctx context.Context, trace string) (map[string]*pb.LiveRun, error) {
	return r.c.FetchAllRunsTraced(ctx, trace)
}

// jobRunner is MODE_JOBS when this coop runs in a cluster with an API token
// (the operator projects one for it); otherwise nil, and the mode is refused.
func jobRunner(s *sm.ServiceManager) coop.Runner {
	rc, err := rest.InClusterConfig()
	if err != nil {
		zap.L().Info("no in-cluster Kubernetes config; MODE_JOBS unavailable", zap.Error(err))
		return nil
	}
	client, err := kubernetes.NewForConfig(rc)
	if err != nil {
		zap.L().Warn("kubernetes client; MODE_JOBS unavailable", zap.Error(err))
		return nil
	}
	// The pigeons get the coop's own bootstrap config, read from where the
	// chassis read it: -c/--config, else the platform's fixed path (tacplus 2.8
	// has no BOOTSTRAP_CONFIG, tacplus#262).
	bootstrapConfig, err := bootstrap.Read(bootstrap.Path(os.Args, grpcconfig_pb.BootstrapConfigPath))
	if err != nil {
		zap.L().Warn("reading the bootstrap config for pigeons; MODE_JOBS unavailable", zap.Error(err))
		return nil
	}
	// The projected API token volume carries this pod's namespace, which is
	// the fleet's.
	ns, err := os.ReadFile("/var/run/secrets/kubernetes.io/serviceaccount/namespace")
	if err != nil {
		zap.L().Warn("reading the pod's namespace; MODE_JOBS unavailable", zap.Error(err))
		return nil
	}
	return &coop.JobRunner{
		Client:         client,
		Mint:           s.Grpc().Clients().Services().MintClient(),
		Bootstrap:      bootstrapConfig,
		FleetNamespace: strings.TrimSpace(string(ns)),
	}
}
