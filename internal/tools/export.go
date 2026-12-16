package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"idp-sandbox/internal/files"
	"idp-sandbox/internal/mcp"
	"idp-sandbox/internal/sandbox"
)

// The errorCode of a failed document_export, in the result's structured content. idp-host's loop guard keys on it
// (platform design delegated-delivery-and-export 6.4), so a code says one kind of failure and the message may change.
const (
	codeInvalid        = "invalid_input"   // the arguments are not valid
	codeTooLarge       = "too_large"       // over 256 KiB of Markdown, or a document of more than 50 pages
	codeNoDelivery     = "no_delivery"     // no usable write ticket: this run cannot deliver files
	codeRateLimited    = "rate_limited"    // more than the exports per minute a member may make
	codeCapacity       = "capacity"        // the export pool is full
	codeRenderFailed   = "render_failed"   // md2pdf failed
	codeRenderTimeout  = "render_timeout"  // md2pdf ran past the time limit: the same input does it again, so the HOST counts it
	codeFileRefused    = "file_refused"    // the file did not pass files.Check
	codeDeliveryFailed = "delivery_failed" // the Workspace did not take the file
)

func exportFailure(code, text string) mcp.Result {
	return mcp.Result{Text: text, IsError: true, Structured: map[string]any{"errorCode": code}}
}

// exportTool is document_export (ADR-0001 D26; platform design delegated-delivery-and-export 6.5): the member's document,
// as Markdown, becomes a PDF (or a .md file) delivered to the member in one call. A deterministic converter in the office
// image, one fixed command, no network; the delivery is sandbox_export_file's (deliveredFile).
func exportTool(a *api, m *sandbox.Manager, fc *files.Client) mcp.Tool {
	return mcp.Tool{Name: "document_export",
		Description: fmt.Sprintf("Make a PDF document for the member from Markdown and deliver it. Set target to output. One call does it all; there is no workspace to manage. Headings, paragraphs, lists, tables, code and quotes are set; a title can be given in front matter (title: ...). Pictures become a [图片：alt] placeholder and raw HTML is dropped; links show their address, and only http, https and mailto are kept. At most %d KiB of Markdown and 50 pages; Chinese is set in Noto Sans SC, and Arabic, Hebrew and emoji are not supported. name is the file name the member sees (its extension is set for you). At most 6 documents per minute.", sandbox.ExportInputMax>>10),
		InputSchema: obj(map[string]any{
			"markdown": map[string]any{"type": "string", "minLength": 1, "maxLength": sandbox.ExportInputMax, "format": "idp-member-text",
				"description": "The document, as Markdown (headings, paragraphs, lists, tables, code, quotes, links). Pictures and HTML are not carried over; a title can go in front matter (title: ...)."},
			"target": map[string]any{"type": "string", "minLength": 1, "maxLength": 8192, "format": "idp-delivery", "description": "output"},
			"name":   map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "format": "idp-pdf-name", "description": "The file name the member sees, for example 季度报告. The extension .pdf is set for you."},
		}, "markdown", "target", "name"),
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false},
		Call: a.wrap("document_export", func(ctx context.Context, owner string, args map[string]json.RawMessage) (mcp.Result, string) {
			var in struct {
				Markdown string `json:"markdown"`
				Target   string `json:"target"`
				Name     string `json:"name"`
			}
			if err := decode(args, &in); err != nil {
				return exportFailure(codeInvalid, err.Error()), ""
			}
			detail := "bytes=" + fmt.Sprint(len(in.Markdown))
			// first of all, the delivery: with no ticket for this member the run cannot hand a file over, and nothing is made
			if err := files.For(in.Target, "write", owner); err != nil {
				return exportFailure(codeNoDelivery, err.Error()), detail + " ticket=refused"
			}
			ext := ".pdf"
			switch {
			case len(in.Markdown) > sandbox.ExportInputMax:
				return exportFailure(codeTooLarge, fmt.Sprintf("the Markdown is larger than %d KiB; shorten it or split it into several documents", sandbox.ExportInputMax>>10)), detail
			case in.Markdown == "" || !utf8.ValidString(in.Markdown):
				return exportFailure(codeInvalid, "markdown must be non-empty UTF-8 text"), detail
			}
			// D257: the name the HOST checked is the name delivered, or nothing is: HOST passes the name ExportName makes, and it is taken only if
			// ExportName leaves it as it is (it drops characters, swaps the extension, trims and cuts at 120 bytes: nothing is left for it to do)
			name := files.ExportName(in.Name, ext)
			if name != in.Name {
				return exportFailure(codeInvalid, "the file name is not the one the document will have (it must have no characters that are not shown or that a name cannot hold, the extension .pdf, and at most 120 bytes)"), detail + " name=refused"
			}
			data, failed, detail := a.render(ctx, m, owner, in.Markdown, detail)
			if failed != nil {
				return *failed, detail
			}
			out, detail, code := a.deliveredFile(ctx, fc, in.Target, name, data, detail)
			if code != "" {
				out.Structured = map[string]any{"errorCode": code}
			}
			return out, detail
		})}
}

// render makes the PDF of the Markdown (one fixed command, no network, within the time limit). A failure comes back as the result to give the model.
func (a *api) render(ctx context.Context, m *sandbox.Manager, owner, markdown, detail string) ([]byte, *mcp.Result, string) {
	fail := func(code, text string) ([]byte, *mcp.Result, string) {
		r := exportFailure(code, text)
		return nil, &r, detail
	}
	res, err := m.RunExport(ctx, owner, []byte(markdown))
	switch {
	case errors.Is(err, sandbox.ErrRateLimited):
		return fail(codeRateLimited, err.Error())
	case errors.Is(err, sandbox.ErrExportBusy):
		return fail(codeCapacity, err.Error())
	case errors.Is(err, sandbox.ErrInvalid), errors.Is(err, sandbox.ErrNoCaller):
		return fail(codeInvalid, err.Error())
	case err != nil:
		a.log.Warn("export", "err", err)
		return fail(codeRenderFailed, "the document could not be made; try again later")
	}
	detail += fmt.Sprintf(" exit=%d ms=%d", res.Run.ExitCode, res.Run.Duration.Milliseconds())
	switch {
	case res.Run.TimedOut:
		return fail(codeRenderTimeout, "making the document took too long; shorten the document (fewer or smaller tables, less text)")
	case res.Run.ExitCode == 3:
		return fail(codeTooLarge, fmt.Sprintf("the Markdown is larger than %d KiB; shorten it", sandbox.ExportInputMax>>10))
	case res.Run.ExitCode == 4:
		return fail(codeTooLarge, "the document would run to more than 50 pages; shorten it or split it into several documents")
	case res.Run.ExitCode != 0 || res.Run.OOMKilled || len(res.Data) == 0:
		return fail(codeRenderFailed, "the document could not be made from this Markdown"+firstLine(res.Run.Stderr))
	}
	return res.Data, nil, detail
}

// firstLine is what the converter said, for the model: the first line of its stderr (the converter's own words, which
// never carry the document), cut short.
func firstLine(stderr string) string {
	line := strings.TrimSpace(strings.SplitN(stderr, "\n", 2)[0])
	if line == "" {
		return ""
	}
	if len(line) > 200 {
		line = string(bytesToValid(line[:200]))
	}
	return ": " + line
}

func bytesToValid(s string) []byte { return []byte(text(s)) }
