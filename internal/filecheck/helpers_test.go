package filecheck

// Helpers of the tests of the Python extractor (deploy/filecheck/filecheck). The extractor is run locally with
// python3 -I -B; pypdf comes from IDP_FILECHECK_PYPDF_PATH (test-only: the image has it installed).
// IDP_FILECHECK_SCRIPT overrides the script (used to see the tests red against a stub).

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

type xout struct {
	V       int    `json:"v"`
	SHA256  string `json:"sha256"`
	Verdict string `json:"verdict"`
	Detail  string `json:"detail"`
	Checked string `json:"checked"`
	Full    string `json:"full"`
	HasFull bool   `json:"-"`
	Stderr  string `json:"-"`
}

func (o xout) segs() []string {
	if o.Full == "" {
		return nil
	}
	return strings.Split(o.Full, "\x1e")
}

func (o xout) has(s string) bool {
	for _, g := range o.segs() {
		if strings.Contains(g, s) {
			return true
		}
	}
	return false
}

func (o xout) hasSeg(s string) bool {
	for _, g := range o.segs() {
		if g == s {
			return true
		}
	}
	return false
}

func fcRoot(t testing.TB) string {
	t.Helper()
	wd, _ := os.Getwd()
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func fcScript(t testing.TB) string {
	if s := os.Getenv("IDP_FILECHECK_SCRIPT"); s != "" {
		return s
	}
	return filepath.Join(fcRoot(t), "deploy", "filecheck", "filecheck")
}

// ciSkip is t.Skip, except that under CI (CI=true) a missing part of the test rig is a failure: the Python side of the check and the
// isolation tests must never be skipped there (delivered-files-design-v2.md, 附三.5).
func ciSkip(t testing.TB, why string) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		t.Fatalf("CI=true and %s: skipping is a failure here (bash deploy/filecheck/fetch-wheel.sh)", why)
	}
	t.Skip(why)
}

func fcPypdf(t testing.TB) string {
	if p := os.Getenv("IDP_FILECHECK_PYPDF_PATH"); p != "" {
		return p
	}
	for _, rel := range []string{"build/filecheck/wheels/pypdf-6.21.4-py3-none-any.whl", "build/office/wheels/pypdf-6.21.4-py3-none-any.whl"} {
		w := filepath.Join(fcRoot(t), rel)
		if _, err := os.Stat(w); err == nil {
			return w
		}
	}
	return ""
}

func fcSkipIfNoPython(t testing.TB) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		ciSkip(t, "python3 not found")
	}
	if os.Getenv("IDP_FILECHECK_SCRIPT") == "" && fcPypdf(t) == "" {
		ciSkip(t, "no pypdf found (IDP_FILECHECK_PYPDF_PATH, build/filecheck/wheels)")
	}
}

func shaHex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// run extracts data as f.<ext> and returns the one JSON object the script prints.
func run(t testing.TB, ext string, data []byte) xout {
	t.Helper()
	fcSkipIfNoPython(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "f."+ext)
	if err := os.WriteFile(p, data, 0o444); err != nil {
		t.Fatal(err)
	}
	return runPath(t, p, shaHex(data))
}

func runPath(t testing.TB, p, want string) xout {
	t.Helper()
	cmd := exec.Command("python3", "-I", "-B", fcScript(t), want, p)
	cmd.Env = append(os.Environ(), "IDP_FILECHECK_PYPDF_PATH="+fcPypdf(t))
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the extractor failed: %v\nstderr: %.300s\nstdout: %.300s", err, se.String(), so.String())
		}
	case <-time.After(120 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("the extractor did not finish in 120 s")
	}
	var o xout
	dec := json.NewDecoder(bytes.NewReader(so.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&o); err != nil {
		t.Fatalf("the output is not one JSON object: %v: %.300s", err, so.String())
	}
	o.Stderr = se.String()
	return o
}

func okFull(t testing.TB, ext string, data []byte) xout {
	t.Helper()
	o := run(t, ext, data)
	if o.Verdict != "ok" {
		t.Fatalf("%s: verdict %s (%s), want ok", ext, o.Verdict, o.Detail)
	}
	return o
}

// refused runs the extractor and wants the verdict (and, when detail is not "", a detail with that prefix).
func refused(t testing.TB, ext string, data []byte, verdict, detail string) {
	t.Helper()
	o := run(t, ext, data)
	if o.Verdict != verdict || !strings.HasPrefix(o.Detail, detail) {
		t.Errorf("%s: verdict %q detail %q, want %q %q*", ext, o.Verdict, o.Detail, verdict, detail)
	}
	if o.Verdict != "ok" && o.Full != "" {
		t.Errorf("%s: a refusal carries a form", ext)
	}
}

// ---- zip skeletons ----

type kv struct{ name, body string }

func zipOf(parts ...kv) []byte {
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, p := range parts {
		h := &zip.FileHeader{Name: p.name, Method: zip.Deflate, Modified: time.Date(2024, 1, 2, 3, 4, 6, 0, time.UTC)}
		f, _ := w.CreateHeader(h)
		_, _ = f.Write([]byte(p.body))
	}
	_ = w.Close()
	return b.Bytes()
}

const (
	nsW   = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`
	nsR   = `xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	nsDoc = nsW + ` ` + nsR + ` xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture" xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006" xmlns:v="urn:schemas-microsoft-com:vml" xmlns:o="urn:schemas-microsoft-com:office:office" xmlns:w15="http://schemas.microsoft.com/office/word/2012/wordml" xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape" xmlns:m="http://schemas.openxmlformats.org/officeDocument/2006/math" xmlns:asvg="http://schemas.microsoft.com/office/drawing/2016/SVG/main"`
	xmlH  = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	relNS = `xmlns="http://schemas.openxmlformats.org/package/2006/relationships"`
	relT  = `http://schemas.openxmlformats.org/officeDocument/2006/relationships/`
)

func ctypes(main string) string {
	ct := "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"
	switch {
	case strings.Contains(main, "/xl/"):
		ct = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"
	case strings.Contains(main, "/ppt/"):
		ct = "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"
	}
	return xmlH + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Default Extension="png" ContentType="image/png"/><Default Extension="jpeg" ContentType="image/jpeg"/><Default Extension="jpg" ContentType="image/jpeg"/><Default Extension="svg" ContentType="image/svg+xml"/><Override PartName="` + main + `" ContentType="` + ct + `"/>` +
		`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/><Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/><Override PartName="/docProps/custom.xml" ContentType="application/vnd.openxmlformats-officedocument.custom-properties+xml"/>` +
		`<Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>` +
		`<Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/></Types>`
}

func rels(rs ...string) string {
	return xmlH + `<Relationships ` + relNS + `>` + strings.Join(rs, "") + `</Relationships>`
}

func rel(id, typ, target string, external bool) string {
	m := ""
	if external {
		m = ` TargetMode="External"`
	}
	t := typ
	if !strings.HasPrefix(t, "http") {
		t = relT + typ
	}
	return fmt.Sprintf(`<Relationship Id="%s" Type="%s" Target="%s"%s/>`, id, t, target, m)
}

// docx makes a package whose document body is body; extras are more parts; docRels are the document's relationships.
func docx(body string, docRels []string, extras ...kv) []byte {
	parts := []kv{{"[Content_Types].xml", ctypes("/word/document.xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "word/document.xml", false))},
		{"word/document.xml", xmlH + `<w:document ` + nsDoc + `><w:body>` + body + `</w:body></w:document>`}}
	if len(docRels) > 0 {
		parts = append(parts, kv{"word/_rels/document.xml.rels", rels(docRels...)})
	}
	return zipOf(append(parts, extras...)...)
}

func para(runs ...string) string { return "<w:p>" + strings.Join(runs, "") + "</w:p>" }
func run1(text string) string    { return `<w:r><w:t xml:space="preserve">` + text + `</w:t></w:r>` }

const nsX = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" ` + nsR

type xo struct {
	sst     string // inner of <sst>: <si>…</si>
	defined string // inner of <definedNames>
	extras  []kv
	rels    []string // sheet rels
	tail    string   // after sheetData in the worksheet
}

// xlsx makes a workbook with one sheet whose rows are given.
func xlsx(rows string, o xo) []byte {
	wbRels := []string{rel("rId1", "worksheet", "worksheets/sheet1.xml", false)}
	parts := []kv{{"[Content_Types].xml", ctypes("/xl/workbook.xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "xl/workbook.xml", false))}}
	dn := ""
	if o.defined != "" {
		dn = `<definedNames>` + o.defined + `</definedNames>`
	}
	parts = append(parts, kv{"xl/workbook.xml", xmlH + `<workbook ` + nsX + `><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets>` + dn + `</workbook>`})
	if o.sst != "" {
		wbRels = append(wbRels, rel("rId2", "sharedStrings", "sharedStrings.xml", false))
		parts = append(parts, kv{"xl/sharedStrings.xml", xmlH + `<sst ` + nsX + `>` + o.sst + `</sst>`})
	}
	parts = append(parts, kv{"xl/_rels/workbook.xml.rels", rels(wbRels...)},
		kv{"xl/worksheets/sheet1.xml", xmlH + `<worksheet ` + nsX + `><sheetData>` + rows + `</sheetData>` + o.tail + `</worksheet>`})
	if len(o.rels) > 0 {
		parts = append(parts, kv{"xl/worksheets/_rels/sheet1.xml.rels", rels(o.rels...)})
	}
	return zipOf(append(parts, o.extras...)...)
}

func xesc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func fcell(ref, f string) string {
	return `<row r="1"><c r="` + ref + `"><f>` + xesc(f) + `</f><v>0</v></c></row>`
}

func pptx(spTree string, slideRels []string, extras ...kv) []byte {
	parts := []kv{{"[Content_Types].xml", ctypes("/ppt/presentation.xml")},
		{"_rels/.rels", rels(rel("rId1", "officeDocument", "ppt/presentation.xml", false))},
		{"ppt/presentation.xml", xmlH + `<p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` + nsR + `><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst></p:presentation>`},
		{"ppt/_rels/presentation.xml.rels", rels(rel("rId1", "slide", "slides/slide1.xml", false))},
		{"ppt/slides/slide1.xml", xmlH + `<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" ` + nsR + `><p:cSld><p:spTree>` + spTree + `</p:spTree></p:cSld></p:sld>`}}
	if len(slideRels) > 0 {
		parts = append(parts, kv{"ppt/slides/_rels/slide1.xml.rels", rels(slideRels...)})
	}
	return zipOf(append(parts, extras...)...)
}

func shape(id int, name, text string) string {
	return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="%d" name="%s"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:p><a:r><a:t>%s</a:t></a:r></a:p></p:txBody></p:sp>`, id, name, text)
}

// ---- PNG and JPEG ----

func pngChunk(typ string, data []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(len(data)))
	b.WriteString(typ)
	b.Write(data)
	c := crc32.NewIEEE()
	c.Write([]byte(typ))
	c.Write(data)
	_ = binary.Write(&b, binary.BigEndian, c.Sum32())
	return b.Bytes()
}

func zl(data []byte) []byte {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write(data)
	_ = w.Close()
	return b.Bytes()
}

// png makes a 1x1 gray PNG with the extra chunks (a full chunk each) in front of IDAT.
func png(extra ...[]byte) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	b.Write(pngChunk("IHDR", []byte{0, 0, 0, 1, 0, 0, 0, 1, 8, 0, 0, 0, 0}))
	for _, e := range extra {
		b.Write(e)
	}
	b.Write(pngChunk("IDAT", zl([]byte{0, 0})))
	b.Write(pngChunk("IEND", nil))
	return b.Bytes()
}

func jpeg(segments ...[]byte) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xff, 0xd8})
	for _, s := range segments {
		b.Write(s)
	}
	b.Write([]byte{0xff, 0xd9})
	return b.Bytes()
}

func jseg(marker byte, data []byte) []byte {
	n := len(data) + 2
	return append([]byte{0xff, marker, byte(n >> 8), byte(n)}, data...)
}

// ---- PDF ----

type pdfOpt struct {
	lines       [][]string // per page? no: lines of page 1 as Td-lines
	content     string     // overrides the content stream
	extra       map[int]string
	catalog     string
	page        string
	trailer     string
	info        string
	fontExtra   string
	noInfoTitle bool
}

func pdfStream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func textContent(lines ...string) string {
	var b strings.Builder
	b.WriteString("BT /F1 12 Tf 14 TL 72 720 Td\n")
	for _, l := range lines {
		fmt.Fprintf(&b, "(%s) Tj T*\n", strings.NewReplacer(`\`, `\\`, `(`, `\(`, `)`, `\)`).Replace(l))
	}
	b.WriteString("ET")
	return b.String()
}

// pdfSimple: 1 catalog, 2 pages, 3 page, 4 contents, 5 font, 6 info (when given), plus extra objects.
func pdfSimple(o pdfOpt) []byte {
	content := o.content
	if content == "" {
		content = textContent("hello")
	}
	objs := map[int]string{
		1: "<< /Type /Catalog /Pages 2 0 R " + o.catalog + " >>",
		2: "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		3: "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> " + o.page + " >>",
		4: pdfStream("", content),
		5: "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding " + o.fontExtra + " >>",
	}
	if o.info != "" {
		objs[6] = "<< " + o.info + " >>"
	}
	for k, v := range o.extra {
		objs[k] = v
	}
	return pdfBuild(objs, o.trailer, o.info != "")
}

func pdfBuild(objs map[int]string, trailer string, info bool) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	max := 0
	for k := range objs {
		if k > max {
			max = k
		}
	}
	off := map[int]int{}
	for n := 1; n <= max; n++ {
		body, ok := objs[n]
		if !ok {
			continue
		}
		off[n] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", max+1)
	for n := 1; n <= max; n++ {
		if o, ok := off[n]; ok {
			fmt.Fprintf(&b, "%010d 00000 n \n", o)
		} else {
			b.WriteString("0000000000 65535 f \n")
		}
	}
	ir := ""
	if info {
		ir = " /Info 6 0 R"
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R%s %s >>\nstartxref\n%d\n%%%%EOF\n", max+1, ir, trailer, x)
	return b.Bytes()
}

// ---- the approximation of idp-host's per-segment check, used by the corpus ----

func deflateBytes(n int) []byte {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, 9)
	_, _ = w.Write(make([]byte, n))
	_ = w.Close()
	return b.Bytes()
}

// pdfU writes a PDF text string as UTF-16BE with a byte order mark, as a PDF with non-Latin text has it.
func pdfU(s string) string {
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, u := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&b, "%04X", u)
	}
	b.WriteString(">")
	return b.String()
}
