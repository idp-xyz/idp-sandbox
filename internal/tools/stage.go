package tools

// The staged form of the two delivering tools, and the two tools only the HOST calls (delivered-files-design-v2.md section 2.2). With the switch on,
// sandbox_export_file and document_export stage and check a file and deliver nothing: the answer is a stagedDelivery, which the HOST reads, checks the
// member's text in, and then commits (sandbox_delivery_commit, the only tool given the write ticket) or discards.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"idp-sandbox/internal/files"
	"idp-sandbox/internal/mcp"
	"idp-sandbox/internal/sandbox"
)

// Codes of a staging or committing tool's failure, in structuredContent.errorCode (idp-host's loop guard keys on them).
const (
	codeNeedsStagedHost = "needs_staged_host" // an older HOST put a ticket where the literal output goes: this sandbox stages, that HOST would deliver unchecked
	codeStageGone       = "stage_gone"
	codeStageMismatch   = "stage_mismatch"
	codeBusy            = "busy"
	codeDeliveryUnknown = "delivery_unknown"
)

// maxEncoded bounds the stagedDelivery as encoded (json.Marshal, which escapes < > & and every control character): the HOST reads at most 8 MiB.
const maxEncoded = 6 << 20

// StagedDelivery is what a staging tool answers with, in structuredContent.stagedDelivery (contract idp.telos.host 1.18.0, $defs/StagedDelivery).
type StagedDelivery struct {
	Stage     string       `json:"stage,omitempty"`  // 32 hex; not there when nothing is kept (a check that ran out of time)
	SHA256    string       `json:"sha256,omitempty"` // always filled in by this service; omitted, not empty, if it ever were not
	Name      string       `json:"name"`
	Size      int          `json:"size"`
	MediaType string       `json:"mediaType,omitempty"`
	Verdict   string       `json:"verdict"`
	Detail    string       `json:"detail,omitempty"`
	Forms     *StagedForms `json:"forms,omitempty"`
	Checked   string       `json:"checked,omitempty"`
}

// StagedForms are the forms of the text of the file: the one, full, in segments split by U+001E that are never joined and are checked one by one.
type StagedForms struct {
	Full string `json:"full"`
}

func stagedTools(a *api, m *sandbox.Manager, fc *files.Client, tools []mcp.Tool) []mcp.Tool {
	for i := range tools {
		switch tools[i].Name {
		case "sandbox_export_file":
			tools[i].Description += " The file is checked first, and delivered only after the checks pass: a file that can run something or reach out when it is opened, or that cannot be read, is not delivered."
			tools[i].Call = a.wrap("sandbox_export_file", func(ctx context.Context, owner string, args map[string]json.RawMessage) (mcp.Result, string) {
				return a.withStageDeadline(ctx, m, func(ctx context.Context, pr *stageProgress) (mcp.Result, string) {
					return a.stageExportFile(ctx, m, owner, args, pr)
				})
			})
		case "document_export":
			tools[i].Description += " The PDF is checked first, and delivered only after the checks pass."
			tools[i].Call = a.wrap("document_export", func(ctx context.Context, owner string, args map[string]json.RawMessage) (mcp.Result, string) {
				return a.withStageDeadline(ctx, m, func(ctx context.Context, pr *stageProgress) (mcp.Result, string) {
					return a.stageDocumentExport(ctx, m, owner, args, pr)
				})
			})
		}
	}
	return append(tools, commitTool(a, m, fc), discardTool(a, m))
}

// stageProgress is what a staging call knows of its file as it goes, for the answer when the deadline comes first.
type stageProgress struct {
	name, sha string
	size      int
}

// withStageDeadline gives the whole of a staging call (the render, the read, the queue and the check) one deadline, 48 s by default, inside the 60 s the
// HOST gives a call. A call that ends in failure when the deadline has passed answers check_timeout as a verdict, which the HOST counts as transient.
func (a *api) withStageDeadline(ctx context.Context, m *sandbox.Manager, f func(context.Context, *stageProgress) (mcp.Result, string)) (mcp.Result, string) {
	d := m.Config().StageDeadline
	pr := &stageProgress{}
	if d <= 0 {
		return f(ctx, pr)
	}
	dctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	res, detail := f(dctx, pr)
	if res.IsError && errors.Is(dctx.Err(), context.DeadlineExceeded) {
		// what is known of the file by now: its name and size (0 when it was not yet read), no stage, the hash when it was made
		sd := StagedDelivery{Name: pr.name, Size: pr.size, SHA256: pr.sha, MediaType: files.MediaType(pr.name), Verdict: files.VerdictCheckTimout, Detail: "other"}
		return mcp.Result{Text: "the file was not accepted: " + sd.Verdict, Structured: map[string]any{"stagedDelivery": sd}}, detail + " verdict=check_timeout"
	}
	return res, detail
}

// stagedTarget is what a staging tool's target must be: the literal output. A value that has the shape of a ticket is an older HOST's, which would
// deliver the file unchecked.
func stagedTarget(t string) (code, text string) {
	switch {
	case t == "output":
		return "", ""
	case strings.Count(t, ".") == 2 || len(t) > 64:
		return codeNeedsStagedHost, "this sandbox stages the files it delivers: the caller must stage, check and commit them (needs_staged_host)"
	}
	return codeInvalid, "target must be output"
}

func (a *api) stageExportFile(ctx context.Context, m *sandbox.Manager, owner string, args map[string]json.RawMessage, pr *stageProgress) (mcp.Result, string) {
	var in struct {
		WorkspaceID string `json:"workspaceId"`
		Path        string `json:"path"`
		Target      string `json:"target"`
		Name        string `json:"name"`
	}
	if err := decode(args, &in); err != nil {
		return failure(err), ""
	}
	detail := "ws=" + short(in.WorkspaceID)
	if code, text := stagedTarget(in.Target); code != "" {
		return exportFailure(code, text), detail + " target=refused"
	}
	name := in.Name
	if name == "" {
		name = path.Base(in.Path)
	}
	if !files.NameUnchanged(name) {
		return mcp.Result{Text: "the file name is not one that can be delivered as it is (it has control or invisible characters, a directory part, / : * ? \" < > |, a space or a dot at an end, or is longer than 200 bytes); give a plain name", IsError: true}, detail + " name=refused"
	}
	pr.name = name
	adm, err := m.AdmitStage(owner, mcp.CallerOf(ctx).Client, true)
	if err != nil {
		return failure(err), detail
	}
	defer adm.Release()
	data, err := m.GetBytes(ctx, owner, in.WorkspaceID, in.Path)
	if err != nil {
		return failure(err), detail
	}
	pr.size = len(data)
	return a.stagedResult(ctx, adm, name, data, detail)
}

func (a *api) stageDocumentExport(ctx context.Context, m *sandbox.Manager, owner string, args map[string]json.RawMessage, pr *stageProgress) (mcp.Result, string) {
	var in struct {
		Markdown string `json:"markdown"`
		Target   string `json:"target"`
		Name     string `json:"name"`
	}
	if err := decode(args, &in); err != nil {
		return exportFailure(codeInvalid, err.Error()), ""
	}
	detail := "bytes=" + fmt.Sprint(len(in.Markdown))
	if code, text := stagedTarget(in.Target); code != "" {
		return exportFailure(code, text), detail + " target=refused"
	}
	switch {
	case len(in.Markdown) > sandbox.ExportInputMax:
		return exportFailure(codeTooLarge, fmt.Sprintf("the Markdown is larger than %d KiB; shorten it or split it into several documents", sandbox.ExportInputMax>>10)), detail
	case in.Markdown == "" || !utf8.ValidString(in.Markdown):
		return exportFailure(codeInvalid, "markdown must be non-empty UTF-8 text"), detail
	}
	name := files.ExportName(in.Name, ".pdf")
	if name != in.Name {
		return exportFailure(codeInvalid, "the file name is not the one the document will have (it must have no characters that are not shown or that a name cannot hold, the extension .pdf, and at most 120 bytes)"), detail + " name=refused"
	}
	pr.name = name
	// the render charges the member's minute; the stage is reserved first, so that a full sandbox renders nothing
	adm, err := m.AdmitStage(owner, mcp.CallerOf(ctx).Client, false)
	if err != nil {
		return failure(err), detail
	}
	defer adm.Release()
	data, failed, detail := a.render(ctx, m, owner, in.Markdown, detail)
	if failed != nil {
		return *failed, detail
	}
	pr.size = len(data)
	return a.stagedResult(ctx, adm, name, data, detail)
}

// stagedResult checks the bytes, keeps them as a stage when they pass, and builds the answer. A refused file is a verdict, not a failure of the tool.
func (a *api) stagedResult(ctx context.Context, adm *sandbox.Admission, name string, data []byte, detail string) (mcp.Result, string) {
	began := time.Now()
	st, err := adm.Check(ctx, name, data)
	if err != nil {
		if !errors.Is(err, sandbox.ErrCapacity) {
			a.log.Warn("check", "err", err)
		}
		r := failure(err)
		return r, detail
	}
	sd := StagedDelivery{Stage: st.Stage, SHA256: st.Result.SHA256, Name: st.Name, Size: st.Result.Size, MediaType: files.MediaType(st.Name),
		Verdict: st.Result.Verdict, Detail: st.Result.Detail}
	if st.Result.OK() {
		sd.Checked = st.Result.Checked
		if st.Result.Checked != "image" {
			sd.Forms = &StagedForms{Full: st.Result.Full}
		}
		if b, err := json.Marshal(sd); err != nil || len(b) > maxEncoded {
			// the text, once encoded, is more than the HOST reads: nothing is kept, and the member is told to split the file
			adm.Discard()
			sd.Verdict, sd.Detail, sd.Forms, sd.Checked = files.VerdictTooLarge, "other", nil, ""
		}
	}
	// the line and the count the platform's run reads (RUNBOOK section 8): the verdict, its detail word, what was checked, the size and the time; never a name or text
	a.log.Info("check", "verdict", sd.Verdict, "detail", sd.Detail, "checked", sd.Checked, "size", sd.Size, "ms", time.Since(began).Milliseconds())
	a.met.Observe("check", sd.Verdict, time.Since(began))
	if sd.Verdict == files.VerdictCheckTimout {
		sd.Stage = "" // nothing was kept
	}
	detail += " verdict=" + sd.Verdict + " sha256=" + short(sd.SHA256)
	if sd.Verdict != files.VerdictOK {
		text := "the file was not accepted: " + sd.Verdict
		if sd.Verdict == files.VerdictActive && strings.HasSuffix(strings.ToLower(st.Name), ".md") {
			// Markdown is checked as it is written, the code in it too: a page of active HTML shown as an example is refused as one that is
			text += " (a Markdown file with active HTML in it is not delivered, even as an example in code: deliver the code as a .txt file, or use document_export to make a PDF)"
		}
		return mcp.Result{Text: text, Structured: map[string]any{"stagedDelivery": sd}}, detail
	}
	return mcp.Result{Text: fmt.Sprintf("staged %d bytes for checking", sd.Size), Structured: map[string]any{"stagedDelivery": sd}}, detail
}

func commitTool(a *api, m *sandbox.Manager, fc *files.Client) mcp.Tool {
	return mcp.Tool{Name: "sandbox_delivery_commit",
		Description: "For the platform's host only: deliver a staged file to the member. Names the stage, the hash and the name that were checked; the bytes delivered are the staged ones.",
		InputSchema: obj(map[string]any{
			"stage":  map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "format": "idp-delivery-commit"},
			"sha256": map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
			"name":   map[string]any{"type": "string", "minLength": 1, "maxLength": 200},
			"target": map[string]any{"type": "string", "minLength": 1, "maxLength": 8192, "format": "idp-delivery", "description": "The run's write ticket."},
		}, "stage", "sha256", "name", "target"),
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false},
		Call: a.wrap("sandbox_delivery_commit", func(ctx context.Context, owner string, args map[string]json.RawMessage) (mcp.Result, string) {
			var in struct{ Stage, SHA256, Name, Target string }
			var raw struct {
				Stage  string `json:"stage"`
				SHA256 string `json:"sha256"`
				Name   string `json:"name"`
				Target string `json:"target"`
			}
			if err := decode(args, &raw); err != nil {
				return failure(err), ""
			}
			in.Stage, in.SHA256, in.Name, in.Target = raw.Stage, raw.SHA256, raw.Name, raw.Target
			detail := "stage=" + short(in.Stage)
			f, err := m.Commit(ctx, sandbox.CommitRequest{Owner: owner, Client: mcp.CallerOf(ctx).Client, Stage: in.Stage, SHA256: in.SHA256, Name: in.Name, Target: in.Target}, fc.Put)
			if err != nil {
				return a.commitFailure(err), detail + " commit=refused"
			}
			return mcp.Result{Text: fmt.Sprintf("delivered %s (%d bytes) to the member", f.Name, f.Size), Structured: map[string]any{"deliveredFile": f}}, detail + " sha256=" + short(f.SHA256)
		})}
}

// commitFailure gives each way a commit fails its code. None of them says whether a stage exists that is not the caller's.
func (a *api) commitFailure(err error) mcp.Result {
	code, text := codeDeliveryFailed, ""
	switch {
	case errors.Is(err, sandbox.ErrStageGone):
		code, text = codeStageGone, sandbox.ErrStageGone.Error()
	case errors.Is(err, sandbox.ErrStageMismatch):
		code, text = codeStageMismatch, sandbox.ErrStageMismatch.Error()
	case errors.Is(err, sandbox.ErrNoDelivery), errors.Is(err, files.ErrTicket), errors.Is(err, files.ErrNotYours):
		code, text = "no_delivery", sandbox.ErrNoDelivery.Error()
	case errors.Is(err, sandbox.ErrBusy):
		code, text = codeBusy, "the staged file is being delivered; try again"
	case errors.Is(err, sandbox.ErrDeliveryUnknown):
		code, text = codeDeliveryUnknown, "the Workspace did not answer: the file may or may not have been delivered; it is not sent again"
	case errors.Is(err, files.ErrTooLarge), errors.Is(err, sandbox.ErrFileTooLarge):
		code, text = codeTooLarge, files.ErrTooLarge.Error()
	case errors.Is(err, sandbox.ErrNoCaller), errors.Is(err, sandbox.ErrInvalid):
		code, text = codeInvalid, err.Error()
	default:
		a.log.Warn("commit", "err", err)
		text = transferFailure(err).Text
	}
	return exportFailure(code, text)
}

func discardTool(a *api, m *sandbox.Manager) mcp.Tool {
	return mcp.Tool{Name: "sandbox_delivery_discard",
		Description: "For the platform's host only: drop a staged file that was not delivered. Does nothing for a stage that is gone or was delivered.",
		InputSchema: obj(map[string]any{"stage": map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "format": "idp-delivery-discard"}}, "stage"),
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false},
		Call: a.wrap("sandbox_delivery_discard", func(ctx context.Context, owner string, args map[string]json.RawMessage) (mcp.Result, string) {
			var in struct {
				Stage string `json:"stage"`
			}
			if err := decode(args, &in); err != nil {
				return failure(err), ""
			}
			m.Discard(owner, mcp.CallerOf(ctx).Client, in.Stage)
			return mcp.Result{Text: "discarded"}, "stage=" + short(in.Stage)
		})}
}
