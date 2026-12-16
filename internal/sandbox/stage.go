package sandbox

// Staged delivery (delivered-files-design-v2.md section 2.2, 2.6). A file the model asks to deliver is first staged: its bytes are held here, in
// memory, never mounted anywhere; they are hashed, checked by the structural rules and by the extractor in a container of its own, and the HOST
// checks the member's text in what the extractor made of them. Only then does a commit, which names the stage, the hash and the name, deliver the
// held bytes (never the workspace's file, which may have changed since) with the run's write ticket.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"idp-sandbox/internal/filecheck"
	"idp-sandbox/internal/files"
)

var (
	// ErrStageGone: no such stage for this owner and client (it never was, it was discarded, evicted or expired, the process restarted, or it is
	// another member's: the answer does not say which).
	ErrStageGone = errors.New("the staged file is gone; stage it again")
	// ErrStageMismatch: the commit names another hash or another name than the stage; the stage is void.
	ErrStageMismatch = errors.New("the hash or the name is not the staged file's; the stage is void")
	// ErrNoDelivery: the commit's ticket is not the owner's write ticket.
	ErrNoDelivery = errors.New("this run has no usable write ticket for the delivery")
	// ErrDeliveryUnknown: the Workspace did not answer, so the file may have been delivered; the commit is not repeated, so as not to deliver two.
	ErrDeliveryUnknown = errors.New("the delivery's outcome is unknown")
)

// CheckSpec is one run of the extractor: Data goes in as f.<Ext>, read only, in a fresh container (or Job) with no network.
type CheckSpec struct {
	Image, Ext, SHA256 string
	Data               []byte
	Timeout            time.Duration
	MemoryBytes        int64
}

// CheckBackend is a Backend that can run the extractor (both do), and remove what a run of it left behind.
type CheckBackend interface {
	// RunCheck returns the extractor's stdout in Stdout; its stderr is not trusted and not kept.
	RunCheck(ctx context.Context, spec CheckSpec) (RunResult, error)
	// ReapChecks removes extractor containers, volumes, Jobs and ConfigMaps older than olderThan.
	ReapChecks(ctx context.Context, olderThan time.Duration) (int, error)
}

const (
	sPending = iota
	sStaged
	sCommitting
	sCommitted
)

type stage struct {
	id, owner, client, name, sha string
	state                        int
	data                         []byte
	created, expires             time.Time
	result                       files.File // the tombstone of a commit
}

// Staged is the outcome of a check: a stage id (also for a refused file, which is not kept), the name and the result.
type Staged struct {
	Stage  string
	Name   string
	Result filecheck.Result
}

// Admission is the right to stage one file: it holds one of the member's slots while the file is made, read and checked.
type Admission struct {
	m             *Manager
	id            string
	owner, client string
	done          bool
}

// StagedDelivery says whether this instance stages deliveries.
func (m *Manager) StagedDelivery() bool { return m.cfg.StagedDelivery }

// SetCheckRunner replaces the extractor's runner (for tests); nil restores the backend's.
func (m *Manager) SetCheckRunner(r filecheck.Runner) {
	m.stageMu.Lock()
	m.runner = r
	m.stageMu.Unlock()
}

// ValidateStaged refuses a configuration that turns the switch on where it must not be, or without what it needs. The ingest instance never stages:
// the knowledge base's import path and its catalogue stay as they are (v2 section 2.7).
func (c Config) ValidateStaged(owner string) error {
	if !c.StagedDelivery {
		return nil
	}
	switch {
	case owner == "ingest":
		return errors.New("staged delivery is never on for the ingest instance")
	case c.FilecheckImage == "":
		return errors.New("IDP_SANDBOX_STAGED_DELIVERY needs IDP_SANDBOX_FILECHECK_IMAGE")
	case c.MaxTransferBytes <= 0:
		return errors.New("IDP_SANDBOX_STAGED_DELIVERY needs file transfers")
	case c.CheckReapAge < c.CheckTimeout+45*time.Second:
		return errors.New("an extractor is reaped no earlier than its time limit, the Job's grace (30 s) and the wait's 15 s")
	case c.MaxStages < 1 || c.MaxStagesPerOwner < 1 || c.MaxChecks < 1 || c.StageTTL <= 0 || c.CheckBudget <= 0 || c.CheckTimeout <= 0:
		return errors.New("the staging limits are not valid")
	}
	return nil
}

func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// AdmitStage reserves a stage for owner's client: refused with ErrCapacity when the member holds the most stages, or the sandbox the most, and none
// of them is old enough to be evicted (older than the HOST's check budget, and the same member's own client's for the member's limit), and with
// ErrRateLimited when the member made more exports than a minute allows (charged here, unless the render already was: document_export).
func (m *Manager) AdmitStage(owner, client string, chargeRate bool) (*Admission, error) {
	if !m.cfg.StagedDelivery {
		return nil, fmt.Errorf("%w: staged delivery is not enabled", ErrInvalid)
	}
	if err := m.checkOwner(owner); err != nil {
		return nil, err
	}
	m.stageMu.Lock()
	m.reapStagesLocked()
	held, mine := 0, 0
	for _, s := range m.stages {
		if s.state == sCommitted {
			continue
		}
		held++
		if s.owner == owner {
			mine++
		}
	}
	if mine >= m.cfg.MaxStagesPerOwner {
		if !m.evictLocked(func(s *stage) bool { return s.owner == owner && s.client == client }) {
			m.stageMu.Unlock()
			return nil, ErrCapacity
		}
		held--
	}
	if held >= m.cfg.MaxStages {
		if !m.evictLocked(func(*stage) bool { return true }) {
			m.stageMu.Unlock()
			return nil, ErrCapacity
		}
	}
	now := m.now()
	a := &Admission{m: m, id: randomID(), owner: owner, client: client}
	m.stages[a.id] = &stage{id: a.id, owner: owner, client: client, state: sPending, created: now, expires: now.Add(m.cfg.StageTTL)}
	m.stageMu.Unlock()
	if chargeRate {
		if err := m.chargeExport(owner); err != nil {
			a.Release()
			return nil, err
		}
	}
	return a, nil
}

// evictLocked drops the oldest staged (not pending, not committing) file that match accepts and that is older than the check budget.
func (m *Manager) evictLocked(match func(*stage) bool) bool {
	var oldest *stage
	now := m.now()
	for _, s := range m.stages {
		if s.state != sStaged || now.Sub(s.created) <= m.cfg.CheckBudget || !match(s) {
			continue
		}
		if oldest == nil || s.created.Before(oldest.created) {
			oldest = s
		}
	}
	if oldest == nil {
		return false
	}
	delete(m.stages, oldest.id)
	oldest.data = nil
	return true
}

func (m *Manager) reapStagesLocked() int {
	now, n := m.now(), 0
	for id, s := range m.stages {
		if now.After(s.expires) && s.state != sCommitting { // a commit that is running is not reaped from under itself
			delete(m.stages, id)
			s.data = nil
			n++
		}
	}
	return n
}

// ReapStages drops the stages and tombstones past their time, and asks the backend to remove the extractors a failed delete left behind (older
// than Config.CheckReapAge: more than a Job lives, its time limit and grace, and a wait for it). Run it every 30 seconds.
func (m *Manager) ReapStages(ctx context.Context) {
	m.stageMu.Lock()
	m.reapStagesLocked()
	m.stageMu.Unlock()
	if cb, ok := m.be.(CheckBackend); ok && m.cfg.StagedDelivery {
		if n, err := cb.ReapChecks(ctx, m.cfg.CheckReapAge); err != nil {
			m.log.Warn("reap of extractors", "err", err)
		} else if n > 0 {
			m.log.Info("removed extractors a failed delete left behind", "n", n)
		}
	}
}

// Discard drops the file that was just checked (it is not to be kept).
func (a *Admission) Discard() {
	m := a.m
	m.stageMu.Lock()
	if s := m.stages[a.id]; s != nil {
		delete(m.stages, a.id)
		s.data = nil
	}
	m.stageMu.Unlock()
}

// Release gives the reservation back (idempotent). Check has turned it into a stage when the file passed.
func (a *Admission) Release() {
	m := a.m
	m.stageMu.Lock()
	defer m.stageMu.Unlock()
	if s := m.stages[a.id]; s != nil && s.state == sPending {
		delete(m.stages, a.id)
	}
	a.done = true
}

// backendRunner runs the extractor in the backend's isolation and maps what came of it to what the driver reads.
func (m *Manager) backendRunner(ctx context.Context, ext, sha string, data []byte) ([]byte, error) {
	cb, ok := m.be.(CheckBackend)
	if !ok {
		return nil, errors.New("this backend cannot run the extractor")
	}
	res, err := cb.RunCheck(ctx, CheckSpec{Image: m.cfg.FilecheckImage, Ext: ext, SHA256: sha, Data: data, Timeout: m.cfg.CheckTimeout, MemoryBytes: m.cfg.CheckMemoryBytes})
	if err != nil {
		return nil, err
	}
	switch {
	case res.TimedOut:
		return nil, &filecheck.RunError{Verdict: files.VerdictCheckTimout}
	case res.OOMKilled || res.ExitCode == 3:
		return nil, &filecheck.RunError{Verdict: files.VerdictCheckOOM}
	case res.Truncated:
		return nil, &filecheck.RunError{Verdict: files.VerdictTooLarge}
	case res.ExitCode != 0:
		return nil, &filecheck.RunError{Verdict: files.VerdictCheckFailed}
	}
	return []byte(res.Stdout), nil
}

func (m *Manager) checkRunner() filecheck.Runner {
	m.stageMu.Lock()
	r := m.runner
	m.stageMu.Unlock()
	if r != nil {
		return r
	}
	return m.backendRunner
}

// acquireCheck takes one of the extractor pool's places: at once, or after waiting up to CheckQueueWait with at most CheckQueue others waiting.
func (m *Manager) acquireCheck(ctx context.Context) error {
	select {
	case m.checks <- struct{}{}:
		return nil
	default:
	}
	m.stageMu.Lock()
	if m.queued >= m.cfg.CheckQueue {
		m.stageMu.Unlock()
		return ErrCapacity
	}
	m.queued++
	m.stageMu.Unlock()
	defer func() { m.stageMu.Lock(); m.queued--; m.stageMu.Unlock() }()
	t := time.NewTimer(m.cfg.CheckQueueWait)
	defer t.Stop()
	select {
	case m.checks <- struct{}{}:
		return nil
	case <-t.C:
		return ErrCapacity
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Check checks the file and, when it passes, keeps its bytes as a stage. The structural rules of Go run first and cost no container; a member has one
// extractor at a time and the sandbox a few. A file that is refused is not kept: its Staged carries an id nobody can commit.
func (a *Admission) Check(ctx context.Context, name string, data []byte) (Staged, error) {
	m := a.m
	out := Staged{Stage: a.id, Name: name}
	m.stageMu.Lock()
	if m.checking[a.owner] {
		m.stageMu.Unlock()
		return Staged{}, ErrCapacity
	}
	m.checking[a.owner] = true
	m.stageMu.Unlock()
	defer func() { m.stageMu.Lock(); delete(m.checking, a.owner); m.stageMu.Unlock() }()
	if err := m.acquireCheck(ctx); err != nil {
		return Staged{}, err
	}
	// the structural check holds the file's parts in memory as it reads them: it runs only with the member's place and one of the pool's
	held, ref := files.CheckDelivery(name, data)
	if ref != nil {
		<-m.checks
		sum := sha256.Sum256(data)
		out.Result = filecheck.Result{Verdict: ref.Verdict, Detail: filecheck.Detail(ref.Detail), SHA256: hex.EncodeToString(sum[:]), Size: len(data)}
		a.Release()
		return out, nil
	}
	res := filecheck.Extract(ctx, m.checkRunner(), name, held)
	<-m.checks
	if !res.OK() && errors.Is(ctx.Err(), context.DeadlineExceeded) { // the staging deadline, not the extractor's own failure
		res = filecheck.Result{Verdict: files.VerdictCheckTimout, Detail: "other", SHA256: res.SHA256, Size: res.Size}
	}
	out.Result = res
	if !res.OK() {
		a.Release()
		return out, nil
	}
	m.stageMu.Lock()
	defer m.stageMu.Unlock()
	s := m.stages[a.id]
	if s == nil || s.state != sPending { // reaped while it was being checked
		return Staged{}, ErrStageGone
	}
	now := m.now()
	s.state, s.name, s.sha, s.data, s.created, s.expires = sStaged, name, res.SHA256, append([]byte(nil), held...), now, now.Add(m.cfg.StageTTL)
	a.done = true
	return out, nil
}

// PutFunc delivers bytes with the ticket (files.Client.Put).
type PutFunc func(ctx context.Context, target, name, mediaType string, data []byte) (files.File, error)

// CommitRequest is what the HOST sends to deliver a stage.
type CommitRequest struct{ Owner, Client, Stage, SHA256, Name, Target string }

// Commit delivers the stage's bytes. Another owner's or client's stage is not found; another hash or name voids the stage; a ticket that is not the
// owner's write ticket leaves it; a commit that is running makes a second one busy; a repeat of a finished commit gets the same answer and delivers
// nothing; and what the Workspace refuses or does not answer voids the stage, never to be tried again.
func (m *Manager) Commit(ctx context.Context, r CommitRequest, put PutFunc) (files.File, error) {
	if err := m.checkOwner(r.Owner); err != nil {
		return files.File{}, err
	}
	m.stageMu.Lock()
	s := m.stages[r.Stage]
	if s == nil || s.owner != r.Owner || s.client != r.Client || s.state == sPending || m.now().After(s.expires) {
		if s != nil && s.owner == r.Owner && m.now().After(s.expires) {
			delete(m.stages, r.Stage)
		}
		m.stageMu.Unlock()
		return files.File{}, ErrStageGone
	}
	if r.SHA256 != s.sha || r.Name != s.name {
		if s.state == sStaged {
			delete(m.stages, s.id)
			s.data = nil
		}
		m.stageMu.Unlock()
		return files.File{}, ErrStageMismatch
	}
	switch s.state {
	case sCommitted:
		f := s.result
		m.stageMu.Unlock()
		return f, nil
	case sCommitting:
		m.stageMu.Unlock()
		return files.File{}, ErrBusy
	}
	if err := files.For(r.Target, "write", r.Owner); err != nil {
		m.stageMu.Unlock()
		return files.File{}, fmt.Errorf("%w: %v", ErrNoDelivery, err)
	}
	sum := sha256.Sum256(s.data)
	if hex.EncodeToString(sum[:]) != s.sha { // the held bytes are not what was checked
		delete(m.stages, s.id)
		s.data = nil
		m.stageMu.Unlock()
		return files.File{}, ErrStageMismatch
	}
	s.state = sCommitting
	data := s.data
	m.stageMu.Unlock()

	f, err := put(ctx, r.Target, s.name, files.MediaType(s.name), data)

	m.stageMu.Lock()
	defer m.stageMu.Unlock()
	if err != nil { // void, and not tried again: a refused file is refused, and one that may have been taken must not be delivered twice
		delete(m.stages, s.id)
		s.data = nil
		if errors.Is(err, files.ErrNoAnswer) {
			return files.File{}, fmt.Errorf("%w: %v", ErrDeliveryUnknown, err)
		}
		return files.File{}, err
	}
	s.state, s.data, s.result = sCommitted, nil, f
	s.expires = m.now().Add(m.cfg.StageTTL)
	return f, nil
}

// Discard drops a stage that has not been committed. It is idempotent, says nothing about stages that are not the caller's, and does not take back
// a delivery.
func (m *Manager) Discard(owner, client, stageID string) {
	m.stageMu.Lock()
	defer m.stageMu.Unlock()
	if s := m.stages[stageID]; s != nil && s.owner == owner && s.client == client && s.state == sStaged {
		delete(m.stages, stageID)
		s.data = nil
	}
}
