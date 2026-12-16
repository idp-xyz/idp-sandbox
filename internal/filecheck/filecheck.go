// Package filecheck drives the check of a file that is about to be delivered (delivered-files-design-v2.md sections 2.5 and 3): the structural
// rules in Go (internal/files), then the extractor in a fresh isolated container (deploy/filecheck), whose output is parsed strictly. Both must
// say ok, and the extractor echoes the hash of the input it read, which must be the hash of the bytes held.
package filecheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"idp-sandbox/internal/files"
)

// Bounds on what the extractor may say: the text form is at most 4 MiB, and what it writes at most 7 MiB (v2 section 2.2, 2.5).
const (
	MaxFull   = 4 << 20
	MaxOutput = 7 << 20
)

//go:embed details_py.txt
var pyDetails string

var vocabulary = func() map[string]bool {
	m := map[string]bool{"": true, "other": true, "input_hash": true}
	for _, d := range files.GoDetails {
		m[d] = true
	}
	for _, l := range strings.Split(pyDetails, "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			m[l] = true
		}
	}
	return m
}()

// Detail is d if it is a word of the closed vocabulary and "other" if not: a detail never carries a name or text out of a file (K12).
func Detail(d string) string {
	if vocabulary[d] {
		return d
	}
	return "other"
}

// Vocabulary lists the words, for tests and for the contract.
func Vocabulary() []string {
	var out []string
	for k := range vocabulary {
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

// Result is the verdict on a file.
type Result struct {
	Verdict string
	Detail  string
	Checked string // text | partial | image, when ok
	Full    string // the text form, when ok: segments joined by U+001E
	SHA256  string // of the bytes that were checked and are to be delivered
	Size    int
}

// OK says whether the file may go on to the HOST's check.
func (r Result) OK() bool { return r.Verdict == files.VerdictOK }

// RunError is a run of the extractor that gave no verdict: it timed out, ran out of memory, or failed.
type RunError struct{ Verdict string }

func (e *RunError) Error() string { return "the extractor gave no verdict: " + e.Verdict }

// Runner runs the extractor on data (as f.<ext>) with the expected hash and returns what it wrote to stdout.
type Runner func(ctx context.Context, ext, sha256hex string, data []byte) ([]byte, error)

var (
	ErrBadOutput = errors.New("the extractor's output is not what the contract says")
	ErrHash      = errors.New("the extractor read other bytes than the ones held")
)

type extractorOut struct {
	V       int     `json:"v"`
	SHA256  string  `json:"sha256"`
	Verdict string  `json:"verdict"`
	Detail  string  `json:"detail"`
	Checked string  `json:"checked"`
	Full    *string `json:"full"`
}

var extractorVerdicts = map[string]bool{files.VerdictOK: true, files.VerdictActive: true, files.VerdictUnreadable: true, files.VerdictEncrypted: true,
	files.VerdictNotAllowed: true, files.VerdictTooLarge: true}

// ParseOutput reads the extractor's stdout strictly: one JSON object, no unknown field, valid UTF-8, a verdict of the closed list, the hash it
// echoes equal to wantSHA, and a text form only with ok.
func ParseOutput(stdout []byte, wantSHA string) (Result, error) {
	return ParseOutputFor(stdout, wantSHA, "")
}

// ParseOutputFor is ParseOutput for a file of the extension ext ("" when not known): "image" is the extractor's word for a png or a jpg and for nothing
// else, and a file that is not an image carries its text form (possibly empty) when it passes.
func ParseOutputFor(stdout []byte, wantSHA, ext string) (Result, error) {
	if len(stdout) > MaxOutput { // more than the extractor may write: the text is too much, whatever else it says
		return Result{Verdict: files.VerdictTooLarge, Detail: "other"}, nil
	}
	if len(stdout) == 0 || !utf8.Valid(stdout) {
		return Result{}, ErrBadOutput
	}
	dec := json.NewDecoder(bytes.NewReader(stdout))
	dec.DisallowUnknownFields()
	var o extractorOut
	if err := dec.Decode(&o); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrBadOutput, err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Result{}, fmt.Errorf("%w: more than one value", ErrBadOutput)
	}
	if o.V != 1 || !extractorVerdicts[o.Verdict] || len(o.SHA256) != 64 {
		return Result{}, ErrBadOutput
	}
	if o.SHA256 != wantSHA {
		return Result{}, ErrHash
	}
	r := Result{Verdict: o.Verdict, Detail: Detail(o.Detail), SHA256: o.SHA256}
	if o.Verdict == files.VerdictOK {
		switch o.Checked {
		case "text", "partial", "image":
			r.Checked = o.Checked
		default:
			return Result{}, ErrBadOutput
		}
		isImage := ext == "png" || ext == "jpg" || ext == "jpeg"
		if ext != "" && (r.Checked == "image") != isImage {
			return Result{}, ErrBadOutput
		}
		if o.Full != nil {
			if len(*o.Full) > MaxFull {
				return Result{Verdict: files.VerdictTooLarge, Detail: "other", SHA256: o.SHA256}, nil
			}
			r.Full = *o.Full
		}
		if r.Checked == "image" && o.Full != nil {
			return Result{}, ErrBadOutput
		}
		if r.Checked != "image" && o.Full == nil {
			return Result{}, ErrBadOutput
		}
	} else if o.Full != nil || o.Checked != "" && o.Checked != "text" && o.Checked != "partial" && o.Checked != "image" {
		return Result{}, ErrBadOutput
	}
	return r, nil
}

// Evaluate checks a file the way a delivery does: the structural rules of Go (which may strip an image's metadata, so the returned bytes are
// the ones to hold), then the extractor. A refusal of either is the result; an extractor that does not answer properly is check_failed,
// check_timeout or check_oom, never ok.
func Evaluate(ctx context.Context, run Runner, name string, data []byte) ([]byte, Result) {
	held, ref := files.CheckDelivery(name, data)
	if ref != nil {
		sum := sha256.Sum256(data)
		return nil, Result{Verdict: ref.Verdict, Detail: Detail(ref.Detail), SHA256: hex.EncodeToString(sum[:]), Size: len(data)}
	}
	res := Extract(ctx, run, name, held)
	if !res.OK() {
		return nil, res
	}
	return held, res
}

// Extract is the second half of Evaluate: the extractor on bytes the structural rules have passed (and, for an image, stripped).
func Extract(ctx context.Context, run Runner, name string, held []byte) Result {
	sum := sha256.Sum256(held)
	res := Result{SHA256: hex.EncodeToString(sum[:]), Size: len(held)}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	out, err := run(ctx, ext, res.SHA256, held)
	if err != nil {
		var re *RunError
		switch {
		case errors.As(err, &re):
			res.Verdict = re.Verdict
		default:
			res.Verdict = files.VerdictCheckFailed
		}
		res.Detail = "other"
		return res
	}
	got, err := ParseOutputFor(out, res.SHA256, ext)
	if err != nil {
		res.Verdict, res.Detail = files.VerdictCheckFailed, "other"
		if errors.Is(err, ErrHash) {
			res.Detail = "input_hash"
		}
		return res
	}
	got.Size = len(held)
	return got
}
