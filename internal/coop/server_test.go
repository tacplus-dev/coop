// Copyright (c) 2026 Jody Scott
// SPDX-License-Identifier: Apache-2.0

package coop

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/tacplus-dev/coop/tacplus/chassis/servicemanager"
	"github.com/tacplus-dev/coop/tacplus/chassis/token"
	pb "github.com/tacplus-dev/coop/tacplus/types/services/coop"
	pigeon_pb "github.com/tacplus-dev/coop/tacplus/types/shared/pigeon"
	token_pb "github.com/tacplus-dev/coop/tacplus/types/sys/token"
)

// acme's dogs are named under its tid (their subjects) and its name (their
// namespace claim), as kernel#23 has it: records route by the tid.
const (
	acme    = "/tenants/acme"
	acmeTid = "acme0001"
	dogAcme = "spiffe://local.dev/tenants/" + acmeTid + "/services/tenantecho"
	coopID  = "spiffe://local.dev/system/services/coop"
)

// as is a verified caller: a tenant service's token.
func as(spiffe, tenant string) *servicemanager.Caller {
	tok := token.NewImmutableToken(&token_pb.Token{Payload: map[string]string{}}).SetSubject(spiffe)
	tok.SetNamespace(tenant)
	return servicemanager.NewCaller(tok, "")
}

// fakeRuns is RunState in memory; calls is each call made of it, with the
// trace_id it carried. allErr, when set, is the next All's error, once.
type fakeRuns struct {
	mu     sync.Mutex
	runs   map[string]*pb.LiveRun
	calls  []runsCall
	allErr error
}

type runsCall struct{ op, trace string }

func (f *fakeRuns) Fetch(_ context.Context, id, trace string) (*pb.LiveRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runsCall{"fetch", trace})
	r, ok := f.runs[id]
	if !ok {
		return nil, nil
	}
	return proto.Clone(r).(*pb.LiveRun), nil
}
func (f *fakeRuns) Put(_ context.Context, r *pb.LiveRun, trace string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runsCall{"put", trace})
	if f.runs == nil {
		f.runs = map[string]*pb.LiveRun{}
	}
	f.runs[r.GetRunId()] = proto.Clone(r).(*pb.LiveRun)
	return nil
}
func (f *fakeRuns) All(_ context.Context, trace string) (map[string]*pb.LiveRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runsCall{"all", trace})
	if err := f.allErr; err != nil {
		f.allErr = nil
		return nil, err
	}
	out := map[string]*pb.LiveRun{}
	for k, v := range f.runs {
		out[k] = proto.Clone(v).(*pb.LiveRun)
	}
	return out, nil
}

type harness struct {
	s    *Server
	runs *fakeRuns
	// store is stratum's record plane; records every row written to it.
	store   *fakeRecords
	msgs    []*pb.PigeonMessage
	records []*pb.PigeonRun
	now     time.Time
}

// newBareHarness is a harness whose server has no config yet.
func newBareHarness() *harness {
	h := &harness{runs: &fakeRuns{}, store: newFakeRecords(), now: time.Unix(1_700_000_000, 0)}
	h.store.onInsert = func(r *pb.PigeonRun) { h.records = append(h.records, r) }
	h.s = &Server{
		Publish: func(_ context.Context, m *pb.PigeonMessage) error { h.msgs = append(h.msgs, m); return nil },
		Records: h.store,
		Runs:    h.runs,
		Self:    coopID,
		Now:     func() time.Time { return h.now },
	}
	return h
}

func newHarness(t *testing.T, cfg *pb.Config) *harness {
	t.Helper()
	h := newBareHarness()
	if err := h.s.CoopConfig(cfg); err != nil {
		t.Fatalf("CoopConfig: %v", err)
	}
	return h
}

func mockCfg() *pb.Config {
	pong := &pigeon_pb.FromPigeon{Body: &pigeon_pb.FromPigeon_Result{Result: &pigeon_pb.PigeonResult{
		Kind: "echo.ping", Status: pigeon_pb.ResultStatus_RESULT_STATUS_OK, Result: []byte("pong"),
	}}}
	return &pb.Config{
		Mode:                 pb.Mode_MODE_MOCK,
		MaxLiveRuns:          32,
		MaxLiveRunsPerTenant: 2,
		ReadyTimeoutMs:       60_000,
		Kinds: []*pb.Kind{{
			Name: "echo.ping", DomainCeiling: []string{"*.example.com", "api.other.org"},
			MaxDeadlineMs: 600_000, MaxBudgetMicros: 1_000_000, MockResult: pong,
		}},
	}
}

func (h *harness) request(kind string) *pb.PigeonRequest {
	return &pb.PigeonRequest{Kind: kind, DeadlineMs: h.now.Add(time.Minute).UnixMilli(), Task: []byte("task")}
}

// toPigeon is what a dog puts on the thread: a ToPigeon task, as the caller.
func (h *harness) toPigeon(tk *pb.PigeonTicket, sender, taskKind string) *pb.PigeonMessage {
	body, _ := proto.Marshal(&pigeon_pb.ToPigeon{Body: &pigeon_pb.ToPigeon_Task{Task: &pigeon_pb.PigeonTask{Kind: taskKind, JobId: "j1"}}})
	return &pb.PigeonMessage{RunId: tk.GetRunId(), ThreadId: tk.GetThreadId(), Direction: pb.Direction_DIRECTION_TO_PIGEON,
		Kind: "echo.ping", Seq: 1, Body: body, TenantNamespace: acme, SpiffeId: sender}
}

func wantCode(t *testing.T, err error, code codes.Code, contains string) {
	t.Helper()
	if status.Code(err) != code {
		t.Fatalf("want %v, got %v", code, err)
	}
	if !strings.Contains(err.Error(), contains) {
		t.Fatalf("want %q in %v", contains, err)
	}
}

func TestCreatePigeonValidations(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)

	_, err := h.s.CreatePigeon(ctx, nil, h.request("echo.ping"))
	wantCode(t, err, codes.Unauthenticated, "no caller identity")

	_, err = h.s.CreatePigeon(ctx, dog, h.request("nope"))
	wantCode(t, err, codes.InvalidArgument, `unknown pigeon kind "nope"`)

	r := h.request("echo.ping")
	r.AllowedDomains = []string{"a.example.com", "evil.org"}
	_, err = h.s.CreatePigeon(ctx, dog, r)
	wantCode(t, err, codes.InvalidArgument, `domain "evil.org" is outside`)

	r = h.request("echo.ping")
	r.DeadlineMs = 0
	_, err = h.s.CreatePigeon(ctx, dog, r)
	wantCode(t, err, codes.InvalidArgument, "deadline_ms is required")

	r.DeadlineMs = h.now.Add(-time.Second).UnixMilli()
	_, err = h.s.CreatePigeon(ctx, dog, r)
	wantCode(t, err, codes.InvalidArgument, "in the past")

	r.DeadlineMs = h.now.Add(time.Hour).UnixMilli()
	_, err = h.s.CreatePigeon(ctx, dog, r)
	wantCode(t, err, codes.InvalidArgument, "exceeds kind echo.ping's maximum")

	r = h.request("echo.ping")
	r.BudgetMicros = 2_000_000
	_, err = h.s.CreatePigeon(ctx, dog, r)
	wantCode(t, err, codes.InvalidArgument, "budget exceeds")

	r = h.request("echo.ping")
	r.LeaseNames = []string{"gmail"}
	_, err = h.s.CreatePigeon(ctx, dog, r)
	wantCode(t, err, codes.FailedPrecondition, "secrets store not available")

	cfg := mockCfg()
	cfg.Mode = pb.Mode_MODE_JOBS
	hj := newHarness(t, cfg)
	_, err = hj.s.CreatePigeon(ctx, dog, hj.request("echo.ping"))
	wantCode(t, err, codes.FailedPrecondition, "MODE_JOBS needs a Kubernetes client")

	cfg = mockCfg()
	cfg.Paused = true
	hp := newHarness(t, cfg)
	_, err = hp.s.CreatePigeon(ctx, dog, hp.request("echo.ping"))
	wantCode(t, err, codes.FailedPrecondition, "coop is paused")

	cfg = mockCfg()
	cfg.PausedTenants = []string{acme}
	hp = newHarness(t, cfg)
	_, err = hp.s.CreatePigeon(ctx, dog, hp.request("echo.ping"))
	wantCode(t, err, codes.FailedPrecondition, "paused for /tenants/acme")
}

func TestCreatePigeonCapsAndIdempotency(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)

	r := h.request("echo.ping")
	r.IdempotencyKey = "k1"
	first, err := h.s.CreatePigeon(ctx, dog, r)
	if err != nil {
		t.Fatal(err)
	}
	again, err := h.s.CreatePigeon(ctx, dog, r)
	if err != nil {
		t.Fatal(err)
	}
	if again.GetRunId() != first.GetRunId() {
		t.Fatalf("same caller + key must return the same run: %s vs %s", again.GetRunId(), first.GetRunId())
	}
	// Another dog with the same key is a different run.
	other, err := h.s.CreatePigeon(ctx, as("spiffe://local.dev/tenants/"+acmeTid+"/services/other", acme), r)
	if err != nil {
		t.Fatal(err)
	}
	if other.GetRunId() == first.GetRunId() {
		t.Fatal("idempotency keys are per caller")
	}
	// The tenant cap is 2 and both are live.
	_, err = h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	wantCode(t, err, codes.ResourceExhausted, "/tenants/acme's cap of 2")

	// A ticket names the mock pigeon as the coop itself and a thread = run id.
	if first.GetPigeonSpiffeId() != coopID || first.GetThreadId() != first.GetRunId() {
		t.Fatalf("ticket %v", first)
	}
	// Two records so far per run: REQUESTED then STARTING, the first carrying the task digest.
	if len(h.records) != 4 || h.records[0].GetState() != pb.RunState_RUN_STATE_REQUESTED || h.records[0].GetTaskDigest() == "" ||
		h.records[1].GetState() != pb.RunState_RUN_STATE_STARTING || h.records[1].GetRecordId() != first.GetRunId()+"/2" {
		t.Fatalf("records %v", h.records)
	}
}

func TestMockRoundTrip(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)
	tk, err := h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	if err := h.s.OnMessage(ctx, h.toPigeon(tk, dogAcme, "echo.ping"), nil); err != nil {
		t.Fatal(err)
	}
	if len(h.msgs) != 2 {
		t.Fatalf("want Ready then Result, got %d messages", len(h.msgs))
	}
	var ready, result pigeon_pb.FromPigeon
	if err := proto.Unmarshal(h.msgs[0].GetBody(), &ready); err != nil || ready.GetReady() == nil {
		t.Fatalf("first message is not Ready: %v %v", err, h.msgs[0])
	}
	if err := proto.Unmarshal(h.msgs[1].GetBody(), &result); err != nil || string(result.GetResult().GetResult()) != "pong" {
		t.Fatalf("second message is not the mock result: %v %v", err, h.msgs[1])
	}
	for i, m := range h.msgs {
		// spiffe_id is eventbus's to stamp from the publish token, so the coop sends none.
		if m.GetDirection() != pb.Direction_DIRECTION_FROM_PIGEON || m.GetSpiffeId() != "" || m.GetSeq() != int64(i+1) || m.GetTenantNamespace() != acme {
			t.Fatalf("message %d: %v", i, m)
		}
	}
	st, err := h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: tk.GetRunId()})
	if err != nil || st.GetState() != pb.RunState_RUN_STATE_RUNNING {
		t.Fatalf("after Ready the run is RUNNING: %v %v", st, err)
	}

	// A task naming another kind fails with INVALID_TASK; the run stays RUNNING.
	if err := h.s.OnMessage(ctx, h.toPigeon(tk, dogAcme, "other.kind"), nil); err != nil {
		t.Fatal(err)
	}
	var bad pigeon_pb.FromPigeon
	_ = proto.Unmarshal(h.msgs[len(h.msgs)-1].GetBody(), &bad)
	if bad.GetResult().GetFailure().GetCode() != pigeon_pb.FailureCode_FAILURE_CODE_INVALID_TASK {
		t.Fatalf("want INVALID_TASK, got %v", bad.GetResult())
	}

	// FROM_* messages are never answered: no loop.
	n := len(h.msgs)
	m := h.toPigeon(tk, dogAcme, "echo.ping")
	m.Direction = pb.Direction_DIRECTION_FROM_PIGEON
	if err := h.s.OnMessage(ctx, m, nil); err != nil || len(h.msgs) != n {
		t.Fatalf("FROM_PIGEON must be ignored: %v %d", err, len(h.msgs)-n)
	}

	// Cancel ends the run DONE and says so on the thread; cancelling again is a no-op.
	if _, err := h.s.CancelPigeon(ctx, dog, &pb.CancelPigeonRequest{RunId: tk.GetRunId()}); err != nil {
		t.Fatal(err)
	}
	last := h.msgs[len(h.msgs)-1]
	if last.GetDirection() != pb.Direction_DIRECTION_FROM_COOP || last.GetError().GetDetail() != "ended: done" {
		t.Fatalf("end message %v", last)
	}
	st, _ = h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: tk.GetRunId()})
	if st.GetState() != pb.RunState_RUN_STATE_ENDED || st.GetEndReason() != pb.EndReason_END_REASON_DONE {
		t.Fatalf("status %v", st)
	}
	n = len(h.msgs)
	if _, err := h.s.CancelPigeon(ctx, dog, &pb.CancelPigeonRequest{RunId: tk.GetRunId()}); err != nil || len(h.msgs) != n {
		t.Fatalf("second cancel: %v %d", err, len(h.msgs)-n)
	}
	// The thread of an ended run answers PIGEON_GONE discarded.
	if err := h.s.OnMessage(ctx, h.toPigeon(tk, dogAcme, "echo.ping"), nil); err != nil {
		t.Fatal(err)
	}
	last = h.msgs[len(h.msgs)-1]
	if last.GetError().GetCode() != pb.MessageErrorCode_MESSAGE_ERROR_CODE_PIGEON_GONE || last.GetError().GetDetail() != "discarded" {
		t.Fatalf("gone message %v", last)
	}
}

func TestOwnRunIsPerCaller(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	tk, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	other := as("spiffe://local.dev/tenants/beta0001/services/tenantecho", "/tenants/beta")
	_, err = h.s.GetPigeon(ctx, other, &pb.GetPigeonRequest{RunId: tk.GetRunId()})
	wantCode(t, err, codes.NotFound, "no run")
	_, err = h.s.CancelPigeon(ctx, other, &pb.CancelPigeonRequest{RunId: tk.GetRunId()})
	wantCode(t, err, codes.NotFound, "no run")
	_, err = h.s.GetPigeon(ctx, as(dogAcme, acme), &pb.GetPigeonRequest{RunId: "missing"})
	wantCode(t, err, codes.NotFound, "no run missing")
}

func TestOnMessageGoneAndForeignSender(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())

	// No such run: never_created.
	m := h.toPigeon(&pb.PigeonTicket{RunId: "nope", ThreadId: "nope"}, dogAcme, "echo.ping")
	if err := h.s.OnMessage(ctx, m, nil); err != nil {
		t.Fatal(err)
	}
	if got := h.msgs[0].GetError(); got.GetCode() != pb.MessageErrorCode_MESSAGE_ERROR_CODE_PIGEON_GONE || got.GetDetail() != "never_created" {
		t.Fatalf("gone %v", h.msgs[0])
	}

	tk, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	// A message from someone other than the run's caller is dropped silently.
	n := len(h.msgs)
	if err := h.s.OnMessage(ctx, h.toPigeon(tk, "spiffe://local.dev/tenants/"+acmeTid+"/services/other", "echo.ping"), nil); err != nil || len(h.msgs) != n {
		t.Fatalf("foreign sender: %v %d", err, len(h.msgs)-n)
	}

	// Killed and expired runs answer with their reason.
	if _, err := h.s.CancelPigeon(ctx, as(dogAcme, acme), &pb.CancelPigeonRequest{RunId: tk.GetRunId(), Reason: pb.DiscardReason_DISCARD_REASON_KILL}); err != nil {
		t.Fatal(err)
	}
	_ = h.s.OnMessage(ctx, h.toPigeon(tk, dogAcme, "echo.ping"), nil)
	if d := h.msgs[len(h.msgs)-1].GetError().GetDetail(); d != "killed" {
		t.Fatalf("want killed, got %q", d)
	}
}

func TestTickEndsLateAndUnreadyRuns(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)
	unready, err := h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	r := h.request("echo.ping")
	r.DeadlineMs = h.now.Add(5 * time.Minute).UnixMilli()
	running, err := h.s.CreatePigeon(ctx, dog, r)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.s.OnMessage(ctx, h.toPigeon(running, dogAcme, "echo.ping"), nil); err != nil {
		t.Fatal(err)
	}

	// Nothing is late yet.
	h.s.Tick(ctx)
	for _, id := range []string{unready.GetRunId(), running.GetRunId()} {
		st, _ := h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: id})
		if st.GetState() == pb.RunState_RUN_STATE_ENDED {
			t.Fatalf("run %s ended early", id)
		}
	}
	// 61s on: the STARTING run missed ready_timeout (60s) and its 60s deadline; the RUNNING one has 5 minutes.
	h.now = h.now.Add(61 * time.Second)
	h.s.Tick(ctx)
	st, _ := h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: unready.GetRunId()})
	if st.GetState() != pb.RunState_RUN_STATE_ENDED || st.GetEndReason() != pb.EndReason_END_REASON_FAILED {
		t.Fatalf("unready run: %v", st)
	}
	st, _ = h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: running.GetRunId()})
	if st.GetState() != pb.RunState_RUN_STATE_RUNNING {
		t.Fatalf("running run: %v", st)
	}
	h.now = h.now.Add(5 * time.Minute)
	h.s.Tick(ctx)
	st, _ = h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: running.GetRunId()})
	if st.GetState() != pb.RunState_RUN_STATE_ENDED || st.GetEndReason() != pb.EndReason_END_REASON_DEADLINE {
		t.Fatalf("expired run: %v", st)
	}
	_ = h.s.OnMessage(ctx, h.toPigeon(running, dogAcme, "echo.ping"), nil)
	if d := h.msgs[len(h.msgs)-1].GetError().GetDetail(); d != "expired" {
		t.Fatalf("want expired, got %q", d)
	}
}

// A run the coop has recorded but not yet started has no pigeon to check;
// the tick leaves it alone until the ready timeout, then ends it FAILED.
func TestTickLeavesARequestedRunAlone(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	run := &pb.LiveRun{RunId: "01req", TenantNamespace: acme, CallerSpiffeId: dogAcme, Kind: "echo.ping",
		State: pb.RunState_RUN_STATE_REQUESTED, DeadlineMs: h.now.Add(10 * time.Minute).UnixMilli(), CreatedMs: h.now.UnixMilli()}
	if err := h.runs.Put(ctx, run, ""); err != nil {
		t.Fatal(err)
	}
	h.s.Tick(ctx)
	got, _ := h.runs.Fetch(ctx, "01req", "")
	if got.GetState() != pb.RunState_RUN_STATE_REQUESTED {
		t.Fatalf("tick touched a run still being started: %v", got)
	}
	h.now = h.now.Add(61 * time.Second)
	h.s.Tick(ctx)
	got, _ = h.runs.Fetch(ctx, "01req", "")
	if got.GetState() != pb.RunState_RUN_STATE_ENDED || got.GetEndReason() != pb.EndReason_END_REASON_FAILED {
		t.Fatalf("an abandoned REQUESTED run must end FAILED: %v", got)
	}
}

const pigeonAcme = dogAcme + "/workloads/pigeon-01job"

// startingJob is a MODE_JOBS run whose Job is up, waiting on its pigeon's Ready.
func startingJob(t *testing.T, h *harness) *pb.LiveRun {
	t.Helper()
	run := &pb.LiveRun{RunId: "01job", ThreadId: "01job", TenantNamespace: acme, CallerSpiffeId: dogAcme, PigeonSpiffeId: pigeonAcme,
		Kind: "echo.ping", State: pb.RunState_RUN_STATE_STARTING, CreatedMs: h.now.UnixMilli(), DeadlineMs: h.now.Add(time.Hour).UnixMilli()}
	if err := h.runs.Put(context.Background(), run, ""); err != nil {
		t.Fatal(err)
	}
	return run
}

// fromPigeon is body, sent on runID's thread by sender.
func fromPigeon(t *testing.T, runID, sender string, body *pigeon_pb.FromPigeon) *pb.PigeonMessage {
	t.Helper()
	raw, err := proto.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return &pb.PigeonMessage{RunId: runID, ThreadId: runID, Direction: pb.Direction_DIRECTION_FROM_PIGEON, Kind: "echo.ping",
		SpiffeId: sender, TenantNamespace: acme, Body: raw}
}

var ready = &pigeon_pb.FromPigeon{Body: &pigeon_pb.FromPigeon_Ready{Ready: &pigeon_pb.Ready{}}}

// A Job pigeon's Ready moves its run to RUNNING, so the ready timeout no
// longer ends it (#32).
func TestJobReadyTransitionsToRunning(t *testing.T) {
	ctx := context.Background()
	h := jobsHarness(t, &traceRunner{}, mockCfg())
	startingJob(t, h)

	m := fromPigeon(t, "01job", pigeonAcme, ready)
	m.TraceId = "trace-ready"
	if err := h.s.OnMessage(ctx, m, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := h.runs.Fetch(ctx, "01job", "")
	if got.GetState() != pb.RunState_RUN_STATE_RUNNING {
		t.Fatalf("ready pigeon remains %s; want RUNNING", got.GetState())
	}
	if len(h.records) != 1 || h.records[0].GetState() != pb.RunState_RUN_STATE_RUNNING || h.records[0].GetTraceId() != "trace-ready" {
		t.Fatalf("want one RUNNING record under trace-ready, got %v", h.records)
	}
	if len(h.msgs) != 0 {
		t.Fatalf("a pigeon's message is never answered: %v", h.msgs)
	}

	// Past ready_timeout_ms (60s), the run is still RUNNING; a second Ready changes nothing.
	h.now = h.now.Add(61 * time.Second)
	h.s.Tick(ctx)
	if err := h.s.OnMessage(ctx, fromPigeon(t, "01job", pigeonAcme, ready), nil); err != nil {
		t.Fatal(err)
	}
	got, _ = h.runs.Fetch(ctx, "01job", "")
	if got.GetState() != pb.RunState_RUN_STATE_RUNNING || len(h.records) != 1 {
		t.Fatalf("ready run after the ready timeout: %v, %d records", got, len(h.records))
	}
}

// Only the run's own pigeon can ready it: a Ready from anyone else, for an
// unknown run, unparseable, or for an ended run changes nothing; in MOCK mode
// the coop's own Ready is mockPigeon's to record.
func TestReadyFromAnotherIdentityChangesNothing(t *testing.T) {
	ctx := context.Background()
	h := jobsHarness(t, &traceRunner{}, mockCfg())
	startingJob(t, h)
	for name, m := range map[string]*pb.PigeonMessage{
		"the caller":         fromPigeon(t, "01job", dogAcme, ready),
		"another pigeon":     fromPigeon(t, "01job", dogAcme+"/workloads/pigeon-01other", ready),
		"no identity":        fromPigeon(t, "01job", "", ready),
		"the coop":           fromPigeon(t, "01job", coopID, ready),
		"an unknown run":     fromPigeon(t, "01nope", pigeonAcme, ready),
		"an unparsable body": {RunId: "01job", Direction: pb.Direction_DIRECTION_FROM_PIGEON, SpiffeId: pigeonAcme, Body: []byte{0xff}},
		"an empty body":      fromPigeon(t, "01job", pigeonAcme, &pigeon_pb.FromPigeon{}),
	} {
		if err := h.s.OnMessage(ctx, m, nil); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got, _ := h.runs.Fetch(ctx, "01job", "")
		if got.GetState() != pb.RunState_RUN_STATE_STARTING || len(h.records) != 0 || len(h.msgs) != 0 {
			t.Fatalf("a Ready from %s changed the run: %v, %d records, %d messages", name, got, len(h.records), len(h.msgs))
		}
		if nope, _ := h.runs.Fetch(ctx, "01nope", ""); nope != nil {
			t.Fatalf("a Ready from %s created a run: %v", name, nope)
		}
	}

	// An ended run stays ended.
	run, _ := h.runs.Fetch(ctx, "01job", "")
	run.State = pb.RunState_RUN_STATE_ENDED
	if err := h.runs.Put(ctx, run, ""); err != nil {
		t.Fatal(err)
	}
	if err := h.s.OnMessage(ctx, fromPigeon(t, "01job", pigeonAcme, ready), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.runs.Fetch(ctx, "01job", ""); got.GetState() != pb.RunState_RUN_STATE_ENDED || len(h.records) != 0 {
		t.Fatalf("a Ready revived an ended run: %v", got)
	}

	// MOCK: the run's pigeon is the coop, and only a task moves it.
	h = newHarness(t, mockCfg())
	tk, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	rec := len(h.records)
	if err := h.s.OnMessage(ctx, fromPigeon(t, tk.GetRunId(), coopID, ready), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.runs.Fetch(ctx, tk.GetRunId(), ""); got.GetState() != pb.RunState_RUN_STATE_STARTING || len(h.records) != rec {
		t.Fatalf("MOCK: the coop's own Ready moved the run: %v", got)
	}
}

func TestPauseKillsLiveRuns(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)
	tk, err := h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := mockCfg()
	cfg.PausedTenants = []string{acme}
	if err := h.s.CoopConfig(cfg); err != nil {
		t.Fatal(err)
	}
	st, _ := h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: tk.GetRunId()})
	if st.GetState() != pb.RunState_RUN_STATE_ENDED || st.GetEndReason() != pb.EndReason_END_REASON_KILLED {
		t.Fatalf("paused tenant's run: %v", st)
	}
}

func TestDomainWithin(t *testing.T) {
	ceiling := []string{"*.example.com", "api.other.org"}
	for d, want := range map[string]bool{
		"a.example.com": true, "A.B.Example.COM": true, "example.com": false, ".example.com": false,
		"api.other.org": true, "x.api.other.org": false, "evil.org": false,
	} {
		if got := domainWithin(d, ceiling); got != want {
			t.Errorf("domainWithin(%q) = %v, want %v", d, got, want)
		}
	}
}

func TestNewRunID(t *testing.T) {
	a, b := NewRunID(), NewRunID()
	if len(a) != 26 || a == b || strings.ToLower(a) != a {
		t.Fatalf("run ids: %q %q", a, b)
	}
}

// ---------------------------------------------------------------- trace_id

// traceRunner is a Runner that remembers the trace_id each Start and Stop
// carried; it can fail Start, and Reconcile returns missing.
type traceRunner struct {
	mockRunner
	failStart bool
	missing   []*pb.LiveRun
	starts    []string
	stops     []string
	// reconciles counts Reconcile's calls; reconcileErr, when set, is the
	// next one's error, once.
	reconciles   int
	reconcileErr error
}

func (r *traceRunner) Start(_ context.Context, _ *pb.Config, _ *pb.LiveRun, _ *pb.Kind, _ []byte, trace string) (string, error) {
	r.starts = append(r.starts, trace)
	if r.failStart {
		return "", errors.New("no pigeon today")
	}
	return r.self, nil
}
func (r *traceRunner) Stop(_ context.Context, _ *pb.Config, _ *pb.LiveRun, trace string) error {
	r.stops = append(r.stops, trace)
	return nil
}
func (r *traceRunner) Reconcile(context.Context, *pb.Config, map[string]*pb.LiveRun) ([]*pb.LiveRun, error) {
	r.reconciles++
	if err := r.reconcileErr; err != nil {
		r.reconcileErr = nil
		return nil, err
	}
	return r.missing, nil
}

// jobsHarness is a harness in MODE_JOBS over a traceRunner.
func jobsHarness(t *testing.T, r *traceRunner, cfg *pb.Config) *harness {
	t.Helper()
	h := newBareHarness()
	r.self = coopID
	h.s.Jobs = r
	cfg.Mode = pb.Mode_MODE_JOBS
	cfg.PigeonsNamespace = "pigeons" // its default, as mockCfg spells out the others
	if err := h.s.CoopConfig(cfg); err != nil {
		t.Fatalf("CoopConfig: %v", err)
	}
	return h
}

// wantTrace: wantMsgs messages were published and wantRecs records written
// since msgs[m] and records[r], and every one of them, and every request to
// the record store, carries trace.
func (h *harness) wantTrace(t *testing.T, trace string, m, r, wantMsgs, wantRecs int) {
	t.Helper()
	if got := len(h.msgs) - m; got != wantMsgs {
		t.Fatalf("want %d messages, got %d: %v", wantMsgs, got, h.msgs[m:])
	}
	if got := len(h.records) - r; got != wantRecs {
		t.Fatalf("want %d records, got %d: %v", wantRecs, got, h.records[r:])
	}
	for _, msg := range h.msgs[m:] {
		if msg.GetTraceId() != trace {
			t.Fatalf("message carries trace_id %q, want %q: %v", msg.GetTraceId(), trace, msg)
		}
	}
	for _, rec := range h.records[r:] {
		if rec.GetTraceId() != trace {
			t.Fatalf("record carries trace_id %q, want %q: %v", rec.GetTraceId(), trace, rec)
		}
	}
	for _, req := range h.store.inserts[len(h.store.inserts)-wantRecs:] {
		if req.GetTraceId() != trace {
			t.Fatalf("InsertIfAbsentPigeonRun carries trace_id %q, want %q: %v", req.GetTraceId(), trace, req)
		}
	}
}

// wantRuns: the RunState calls made since calls[c] are ops, in order, and
// every one of them carries trace.
func (h *harness) wantRuns(t *testing.T, trace string, c int, ops ...string) {
	t.Helper()
	var got []string
	for _, call := range h.runs.calls[c:] {
		got = append(got, call.op)
		if call.trace != trace {
			t.Fatalf("RunState %s carries trace_id %q, want %q", call.op, call.trace, trace)
		}
	}
	if strings.Join(got, ",") != strings.Join(ops, ",") {
		t.Fatalf("RunState calls %q, want %q", got, ops)
	}
}

func wantStops(t *testing.T, r *traceRunner, want ...string) {
	t.Helper()
	if strings.Join(r.stops, ",") != strings.Join(want, ",") {
		t.Fatalf("Stop carried trace_ids %q, want %q", r.stops, want)
	}
}

func TestCreatePigeonCarriesTraceID(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	r := h.request("echo.ping")
	r.TraceId = "trace-create"
	if _, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), r); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-create", 0, 0, 0, 2) // REQUESTED, STARTING
	h.wantRuns(t, "trace-create", 0, "all", "put", "put")
	// The live run is stored, and a stored type never keeps a trace.
	for _, run := range h.runs.runs {
		if run.GetTraceId() != "" {
			t.Fatalf("stored live run keeps trace_id %q", run.GetTraceId())
		}
	}

	// A failed Start owns its rollback. The ENDED record and the
	// FROM_COOP message carry the request's trace too.
	runner := &traceRunner{failStart: true}
	hj := jobsHarness(t, runner, mockCfg())
	c := len(hj.runs.calls)
	if _, err := hj.s.CreatePigeon(ctx, as(dogAcme, acme), r); err == nil {
		t.Fatal("want the start to fail")
	}
	hj.wantTrace(t, "trace-create", 0, 0, 1, 2) // REQUESTED, ENDED; "ended: start failed"
	hj.wantRuns(t, "trace-create", c, "all", "put", "put")
	if strings.Join(runner.starts, ",") != "trace-create" {
		t.Fatalf("Start carried trace_ids %q", runner.starts)
	}
	if len(runner.stops) != 0 {
		t.Fatalf("Stop called after failed Start: %q", runner.stops)
	}
}

func TestCancelPigeonCarriesTraceID(t *testing.T) {
	ctx := context.Background()
	runner := &traceRunner{}
	h := jobsHarness(t, runner, mockCfg())
	dog := as(dogAcme, acme)
	tk, err := h.s.CreatePigeon(ctx, dog, &pb.PigeonRequest{Kind: "echo.ping", DeadlineMs: h.now.Add(time.Minute).UnixMilli(), TraceId: "trace-create"})
	if err != nil {
		t.Fatal(err)
	}
	m, rec, c := len(h.msgs), len(h.records), len(h.runs.calls)
	if _, err := h.s.CancelPigeon(ctx, dog, &pb.CancelPigeonRequest{RunId: tk.GetRunId(), TraceId: "trace-cancel"}); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-cancel", m, rec, 1, 1) // ENDED; "ended: done"
	h.wantRuns(t, "trace-cancel", c, "fetch", "put")
	wantStops(t, runner, "trace-cancel")
}

func TestGetPigeonCarriesTraceID(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)
	tk, err := h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	m, rec, c := len(h.msgs), len(h.records), len(h.runs.calls)
	if _, err := h.s.GetPigeon(ctx, dog, &pb.GetPigeonRequest{RunId: tk.GetRunId(), TraceId: "trace-get"}); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-get", m, rec, 0, 0)
	h.wantRuns(t, "trace-get", c, "fetch")
}

func TestOnMessageCarriesTraceID(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, mockCfg())
	dog := as(dogAcme, acme)
	tk, err := h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}

	// The mock pigeon: Ready, the RUNNING record and the Result.
	m, rec, c := len(h.msgs), len(h.records), len(h.runs.calls)
	task := h.toPigeon(tk, dogAcme, "echo.ping")
	task.TraceId = "trace-task"
	if err := h.s.OnMessage(ctx, task, nil); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-task", m, rec, 2, 1)
	h.wantRuns(t, "trace-task", c, "fetch", "put")

	// No such run: PIGEON_GONE never_created.
	m, rec, c = len(h.msgs), len(h.records), len(h.runs.calls)
	nope := h.toPigeon(&pb.PigeonTicket{RunId: "nope", ThreadId: "nope"}, dogAcme, "echo.ping")
	nope.TraceId = "trace-nope"
	if err := h.s.OnMessage(ctx, nope, nil); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-nope", m, rec, 1, 0)
	h.wantRuns(t, "trace-nope", c, "fetch")

	// An ended run: PIGEON_GONE with its reason.
	if _, err := h.s.CancelPigeon(ctx, dog, &pb.CancelPigeonRequest{RunId: tk.GetRunId()}); err != nil {
		t.Fatal(err)
	}
	m, rec, c = len(h.msgs), len(h.records), len(h.runs.calls)
	late := h.toPigeon(tk, dogAcme, "echo.ping")
	late.TraceId = "trace-late"
	if err := h.s.OnMessage(ctx, late, nil); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-late", m, rec, 1, 0)
	h.wantRuns(t, "trace-late", c, "fetch")

	// A kind gone from the config under a live run: PIGEON_GONE failed.
	tk, err = h.s.CreatePigeon(ctx, dog, h.request("echo.ping"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := mockCfg()
	cfg.Kinds = nil
	if err := h.s.CoopConfig(cfg); err != nil {
		t.Fatal(err)
	}
	m, rec, c = len(h.msgs), len(h.records), len(h.runs.calls)
	orphan := h.toPigeon(tk, dogAcme, "echo.ping")
	orphan.TraceId = "trace-orphan"
	if err := h.s.OnMessage(ctx, orphan, nil); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-orphan", m, rec, 1, 0)
	h.wantRuns(t, "trace-orphan", c, "fetch")
}

func TestCoopConfigCarriesTraceID(t *testing.T) {
	ctx := context.Background()

	// The first config in MODE_JOBS reconciles: a live run with no pigeon
	// ends FAILED under the config's trace.
	lost := &pb.LiveRun{RunId: "01lost", ThreadId: "01lost", TenantNamespace: acme, CallerSpiffeId: dogAcme, Kind: "echo.ping",
		State: pb.RunState_RUN_STATE_RUNNING, DeadlineMs: time.Unix(1_700_000_000, 0).Add(time.Minute).UnixMilli()}
	runner := &traceRunner{missing: []*pb.LiveRun{lost}}
	cfg := mockCfg()
	cfg.TraceId = "trace-config"
	h := jobsHarness(t, runner, cfg)
	h.wantTrace(t, "trace-config", 0, 0, 1, 1)
	h.wantRuns(t, "trace-config", 0, "all", "put")
	wantStops(t, runner, "trace-config")

	// A pause ends the tenant's live runs under the trace of the config that paused it.
	runner.missing = nil
	if _, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), h.request("echo.ping")); err != nil {
		t.Fatal(err)
	}
	m, rec, c := len(h.msgs), len(h.records), len(h.runs.calls)
	runner.stops = nil
	cfg = mockCfg()
	cfg.Mode = pb.Mode_MODE_JOBS
	cfg.PausedTenants = []string{acme}
	cfg.TraceId = "trace-pause"
	if err := h.s.CoopConfig(cfg); err != nil {
		t.Fatal(err)
	}
	h.wantTrace(t, "trace-pause", m, rec, 1, 1)
	h.wantRuns(t, "trace-pause", c, "all", "put")
	wantStops(t, runner, "trace-pause")
}

// Tick is not a request: what it ends carries no trace, not even that of the
// request that created the run.
func TestTickCarriesNoTraceID(t *testing.T) {
	ctx := context.Background()
	runner := &traceRunner{}
	h := jobsHarness(t, runner, mockCfg())
	r := h.request("echo.ping")
	r.TraceId = "trace-create"
	if _, err := h.s.CreatePigeon(ctx, as(dogAcme, acme), r); err != nil {
		t.Fatal(err)
	}
	m, rec, c := len(h.msgs), len(h.records), len(h.runs.calls)
	h.now = h.now.Add(61 * time.Second)
	h.s.Tick(ctx)
	h.wantTrace(t, "", m, rec, 1, 1)
	h.wantRuns(t, "", c, "all", "put")
	wantStops(t, runner, "")
}

// A reconcile that fails, reading the live runs or in the runner, is the
// config delivery's error and stays due: the next delivery reconciles (#34).
func TestReconcileRetriesAfterTransientFailure(t *testing.T) {
	lost := liveRun("01lost", pb.RunState_RUN_STATE_RUNNING)
	runner := &traceRunner{missing: []*pb.LiveRun{lost}}
	h := newBareHarness()
	h.s.Jobs = runner
	if err := h.runs.Put(context.Background(), lost, ""); err != nil {
		t.Fatal(err)
	}

	h.runs.allErr = errors.New("temporary state outage")
	if err := h.s.CoopConfig(jobsCfg()); err == nil || !strings.Contains(err.Error(), "temporary state outage") {
		t.Fatalf("a failed read of the live runs must fail the delivery: %v", err)
	}
	runner.reconcileErr = errors.New("kubernetes unavailable")
	if err := h.s.CoopConfig(jobsCfg()); err == nil || !strings.Contains(err.Error(), "kubernetes unavailable") {
		t.Fatalf("a failed runner reconcile must fail the delivery: %v", err)
	}
	if runner.reconciles != 1 || len(h.msgs) != 0 {
		t.Fatalf("after two failures: %d reconciles, %d messages", runner.reconciles, len(h.msgs))
	}

	if err := h.s.CoopConfig(jobsCfg()); err != nil {
		t.Fatal(err)
	}
	if runner.reconciles != 2 {
		t.Fatalf("reconcile called %d times after retry; want 2", runner.reconciles)
	}
	if got, _ := h.runs.Fetch(context.Background(), "01lost", ""); got.GetState() != pb.RunState_RUN_STATE_ENDED ||
		got.GetEndReason() != pb.EndReason_END_REASON_FAILED {
		t.Fatalf("the run with no pigeon after the retry: %v", got)
	}

	// Succeeded once, it is not repeated.
	if err := h.s.CoopConfig(jobsCfg()); err != nil {
		t.Fatal(err)
	}
	if runner.reconciles != 2 {
		t.Fatalf("a successful reconcile was repeated: %d", runner.reconciles)
	}
}

// A config that is not MODE_JOBS reconciles nothing and leaves the reconcile
// due for the first MODE_JOBS one (#34).
func TestReconcileWaitsForJobsMode(t *testing.T) {
	runner := &traceRunner{}
	h := newBareHarness()
	h.s.Jobs = runner
	if err := h.s.CoopConfig(mockCfg()); err != nil {
		t.Fatal(err)
	}
	if runner.reconciles != 0 {
		t.Fatalf("a MOCK config reconciled: %d", runner.reconciles)
	}
	for range 2 {
		if err := h.s.CoopConfig(jobsCfg()); err != nil {
			t.Fatal(err)
		}
	}
	if runner.reconciles != 1 {
		t.Fatalf("MOCK then two MODE_JOBS configs reconciled %d times; want 1", runner.reconciles)
	}
}

// Config deliveries at once reconcile once, never side by side (#34).
func TestReconcileIsSerialized(t *testing.T) {
	runner := &traceRunner{}
	h := newBareHarness()
	h.s.Jobs = runner
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.s.CoopConfig(jobsCfg()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if runner.reconciles != 1 {
		t.Fatalf("concurrent configs reconciled %d times; want 1", runner.reconciles)
	}
}
