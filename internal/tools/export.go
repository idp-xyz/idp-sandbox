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
	codeTimeout        = "timeout"         // md2pdf ran past the time limit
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
		Description: fmt.Sprintf("Make a document for the member from Markdown and deliver it: a PDF (default) or the Markdown itself as a .md file. Set target to output. One call does it all; there is no workspace to manage. Headings, paragraphs, lists, tables, code and quotes are set; a title can be given in front matter (title: ...). Pictures become a [图片：alt] placeholder and raw HTML is dropped; links show their address, and only http, https and mailto are kept. At most %d KiB of Markdown and 50 pages; Chinese is set in Noto Sans SC, and Arabic, Hebrew and emoji are not supported. name is the file name the member sees (its extension is set for you). At most 6 documents per minute.", sandbox.ExportInputMax>>10),
		InputSchema: obj(map[string]any{
			"markdown": map[string]any{"type": "string", "minLength": 1, "maxLength": sandbox.ExportInputMax, "format": "idp-member-text",
				"description": "The document, as Markdown (headings, paragraphs, lists, tables, code, quotes, links). Pictures and HTML are not carried over; a title can go in front matter (title: ...)."},
			"target": map[string]any{"type": "string", "minLength": 1, "maxLength": 8192, "format": "idp-delivery", "description": "output"},
			"name":   map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "description": "The file name the member sees, for example 季度报告. The extension is set from format."},
			"format": map[string]any{"type": "string", "enum": []string{"pdf", "md"}, "description": "pdf (default) or md (the Markdown itself, as a .md file)."},
		}, "markdown", "target", "name"),
		Annotations: map[string]any{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false},
		Call: a.wrap("document_export", func(ctx context.Context, owner string, args map[string]json.RawMessage) (mcp.Result, string) {
			var in struct {
				Markdown string `json:"markdown"`
				Target   string `json:"target"`
				Name     string `json:"name"`
				Format   string `json:"format"`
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
			switch in.Format {
			case "", "pdf":
			case "md":
				ext = ".md"
			default:
				return exportFailure(codeInvalid, "format must be pdf or md"), detail
			}
			detail += " format=" + strings.TrimPrefix(ext, ".")
			switch {
			case len(in.Markdown) > sandbox.ExportInputMax:
				return exportFailure(codeTooLarge, fmt.Sprintf("the Markdown is larger than %d KiB; shorten it or split it into several documents", sandbox.ExportInputMax>>10)), detail
			case in.Markdown == "" || !utf8.ValidString(in.Markdown):
				return exportFailure(codeInvalid, "markdown must be non-empty UTF-8 text"), detail
			}
			if err := m.AdmitExport(owner); err != nil {
				if errors.Is(err, sandbox.ErrRateLimited) {
					return exportFailure(codeRateLimited, err.Error()), detail
				}
				return exportFailure(codeInvalid, err.Error()), detail
			}
			name := files.ExportName(in.Name, ext)
			data := []byte(in.Markdown)
			if ext == ".pdf" {
				res, err := m.RunExport(ctx, owner, data)
				switch {
				case errors.Is(err, sandbox.ErrExportBusy):
					return exportFailure(codeCapacity, err.Error()), detail
				case errors.Is(err, sandbox.ErrInvalid), errors.Is(err, sandbox.ErrNoCaller):
					return exportFailure(codeInvalid, err.Error()), detail
				case err != nil:
					a.log.Warn("export", "err", err)
					return exportFailure(codeRenderFailed, "the document could not be made; try again later"), detail
				}
				detail += fmt.Sprintf(" exit=%d ms=%d", res.Run.ExitCode, res.Run.Duration.Milliseconds())
				switch {
				case res.Run.TimedOut:
					return exportFailure(codeTimeout, "making the PDF took too long; shorten the document (fewer or smaller tables, less text)"), detail
				case res.Run.ExitCode == 3:
					return exportFailure(codeTooLarge, fmt.Sprintf("the Markdown is larger than %d KiB; shorten it", sandbox.ExportInputMax>>10)), detail
				case res.Run.ExitCode == 4:
					return exportFailure(codeTooLarge, "the document would run to more than 50 pages; shorten it or split it into several documents"), detail
				case res.Run.ExitCode != 0 || res.Run.OOMKilled || len(res.PDF) == 0:
					return exportFailure(codeRenderFailed, "the PDF could not be made from this Markdown"+firstLine(res.Run.Stderr)), detail
				}
				data = res.PDF
			}
			out, detail, code := a.deliveredFile(ctx, fc, in.Target, name, data, detail)
			if code != "" {
				out.Structured = map[string]any{"errorCode": code}
			}
			return out, detail
		})}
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
