package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"idp-sandbox/internal/files"
)

// The state machine and the limits of staged delivery (delivered-files-design-v2.md sections 2.6, 6, 7), written before the code.

type stageBE struct {
	mu     sync.Mutex
	reaped []time.Duration
	runs   int
}

func (b *stageBE) Ping(context.Context) error                              { return nil }
func (b *stageBE) CreateWorkspace(context.Context, string, int64) error    { return nil }
func (b *stageBE) DeleteWorkspace(context.Context, string) error           { return nil }
func (b *stageBE) Sweep(context.Context) error                             { return nil }
func (b *stageBE) WriteFile(context.Context, string, string, []byte) error { return nil }
func (b *stageBE) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNoFile
}
func (b *stageBE) ListFiles(context.Context, string, int) ([]FileInfo, error) { return nil, nil }
func (b *stageBE) Run(context.Context, RunSpec) (RunResult, error)            { return RunResult{}, nil }
func (b *stageBE) BinaryFiles() bool                                          { return true }
func (b *stageBE) RunCheck(context.Context, CheckSpec) (RunResult, error) {
	b.mu.Lock()
	b.runs++
	b.mu.Unlock()
	return RunResult{}, nil
}
func (b *stageBE) ReapChecks(_ context.Context, age time.Duration) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reaped = append(b.reaped, age)
	return 0, nil
}

func ticket(tenant, sub, kind string) string {
	b, _ := json.Marshal(map[string]string{"tenant_id": tenant, "sub": sub, "kind": kind})
	return "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(b) + ".c2ln"
}

type rig struct {
	m    *Manager
	be   *stageBE
	now  time.Time
	mu   sync.Mutex
	puts int32
	last struct {
		name string
		data []byte
	}
	putErr error
}

func (r *rig) clock() time.Time        { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
func (r *rig) advance(d time.Duration) { r.mu.Lock(); r.now = r.now.Add(d); r.mu.Unlock() }

func okRunner(_ context.Context, _ string, s string, _ []byte) ([]byte, error) {
	b, _ := json.Marshal(map[string]any{"v": 1, "sha256": s, "verdict": "ok", "detail": "", "checked": "text", "full": "hello"})
	return b, nil
}

func newRig(t *testing.T, tweak func(*Config)) *rig {
	t.Helper()
	cfg := DefaultConfig("py", "sh")
	cfg.StagedDelivery, cfg.FilecheckImage = true, "filecheck-img"
	if tweak != nil {
		tweak(&cfg)
	}
	be := &stageBE{}
	m, err := New(context.Background(), cfg, be, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{m: m, be: be, now: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	m.now = r.clock
	m.SetCheckRunner(okRunner)
	return r
}

func (r *rig) put(_ context.Context, _, name, mt string, data []byte) (files.File, error) {
	atomic.AddInt32(&r.puts, 1)
	r.mu.Lock()
	r.last.name, r.last.data = name, append([]byte(nil), data...)
	r.mu.Unlock()
	if r.putErr != nil {
		return files.File{}, r.putErr
	}
	s := sha256.Sum256(data)
	return files.File{Ref: "file-out", Name: name, MediaType: mt, Size: int64(len(data)), SHA256: hex.EncodeToString(s[:])}, nil
}

var body = []byte("quarterly notes\n")

func (r *rig) stage(t *testing.T, owner, client, name string) Staged {
	t.Helper()
	a, err := r.m.AdmitStage(owner, client, true)
	if err != nil {
		t.Fatalf("admit: %v", err)
	}
	defer a.Release()
	s, err := a.Check(context.Background(), name, body)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if !s.Result.OK() {
		t.Fatalf("%+v", s.Result)
	}
	return s
}

func (r *rig) commit(owner, client string, s Staged) (files.File, error) {
	return r.m.Commit(context.Background(), CommitRequest{Owner: owner, Client: client, Stage: s.Stage, SHA256: s.Result.SHA256, Name: s.Name, Target: ticket("acme", strings.TrimPrefix(owner, "acme/"), "write")}, r.put)
}

const bob, eve = "acme/bob", "acme/eve"

func TestAStageIsIdentifiedAndHoldsTheBytesWithoutDelivering(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	if len(s.Stage) != 32 || s.Name != "notes.txt" || s.Result.SHA256 != hex.EncodeToString(func() []byte { h := sha256.Sum256(body); return h[:] }()) || s.Result.Full != "hello" {
		t.Fatalf("%+v", s)
	}
	if atomic.LoadInt32(&r.puts) != 0 {
		t.Fatal("staging delivered")
	}
	if s2 := r.stage(t, bob, "web", "notes.txt"); s2.Stage == s.Stage {
		t.Fatal("two stages have one id")
	}
}

// K4
func TestAStageOfAnotherOwnerOrClientIsGone(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	for name, who := range map[string][2]string{"another owner": {eve, "web"}, "another client": {bob, "other"}} {
		if _, err := r.commit(who[0], who[1], s); !errors.Is(err, ErrStageGone) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r.m.Discard(eve, "web", s.Stage) // not theirs: nothing happens, and nothing is revealed
	if _, err := r.commit(bob, "web", s); err != nil {
		t.Fatalf("the owner's stage was dropped by another's discard: %v", err)
	}
	if _, err := r.commit(bob, "web", Staged{Stage: strings.Repeat("0", 32), Name: "notes.txt", Result: s.Result}); !errors.Is(err, ErrStageGone) {
		t.Errorf("an unknown stage: %v", err)
	}
}

// K5
func TestTheCommittedBytesAreTheStagedBytes(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	f, err := r.commit(bob, "web", s)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.last.data, body) || f.SHA256 != s.Result.SHA256 || r.last.name != "notes.txt" {
		t.Fatalf("delivered %q as %q (%s)", r.last.data, r.last.name, f.SHA256)
	}
	// the held bytes are hashed again at commit: bytes that changed in memory are not delivered
	s = r.stage(t, bob, "web", "notes.txt")
	r.m.stageMu.Lock()
	r.m.stages[s.Stage].data[0] ^= 1
	r.m.stageMu.Unlock()
	before := atomic.LoadInt32(&r.puts)
	if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageMismatch) || atomic.LoadInt32(&r.puts) != before {
		t.Fatalf("%v, puts %d", err, atomic.LoadInt32(&r.puts))
	}
}

// K6
func TestACommitWithAnotherHashOrNameIsRefusedAndVoids(t *testing.T) {
	for name, tweak := range map[string]func(*CommitRequest){
		"another hash": func(c *CommitRequest) { c.SHA256 = strings.Repeat("a", 64) },
		"another name": func(c *CommitRequest) { c.Name = "other.txt" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			s := r.stage(t, bob, "web", "notes.txt")
			req := CommitRequest{Owner: bob, Client: "web", Stage: s.Stage, SHA256: s.Result.SHA256, Name: s.Name, Target: ticket("acme", "bob", "write")}
			tweak(&req)
			if _, err := r.m.Commit(context.Background(), req, r.put); !errors.Is(err, ErrStageMismatch) {
				t.Fatalf("%v", err)
			}
			// the stage is void: the right request now finds nothing
			if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageGone) {
				t.Fatalf("%v", err)
			}
			if atomic.LoadInt32(&r.puts) != 0 {
				t.Fatal("delivered")
			}
		})
	}
}

// K7
func TestADoubleCommitDeliversOnce(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	a, err := r.commit(bob, "web", s)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.commit(bob, "web", s)
	if err != nil || a != b || atomic.LoadInt32(&r.puts) != 1 {
		t.Fatalf("%v %+v %+v puts %d", err, a, b, atomic.LoadInt32(&r.puts))
	}
	// a repeat with another name or hash is not the same commit
	if _, err := r.m.Commit(context.Background(), CommitRequest{Owner: bob, Client: "web", Stage: s.Stage, SHA256: s.Result.SHA256, Name: "x.txt", Target: ticket("acme", "bob", "write")}, r.put); !errors.Is(err, ErrStageMismatch) {
		t.Errorf("%v", err)
	}
	// the held bytes are released after the commit; only the result stays
	r.m.stageMu.Lock()
	held := r.m.stages[s.Stage].data
	r.m.stageMu.Unlock()
	if held != nil {
		t.Error("the bytes are still held after the commit")
	}
	// the tombstone goes with the TTL
	r.advance(6 * time.Minute)
	r.m.ReapStages(context.Background())
	if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageGone) {
		t.Errorf("%v", err)
	}
}

// K7
func TestACommitAfterDiscardOrEvictionIsGone(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	r.m.Discard(bob, "web", s.Stage)
	r.m.Discard(bob, "web", s.Stage) // idempotent
	r.m.Discard(bob, "web", "nothing")
	if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageGone) {
		t.Fatalf("after a discard: %v", err)
	}
	// a discard does not take back what was committed
	s = r.stage(t, bob, "web", "notes.txt")
	if _, err := r.commit(bob, "web", s); err != nil {
		t.Fatal(err)
	}
	r.m.Discard(bob, "web", s.Stage)
	if _, err := r.commit(bob, "web", s); err != nil {
		t.Fatalf("a committed stage was dropped by a discard: %v", err)
	}
	// eviction
	r = newRig(t, nil)
	first := r.stage(t, bob, "web", "a.txt")
	r.advance(91 * time.Second)
	r.stage(t, bob, "web", "b.txt")
	r.stage(t, bob, "web", "c.txt") // the third evicts the first
	if _, err := r.commit(bob, "web", first); !errors.Is(err, ErrStageGone) {
		t.Fatalf("after eviction: %v", err)
	}
}

// the ticket of a commit is the owner's write ticket; with another the stage stays
func TestACommitWithoutTheOwnersWriteTicketKeepsTheStage(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	for name, target := range map[string]string{"output": "output", "another owner's": ticket("acme", "eve", "write"), "a read ticket": ticket("acme", "bob", "read")} {
		req := CommitRequest{Owner: bob, Client: "web", Stage: s.Stage, SHA256: s.Result.SHA256, Name: s.Name, Target: target}
		if _, err := r.m.Commit(context.Background(), req, r.put); !errors.Is(err, ErrNoDelivery) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if atomic.LoadInt32(&r.puts) != 0 {
		t.Fatal("delivered")
	}
	if _, err := r.commit(bob, "web", s); err != nil {
		t.Fatalf("the stage did not stay: %v", err)
	}
}

func TestACommitDuringACommitIsBusyAndAWorkspaceFailureVoids(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "notes.txt")
	in, out := make(chan struct{}), make(chan struct{})
	slow := func(ctx context.Context, tg, n, mt string, d []byte) (files.File, error) {
		close(in)
		<-out
		return r.put(ctx, tg, n, mt, d)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.m.Commit(context.Background(), CommitRequest{Owner: bob, Client: "web", Stage: s.Stage, SHA256: s.Result.SHA256, Name: s.Name, Target: ticket("acme", "bob", "write")}, slow)
		done <- err
	}()
	<-in
	if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrBusy) {
		t.Errorf("a second commit while one runs: %v", err)
	}
	close(out)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// the Workspace refuses: void, and not tried again
	for name, tc := range map[string]struct {
		err  error
		want error
	}{"a refusal": {errors.New("the Workspace refused the file: no"), nil}, "no answer": {fmt.Errorf("%w: timeout", files.ErrNoAnswer), ErrDeliveryUnknown}, "the ticket": {files.ErrTicket, files.ErrTicket}} {
		r = newRig(t, nil)
		s = r.stage(t, bob, "web", "notes.txt")
		r.putErr = tc.err
		_, err := r.commit(bob, "web", s)
		if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("%s: %v", name, err)
		}
		r.putErr = nil
		if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageGone) || atomic.LoadInt32(&r.puts) != 1 {
			t.Errorf("%s: the stage was not voided: %v puts %d", name, err, atomic.LoadInt32(&r.puts))
		}
	}
}

// K9
func TestAStageYoungerThanTheCheckBudgetIsNeverEvicted(t *testing.T) {
	r := newRig(t, nil)
	a := r.stage(t, bob, "web", "a.txt")
	r.advance(30 * time.Second)
	b := r.stage(t, bob, "web", "b.txt")
	r.advance(10 * time.Second) // a is 40 s old, b 10 s: both are younger than the 90 s a stage is safe for
	if _, err := r.m.AdmitStage(bob, "web", true); !errors.Is(err, ErrCapacity) {
		t.Fatalf("a third stage while two are young: %v", err)
	}
	for _, s := range []Staged{a, b} {
		if _, err := r.commit(bob, "web", s); err != nil {
			t.Fatalf("a young stage was evicted: %v", err)
		}
	}
	// the oldest stage over the budget is the one that goes
	r = newRig(t, nil)
	a = r.stage(t, bob, "web", "a.txt")
	r.advance(10 * time.Second)
	b = r.stage(t, bob, "web", "b.txt")
	r.advance(85 * time.Second) // a is 95 s old, b 85 s
	r.stage(t, bob, "web", "c.txt")
	if _, err := r.commit(bob, "web", b); err != nil {
		t.Errorf("the younger stage was evicted: %v", err)
	}
	if _, err := r.commit(bob, "web", a); !errors.Is(err, ErrStageGone) {
		t.Errorf("the older stage stayed: %v", err)
	}
	// one member's old stage is not evicted for another member's client
	r = newRig(t, nil)
	a = r.stage(t, bob, "web", "a.txt")
	r.stage(t, bob, "web", "b.txt")
	r.advance(2 * time.Minute)
	if adm, err := r.m.AdmitStage(bob, "other-client", true); err == nil {
		adm.Release()
		t.Error("a stage of another client was evicted")
	}
}

// K9
func TestStageLimitsAndTtl(t *testing.T) {
	r := newRig(t, nil)
	r.stage(t, bob, "web", "a.txt")
	r.stage(t, bob, "web", "b.txt")
	if _, err := r.m.AdmitStage(bob, "web", true); !errors.Is(err, ErrCapacity) {
		t.Fatalf("two stages per member: %v", err)
	}
}

func TestTheGlobalStageLimitAndTheTtl(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxStagesPerOwner = 4; c.MaxStages = 8 })
	for i := 0; i < 8; i++ {
		r.stage(t, fmt.Sprintf("acme/u%d", i/4), "web", "a.txt")
	}
	if _, err := r.m.AdmitStage("acme/u9", "web", true); !errors.Is(err, ErrCapacity) {
		t.Fatalf("the ninth: %v", err)
	}
	// stages live five minutes
	r.advance(5*time.Minute + time.Second)
	r.m.ReapStages(context.Background())
	r.m.stageMu.Lock()
	n := len(r.m.stages)
	r.m.stageMu.Unlock()
	if n != 0 {
		t.Fatalf("%d stages after the TTL", n)
	}
	// and one is gone at its commit even before a reap runs
	r = newRig(t, nil)
	s := r.stage(t, bob, "web", "a.txt")
	r.advance(5*time.Minute + time.Second)
	if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageGone) {
		t.Fatalf("%v", err)
	}
}

// a refused file leaves no stage and costs no slot
func TestAStageTheCheckRefusesIsDroppedAtOnce(t *testing.T) {
	r := newRig(t, nil)
	for i := 0; i < 5; i++ {
		r.advance(15 * time.Second)
		a, err := r.m.AdmitStage(bob, "web", true)
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		s, err := a.Check(context.Background(), "a.txt", []byte("a\x00b"))
		a.Release()
		if err != nil || s.Result.Verdict != files.VerdictUnreadable || len(s.Stage) != 32 {
			t.Fatalf("%v %+v", err, s)
		}
		if _, err := r.commit(bob, "web", s); !errors.Is(err, ErrStageGone) {
			t.Fatalf("a refused file can be committed: %v", err)
		}
	}
	if r.be.runs != 0 {
		t.Errorf("a container ran for a file the structural check refuses")
	}
	// the extractor's refusal likewise
	r.m.SetCheckRunner(func(_ context.Context, _ string, s string, _ []byte) ([]byte, error) {
		return []byte(`{"v":1,"sha256":"` + s + `","verdict":"active_content","detail":"docx.field.DDEAUTO"}`), nil
	})
	for i := 0; i < 5; i++ {
		r.advance(15 * time.Second)
		a, err := r.m.AdmitStage(bob, "web", true)
		if err != nil {
			t.Fatalf("round %d: %v", i, err)
		}
		s, err := a.Check(context.Background(), "a.txt", body)
		a.Release()
		if err != nil || s.Result.Verdict != files.VerdictActive {
			t.Fatalf("%v %+v", err, s)
		}
	}
}

// the checks: one per member at a time, a pool of two, a queue of four waiting five seconds
func TestChecksAreBoundedPerMemberAndInAll(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxStagesPerOwner = 4; c.MaxStages = 16; c.CheckQueueWait = 200 * time.Millisecond })
	gate := make(chan struct{})
	var in int32
	r.m.SetCheckRunner(func(ctx context.Context, e, s string, d []byte) ([]byte, error) {
		atomic.AddInt32(&in, 1)
		<-gate
		return okRunner(ctx, e, s, d)
	})
	check := func(owner string, res chan error) {
		a, err := r.m.AdmitStage(owner, "web", true)
		if err != nil {
			res <- err
			return
		}
		defer a.Release()
		_, err = a.Check(context.Background(), "a.txt", body)
		res <- err
	}
	wait := func(n int32) {
		for i := 0; i < 200 && atomic.LoadInt32(&in) < n; i++ {
			time.Sleep(10 * time.Millisecond)
		}
	}
	res := make(chan error, 16)
	go check("acme/a", res)
	wait(1)
	// the same member again: capacity at once
	again := make(chan error, 1)
	go check("acme/a", again)
	if err := <-again; !errors.Is(err, ErrCapacity) {
		t.Fatalf("a second check of one member: %v", err)
	}
	go check("acme/b", res)
	wait(2)
	// the pool is full: the next ones queue (four of them), and the sixth member is refused at once
	for _, o := range []string{"acme/c", "acme/d", "acme/e", "acme/f"} {
		go check(o, res)
	}
	time.Sleep(50 * time.Millisecond)
	over := make(chan error, 1)
	begun := time.Now()
	go check("acme/g", over)
	if err := <-over; !errors.Is(err, ErrCapacity) || time.Since(begun) > 100*time.Millisecond {
		t.Fatalf("a check past the queue is refused at once, not after the wait: %v after %v", err, time.Since(begun))
	}
	// the queued ones give up after their wait
	var gaveUp int
	deadline := time.After(2 * time.Second)
	for gaveUp < 4 {
		select {
		case err := <-res:
			if !errors.Is(err, ErrCapacity) {
				t.Fatalf("a queued check: %v", err)
			}
			gaveUp++
		case <-deadline:
			t.Fatalf("only %d queued checks gave up", gaveUp)
		}
	}
	close(gate)
	for i := 0; i < 2; i++ {
		if err := <-res; err != nil {
			t.Fatalf("a running check failed: %v", err)
		}
	}
}

func TestExportsAreRatedPerMember(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxStagesPerOwner = 20; c.MaxStages = 20 })
	for i := 0; i < 6; i++ {
		a, err := r.m.AdmitStage(bob, "web", true)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		a.Release()
	}
	if _, err := r.m.AdmitStage(bob, "web", true); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("the seventh in a minute: %v", err)
	}
	if a, err := r.m.AdmitStage(eve, "web", true); err != nil {
		t.Fatalf("another member: %v", err)
	} else {
		a.Release()
	}
	// a document_export has been charged by its render already
	if a, err := r.m.AdmitStage(bob, "web", false); err != nil {
		t.Fatalf("an uncharged admission: %v", err)
	} else {
		a.Release()
	}
	r.advance(61 * time.Second)
	if a, err := r.m.AdmitStage(bob, "web", true); err != nil {
		t.Fatalf("after a minute: %v", err)
	} else {
		a.Release()
	}
}

// what the extractor container gave no verdict on is never ok
func TestTheBackendRunnerMapsWhatTheContainerDid(t *testing.T) {
	r := newRig(t, nil)
	r.m.SetCheckRunner(nil) // the backend's own
	for name, tc := range map[string]struct {
		res  RunResult
		want string
	}{
		"a timeout":             {RunResult{TimedOut: true, ExitCode: 137}, files.VerdictCheckTimout},
		"out of memory":         {RunResult{OOMKilled: true, ExitCode: 137}, files.VerdictCheckOOM},
		"a python memory error": {RunResult{ExitCode: 3}, files.VerdictCheckOOM},
		"a crash":               {RunResult{ExitCode: 1, Stderr: "Traceback"}, files.VerdictCheckFailed},
		"too much output":       {RunResult{Truncated: true}, files.VerdictTooLarge},
	} {
		be := &runBE{stageBE: r.be, res: tc.res}
		r.m.be = be
		a, err := r.m.AdmitStage(bob, "web", true)
		if err != nil {
			t.Fatal(err)
		}
		s, err := a.Check(context.Background(), "a.txt", body)
		a.Release()
		if err != nil || s.Result.Verdict != tc.want {
			t.Errorf("%s: %v %+v", name, err, s.Result)
		}
		if be.spec.Image != "filecheck-img" || be.spec.Ext != "txt" || be.spec.SHA256 != s.Result.SHA256 || be.spec.Timeout != 20*time.Second || be.spec.MemoryBytes != 512<<20 || !bytes.Equal(be.spec.Data, body) {
			t.Errorf("%s: spec %+v", name, be.spec)
		}
	}
}

type runBE struct {
	*stageBE
	res  RunResult
	spec CheckSpec
}

func (b *runBE) RunCheck(_ context.Context, s CheckSpec) (RunResult, error) {
	b.spec = s
	return b.res, nil
}

// K-reap: leftovers of an extractor (a delete that failed) are removed by the periodic reap, not only at start
func TestReapRemovesLeftoverCheckContainers(t *testing.T) {
	r := newRig(t, nil)
	r.m.Reap(context.Background())
	r.m.ReapStages(context.Background())
	// a Job lives its 20 s and 30 s of grace and is waited for 15 s more: nothing younger than that is a leftover (v2 appendix 3, 10)
	if len(r.be.reaped) == 0 || r.be.reaped[0] < 65*time.Second {
		t.Fatalf("the backend was asked to reap %v: want older than 65 s", r.be.reaped)
	}
}

// M12
func TestStagedDeliveryIsOffByDefaultAndNeverOnTheIngestInstance(t *testing.T) {
	if DefaultConfig("p", "s").StagedDelivery {
		t.Fatal("on by default")
	}
	cfg := DefaultConfig("p", "s")
	cfg.StagedDelivery = true
	for name, c := range map[string]struct {
		tweak func(*Config)
		owner string
		bad   bool
	}{
		"ok":                                  {func(c *Config) { c.FilecheckImage = "img" }, "default", false},
		"no image":                            {func(c *Config) {}, "default", true},
		"the ingest instance":                 {func(c *Config) { c.FilecheckImage = "img" }, "ingest", true},
		"no transfers":                        {func(c *Config) { c.FilecheckImage = "img"; c.MaxTransferBytes = 0 }, "default", true},
		"a reap age shorter than a Job lives": {func(c *Config) { c.FilecheckImage = "img"; c.CheckReapAge = 40 * time.Second }, "default", true},
	} {
		x := cfg
		c.tweak(&x)
		err := x.ValidateStaged(c.owner)
		if (err != nil) != c.bad {
			t.Errorf("%s: %v", name, err)
		}
	}
	off := DefaultConfig("p", "s")
	if err := off.ValidateStaged("ingest"); err != nil {
		t.Errorf("a switch that is off is no problem: %v", err)
	}
}

// 附三.4: the structural check, which holds parts in memory, runs only with the member's place and one of the pool's
func TestTheStructuralCheckRunsOnlyWithAPlace(t *testing.T) {
	r := newRig(t, func(c *Config) { c.MaxStagesPerOwner = 4; c.MaxStages = 16 })
	gate := make(chan struct{})
	in := make(chan struct{}, 1)
	r.m.SetCheckRunner(func(ctx context.Context, e, s string, d []byte) ([]byte, error) {
		in <- struct{}{}
		<-gate
		return okRunner(ctx, e, s, d)
	})
	first := make(chan error, 1)
	go func() {
		a, err := r.m.AdmitStage(bob, "web", true)
		if err != nil {
			first <- err
			return
		}
		defer a.Release()
		_, err = a.Check(context.Background(), "a.txt", body)
		first <- err
	}()
	<-in
	a, err := r.m.AdmitStage(bob, "web", true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	// a file the structural check refuses: with no place it is not looked at, it is told to wait
	if _, err := a.Check(context.Background(), "a.txt", []byte("a\x00b")); !errors.Is(err, ErrCapacity) {
		t.Fatalf("a file was inspected without a place: %v", err)
	}
	close(gate)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// 附三.14: a commit that runs is not reaped from under itself, even past its time
func TestAStageBeingCommittedIsNotReaped(t *testing.T) {
	r := newRig(t, nil)
	s := r.stage(t, bob, "web", "a.txt")
	in, out := make(chan struct{}), make(chan struct{})
	slow := func(ctx context.Context, tg, n, mt string, d []byte) (files.File, error) {
		close(in)
		<-out
		return r.put(ctx, tg, n, mt, d)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.m.Commit(context.Background(), CommitRequest{Owner: bob, Client: "web", Stage: s.Stage, SHA256: s.Result.SHA256, Name: s.Name, Target: ticket("acme", "bob", "write")}, slow)
		done <- err
	}()
	<-in
	r.advance(10 * time.Minute)
	r.m.ReapStages(context.Background())
	close(out)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if f, err := r.commit(bob, "web", s); err != nil || f.Ref != "file-out" {
		t.Fatalf("the tombstone of the commit was reaped: %v", err)
	}
}

// 附二.7: a deadline over the whole of the check is a verdict, check_timeout, and frees the place
func TestADeadlineOverTheCheckIsACheckTimeout(t *testing.T) {
	r := newRig(t, nil)
	r.m.SetCheckRunner(func(ctx context.Context, _, _ string, _ []byte) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	a, err := r.m.AdmitStage(bob, "web", true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	s, err := a.Check(ctx, "a.txt", body)
	if err != nil || s.Result.Verdict != files.VerdictCheckTimout {
		t.Fatalf("%v %+v", err, s.Result)
	}
	r.m.SetCheckRunner(okRunner)
	a2, err := r.m.AdmitStage(bob, "web", true)
	if err != nil {
		t.Fatalf("the place was not freed: %v", err)
	}
	if _, err := a2.Check(context.Background(), "a.txt", body); err != nil {
		t.Fatal(err)
	}
	a2.Release()
}

// 附二.9: a stage is safe from eviction for 90 s, the HOST's budget and what it takes to reach the commit
func TestAStageIsSafeFromEvictionForNinetySeconds(t *testing.T) {
	r := newRig(t, nil)
	r.stage(t, bob, "web", "a.txt")
	r.stage(t, bob, "web", "b.txt")
	r.advance(80 * time.Second)
	if _, err := r.m.AdmitStage(bob, "web", true); !errors.Is(err, ErrCapacity) {
		t.Fatalf("a stage 80 s old was evicted: %v", err)
	}
	r.advance(15 * time.Second)
	if a, err := r.m.AdmitStage(bob, "web", true); err != nil {
		t.Fatalf("a stage 95 s old was not: %v", err)
	} else {
		a.Release()
	}
}
