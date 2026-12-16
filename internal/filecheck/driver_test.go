package filecheck

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"idp-sandbox/internal/files"
)

func okJSON(sha, full string) []byte {
	b, _ := json.Marshal(map[string]any{"v": 1, "sha256": sha, "verdict": "ok", "detail": "", "checked": "text", "full": full})
	return b
}

// fakeRunner stands in for the extractor container: it answers with out(sha), whatever the bytes are.
func fakeRunner(out func(sha string) []byte, err error) Runner {
	return func(_ context.Context, _ string, sha string, _ []byte) ([]byte, error) {
		if err != nil {
			return nil, err
		}
		return out(sha), nil
	}
}

func drvSum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

var drvPlain = []byte("hello 世界\n")

// K15: the extractor echoes the hash of the input it read; another hash means the input was changed on its way (the Kubernetes reassembly) and
// the file is not delivered.
func TestAMismatchedInputHashIsRefused(t *testing.T) {
	good := fakeRunner(func(s string) []byte { return okJSON(s, "hello") }, nil)
	held, res := Evaluate(context.Background(), good, "a.txt", drvPlain)
	if !res.OK() || !bytes.Equal(held, drvPlain) || res.SHA256 != drvSum(drvPlain) || res.Full != "hello" {
		t.Fatalf("%+v", res)
	}
	other := fakeRunner(func(string) []byte { return okJSON(drvSum([]byte("other bytes")), "hello") }, nil)
	held, res = Evaluate(context.Background(), other, "a.txt", drvPlain)
	if res.Verdict != files.VerdictCheckFailed || res.Detail != "input_hash" || held != nil || res.Full != "" {
		t.Fatalf("a mismatched hash was taken: %+v", res)
	}
}

// K14: whatever the extractor says, the structural rules of Go are not overridden; and a file Go refuses never reaches the extractor.
func TestAnExtractorThatSaysOkCannotOverrideTheStructuralCheck(t *testing.T) {
	ran := false
	run := func(_ context.Context, _ string, s string, _ []byte) ([]byte, error) {
		ran = true
		return okJSON(s, "x"), nil
	}
	_, res := Evaluate(context.Background(), run, "a.txt", []byte("a\x00b"))
	if res.OK() || res.Verdict != files.VerdictUnreadable || ran {
		t.Fatalf("%+v ran=%v", res, ran)
	}
	_, res = Evaluate(context.Background(), run, "a.docx", []byte("PK\x03\x04 not a zip"))
	if res.OK() || ran {
		t.Fatalf("%+v ran=%v", res, ran)
	}
	// and the other way: Go says fine, the extractor refuses
	no := fakeRunner(func(s string) []byte {
		b, _ := json.Marshal(map[string]any{"v": 1, "sha256": s, "verdict": "active_content", "detail": "docx.field.DDEAUTO"})
		return b
	}, nil)
	_, res = Evaluate(context.Background(), no, "a.txt", drvPlain)
	if res.Verdict != files.VerdictActive || res.Full != "" {
		t.Fatalf("%+v", res)
	}
}

// What the extractor writes is read strictly, and a run that gave no verdict is never ok.
func TestTheExtractorsOutputIsReadStrictly(t *testing.T) {
	s := drvSum(drvPlain)
	bad := map[string][]byte{
		"empty":               {},
		"not json":            []byte("hello"),
		"an unknown field":    []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text","full":"","extra":1}`),
		"two objects":         append(okJSON(s, ""), okJSON(s, "")...),
		"a new verdict":       []byte(`{"v":1,"sha256":"` + s + `","verdict":"fine","detail":"","checked":"text"}`),
		"a service verdict":   []byte(`{"v":1,"sha256":"` + s + `","verdict":"check_timeout","detail":""}`),
		"no checked":          []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","full":"x"}`),
		"text with a refusal": []byte(`{"v":1,"sha256":"` + s + `","verdict":"unreadable","detail":"x","full":"leak"}`),
		"version 2":           []byte(`{"v":2,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text"}`),
		"invalid UTF-8":       append([]byte(`{"v":1,"sha256":"`+s+`","verdict":"ok","detail":"","checked":"text","full":"`), 0xff, '"', '}'),
		"image with text":     []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"image","full":"x"}`),
	}
	for name, out := range bad {
		t.Run(name, func(t *testing.T) {
			_, res := Evaluate(context.Background(), fakeRunner(func(string) []byte { return out }, nil), "a.txt", drvPlain)
			if res.OK() || res.Verdict != files.VerdictCheckFailed {
				t.Fatalf("%+v", res)
			}
		})
	}
	for name, err := range map[string]error{"timeout": &RunError{files.VerdictCheckTimout}, "oom": &RunError{files.VerdictCheckOOM}, "other": errors.New("x")} {
		_, res := Evaluate(context.Background(), fakeRunner(nil, err), "a.txt", drvPlain)
		want := map[string]string{"timeout": files.VerdictCheckTimout, "oom": files.VerdictCheckOOM, "other": files.VerdictCheckFailed}[name]
		if res.OK() || res.Verdict != want {
			t.Errorf("%s: %+v", name, res)
		}
	}
	// more than 7 MiB of output is too much text
	_, res := Evaluate(context.Background(), fakeRunner(func(s string) []byte { return okJSON(s, strings.Repeat("\x01", 1300000)) }, nil), "a.txt", drvPlain)
	if res.Verdict != files.VerdictTooLarge {
		t.Errorf("an output of %d bytes: %+v", 1300000*6, res)
	}
	// the text form over 4 MiB is too_large
	_, res = Evaluate(context.Background(), fakeRunner(func(s string) []byte { return okJSON(s, strings.Repeat("a", MaxFull+1)) }, nil), "a.txt", drvPlain)
	if res.Verdict != files.VerdictTooLarge {
		t.Errorf("%+v", res)
	}
}

// K12: a detail is a word of the closed vocabulary, whatever the extractor writes; the name or text of a file never comes out in it.
func TestRefusalDetailIsFromTheClosedList(t *testing.T) {
	for _, in := range []string{"report-secret-name.docx", "J2BLOCK", "docx.field.‮DDE", strings.Repeat("a", 100), "../../etc"} {
		if got := Detail(in); got != "other" {
			t.Errorf("%q came out as %q", in, got)
		}
	}
	for _, in := range []string{"", "zip.gap", "ooxml.rel.external", "input_hash"} {
		if got := Detail(in); got != in {
			t.Errorf("%q came out as %q", in, got)
		}
	}
	// through the whole path: the extractor's own words are mapped, and so is the Go layer's
	no := fakeRunner(func(s string) []byte {
		b, _ := json.Marshal(map[string]any{"v": 1, "sha256": s, "verdict": "active_content", "detail": "the name of the member's file.docx"})
		return b
	}, nil)
	_, res := Evaluate(context.Background(), no, "a.txt", drvPlain)
	if res.Detail != "other" {
		t.Errorf("%+v", res)
	}
	for _, w := range Vocabulary() {
		if len(w) > 48 || strings.ContainsAny(w, " \t\n") {
			t.Errorf("%q is not a word", w)
		}
	}
}

// 附三.12: "image" is the word for a png or a jpg and for nothing else; text and partial carry the text form
func TestCheckedIsImageIfAndOnlyIfTheFileIsAPngOrAJpg(t *testing.T) {
	s := drvSum(drvPlain)
	img := []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"image"}`)
	txt := []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text","full":"a"}`)
	part := []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"partial"}`)
	for name, c := range map[string]struct {
		out []byte
		ext string
		ok  bool
	}{
		"an image for a png":     {img, "png", true},
		"an image for a jpg":     {img, "jpg", true},
		"an image for a jpeg":    {img, "jpeg", true},
		"an image for a pdf":     {img, "pdf", false},
		"an image for a txt":     {img, "txt", false},
		"text for a png":         {txt, "png", false},
		"text for a pdf":         {txt, "pdf", true},
		"partial without a text": {part, "pdf", false},
		"text for no extension":  {txt, "", true},
	} {
		_, err := ParseOutputFor(c.out, s, c.ext)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
