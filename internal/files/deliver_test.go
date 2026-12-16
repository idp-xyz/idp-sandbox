package files

import (
	"bytes"
	"encoding/binary"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The attack table of delivered-files-design-v2.md section 6 for the Go half of B1 (CheckDelivery), written before the code.

func TestNormalFilesPassTheStructuralCheck(t *testing.T) {
	for _, k := range []string{"docx", "xlsx", "pptx"} {
		mustOK(t, "a."+k, pkg{kind: k}.bytes())
	}
	mustOK(t, "a.pdf", minimalPDF(""))
	mustOK(t, "a.txt", []byte("plain 文字\n\ttab\r\n"))
	mustOK(t, "a.md", []byte("# title\n\n<b>bold</b> html is not refused here\n"))
	mustOK(t, "a.csv", append([]byte("\xef\xbb\xbf"), []byte("a,b\n1,-5\n")...))
	mustOK(t, "A.PNG", pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil)))
	mustOK(t, "a.jpg", jpegCore())
	mustOK(t, "a.jpeg", jpegCore())
	// a type outside the list, and a macro-enabled name
	mustRefuse(t, "a.exe", []byte("MZ"), VerdictNotAllowed)
	mustRefuse(t, "a.docm", pkg{kind: "docx"}.bytes(), VerdictNotAllowed)
	mustRefuse(t, "a.svg", []byte("<svg/>"), VerdictNotAllowed)
}

// K18: zip bombs, within the limits of the actual bytes read (Z3).
func TestZipBombsAreRefusedWithinTheLimits(t *testing.T) {
	old := limits
	t.Cleanup(func() { limits = old })
	limits.part, limits.total = 1<<20, 3<<20
	big := func(n int) []byte { return bytes.Repeat([]byte("abcdefghijklmnop"), n/16) }
	// a part larger than the cap, stored so that the ratio is 1
	p := pkg{kind: "docx", extra: []zent{{name: "word/media/image1.png", data: append([]byte(pngSig), big(1<<20+64)...), store: true}}}
	r := mustRefuse(t, "a.docx", p.bytes(), "")
	if r.Verdict != VerdictTooLarge {
		t.Errorf("one part over the cap: %v", r)
	}
	// the sum over the cap, every part under it
	p = pkg{kind: "docx"}
	for i := 0; i < 5; i++ {
		p.extra = append(p.extra, zent{name: "word/media/image" + strconv.Itoa(i) + ".png", data: append([]byte(pngSig), big(900<<10)...), store: true})
	}
	if r := mustRefuse(t, "a.docx", p.bytes(), ""); r.Verdict != VerdictTooLarge {
		t.Errorf("the sum over the cap: %v", r)
	}
	// ratio: a megabyte of zeros deflates to about a kilobyte
	limits = old
	zeros := bytes.Repeat([]byte{0}, 8<<20)
	p = pkg{kind: "docx", extra: []zent{{name: "word/media/image1.png", data: append([]byte(pngSig), zeros...)}}}
	if r := mustRefuse(t, "a.docx", p.bytes(), ""); r.Verdict != VerdictTooLarge {
		t.Errorf("the ratio: %v", r)
	}
	// a header that lies about the size: what is read counts, not what is declared
	limits.part, limits.total = 1<<20, 3<<20
	lie := uint32(10)
	p = pkg{kind: "docx", extra: []zent{{name: "word/media/image1.png", data: append([]byte(pngSig), big(2<<20)...), usize: &lie, store: true}}}
	if r := mustRefuse(t, "a.docx", p.bytes(), ""); r.Verdict != VerdictTooLarge && r.Verdict != VerdictUnreadable {
		t.Errorf("a lying size: %v", r)
	}
	// too many entries
	limits = old
	var many []zent
	for i := 0; i < maxEntries+1; i++ {
		many = append(many, zent{name: "customXml/p" + strconv.Itoa(i) + ".xml", data: []byte("<a/>"), store: true})
	}
	if r := mustRefuse(t, "a.docx", pkg{kind: "docx", extra: many}.bytes(), ""); r.Verdict != VerdictTooLarge {
		t.Errorf("entries: %v", r)
	}
}

// K18: the anomalies of a zip (Z2). Every one of them is a way to make two readers see two files.
func TestZipAnomaliesAreRefused(t *testing.T) {
	base := pkg{kind: "docx"}.entries()
	cases := map[string][]byte{
		"data before the first header":              zipOf(base, zopt{prefix: []byte("junk")}),
		"a comment":                                 zipOf(base, zopt{comment: []byte("hi")}),
		"bytes after the end":                       zipOf(base, zopt{trailing: []byte("tail")}),
		"bytes before the directory":                zipOf(base, zopt{beforeCD: []byte("hidden")}),
		"a gap between entries":                     zipOf(append([]zent{func() zent { e := base[0]; e.gapAfter = []byte("xx"); return e }()}, base[1:]...), zopt{}),
		"a local name that is not the central name": zipOf(append([]zent{func() zent { e := base[0]; e.centName = "[Content_Types].xmL"; return e }()}, base[1:]...), zopt{}),
		"a duplicate name":                          zipOf(append(append([]zent{}, base...), zent{name: "WORD/document.xml", data: []byte("<a/>")}), zopt{}),
		"the encryption bit":                        zipOf(append([]zent{func() zent { e := base[0]; e.flags = 1; return e }()}, base[1:]...), zopt{}),
		"bzip2":                                     zipOf(append([]zent{func() zent { e := base[0]; e.method = 12; return e }()}, base[1:]...), zopt{}),
		"a symbolic link":                           zipOf(append(append([]zent{}, base...), zent{name: "word/link.xml", data: []byte("<a/>"), attr: 0xA1FF << 16, creator: 3}), zopt{}),
		"a path that climbs":                        zipOf(append(append([]zent{}, base...), zent{name: "word/../../x.xml", data: []byte("<a/>")}), zopt{}),
		"an absolute path":                          zipOf(append(append([]zent{}, base...), zent{name: "/word/x.xml", data: []byte("<a/>")}), zopt{}),
		"a backslash":                               zipOf(append(append([]zent{}, base...), zent{name: "word\\x.xml", data: []byte("<a/>")}), zopt{}),
		"a wrong CRC":                               zipOf(append([]zent{func() zent { e := base[0]; c := uint32(12345); e.crc = &c; return e }()}, base[1:]...), zopt{}),
		"overlapping entries":                       zipOf(append([]zent{base[0], func() zent { e := base[1]; o := uint32(0); e.offset = &o; return e }()}, base[2:]...), zopt{}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			r := mustRefuse(t, "a.docx", data, "")
			if r.Verdict != VerdictUnreadable && r.Verdict != VerdictActive && r.Verdict != VerdictNotAllowed && r.Verdict != VerdictEncrypted {
				t.Errorf("%v", r)
			}
		})
	}
	// the untouched skeleton is fine, and go's own zip writer makes one that passes
	mustOK(t, "a.docx", zipOf(base, zopt{}))
}

// K18: XML that can reach out, or be a bomb (Z5), seen by the structural scan.
func TestXmlHazardsAreRefusedByTheStructuralCheck(t *testing.T) {
	deep := strings.Repeat("<a>", 300) + strings.Repeat("</a>", 300)
	for name, body := range map[string]string{
		"a doctype":                  `<!DOCTYPE w [<!ENTITY x SYSTEM "file:///etc/passwd">]><w:document xmlns:w="urn:x">&x;</w:document>`,
		"a doctype without entities": `<!DOCTYPE w><w:document xmlns:w="urn:x"/>`,
		"an internal entity":         `<!DOCTYPE lolz [<!ENTITY a "aaaa"><!ENTITY b "&a;&a;&a;&a;">]><w:document xmlns:w="urn:x">&b;</w:document>`,
		"a processing instruction":   `<?xml-stylesheet href="x.xsl"?><w:document xmlns:w="urn:x"/>`,
		"a document nested too deep": `<w:document xmlns:w="urn:x">` + deep + `</w:document>`,
		"not well formed":            `<w:document xmlns:w="urn:x"><w:p></w:document>`,
	} {
		t.Run(name, func(t *testing.T) {
			r := mustRefuse(t, "a.docx", pkg{kind: "docx", body: body}.bytes(), VerdictUnreadable)
			if !strings.HasPrefix(r.Detail, "xml.") {
				t.Errorf("detail %q", r.Detail)
			}
		})
	}
	// an encoding other than UTF-8 or UTF-16
	p := pkg{kind: "docx"}
	es := p.entries()
	es[2].data = []byte(`<?xml version="1.0" encoding="ISO-8859-1"?><w:document xmlns:w="urn:x"/>`)
	mustRefuse(t, "a.docx", zipOf(es, zopt{}), VerdictUnreadable)
	// UTF-16 with its byte order mark is accepted
	u16 := []byte{0xff, 0xfe}
	for _, c := range `<?xml version="1.0" encoding="UTF-16"?><w:document xmlns:w="urn:x"/>` {
		u16 = append(u16, byte(c), 0)
	}
	es[2].data = u16
	mustOK(t, "a.docx", zipOf(es, zopt{}))
}

// K19: files that are two files (PDF+ZIP, PNG+ZIP, JPEG tail, a header that is not at byte 0).
func TestPolyglotsAreRefused(t *testing.T) {
	z := pkg{kind: "docx"}.bytes()
	mustRefuse(t, "a.pdf", append(minimalPDF(""), z...), "")
	mustRefuse(t, "a.pdf", append([]byte("junk"), minimalPDF("")...), "")
	mustRefuse(t, "a.png", append(pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil)), z...), "")
	mustRefuse(t, "a.jpg", append(jpegCore(), z...), "")
	mustRefuse(t, "a.docx", append([]byte("%PDF-1.4\n"), z...), "")
	mustRefuse(t, "a.docx", minimalPDF(""), VerdictNotAllowed)
	mustOK(t, "a.txt", minimalPDF("")) // text is not sniffed by its first bytes (v2 appendix 3, 7): it is text, and is delivered as text
	mustRefuse(t, "a.md", z, "")
	mustRefuse(t, "a.csv", pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil)), "")
	mustRefuse(t, "a.png", jpegCore(), "")
	mustRefuse(t, "a.pdf", z, "")
	// only newlines may follow the last %%EOF
	mustOK(t, "a.pdf", append(minimalPDF(""), "\n\r\n"...))
}

// K20: encrypted files, an OOXML package in its CFB wrapper and a PDF with /Encrypt (the empty password included).
func TestEncryptedFilesAreRefused(t *testing.T) {
	cfb := append([]byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}, make([]byte, 600)...)
	for _, n := range []string{"a.docx", "a.xlsx", "a.pptx"} {
		mustRefuse(t, n, cfb, VerdictEncrypted)
	}
	mustRefuse(t, "a.pdf", minimalPDF("/Encrypt 9 0 R "), VerdictEncrypted)
}

// K23: a renamed or macro-enabled package is refused by its main part's content type, not by its name.
func TestRenamedAndMacroEnabledPackagesAreRefused(t *testing.T) {
	for name, p := range map[string]pkg{
		"docm": {kind: "docx", main: "application/vnd.ms-word.document.macroEnabled.main+xml"},
		"dotx": {kind: "docx", main: "application/vnd.openxmlformats-officedocument.wordprocessingml.template.main+xml"},
		"dotm": {kind: "docx", main: "application/vnd.ms-word.template.macroEnabledTemplate.main+xml"},
		"xlsm": {kind: "xlsx", main: "application/vnd.ms-excel.sheet.macroEnabled.main+xml"},
		"xlsb": {kind: "xlsx", main: "application/vnd.ms-excel.sheet.binary.macroEnabled.main"},
		"xltx": {kind: "xlsx", main: "application/vnd.openxmlformats-officedocument.spreadsheetml.template.main+xml"},
		"pptm": {kind: "pptx", main: "application/vnd.ms-powerpoint.presentation.macroEnabled.main+xml"},
		"ppsx": {kind: "pptx", main: "application/vnd.openxmlformats-officedocument.presentationml.slideshow.main+xml"},
		"potx": {kind: "pptx", main: "application/vnd.openxmlformats-officedocument.presentationml.template.main+xml"},
	} {
		ext := map[string]string{"docx": ".docx", "xlsx": ".xlsx", "pptx": ".pptx"}[p.kind]
		t.Run(name, func(t *testing.T) { mustRefuse(t, "renamed"+ext, p.bytes(), VerdictNotAllowed) })
	}
	// an xlsx package named .docx
	mustRefuse(t, "a.docx", pkg{kind: "xlsx"}.bytes(), VerdictNotAllowed)
	mustRefuse(t, "a.xlsx", pkg{kind: "pptx"}.bytes(), VerdictNotAllowed)
	for _, n := range []string{"a.docm", "a.xlsm", "a.pptm", "a.xlsb", "a.ppsx", "a.dotx", "a.xltx", "a.potx", "a.potm"} {
		mustRefuse(t, n, pkg{kind: "docx"}.bytes(), VerdictNotAllowed)
	}
	// a package without content types or relationships is not a package
	mustRefuse(t, "a.docx", zipOf([]zent{{name: "word/document.xml", data: []byte("<a/>")}}, zopt{}), VerdictUnreadable)
}

// K29: UTF-16 and control characters (T2).
func TestUtf16TextIsRefused(t *testing.T) {
	u16 := func(bom []byte, s string, le bool) []byte {
		out := append([]byte(nil), bom...)
		for _, c := range s {
			if le {
				out = append(out, byte(c), 0)
			} else {
				out = append(out, 0, byte(c))
			}
		}
		return out
	}
	for _, n := range []string{"a.txt", "a.md", "a.csv"} {
		mustRefuse(t, n, u16([]byte{0xff, 0xfe}, "a,b\n1,2\n", true), VerdictUnreadable)
		mustRefuse(t, n, u16([]byte{0xfe, 0xff}, "a,b\n1,2\n", false), VerdictUnreadable)
		mustRefuse(t, n, u16(nil, "a,b\n1,2\n", true), VerdictUnreadable)
		mustRefuse(t, n, u16(nil, "a,b\n1,2\n", false), VerdictUnreadable)
		mustRefuse(t, n, []byte("a\x00b"), VerdictUnreadable)
		mustRefuse(t, n, []byte("a\x01b"), VerdictUnreadable)
		mustRefuse(t, n, []byte("a\x1bb"), VerdictUnreadable)
		mustRefuse(t, n, []byte("a\xc2\x85b"), VerdictUnreadable) // U+0085, a C1 control
		mustRefuse(t, n, []byte("a\xffb"), VerdictUnreadable)     // not UTF-8
		mustOK(t, n, []byte("\xef\xbb\xbfa\tb\r\nc\n"))
	}
}

// K21 (Go half): one revision, and only a linearized file that meets all four conditions of ISO 32000-1 Annex F.
func TestAnIncrementalUpdateIsRefusedAndARealLinearizedFileIsNot(t *testing.T) {
	mustOK(t, "a.pdf", minimalPDF(""))
	mustRefuse(t, "a.pdf", incrementalPDF(), VerdictUnreadable)
	mustOK(t, "lin.pdf", linearizedPDF(linBreak{}))
	for name, br := range map[string]linBreak{
		"/L is not the file length":                     {wrongL: true},
		"a third xref section":                          {thirdXref: true},
		"/Prev points elsewhere":                        {wrongPrev: true},
		"a third %%EOF":                                 {thirdEOF: true},
		"overlapping sections":                          {overlap: true},
		"the last startxref points at the main section": {lastStartxref: true},
	} {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "lin.pdf", linearizedPDF(br), VerdictUnreadable) })
	}
	// a PDF that only says it is linearized
	fake := bytes.Replace(incrementalPDF(), []byte("1 0 obj"), []byte("1 0 obj\n<< /Linearized 1 /L 1 >>\nendobj\n9 0 obj"), 1)
	mustRefuse(t, "a.pdf", fake, VerdictUnreadable)
}

// K28 (Go half): parts of an OOXML package are sniffed by their bytes; a media type that is not PNG or JPEG is refused.
func TestOoxmlMediaIsSniffed(t *testing.T) {
	png := pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil))
	ok := pkg{kind: "docx", extra: []zent{{name: "word/media/image1.png", data: png}, {name: "word/media/image2.jpeg", data: jpegCore()},
		{name: "docProps/thumbnail.jpeg", data: jpegCore()}, {name: "word/fonts/font1.odttf", data: []byte("fontbytes")},
		{name: "word/printerSettings/printerSettings1.bin", data: []byte("ps")}}, ctXML: printerType + `<Default Extension="odttf" ContentType="application/vnd.openxmlformats-officedocument.obfuscatedFont"/>`}
	mustOK(t, "a.docx", ok.bytes())
	emf := append([]byte{1, 0, 0, 0, 0x6c, 0, 0, 0}, make([]byte, 80)...)
	for name, part := range map[string]zent{
		"an EMF called .png":             {name: "word/media/image1.png", data: emf},
		"a GIF":                          {name: "word/media/image1.gif", data: []byte("GIF89a\x01\x00\x01\x00")},
		"a GIF called .png":              {name: "word/media/image1.png", data: []byte("GIF89a\x01\x00\x01\x00")},
		"a WMF":                          {name: "word/media/image1.wmf", data: []byte{0xd7, 0xcd, 0xc6, 0x9a, 0, 0}},
		"a JPEG called .png":             {name: "word/media/image1.png", data: jpegCore()},
		"a TIFF":                         {name: "word/media/image1.tiff", data: []byte("II*\x00")},
		"a video":                        {name: "word/media/media1.mp4", data: []byte("\x00\x00\x00\x18ftypmp42")},
		"an unknown binary part":         {name: "word/something.dat", data: []byte("x")},
		"a printer settings over 64 KiB": {name: "word/printerSettings/printerSettings1.bin", data: make([]byte, 70<<10)},
		"a png with a different type in the name": {name: "word/media/image1.jpeg", data: png},
	} {
		t.Run(name, func(t *testing.T) {
			p := pkg{kind: "docx", extra: []zent{part}, ctXML: printerType}
			r := mustRefuse(t, "a.docx", p.bytes(), "")
			if r.Verdict != VerdictActive && r.Verdict != VerdictNotAllowed {
				t.Errorf("%v", r)
			}
		})
	}
}

// K26 (Go half): the parts and the relationships that run something or reach out when the file is opened (O1-O4).
func TestPartsAndRelationshipsThatCallOutAreRefused(t *testing.T) {
	rel := func(typ, target string, external bool) string {
		m := ""
		if external {
			m = ` TargetMode="External"`
		}
		return `<Relationship Id="rIdX" Type="` + typ + `" Target="` + target + `"` + m + `/>`
	}
	const rt = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
	parts := map[string]pkg{
		"vbaProject":                          {kind: "docx", extra: []zent{{name: "word/vbaProject.bin", data: []byte("x")}}},
		"vbaData":                             {kind: "docx", extra: []zent{{name: "word/vbaData.xml", data: []byte("<a/>")}}},
		"customUI":                            {kind: "docx", extra: []zent{{name: "customUI/customUI.xml", data: []byte("<a/>")}}},
		"keyMap":                              {kind: "docx", extra: []zent{{name: "word/keyMapCustomizations.xml", data: []byte("<a/>")}}},
		"toolbars":                            {kind: "docx", extra: []zent{{name: "word/attachedToolbars.bin", data: []byte("<a/>")}}},
		"macrosheet":                          {kind: "xlsx", extra: []zent{{name: "xl/macrosheets/sheet1.xml", data: []byte("<a/>")}}},
		"dialogsheet":                         {kind: "xlsx", extra: []zent{{name: "xl/dialogsheets/sheet1.xml", data: []byte("<a/>")}}},
		"an embedded OLE object":              {kind: "docx", extra: []zent{{name: "word/embeddings/oleObject1.bin", data: []byte("x")}}},
		"an embedded package":                 {kind: "docx", extra: []zent{{name: "word/embeddings/Microsoft_Excel_Sheet1.xlsx", data: pkg{kind: "xlsx"}.bytes()}}},
		"an activeX control":                  {kind: "docx", extra: []zent{{name: "word/activeX/activeX1.xml", data: []byte("<a/>")}, {name: "word/activeX/activeX1.bin", data: []byte("x")}}},
		"web extensions":                      {kind: "xlsx", extra: []zent{{name: "xl/webextensions/webextension1.xml", data: []byte("<a/>")}}},
		"external links":                      {kind: "xlsx", extra: []zent{{name: "xl/externalLinks/externalLink1.xml", data: []byte("<a/>")}}},
		"connections":                         {kind: "xlsx", extra: []zent{{name: "xl/connections.xml", data: []byte("<a/>")}}},
		"query tables":                        {kind: "xlsx", extra: []zent{{name: "xl/queryTables/queryTable1.xml", data: []byte("<a/>")}}},
		"the data model":                      {kind: "xlsx", extra: []zent{{name: "xl/model/item.data", data: []byte("x")}}},
		"a data mashup":                       {kind: "xlsx", extra: []zent{{name: "customXml/item1.xml", data: []byte(`<DataMashup xmlns="http://schemas.microsoft.com/DataMashup">AAA</DataMashup>`)}}},
		"a mail merge":                        {kind: "docx", extra: []zent{{name: "word/settings.xml", data: []byte(`<w:settings xmlns:w="urn:w"><w:mailMerge/></w:settings>`)}}},
		"an attached template":                {kind: "docx", extra: []zent{{name: "word/settings.xml", data: []byte(`<w:settings xmlns:w="urn:w"><w:attachedTemplate r:id="r1" xmlns:r="urn:r"/></w:settings>`)}}},
		"a frameset":                          {kind: "docx", extra: []zent{{name: "word/webSettings.xml", data: []byte(`<w:webSettings xmlns:w="urn:w"><w:frameset/></w:webSettings>`)}}},
		"a remote template":                   {kind: "docx", rels: rel(rt+"attachedTemplate", "https://evil.example/t.dotm", true)},
		"a linked image":                      {kind: "docx", rels: rel(rt+"image", "https://evil.example/i.png", true)},
		"a file hyperlink":                    {kind: "docx", rels: rel(rt+"hyperlink", "file:///c:/x.exe", true)},
		"a javascript hyperlink":              {kind: "docx", rels: rel(rt+"hyperlink", "javascript:alert(1)", true)},
		"a UNC target":                        {kind: "docx", rels: rel(rt+"image", `\\srv\share\i.png`, false)},
		"an absolute URI not marked external": {kind: "docx", rels: rel(rt+"image", "http://evil.example/i.png", false)},
		"an oleObject relationship":           {kind: "docx", rels: rel(rt+"oleObject", "embeddings/o.bin", false)},
		"an altChunk relationship":            {kind: "docx", rels: rel(rt+"aFChunk", "chunk.html", false)},
		"a subDocument":                       {kind: "docx", rels: rel(rt+"subDocument", "sub.docx", false)},
		"a macro-enabled content type":        {kind: "docx", ctXML: `<Override PartName="/word/vbaProject.bin" ContentType="application/vnd.ms-office.vbaProject"/>`, extra: []zent{{name: "word/vbaProject.bin", data: []byte("x")}}},
	}
	for name, p := range parts {
		t.Run(name, func(t *testing.T) {
			r := mustRefuse(t, "a."+p.kind, p.bytes(), "")
			if r.Verdict != VerdictActive {
				t.Errorf("%v", r)
			}

		})
	}
	// what is fine: an external hyperlink to http, https or mailto, and an internal relationship
	mustOK(t, "a.docx", pkg{kind: "docx", rels: rel(rt+"hyperlink", "https://example.com/a?b=1&amp;c=2", true) + rel(rt+"hyperlink", "mailto:a@b.cn", true) + rel(rt+"hyperlink", "HTTP://EXAMPLE.COM", true) +
		rel(rt+"styles", "styles.xml", false)}.bytes())
	// the chart's own embedded workbook is the one exception of O2
	chart := pkg{kind: "docx", extra: []zent{
		{name: "word/charts/chart1.xml", data: []byte(`<c:chartSpace xmlns:c="urn:c"/>`)},
		{name: "word/charts/_rels/chart1.xml.rels", data: []byte(xmlDecl + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="` + rt + `package" Target="../embeddings/Microsoft_Excel_Sheet1.xlsx"/></Relationships>`)},
		{name: "word/embeddings/Microsoft_Excel_Sheet1.xlsx", data: pkg{kind: "xlsx"}.bytes()}}}
	mustOK(t, "a.docx", chart.bytes())
	// and the embedded workbook is checked as a file of its own
	bad := chart
	bad.extra = append([]zent(nil), chart.extra...)
	bad.extra[2].data = pkg{kind: "xlsx", extra: []zent{{name: "xl/vbaProject.bin", data: []byte("x")}}}.bytes()
	mustRefuse(t, "a.docx", bad.bytes(), VerdictActive)
}

// K37 (Go half): PNG metadata is taken out before anything is hashed, and what is left is the same bytes again when it is checked again.
func TestPngMetadataIsStrippedAndAnythingOddIsRefused(t *testing.T) {
	text := pngChunk("tEXt", []byte("Comment\x00J2BLOCK secret"))
	bomb := pngChunk("zTXt", append([]byte("k\x00\x00"), bytes.Repeat([]byte{0x78}, 100)...))
	in := pngOf(ihdr(2, 2), pngChunk("gAMA", []byte{0, 1, 0, 0}), text, pngChunk("eXIf", []byte("Exif\x00\x00")), pngChunk("iTXt", []byte("k\x00\x00\x00\x00\x00hello")), bomb,
		pngChunk("tIME", make([]byte, 7)), pngChunk("iCCP", []byte("p\x00\x00xx")), pngChunk("prVt", []byte("private")), idat(), pngChunk("IEND", nil))
	out := mustOK(t, "a.png", in)
	if got := strings.Join(chunkTypes(out), " "); got != "IHDR gAMA IDAT IEND" {
		t.Errorf("chunks %q", got)
	}
	if bytes.Contains(out, []byte("J2BLOCK")) {
		t.Error("metadata survived")
	}
	if again := mustOK(t, "a.png", out); !bytes.Equal(again, out) {
		t.Error("stripping is not idempotent")
	}
	for _, k := range []string{"PLTE", "tRNS", "cHRM", "sRGB", "pHYs", "sBIT", "bKGD"} {
		o := mustOK(t, "a.png", pngOf(ihdr(2, 2), pngChunk(k, []byte{1, 2, 3}), idat(), pngChunk("IEND", nil)))
		if !strings.Contains(strings.Join(chunkTypes(o), " "), k) {
			t.Errorf("%s was dropped", k)
		}
	}
	bad := pngOf(ihdr(2, 2), idat(), pngChunk("IEND", nil))
	badCRC := append([]byte(nil), bad...)
	badCRC[len(badCRC)-20] ^= 0xff
	for name, data := range map[string][]byte{
		"a bad CRC":         badCRC,
		"data after IEND":   append(append([]byte(nil), bad...), 1),
		"no IEND":           pngOf(ihdr(2, 2), idat()),
		"IHDR not first":    pngOf(idat(), ihdr(2, 2), pngChunk("IEND", nil)),
		"an APNG":           pngOf(ihdr(2, 2), pngChunk("acTL", make([]byte, 8)), idat(), pngChunk("IEND", nil)),
		"too many pixels":   pngOf(ihdr(8000, 8000), idat(), pngChunk("IEND", nil)),
		"a truncated chunk": bad[:len(bad)-14],
		"no image data":     pngOf(ihdr(2, 2), pngChunk("IEND", nil)),
		"a zero size":       pngOf(ihdr(0, 2), idat(), pngChunk("IEND", nil)),
	} {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "a.png", data, VerdictUnreadable) })
	}
}

// K37 (Go half): JPEG segments that carry metadata are taken out.
func TestJpegMetadataIsStrippedAndAnythingOddIsRefused(t *testing.T) {
	exif := seg(0xe1, append([]byte("Exif\x00\x00"), []byte("J2BLOCK in EXIF")...))
	xmp := seg(0xe1, []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta>J2BLOCK</x:xmpmeta>"))
	icc := seg(0xe2, []byte("ICC_PROFILE\x00\x01\x01abc"))
	iptc := seg(0xed, []byte("Photoshop 3.0\x008BIM\x04\x04J2BLOCK"))
	com := seg(0xfe, []byte("J2BLOCK comment"))
	app5 := seg(0xe5, []byte("other"))
	adobe := seg(0xee, []byte("Adobe\x00\x64\x00\x00\x00\x00\x01"))
	in := jpegOf(jfif(true), exif, xmp, icc, iptc, com, app5, adobe, seg(0xdb, append([]byte{0}, bytes.Repeat([]byte{1}, 64)...)), sof(8, 8), jpegScan)
	out := mustOK(t, "a.jpg", in)
	if bytes.Contains(out, []byte("J2BLOCK")) || bytes.Contains(out, []byte("Exif")) {
		t.Error("metadata survived")
	}
	for _, m := range segTypes(out) {
		switch m {
		case 0xe1, 0xe2, 0xed, 0xfe, 0xe5:
			t.Errorf("segment %#x survived", m)
		}
	}
	if !bytes.Contains(out, []byte("Adobe")) || !bytes.Contains(out, []byte("JFIF")) {
		t.Error("JFIF or Adobe was dropped")
	}
	if bytes.Contains(out, []byte{1, 2, 3, 4, 5, 6}) {
		t.Error("the JFIF thumbnail survived")
	}
	if again := mustOK(t, "a.jpg", out); !bytes.Equal(again, out) {
		t.Error("stripping is not idempotent")
	}
	good := jpegCore()
	for name, data := range map[string][]byte{
		"data after EOI":      append(append([]byte(nil), good...), 'x'),
		"no EOI":              good[:len(good)-2],
		"too many pixels":     jpegOf(sof(30000, 30000), jpegScan),
		"no SOI":              good[2:],
		"a truncated segment": good[:12],
	} {
		t.Run(name, func(t *testing.T) { mustRefuse(t, "a.jpg", data, VerdictUnreadable) })
	}
}

// K12: a detail is a word of the closed vocabulary, never text of the file.
func TestGoRefusalDetailsAreFromTheClosedList(t *testing.T) {
	src, err := os.ReadFile("deliver.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "deliver.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, d := range GoDetails {
		known[d] = true
	}
	n := 0
	ast.Inspect(f, func(x ast.Node) bool {
		c, ok := x.(*ast.CallExpr)
		if !ok {
			return true
		}
		id, ok := c.Fun.(*ast.Ident)
		if !ok || id.Name != "ref" || len(c.Args) != 2 {
			return true
		}
		n++
		return true
	})
	// every string of the file that has the shape of a detail (the tables that name one included) must be in the list
	ast.Inspect(f, func(x ast.Node) bool {
		lit, ok := x.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, _ := strconv.Unquote(lit.Value)
		if detailShape.MatchString(s) && !known[s] {
			t.Errorf("%v: detail %q is not in GoDetails", fset.Position(lit.Pos()), s)
		}
		return true
	})
	for _, d := range GoDetails {
		if !strings.Contains(string(src), `"`+d+`"`) || strings.Count(string(src), `"`+d+`"`) < 2 {
			t.Errorf("detail %q is in GoDetails but nothing refuses with it", d)
		}
	}
	if n < 30 {
		t.Errorf("only %d refusals found in deliver.go", n)
	}
	for _, d := range GoDetails {
		if d == "" || strings.ContainsAny(d, " \n\x00") || len(d) > 40 {
			t.Errorf("detail %q is not a word", d)
		}
	}
}

var _ = binary.BigEndian

var detailShape = regexp.MustCompile(`^(type|zip|xml|ooxml|pdf|png|jpeg|text)\.[a-z_.0-9]+$`)

const printerType = `<Override PartName="/word/printerSettings/printerSettings1.bin" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.printerSettings"/>`
