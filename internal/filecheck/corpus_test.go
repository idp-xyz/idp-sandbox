package filecheck

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"idp-sandbox/internal/files"
)

// The false-refusal corpus (v2 §8.1; acceptance: false refusals are 0). tests/corpus/gen.py writes the files from text
// skeletons; every one must pass the structural check of the Go side (files.CheckDelivery) and the extractor, and with the
// redaction on (e-mail, phone, card, \d{17}[\dXx]) not one segment of its form may hit.

type corpusFile struct {
	Case string `json:"case"`
	Name string `json:"name"`
	Ext  string `json:"ext"`
	data []byte
}

func corpus(t testing.TB) []corpusFile {
	t.Helper()
	fcSkipIfNoPython(t)
	dir := t.TempDir()
	cmd := exec.Command("python3", "-I", "-B", filepath.Join(fcRoot(t), "tests", "corpus", "gen.py"), dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gen.py: %v: %s", err, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var list []corpusFile
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	for i := range list {
		if list[i].data, err = os.ReadFile(filepath.Join(dir, list[i].Name)); err != nil {
			t.Fatal(err)
		}
	}
	return list
}

var (
	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	rePhone = regexp.MustCompile(`(?:^|\D)(?:\+?86[- ]?)?1[3-9]\d{9}(?:\D|$)`)
	reID18  = regexp.MustCompile(`\d{17}[\dXx]`)
	reCard  = regexp.MustCompile(`\d(?:[ -]?\d){12,18}`)
)

func luhn(digits string) bool {
	sum, alt := 0, false
	for i := len(digits) - 1; i >= 0; i-- {
		d := int(digits[i] - '0')
		if alt {
			if d *= 2; d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
	}
	return sum%10 == 0
}

// hostHits is an approximation of what idp-host does to one segment with the redaction on: e-mail, mainland phone, card (13 to 19
// digits, Luhn) and the forbidden pattern \d{17}[\dXx].
func hostHits(seg string) []string {
	var hits []string
	if reEmail.MatchString(seg) {
		hits = append(hits, "email")
	}
	if rePhone.MatchString(seg) {
		hits = append(hits, "phone")
	}
	if reID18.MatchString(seg) {
		hits = append(hits, "id18")
	}
	for _, m := range reCard.FindAllString(seg, -1) {
		d := strings.NewReplacer(" ", "", "-", "").Replace(m)
		// every window of 13 to 19 digits in the run: a card number may sit inside a longer run of digits
		for i := 0; i < len(d); i++ {
			for n := 13; n <= 19 && i+n <= len(d); n++ {
				if luhn(d[i : i+n]) {
					hits = append(hits, "card")
					i, n = len(d), 20
				}
			}
		}
	}
	return hits
}

func TestHostApproximationRecognisesWhatItShould(t *testing.T) {
	for _, s := range []string{"a@b.cn", "13800138000", "4111 1111 1111 1111", "11010519491231002X", "+86 13800138000"} {
		if len(hostHits(s)) == 0 {
			t.Errorf("%q is not a hit", s)
		}
	}
	for _, s := range []string{"4111", "1,280.50", "20261216-0001", "13800 138000", "2260.50"} {
		if h := hostHits(s); len(h) != 0 {
			t.Errorf("%q hits %v", s, h)
		}
	}
}

func TestTheFalseRefusalCorpusIsDeliveredWhole(t *testing.T) {
	list := corpus(t)
	count := map[string]int{}
	var falseRefusals []string
	for _, f := range list {
		count[f.Ext]++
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
		if f.Ext == "png" || f.Ext == "jpg" {
			if o.Checked != "image" {
				t.Errorf("%s: checked %q", f.Name, o.Checked)
			}
			continue
		}
		if len(o.segs()) == 0 {
			t.Errorf("%s: no form was produced", f.Name)
		}
		for _, g := range o.segs() {
			if h := hostHits(g); len(h) > 0 {
				falseRefusals = append(falseRefusals, f.Name+": segment hits "+strings.Join(h, ",")+": "+g)
			}
		}
	}
	var exts []string
	for e := range count {
		exts = append(exts, e)
	}
	sort.Strings(exts)
	var sum []string
	for _, e := range exts {
		sum = append(sum, e+"="+strings.TrimSpace(strings.Repeat(" ", 0)+itoa(count[e])))
	}
	t.Logf("corpus files per format: %s; false refusals: %d", strings.Join(sum, " "), len(falseRefusals))
	for _, e := range []string{"docx", "xlsx", "pptx", "pdf", "md", "txt", "csv", "png", "jpg"} {
		if count[e] < 5 {
			t.Errorf("only %d %s files in the corpus, want at least 5", count[e], e)
		}
	}
	for _, fr := range falseRefusals {
		t.Errorf("false refusal: %s", fr)
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

type formFile struct {
	Case     string   `json:"case"`
	Name     string   `json:"name"`
	Checked  string   `json:"checked"`
	Segments []string `json:"segments"`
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
		Name string `json:"name"`
		Full string `json:"full"`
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
		if f.Ext == "png" || f.Ext == "jpg" {
			continue
		}
		o := okFull(t, f.Ext, f.data)
		all = append(all, entry{f.Name, o.Full})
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

// Why the hard boundary exists: with the segments joined by a space (as a flat text would be) the corpus has false hits; with
// U+001E and a check per segment it has none (v2 §0 item 4).
func TestJoiningTheSegmentsWouldCauseFalseHits(t *testing.T) {
	joined, seg := 0, 0
	var which []string
	for _, f := range corpus(t) {
		if f.Ext == "png" || f.Ext == "jpg" {
			continue
		}
		o := okFull(t, f.Ext, f.data)
		if len(hostHits(strings.ReplaceAll(o.Full, "\x1e", " "))) > 0 {
			joined++
			which = append(which, f.Case)
		}
		for _, g := range o.segs() {
			seg += len(hostHits(g))
		}
	}
	t.Logf("files with a false hit when joined by a space: %v", which)
	if joined == 0 {
		t.Error("joining the segments with a space causes no false hit in the corpus: the corpus does not show why the boundary exists")
	}
	if seg != 0 {
		t.Errorf("%d hits on single segments", seg)
	}
}
