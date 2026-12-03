package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// document_export's run (ADR-0001 D26). The command is one fixed argument vector: no text of the caller's reaches it, the
// file's content goes in as in.md and nothing but the file's path is named. A title comes from the Markdown's front matter.
var exportArgv = [...]string{"md2pdf", "--export", "/work/in.md", "/work/out.pdf"}

// exportArgvMD is the command of format md: the same sanitiser, written out as Markdown.
var exportArgvMD = [...]string{"md2pdf", "--export-md", "/work/in.md", "/work/out.md"}

// ExportArgv is the command an export to PDF runs.
func ExportArgv() []string { return append([]string(nil), exportArgv[:]...) }

// ExportArgvFor is the command of a format: "pdf" or "md". Nothing else is a format.
func ExportArgvFor(format string) []string {
	if format == "md" {
		return append([]string(nil), exportArgvMD[:]...)
	}
	return ExportArgv()
}

// ExportInputMax is the largest Markdown an export takes (md2pdf --export refuses more as well).
const ExportInputMax = 256 << 10

// chargeExport counts one export of owner in the last minute and refuses (ErrRateLimited) the one over
// Config.ExportsPerMinute. It is called only by a caller that holds a pool slot, so a full pool never costs a member one.
func (m *Manager) chargeExport(owner string) error {
	m.exportMu.Lock()
	defer m.exportMu.Unlock()
	now := m.now()
	recent := m.exportTimes[owner][:0]
	for _, at := range m.exportTimes[owner] {
		if now.Sub(at) < time.Minute {
			recent = append(recent, at)
		}
	}
	if len(recent) >= m.cfg.ExportsPerMinute {
		m.exportTimes[owner] = recent
		return ErrRateLimited
	}
	m.exportTimes[owner] = append(recent, now)
	return nil
}

func (m *Manager) pruneExportTimes() {
	m.exportMu.Lock()
	defer m.exportMu.Unlock()
	now := m.now()
	for owner, times := range m.exportTimes {
		if len(times) == 0 || now.Sub(times[len(times)-1]) >= time.Minute {
			delete(m.exportTimes, owner)
		}
	}
}

// ExportResult is what an export run left: its result and, when it exited 0 and wrote one, the file (the PDF or the Markdown).
type ExportResult struct {
	Run  RunResult
	Data []byte
}

// RunExport makes a PDF ("pdf") or sanitised Markdown ("md") of markdown: a slot of the export pool (Config.MaxExports,
// never MaxWorkspaces or the member's MaxPerOwner; ErrExportBusy when it is full), then the member's rate is charged
// (ErrRateLimited; the slot is given back), a fresh workspace of its own with the text as in.md, the one fixed command of
// the format in the office image without network and within the run time limit, the file read back, and the workspace
// deleted whatever happened.
func (m *Manager) RunExport(ctx context.Context, owner, format string, markdown []byte) (ExportResult, error) {
	if format != "pdf" && format != "md" {
		return ExportResult{}, fmt.Errorf("%w: format must be pdf or md", ErrInvalid)
	}
	if err := m.checkOwner(owner); err != nil {
		return ExportResult{}, err
	}
	lang, ok := m.cfg.Languages["office"]
	if !ok {
		return ExportResult{}, fmt.Errorf("%w: the office image is not configured", ErrInvalid)
	}
	if len(markdown) == 0 || len(markdown) > ExportInputMax {
		return ExportResult{}, fmt.Errorf("%w: the Markdown must be 1..%d bytes", ErrInvalid, ExportInputMax)
	}
	m.exportMu.Lock()
	if m.exportsLive >= m.cfg.MaxExports {
		m.exportMu.Unlock()
		return ExportResult{}, ErrExportBusy
	}
	m.exportsLive++
	m.exportMu.Unlock()
	defer func() {
		m.exportMu.Lock()
		m.exportsLive--
		m.exportMu.Unlock()
	}()
	if err := m.chargeExport(owner); err != nil {
		return ExportResult{}, err
	}

	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ExportResult{}, err
	}
	name := m.cfg.Namespace + "x" + hex.EncodeToString(b[:])
	if err := m.be.CreateWorkspace(ctx, name, m.cfg.Limits.WorkspaceBytes); err != nil {
		return ExportResult{}, err
	}
	defer func() {
		// the caller may have gone away (a timeout, a cancelled request): the workspace is deleted all the same
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := m.be.DeleteWorkspace(dctx, name); err != nil {
			m.log.Warn("export: delete", "err", err)
		}
	}()
	if err := m.be.WriteFile(ctx, name, "in.md", markdown); err != nil {
		return ExportResult{}, err
	}
	timeout := m.cfg.Limits.Timeout
	if timeout <= 0 || timeout > 20*time.Second {
		timeout = 20 * time.Second
	}
	res, err := m.be.Run(ctx, RunSpec{Workspace: name, Image: lang.Image, Cmd: ExportArgvFor(format), Limits: m.cfg.Limits,
		Timeout: timeout, Egress: false})
	if err != nil {
		return ExportResult{}, err
	}
	out := ExportResult{Run: res}
	if res.ExitCode != 0 || res.TimedOut || res.OOMKilled {
		return out, nil
	}
	outFile := "out." + format
	var data []byte
	if br, ok := m.be.(BinaryReader); ok {
		data, err = br.ReadBytes(ctx, name, outFile, m.cfg.MaxTransferBytes)
	} else {
		data, err = m.be.ReadFile(ctx, name, outFile, m.cfg.MaxTransferBytes)
	}
	if err != nil && !errors.Is(err, ErrNoFile) {
		return ExportResult{}, err
	}
	out.Data = data
	return out, nil
}
