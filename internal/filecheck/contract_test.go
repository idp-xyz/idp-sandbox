package filecheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"idp-sandbox/internal/files"
)

// K12 (v2 §6; extractor side): every detail word the extractor can write is in the closed vocabulary (details_py.txt, or
// the Go side's own words); a detail never carries a name or text of the file.
func TestExtractorDetailWordsAreInDetailsPyTxt(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(fcRoot(t), "deploy", "filecheck", "filecheck"))
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{"input_hash": true, "other": true}
	for _, w := range files.GoDetails {
		known[w] = true
	}
	list, err := os.ReadFile("details_py.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(list), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			known[l] = true
		}
	}
	re := regexp.MustCompile(`"((?:docx|xlsx|pptx|svg|csv|md|pdf|image|text|xml|zip|png|jpeg|ooxml|type)\.[A-Za-z_.0-9]+|input_hash)"`)
	n := 0
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		n++
		if !known[m[1]] {
			t.Errorf("the extractor can say %q, which is not in details_py.txt", m[1])
		}
	}
	if n < 60 {
		t.Errorf("only %d detail words found in the extractor", n)
	}
	// and every refuse() call has a literal detail (a computed one could carry text out)
	for _, m := range regexp.MustCompile(`refuse\(\s*"[a-z_]+"\s*,\s*([^)]*)\)`).FindAllStringSubmatch(string(src), -1) {
		if !strings.HasPrefix(strings.TrimSpace(m[1]), `"`) && !strings.Contains(m[1], "FIELD_DENY.get") && !strings.Contains(m[1], "AUTO_RELS[tl]") {
			t.Errorf("a refuse() with a computed detail: %s", m[1])
		}
	}
}

// the extractor hashes what it reads and a wrong expected hash is a refusal that still names the real one (v2 §2.5, K15)
func TestTheExtractorEchoesTheInputHashAndRefusesAnotherOne(t *testing.T) {
	fcSkipIfNoPython(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "f.txt")
	data := []byte("hello\n")
	_ = os.WriteFile(p, data, 0o444)
	o := runPath(t, p, shaHex(data))
	if o.SHA256 != shaHex(data) || o.Verdict != "ok" {
		t.Errorf("%+v", o)
	}
	o = runPath(t, p, strings.Repeat("0", 64))
	if o.Verdict != "unreadable" || o.Detail != "input_hash" || o.SHA256 != shaHex(data) || o.Full != "" {
		t.Errorf("%+v", o)
	}
}

// Kubernetes puts the input in as chunks c00000, c00001, ... of a ConfigMap (v2 §2.5): the extractor puts them together and hashes the whole.
func TestChunkedInputIsReassembled(t *testing.T) {
	fcSkipIfNoPython(t)
	whole := docx(para(run1("分块输入词")), nil)
	dir := t.TempDir()
	for i, off := 0, 0; off < len(whole); i, off = i+1, off+700 {
		end := min(off+700, len(whole))
		if err := os.WriteFile(filepath.Join(dir, "c0000"+string(rune('0'+i))), whole[off:end], 0o644); err != nil {
			t.Fatal(err)
		}
	}
	o := runPath(t, filepath.Join(dir, "f.docx"), shaHex(whole))
	if o.Verdict != "ok" || !o.has("分块输入词") || o.SHA256 != shaHex(whole) {
		t.Errorf("%+v", o)
	}
	// a piece swapped: the hash differs from the one the service holds
	_ = os.WriteFile(filepath.Join(dir, "c00001"), []byte("swapped"), 0o644)
	if o := runPath(t, filepath.Join(dir, "f.docx"), shaHex(whole)); o.Verdict != "unreadable" || o.Detail != "input_hash" {
		t.Errorf("%+v", o)
	}
}

// the extractor says nothing on stderr that could carry the file (v2 §2.5): on a broken input, no text of it
func TestStderrCarriesNoTextOfTheFile(t *testing.T) {
	d := docx(para(run1("机密内容XYZ")), nil)
	o := run(t, "docx", append(d[:len(d)-30:len(d)-30], []byte("机密内容XYZ")...))
	if strings.Contains(o.Stderr, "机密") || strings.Contains(o.Stderr, "XYZ") {
		t.Errorf("stderr %q", o.Stderr)
	}
	for _, ext := range []string{"pdf", "docx", "xlsx"} {
		o := run(t, ext, []byte("机密内容XYZ garbage"))
		if strings.Contains(o.Stderr, "XYZ") || strings.Contains(o.Full, "XYZ") {
			t.Errorf("%s: %q", ext, o.Stderr)
		}
	}
}

// the detail of a verdict is at most 64 characters of [A-Za-z0-9._-] (the contract's pattern)
func TestDetailWordsHaveTheContractsShape(t *testing.T) {
	list, _ := os.ReadFile("details_py.txt")
	re := regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	for _, l := range strings.Split(string(list), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") && !re.MatchString(l) {
			t.Errorf("%q", l)
		}
	}
}
