package files

import (
	"bytes"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The fix round (delivered-files-design-v2.md appendix 2 and 3): dispatch by content type, a PDF's outlines, memory, and the ordinary files that were refused.

const wsType = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"

// 附三.1: a part is what its content type says, whatever its path; the Python side checks every XML part, and this side refuses a part whose type and name disagree.
func TestPartsAreDispatchedByContentTypeNotByPath(t *testing.T) {
	sheet := `<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData/></worksheet>`
	for name, p := range map[string]pkg{
		"a worksheet called printerSettings .bin": {kind: "xlsx", extra: []zent{{name: "xl/printerSettings/sheet1.bin", data: []byte(xmlDecl + sheet)}},
			ctXML: `<Override PartName="/xl/printerSettings/sheet1.bin" ContentType="` + wsType + `"/>`},
		"printer settings that are XML": {kind: "xlsx", extra: []zent{{name: "xl/printerSettings/printerSettings1.bin", data: []byte(xmlDecl + sheet)}},
			ctXML: `<Override PartName="/xl/printerSettings/printerSettings1.bin" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.printerSettings"/>`},
		"printer settings that are a zip": {kind: "xlsx", extra: []zent{{name: "xl/printerSettings/printerSettings1.bin", data: pkg{kind: "docx"}.bytes()}},
			ctXML: `<Override PartName="/xl/printerSettings/printerSettings1.bin" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.printerSettings"/>`},
		"a binary typed as a worksheet":   {kind: "xlsx", extra: []zent{{name: "xl/printerSettings/printerSettings1.bin", data: []byte{1, 2, 3, 4, 5, 6, 7, 8}}}, ctXML: `<Override PartName="/xl/printerSettings/printerSettings1.bin" ContentType="` + wsType + `"/>`},
		"an xml part typed as an image":   {kind: "docx", extra: []zent{{name: "word/extra.xml", data: []byte("<a/>")}}, ctXML: `<Override PartName="/word/extra.xml" ContentType="image/png"/>`},
		"an xml part typed as a binary":   {kind: "docx", extra: []zent{{name: "word/extra.xml", data: []byte("<a/>")}}, ctXML: `<Override PartName="/word/extra.xml" ContentType="application/octet-stream"/>`},
		"an xml part with no type at all": {kind: "docx", extra: []zent{{name: "word/extra.dat.xml", data: []byte("<a/>")}}, ctXML: `<Override PartName="/word/extra.dat.xml" ContentType=""/>`},
		"a png typed as xml":              {kind: "docx", extra: []zent{{name: "word/media/image1.png", data: pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil))}}, ctXML: `<Override PartName="/word/media/image1.png" ContentType="application/xml"/>`},
	} {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "a."+p.kind, p.bytes(), VerdictActive) })
	}
	// the worksheet at an ordinary path is fine
	mustOK(t, "a.xlsx", pkg{kind: "xlsx", extra: []zent{{name: "xl/worksheets/sheet1.xml", data: []byte(xmlDecl + sheet)}}, ctXML: `<Override PartName="/xl/worksheets/sheet1.xml" ContentType="` + wsType + `"/>`}.bytes())
}

// 附三.3: /Prev in an outline is not an incremental update
func TestAPdfWithOutlinesIsNotAnIncrementalUpdate(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offs []int
	for _, o := range []string{
		"1 0 obj\n<< /Type /Catalog /Pages 2 0 R /Outlines 4 0 R >>\nendobj\n",
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n",
		"3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 9 9] >>\nendobj\n",
		"4 0 obj\n<< /Type /Outlines /First 5 0 R /Last 6 0 R /Count 2 >>\nendobj\n",
		"5 0 obj\n<< /Title (one) /Parent 4 0 R /Next 6 0 R >>\nendobj\n",
		"6 0 obj\n<< /Title (two) /Parent 4 0 R /Prev 5 0 R >>\nendobj\n"} {
		offs = append(offs, b.Len())
		b.WriteString(o)
	}
	x := b.Len()
	b.WriteString("xref\n0 7\n0000000000 65535 f \n")
	for _, o := range offs {
		b.WriteString(strings.Repeat("0", 10-len(itoa(o))) + itoa(o) + " 00000 n \n")
	}
	b.WriteString("trailer\n<< /Size 7 /Root 1 0 R >>\nstartxref\n" + itoa(x) + "\n%%EOF\n")
	mustOK(t, "outlines.pdf", b.Bytes())
	mustRefuse(t, "a.pdf", incrementalPDF(), VerdictUnreadable) // and a real one is still refused
}

func itoa(n int) string {
	return strings.TrimSpace(strings.Replace(string(rune('0')), "0", "", 1)) + fmtInt(n)
}

func fmtInt(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

// 附三.7: ordinary files that were refused
func TestOrdinaryFilesThatWereRefusedAreNot(t *testing.T) {
	for name, data := range map[string][]byte{
		"a text that begins MZ":   []byte("MZ is a polish abbreviation\n"),
		"a text that begins GIF8": []byte("GIF89a is a format\n"),
		"a form feed":             []byte("page one\n\fpage two\n"),
		"a csv with a form feed":  []byte("a,b\n1,\f2\n"),
	} {
		for _, ext := range []string{".txt", ".md", ".csv"} {
			t.Run(name+ext, func(t *testing.T) { mustOK(t, "a"+ext, data) })
		}
	}
	// still refused: other controls
	mustRefuse(t, "a.txt", []byte("a\x0bb"), VerdictUnreadable)
	// an image with 0 bytes of padding after its end (a Mac thumbnail): taken, and the padding is not delivered
	png := pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil))
	if out := mustOK(t, "a.png", append(append([]byte(nil), png...), make([]byte, 300)...)); !bytes.Equal(out, png) {
		t.Error("the padding was delivered")
	}
	jp := jpegCore()
	if out := mustOK(t, "a.jpg", append(append([]byte(nil), jp...), make([]byte, 300)...)); !bytes.Equal(out, jp) {
		t.Error("the padding was delivered")
	}
	mustRefuse(t, "a.png", append(append([]byte(nil), png...), 0, 0, 1), VerdictUnreadable)
	mustRefuse(t, "a.jpg", append(append([]byte(nil), jp...), 0, 0, 1), VerdictUnreadable)
	// an embedded font by its bytes, and the processing instructions Office writes
	ttf := append([]byte{0, 1, 0, 0}, make([]byte, 60)...)
	mustOK(t, "a.docx", pkg{kind: "docx", extra: []zent{{name: "word/fonts/font1.ttf", data: ttf}, {name: "word/fonts/font2.otf", data: append([]byte("OTTO"), make([]byte, 60)...)}}}.bytes())
	mustRefuse(t, "a.docx", pkg{kind: "docx", extra: []zent{{name: "word/fonts/font1.ttf", data: []byte("not a font at all, this one")}}}.bytes(), VerdictActive)
	pi := xmlDecl + `<?mso-contentType?><FormTemplates xmlns="http://schemas.microsoft.com/sharepoint/v3/contenttype/forms"/>`
	mustOK(t, "a.docx", pkg{kind: "docx", extra: []zent{{name: "customXml/item1.xml", data: []byte(pi)}}}.bytes())
	mustOK(t, "a.docx", pkg{kind: "docx", extra: []zent{{name: "customXml/item1.xml", data: []byte(xmlDecl + `<?mso-application progid="Word.Document"?><a/>`)}}}.bytes())
	mustRefuse(t, "a.docx", pkg{kind: "docx", extra: []zent{{name: "customXml/item1.xml", data: []byte(xmlDecl + `<?xml-stylesheet href="x"?><a/>`)}}}.bytes(), VerdictUnreadable)
	// the Mac thumbnail inside a package, with its padding
	jpg := append(append([]byte(nil), jp...), make([]byte, 512)...)
	mustOK(t, "a.docx", pkg{kind: "docx", extra: []zent{{name: "docProps/thumbnail.jpeg", data: jpg}}}.bytes())
}

// 附三.4: a package is read as a stream. A 2 MiB docx whose parts inflate to 40 MiB was 319 MiB of heap; it is now a few.
func TestAnOoxmlPackageIsCheckedAsAStream(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	for i := 0; sb.Len() < 40<<20; i++ {
		fmt.Fprintf(&sb, `<w:p><w:r><w:t>row %d of text %d that repeats and %d</w:t></w:r></w:p>`, i, i*7919%100003, i%97)
	}
	sb.WriteString(`</w:body></w:document>`)
	data := pkg{kind: "docx", body: sb.String()}.bytes()
	if len(data) > 8<<20 {
		t.Fatalf("the package is %d bytes: not the shape of the attack", len(data))
	}
	old := debug.SetGCPercent(10)
	defer debug.SetGCPercent(old)
	runtime.GC()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	var peak atomic.Uint64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	mustOK(t, "a.docx", data)
	close(stop)
	<-done
	used := int64(peak.Load()) - int64(base.HeapAlloc)
	t.Logf("a %d byte docx of 40 MiB of XML: heap peak %d MiB over the base", len(data), used>>20)
	if used > 48<<20 {
		t.Errorf("the heap grew by %d MiB for a %d byte package", used>>20, len(data))
	}
}

// 附三.7: a hyperlink inside the workbook or document is written as an external relationship whose target starts with #; it goes nowhere
func TestAnInDocumentHyperlinkIsNotExternal(t *testing.T) {
	const rt = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink"
	rel := func(target string) string {
		return `<Relationship Id="rIdH" Type="` + rt + `" Target="` + target + `" TargetMode="External"/>`
	}
	mustOK(t, "a.xlsx", pkg{kind: "xlsx", rels: rel("#Sheet2!A1")}.bytes())
	mustOK(t, "a.docx", pkg{kind: "docx", rels: rel("#_Toc185402761")}.bytes())
	mustRefuse(t, "a.docx", pkg{kind: "docx", rels: rel("file:///c:/x.exe#frag")}.bytes(), VerdictActive)
	mustRefuse(t, "a.docx", pkg{kind: "docx", rels: rel(`\\srv\share\x#y`)}.bytes(), VerdictActive)
}
