package filecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-sandbox/internal/files"
)

// The false-refusal corpus (v2 §8.1; acceptance: false refusals are 0). tests/corpus/gen.py writes the files from text
// skeletons; every one must pass the structural check of the Go side (files.CheckDelivery) and the extractor, and with the
// redaction on (e-mail, phone, card, \d{17}[\dXx]) not one segment of its form may hit.

type corpusFile struct {
	Case     string `json:"case"`
	Name     string `json:"name"`
	Ext      string `json:"ext"`
	Producer string `json:"producer"`
	data     []byte
}

const corpusgenImage = "idp-sandbox-corpusgen:dev"

var (
	corpusOnce  sync.Once
	corpusFiles []corpusFile
	corpusErr   string
)

// corpus is the corpus of the whole: the skeletons of tests/corpus/gen.py (what the tools cannot make: WPS parts, sensitivity labels, SVG icons with
// a PNG fallback, the comments of Microsoft 365, creationId) and the files the real tools write, python-docx, openpyxl, python-pptx, matplotlib,
// Pillow, reportlab and pypdf, made in the image of deploy/corpusgen when the test runs. Under CI a corpus without its real half is a failure.
func corpus(t testing.TB) []corpusFile {
	t.Helper()
	fcSkipIfNoPython(t)
	corpusOnce.Do(func() { corpusFiles, corpusErr = makeCorpus(t) })
	if corpusErr != "" {
		ciSkip(t, corpusErr)
	}
	return corpusFiles
}

func makeCorpus(t testing.TB) ([]corpusFile, string) {
	read := func(dir, producer string) ([]corpusFile, error) {
		b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			return nil, err
		}
		var list []corpusFile
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, err
		}
		for i := range list {
			if list[i].Producer == "" {
				list[i].Producer = producer
			}
			if list[i].data, err = os.ReadFile(filepath.Join(dir, list[i].Name)); err != nil {
				return nil, err
			}
		}
		return list, nil
	}
	dir, err := os.MkdirTemp("", "corpus-skel-")
	if err != nil {
		return nil, err.Error()
	}
	cmd := exec.Command("python3", "-I", "-B", filepath.Join(fcRoot(t), "tests", "corpus", "gen.py"), dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gen.py: %v: %s", err, out)
	}
	list, err := read(dir, "skeleton")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		return nil, "docker not found: the corpus of the real producers needs " + corpusgenImage
	}
	if err := exec.Command("docker", "image", "inspect", corpusgenImage).Run(); err != nil {
		return nil, "image " + corpusgenImage + " is not built (bash deploy/corpusgen/build.sh)"
	}
	out, err := os.MkdirTemp("", "corpus-real-")
	if err != nil {
		return nil, err.Error()
	}
	if err := os.Chmod(out, 0o777); err != nil { // the generator runs as 65534 and writes here, whatever the umask of this process is
		return nil, err.Error()
	}
	name := uniq("claude-fc-gen-")
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Second)
	defer cancel()
	gen := exec.CommandContext(ctx, "docker", "run", "--rm", "--name", name, "--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"--user", "65534:65534", "--memory", "2g", "--tmpfs", "/tmp:rw,nosuid,nodev,size=512m", "-e", "HOME=/tmp", "-v", out+":/out", corpusgenImage,
		"python", "-I", "-B", "/usr/local/bin/gen_real.py", "/out")
	if b, err := gen.CombinedOutput(); err != nil {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		t.Fatalf("the corpus of the real producers could not be made: %v: %.2000s", err, b)
	}
	real, err := read(out, "")
	if err != nil {
		t.Fatal(err)
	}
	all := append(list, real...)
	sort.Slice(all, func(i, j int) bool { return all[i].Case < all[j].Case })
	return all, ""
}

func isImage(ext string) bool { return ext == "png" || ext == "jpg" }

// The acceptance: no file of the corpus is refused (false refusals are 0). A file passes when the structural check of Go says nothing against it,
// the extractor says ok, and a form is made of everything that has text. What idp-host does to the segments with the real rules of the release
// is its own test (idp-host internal/harness, with tests/corpus/forms/corpus_forms.json): this one does not guess at them.
func TestTheFalseRefusalCorpusIsDeliveredWhole(t *testing.T) {
	list := corpus(t)
	count := map[string]int{}
	byProducer := map[string]int{}
	var falseRefusals []string
	for _, f := range list {
		count[f.Ext]++
		byProducer[f.Producer]++
		out, ref := files.CheckDelivery(f.Name, f.data)
		if ref != nil {
			falseRefusals = append(falseRefusals, f.Name+": Go "+ref.Error())
			continue
		}
		o := run(t, f.Ext, out)
		if o.Verdict != "ok" {
			falseRefusals = append(falseRefusals, f.Name+": extractor "+o.Verdict+" "+o.Detail)
			continue
		}
		if isImage(f.Ext) {
			if o.Checked != "image" {
				t.Errorf("%s: checked %q", f.Name, o.Checked)
			}
			continue
		}
		if len(o.segs()) == 0 {
			t.Errorf("%s: no form was produced", f.Name)
		}
	}
	var exts, prods []string
	for e := range count {
		exts = append(exts, e)
	}
	for p := range byProducer {
		prods = append(prods, p)
	}
	sort.Strings(exts)
	sort.Strings(prods)
	var sum, psum []string
	for _, e := range exts {
		sum = append(sum, fmt.Sprintf("%s=%d", e, count[e]))
	}
	for _, p := range prods {
		psum = append(psum, fmt.Sprintf("%s=%d", p, byProducer[p]))
	}
	t.Logf("corpus files per format: %s; per producer: %s; false refusals: %d", strings.Join(sum, " "), strings.Join(psum, " "), len(falseRefusals))
	for _, e := range []string{"docx", "xlsx", "pptx", "pdf", "md", "txt", "csv", "png", "jpg"} {
		if count[e] < 5 {
			t.Errorf("only %d %s files in the corpus, want at least 5", count[e], e)
		}
	}
	for _, p := range []string{"python-docx", "openpyxl", "python-pptx", "matplotlib", "Pillow", "reportlab", "pypdf"} {
		if byProducer[p] < 5 {
			t.Errorf("only %d files of %s in the corpus, want at least 5", byProducer[p], p)
		}
	}
	// the files of the real files that were refused once: each of these cases is in the corpus
	have := map[string]bool{}
	for _, f := range list {
		have[f.Case] = true
	}
	for _, c := range []string{"xlsx_op_inworkbook_hyperlink", "docx_pd_embedded_ttf", "pptx_pp_embedded_ttf", "docx_pd_thumbnail_nul", "docx_pd_sharepoint_pi", "xlsx_op_big_sheet_110k",
		"pdf_py_two_bookmarks", "pdf_rl_bookmarks", "pptx_pp_chart_embedded_workbook", "pptx_pp_hyperlinks_jumps", "xlsx_op_chart_literal_title"} {
		if !have[c] {
			t.Errorf("the case %s is not in the corpus", c)
		}
	}
	for _, fr := range falseRefusals {
		t.Errorf("false refusal: %s", fr)
	}
}

type formFile struct {
	Case     string   `json:"case"`
	Name     string   `json:"name"`
	Checked  string   `json:"checked"`
	Segments []string `json:"segments"`
}

// mustRefuse names the corpus files that a redaction must refuse, by case, and the kind of redaction (HOST's per-segment check with every redaction on): the
// golden form carries it as "expect" ("refused:email", "refused:phone", "refused:card"). Every other form must be delivered with all of them on. A file with an
// address, a real mobile number or a card number in it is refused, and rightly: those cases are here so that the refusal is tested as well.
var emailLike = regexp.MustCompile(`[A-Za-z0-9._+-]+@[A-Za-z0-9-]+\.[A-Za-z0-9.-]+`)

var mustRefuse = map[string]string{
	"xlsx_op_mailto_hyperlink": "refused:email",
	"docx_pd_mobile_number":    "refused:phone",
	"docx_pd_card_number":      "refused:card",
}

// The forms of the corpus are written as JSON, one file per case, for HOST's per-segment check to be exercised with them
// (tests/corpus/forms/<case>.json; IDP_CORPUS_WRITE_FORMS=1 writes them, otherwise they are compared: a changed form is a changed
// contract and shows in the diff).
func TestCorpusFormsMatchTheGoldenFiles(t *testing.T) {
	list := corpus(t)
	dir := filepath.Join(fcRoot(t), "tests", "corpus", "forms")
	write := os.Getenv("IDP_CORPUS_WRITE_FORMS") == "1"
	if write {
		_ = os.MkdirAll(dir, 0o755)
	}
	type entry struct {
		Name   string `json:"name"`
		Full   string `json:"full"`
		Expect string `json:"expect,omitempty"`
	}
	var all []entry
	defer func() {
		// HOST's golden: {"forms":[{"name":..., "full": segments joined by U+001E}]}, in the order of the manifest
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", " ")
		_ = enc.Encode(map[string][]entry{"forms": all})
		p := filepath.Join(dir, "corpus_forms.json")
		if write {
			if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
				t.Error(err)
			}
			return
		}
		if want, err := os.ReadFile(p); err != nil || !bytes.Equal(want, buf.Bytes()) {
			t.Errorf("corpus_forms.json is missing or differs from the forms (IDP_CORPUS_WRITE_FORMS=1 writes it)")
		}
	}()
	for _, f := range list {
		if isImage(f.Ext) {
			continue
		}
		o := okFull(t, f.Ext, f.data)
		all = append(all, entry{f.Name, o.Full, mustRefuse[f.Case]})
		if want := map[string]string{"refused:email": "mailto:a@example.com", "refused:phone": "13812345678", "refused:card": "6222 0212 3456 7894"}[mustRefuse[f.Case]]; want != "" {
			if !strings.Contains(o.Full, want) {
				t.Errorf("%s is to be refused but its form does not carry %q", f.Case, want)
			}
		} else if emailLike.MatchString(o.Full) {
			t.Errorf("%s carries an address and is not marked to be refused: %q", f.Case, emailLike.FindString(o.Full))
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", " ")
		segs := o.segs()
		if segs == nil {
			segs = []string{}
		}
		_ = enc.Encode(formFile{f.Case, f.Name, o.Checked, segs})
		p := filepath.Join(dir, f.Case+".json")
		if write {
			if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		want, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("%s: no golden form (IDP_CORPUS_WRITE_FORMS=1 writes them)", f.Case)
			continue
		}
		if !bytes.Equal(want, buf.Bytes()) {
			t.Errorf("%s: the form changed:\n got %s\nwant %s", f.Case, buf.String(), want)
		}
	}
}
