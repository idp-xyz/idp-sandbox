package filecheck

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var lengthRe = regexp.MustCompile(`/Length (\d+)`)

func longer(b []byte) []byte {
	m := lengthRe.FindSubmatchIndex(b)
	n, _ := strconv.Atoi(string(b[m[2]:m[3]]))
	return append(append(append([]byte(nil), b[:m[2]]...), []byte(strconv.Itoa(n+60))...), b[m[3]:]...)
}

func mutate(b []byte, from, to string) []byte {
	if !bytes.Contains(b, []byte(from)) {
		panic("mutate: " + from)
	}
	return bytes.Replace(b, []byte(from), []byte(to), 1)
}

// K22 (v2 §3 F2; §6): pypdf runs strict and any structural warning refuses; a lenient parser would repair another
// structure than the one a reader opens.
func TestAnyPdfStructureWarningRefuses(t *testing.T) {
	good := pdfSimple(pdfOpt{content: textContent("正常 text")})
	okFull(t, "pdf", good)
	s := string(good)
	xi := strings.LastIndex(s, "startxref\n") + len("startxref\n")
	xe := strings.Index(s[xi:], "\n")
	cases := map[string][]byte{
		"startxref points elsewhere":  append(append([]byte(s[:xi]), []byte(fmt.Sprint(len(s)/2))...), []byte(s[xi+xe:])...),
		"an object offset is off":     mutate(good, "0000000015 00000 n", "0000000019 00000 n"),
		"a stream length is too long": longer(good),
		"endobj missing":              mutate(good, "endobj\n2 0 obj", "\n2 0 obj"),
		"junk between objects":        mutate(good, "endobj\n2 0 obj", "endobj\nJUNKJUNK\n2 0 obj"),
		"trailer without Root":        mutate(good, "/Root 1 0 R", ""),
		"page tree count wrong":       mutate(good, "/Count 1", "/Count 7"),
		"kids of the wrong type":      mutate(good, "/Kids [3 0 R]", "/Kids [9 0 R]"),
		"truncated":                   good[:len(good)/2],
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			o := run(t, "pdf", d)
			if o.Verdict != "unreadable" && o.Verdict != "active_content" {
				t.Errorf("verdict %q (%s), want a refusal", o.Verdict, o.Detail)
			}
		})
	}
}

// F2 detail (v2 §3): the refusal of a structure that does not parse says pdf.structure.
func TestAPdfThatDoesNotParseIsUnreadable(t *testing.T) {
	good := pdfSimple(pdfOpt{})
	refused(t, "pdf", mutate(good, "/Root 1 0 R", ""), "unreadable", "pdf.")
}

// K20 (v2 §3 F3): an encrypted PDF is refused, whatever the password.
func TestEncryptedPdfIsRefusedByTheExtractor(t *testing.T) {
	d := pdfSimple(pdfOpt{trailer: "/Encrypt 7 0 R", extra: map[int]string{7: "<< /Filter /Standard /V 1 /R 2 /O (aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa) /U (bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb) /P -4 >>"}})
	refused(t, "pdf", d, "encrypted", "")
}

// linearized builds a file shaped like Annex F: the linearization dictionary first, the first-page xref with /Prev,
// startxref 0, the rest of the objects, the main xref and the last startxref pointing at the first-page xref.
type linOpt struct {
	badL        bool
	threeXrefs  bool
	overlap     bool
	badPrev     bool
	badStartxrf bool
	extraEOF    bool
}

func linearized(o linOpt) []byte {
	offs := map[string]int{}
	var out []byte
	for i := 0; i < 5; i++ { // the numbers settle; every field that moves has a fixed width except the startxref values
		out, offs = linLayout(o, len(out), offs)
	}
	return out
}

func linLayout(o linOpt, total int, in map[string]int) ([]byte, map[string]int) {
	var b bytes.Buffer
	got := map[string]int{}
	obj := func(n string, body string) {
		got[n] = b.Len()
		fmt.Fprintf(&b, "%s 0 obj\n%s\nendobj\n", n, body)
	}
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	l := total
	if o.badL {
		l = total + 5
	}
	obj("6", fmt.Sprintf("<< /Linearized 1 /L %010d /H [0 0] /O 8 /E 0 /N 1 /T 0 >>", l))
	got["firstX"] = b.Len()
	prev := in["mainX"]
	if o.badPrev {
		prev += 3
	}
	fmt.Fprintf(&b, "xref\n6 4\n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n", got["6"], in["7"], in["8"], in["9"])
	fmt.Fprintf(&b, "trailer\n<< /Size 10 /Root 7 0 R /Prev %010d >>\nstartxref\n0\n%%%%EOF\n", prev)
	obj("7", "<< /Type /Catalog /Pages 2 0 R >>")
	obj("8", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 9 0 R /Resources << /Font << /F1 5 0 R >> >> >>")
	obj("9", pdfStream("", textContent("linearized")))
	obj("2", "<< /Type /Pages /Kids [8 0 R] /Count 1 >>")
	obj("5", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	if o.threeXrefs {
		fmt.Fprintf(&b, "xref\n0 1\n0000000000 65535 f \ntrailer\n<< /Size 10 /Root 7 0 R >>\nstartxref\n%d\n%%%%EOF\n", got["firstX"])
	}
	got["mainX"] = b.Len()
	count := 6
	if o.overlap {
		count = 7
	}
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", count)
	for n := 1; n < count; n++ {
		switch n {
		case 2, 5:
			fmt.Fprintf(&b, "%010d 00000 n \n", got[fmt.Sprint(n)])
		case 6:
			fmt.Fprintf(&b, "%010d 00000 n \n", got["6"])
		default:
			b.WriteString("0000000000 65535 f \n")
		}
	}
	last := in["firstX"]
	if o.badStartxrf {
		last = got["mainX"]
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 10 /Root 7 0 R >>\nstartxref\n%d\n%%%%EOF\n", last)
	if o.extraEOF {
		b.WriteString("%%EOF\n")
	}
	return b.Bytes(), got
}

func contains(s []int, n int) bool {
	for _, x := range s {
		if x == n {
			return true
		}
	}
	return false
}

// K21 (Py side; v2 §3 F1): an incremental update is refused, a real linearized file is not, the four forgeries are.
func TestPdfRevisionsAndLinearizationExtractor(t *testing.T) {
	good := pdfSimple(pdfOpt{})
	t.Run("a second revision", func(t *testing.T) {
		upd := append(append([]byte(nil), good...), []byte("\n5 0 obj\n<< /Type /Font /Subtype /Type1 /BaseFont /Courier >>\nendobj\nxref\n5 1\n0000000009 00000 n \ntrailer\n<< /Size 7 /Root 1 0 R /Prev 1 >>\nstartxref\n"+fmt.Sprint(len(good)+70)+"\n%%EOF\n")...)
		refused(t, "pdf", upd, "unreadable", "pdf.incremental")
	})
	t.Run("data after the last EOF", func(t *testing.T) {
		refused(t, "pdf", append(append([]byte(nil), good...), []byte("PK\x03\x04junk")...), "unreadable", "pdf.")
	})
	t.Run("not at byte 0", func(t *testing.T) {
		refused(t, "pdf", append([]byte("\n"), good...), "unreadable", "pdf.")
	})
	t.Run("a real linearized file", func(t *testing.T) {
		o := okFull(t, "pdf", linearized(linOpt{}))
		if !o.has("linearized") {
			t.Errorf("%q", o.segs())
		}
	})
	forgeries := map[string]linOpt{
		"wrong /L":                   {badL: true},
		"three xref sections":        {threeXrefs: true},
		"overlapping object numbers": {overlap: true},
		"/Prev not at the main xref": {badPrev: true},
		"last startxref at the main": {badStartxrf: true},
		"three EOF markers":          {extraEOF: true},
	}
	for name, f := range forgeries {
		t.Run("forged: "+name, func(t *testing.T) {
			o := run(t, "pdf", linearized(f))
			if o.Verdict != "unreadable" {
				t.Errorf("verdict %q (%s), want unreadable", o.Verdict, o.Detail)
			}
		})
	}
}

// F7 + K10 (v2 §3 F7): the page limit and the object limit refuse as too large.
func TestPdfLimits(t *testing.T) {
	var kids, objs strings.Builder
	objsMap := map[int]string{}
	n := 2001
	for i := 0; i < n; i++ {
		fmt.Fprintf(&kids, "%d 0 R ", 10+i)
		objsMap[10+i] = "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 1 1] >>"
	}
	_ = objs
	objsMap[1] = "<< /Type /Catalog /Pages 2 0 R >>"
	objsMap[2] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), n)
	d := pdfBuild(objsMap, "", false)
	refused(t, "pdf", d, "too_large", "pdf.")
}

// PDF text forms (v2 §4 PDF row): metadata, bookmarks, annotations, form fields, alt text are in the form; dates and ids are not.
func TestPdfFormHasMetadataAnnotationsAndBookmarks(t *testing.T) {
	d := pdfSimple(pdfOpt{
		info:    "/Title " + pdfU("标题词") + " /Author " + pdfU("作者词") + " /Subject " + pdfU("主题词") + " /Keywords " + pdfU("关键词词") + " /Creator " + pdfU("创建工具词") + " /Producer " + pdfU("生成器词") + " /CreationDate (D:20240101000000Z)",
		catalog: "/Outlines 10 0 R /AcroForm << /Fields [14 0 R] >> /PageLabels << /Nums [0 << /P " + pdfU("前缀词") + " >>] >> /Metadata 13 0 R",
		page:    "/Annots [12 0 R 14 0 R]",
		trailer: "/ID [<00112233445566778899aabbccddeeff> <00112233445566778899aabbccddeeff>]",
		extra: map[int]string{
			10: "<< /Type /Outlines /First 11 0 R /Last 11 0 R /Count 1 >>",
			11: "<< /Title " + pdfU("书签词") + " /Parent 10 0 R /A << /S /GoTo /D [3 0 R /Fit] >> >>",
			12: "<< /Type /Annot /Subtype /Text /Rect [0 0 1 1] /Contents " + pdfU("注释内容词") + " /T " + pdfU("注释作者词") + " /Subj " + pdfU("注释主题词") + " /RC " + pdfU("<body><p>富文本词</p></body>") + " >>",
			13: pdfStream("/Type /Metadata /Subtype /XML", `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:xmp="http://ns.adobe.com/xap/1.0/"><rdf:Description><dc:title><rdf:Alt><rdf:li>XMP标题词</rdf:li></rdf:Alt></dc:title><dc:creator><rdf:Seq><rdf:li>XMP作者词</rdf:li></rdf:Seq></dc:creator><xmp:CreatorTool>XMP工具词</xmp:CreatorTool></rdf:Description></rdf:RDF></x:xmpmeta>`),
			14: "<< /Type /Annot /Subtype /Widget /FT /Tx /Rect [0 0 1 1] /T " + pdfU("字段名词") + " /TU " + pdfU("字段提示词") + " /V " + pdfU("字段值词") + " >>",
		}})
	o := okFull(t, "pdf", d)
	for _, w := range []string{"标题词", "作者词", "主题词", "关键词词", "创建工具词", "生成器词", "书签词", "注释内容词", "注释作者词", "注释主题词", "富文本词", "XMP标题词", "XMP作者词", "XMP工具词", "字段名词", "字段提示词", "字段值词", "前缀词"} {
		if !o.has(w) {
			t.Errorf("%q is not in the form", w)
		}
	}
	if o.has("20240101") || o.has("00112233") {
		t.Errorf("a date or an id is in the form")
	}
}

// the in-line gap splits lines of a table; in a pdf made without Td gaps the words of a sentence stay together
func TestPdfSentenceStaysOneSegment(t *testing.T) {
	o := okFull(t, "pdf", pdfSimple(pdfOpt{content: textContent("The quick brown fox jumps over the lazy dog")}))
	if !o.hasSeg("The quick brown fox jumps over the lazy dog") {
		t.Errorf("%q", o.segs())
	}
}
