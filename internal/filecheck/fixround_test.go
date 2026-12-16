package filecheck

// The fix round after the code review (delivered-files-design-v2.md 附二, 附三). Every bypass and every false refusal has its test here (or in
// the file of its family), written before the fix and seen red.

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"idp-sandbox/internal/files"
)

const (
	ctDocMain = "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"
	ctXlMain  = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"
	ctPpMain  = "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"
	ctSheet   = "application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"
)

// pkgx is a package whose main part and content types are as the test says (a part is told what it is by its content type, not by its path).
func pkgx(mainPart, mainCT string, overrides [][2]string, defaults string, parts ...kv) []byte {
	var o strings.Builder
	o.WriteString(`<Override PartName="/` + mainPart + `" ContentType="` + mainCT + `"/>`)
	for _, x := range overrides {
		o.WriteString(`<Override PartName="/` + x[0] + `" ContentType="` + x[1] + `"/>`)
	}
	ct := xmlH + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>` + defaults + o.String() + `</Types>`
	all := []kv{{"[Content_Types].xml", ct}, {"_rels/.rels", rels(rel("rId1", "officeDocument", mainPart, false))}}
	return zipOf(append(all, parts...)...)
}

const nsXlPlain = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" ` + nsR

func wbXML() string {
	return xmlH + `<workbook ` + nsXlPlain + `><sheets><sheet name="S" sheetId="1" r:id="rId1"/></sheets></workbook>`
}

func ddeBody() string {
	return `<w:p>` + fieldRuns("instrText", ` DDEAUTO c:\\windows\\system32\\cmd.exe "/k calc" `) + `</w:p>`
}

func docPart(body string) string {
	return xmlH + `<w:document ` + nsDoc + `><w:body>` + body + `</w:body></w:document>`
}

func wsWith(f string) string {
	return xmlH + `<worksheet ` + nsXlPlain + `><sheetData><row r="1"><c r="A1" t="str"><f>` + xesc(f) + `</f><v>a</v></c></row></sheetData></worksheet>`
}

// 附三.1: a part is what its content type says it is. Nothing may skip a check because of the path or the extension it was stored under.
func TestPartsAreDispatchedByContentTypeNotPath(t *testing.T) {
	t.Run("a document whose main part is in docProps", func(t *testing.T) {
		refused(t, "docx", pkgx("docProps/document.xml", ctDocMain, nil, "", kv{"docProps/document.xml", docPart(ddeBody())}), "active_content", "docx.field.DDEAUTO")
	})
	t.Run("a document whose main part is outside word", func(t *testing.T) {
		refused(t, "docx", pkgx("doc/document.xml", ctDocMain, nil, "", kv{"doc/document.xml", docPart(ddeBody())}), "active_content", "docx.field.DDEAUTO")
	})
	t.Run("a header stored under another directory", func(t *testing.T) {
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{"misc/h1.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.header+xml"}}, "",
			kv{"word/document.xml", docPart(para(run1("x")))}, kv{"misc/h1.xml", xmlH + `<w:hdr ` + nsDoc + `>` + ddeBody() + `</w:hdr>`})
		refused(t, "docx", d, "active_content", "docx.field.DDEAUTO")
	})
	t.Run("the control: the same field in word/document.xml", func(t *testing.T) {
		refused(t, "docx", pkgx("word/document.xml", ctDocMain, nil, "", kv{"word/document.xml", docPart(ddeBody())}), "active_content", "docx.field.DDEAUTO")
	})
	sheetPkg := func(path string) []byte {
		return pkgx("xl/workbook.xml", ctXlMain, [][2]string{{path, ctSheet}}, "",
			kv{"xl/workbook.xml", wbXML()}, kv{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "/"+path, false))}, kv{path, wsWith(`_xlfn.WEBSERVICE("http://evil.example/x")`)})
	}
	for _, p := range []string{"xl/printerSettings/sheet1.bin", "docProps/sheet1.xml", "xl/worksheets/sheet1.xml", "other/dir/s.dat"} {
		p := p
		t.Run("a worksheet stored as "+p, func(t *testing.T) { refused(t, "xlsx", sheetPkg(p), "active_content", "xlsx.function.denied") })
	}
	t.Run("a worksheet of another family under docProps", func(t *testing.T) {
		okFull(t, "xlsx", pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"docProps/s.xml", ctSheet}}, "",
			kv{"xl/workbook.xml", wbXML()}, kv{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "/docProps/s.xml", false))}, kv{"docProps/s.xml", wsWith(`SUM(1,2)`)}))
	})
	t.Run("a workbook that is not xl/workbook.xml still has its defined names read", func(t *testing.T) {
		wb := xmlH + `<workbook ` + nsXlPlain + `><sheets><sheet name="S" sheetId="1" r:id="rId1"/></sheets><definedNames><definedName name="_xlnm.Auto_Open">S!$A$1</definedName></definedNames></workbook>`
		refused(t, "xlsx", pkgx("xl/book1.xml", ctXlMain, nil, "", kv{"xl/book1.xml", wb}), "active_content", "xlsx.autoopen")
	})
	t.Run("a spreadsheet part inside a document is read as one", func(t *testing.T) {
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{"word/embedded/s.xml", ctSheet}}, "", kv{"word/document.xml", docPart(para(run1("x")))}, kv{"word/embedded/s.xml", wsWith(`WEBSERVICE("http://x")`)})
		refused(t, "docx", d, "active_content", "xlsx.function.denied")
	})
	svg := xmlH + `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><script>alert(1)</script><image xlink:href="https://evil.example/p.png"/></svg>`
	blip := `<w:r><w:drawing><wp:inline xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"><wp:docPr id="1" name="Graphic 1"/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic><pic:blipFill><a:blip r:embed="rId2"><a:extLst><a:ext uri="{96DAC541-7B7A-43D3-8B79-37D633B846F1}"><asvg:svgBlip r:embed="rId3"/></a:ext></a:extLst></a:blip></pic:blipFill></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>`
	pngB := png()
	svgPkg := func(svgPart, ctSvg string) []byte {
		return pkgx("word/document.xml", ctDocMain, [][2]string{{svgPart, ctSvg}}, `<Default Extension="png" ContentType="image/png"/>`,
			kv{"word/document.xml", docPart(para(blip))}, kv{"word/_rels/document.xml.rels", rels(rel("rId2", "image", "media/image1.png", false), rel("rId3", "image", strings.TrimPrefix(svgPart, "word/"), false))},
			kv{"word/media/image1.png", string(pngB)}, kv{svgPart, svg})
	}
	t.Run("an SVG stored as image2.xml is checked as an SVG", func(t *testing.T) {
		refused(t, "docx", svgPkg("word/media/image2.xml", "image/svg+xml"), "active_content", "svg.")
	})
	t.Run("an SVG whose content type says XML is still an SVG", func(t *testing.T) {
		refused(t, "docx", svgPkg("word/media/image2.xml", "application/xml"), "active_content", "svg.")
	})
}

// 附三.6: the limit of one PDF stream is the one pypdf reads (pypdf.Configuration), not the deprecated constants.
func TestAPdfStreamOfFortyMiBIsTooLarge(t *testing.T) {
	big := string(zl(make([]byte, 40<<20)))
	content := "<< /Filter /FlateDecode /Length " + fmt.Sprint(len(big)) + " >>\nstream\n" + big + "\nendstream"
	d := pdfSimple(pdfOpt{extra: map[int]string{4: content}})
	refused(t, "pdf", d, "too_large", "pdf.")
}

func zTXtPNG(inflated int) []byte {
	var z bytes.Buffer
	w := zlib.NewWriter(&z)
	_, _ = w.Write(bytes.Repeat([]byte("a"), inflated))
	_ = w.Close()
	return png(pngChunk("zTXt", append([]byte("Comment\x00\x00"), z.Bytes()...)))
}

// 附三.8: the budget for inflating the text metadata of the images is the file's, not each image's.
func TestTheInflateBudgetOfImageMetadataIsPerFile(t *testing.T) {
	var parts []kv
	for i := 0; i < 10; i++ {
		parts = append(parts, kv{fmt.Sprintf("word/media/image%d.png", i), string(zTXtPNG(900 << 10))})
	}
	d := pkgx("word/document.xml", ctDocMain, nil, `<Default Extension="png" ContentType="image/png"/>`, append([]kv{{"word/document.xml", docPart(para(run1("x")))}}, parts...)...)
	refused(t, "docx", d, "too_large", "image.total")
	// the same images within the budget are fine
	d = pkgx("word/document.xml", ctDocMain, nil, `<Default Extension="png" ContentType="image/png"/>`, append([]kv{{"word/document.xml", docPart(para(run1("x")))}}, parts[:3]...)...)
	okFull(t, "docx", d)
}

// 附三.7: files that real producers write must not be refused.
func TestOrdinaryFilesAreNotRefused(t *testing.T) {
	t.Run("a hyperlink inside the workbook", func(t *testing.T) {
		o := xo{tail: `<hyperlinks><hyperlink ref="A1" r:id="rId1" display="to sheet two"/><hyperlink ref="A2" location="Sheet2!A1" display="in place"/></hyperlinks>`,
			rels: []string{rel("rId1", "hyperlink", "#Sheet2!A1", true)}}
		okFull(t, "xlsx", xlsx(`<row r="1"><c r="A1" t="inlineStr"><is><t>go</t></is></c></row>`, o))
	})
	t.Run("a hyperlink to a bookmark in a document", func(t *testing.T) {
		okFull(t, "docx", docx(para(`<w:hyperlink r:id="rId9"><w:r><w:t>see</w:t></w:r></w:hyperlink>`), []string{rel("rId9", "hyperlink", "#_Toc185402761", true)}))
	})
	t.Run("a relative file hyperlink is still refused", func(t *testing.T) {
		refused(t, "docx", docx(para(run1("x")), []string{rel("rId9", "hyperlink", "other.docx", true)}), "active_content", "ooxml.rel.external")
	})
	t.Run("a SharePoint processing instruction in a custom part", func(t *testing.T) {
		d := docx(para(run1("hello")), nil, kv{"customXml/item1.xml", xmlH + `<?mso-contentType?><FormTemplates xmlns="http://schemas.microsoft.com/sharepoint/v3/contenttype/forms"><Display>DocumentLibraryForm</Display></FormTemplates>`})
		okFull(t, "docx", d)
		d = docx(para(run1("hello")), nil, kv{"customXml/item1.xml", xmlH + `<?mso-application progid="Word.Document"?><a/>`})
		okFull(t, "docx", d)
		d = docx(para(run1("hello")), nil, kv{"customXml/item1.xml", xmlH + `<?xml-stylesheet href="x.xsl"?><a/>`})
		refused(t, "docx", d, "unreadable", "xml.pi")
	})
	t.Run("an embedded font", func(t *testing.T) {
		okFull(t, "docx", docx(para(run1("hello")), nil, kv{"word/fonts/font1.ttf", "\x00\x01\x00\x00" + strings.Repeat("f", 200)}, kv{"word/fonts/font2.otf", "OTTO" + strings.Repeat("f", 200)}))
	})
	t.Run("a thumbnail with NUL padding", func(t *testing.T) {
		j := append(jpeg(jseg(0xe0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))), make([]byte, 16)...)
		okFull(t, "docx", docx(para(run1("hello")), nil, kv{"docProps/thumbnail.jpeg", string(j)}))
		p := append(png(), make([]byte, 7)...)
		okFull(t, "docx", docx(para(run1("hello")), nil, kv{"word/media/image1.png", string(p)}))
		// anything but NUL after the end is still a trailer
		bad := append(png(), 'x')
		refused(t, "docx", docx(para(run1("hello")), nil, kv{"word/media/image1.png", string(bad)}), "unreadable", "png.trailing")
	})
	t.Run("a text file with a form feed", func(t *testing.T) {
		o := okFull(t, "txt", []byte("page one\fpage two\n"))
		if !o.has("page one") {
			t.Errorf("%q", o.segs())
		}
		refused(t, "txt", []byte("a\x01b"), "unreadable", "text.control")
		refused(t, "md", []byte("a\x1bb"), "unreadable", "text.control")
		refused(t, "csv", []byte("a,\u0085b\n"), "unreadable", "text.control")
	})
	t.Run("a text file that begins like another type", func(t *testing.T) {
		okFull(t, "txt", []byte("MZ is how some programs begin\n"))
		okFull(t, "md", []byte("GIF8 is a format\n"))
	})
	for _, c := range []struct{ name, act string }{{"noaction", "ppaction://noaction"}, {"hlinkshowjump", "ppaction://hlinkshowjump?jump=nextslide"}, {"hlinksldjump", "ppaction://hlinksldjump"}} {
		c := c
		t.Run("ppaction "+c.name, func(t *testing.T) {
			okFull(t, "pptx", pptx(shapeWithAction(c.act), nil))
		})
	}
	for _, c := range []string{"hlinkpres", "hlinkfile", "ole", "macro", "program"} {
		c := c
		t.Run("ppaction "+c+" is refused", func(t *testing.T) {
			refused(t, "pptx", pptx(shapeWithAction("ppaction://"+c+"?x=1"), nil), "active_content", "pptx.action")
		})
	}
}

func shapeWithAction(act string) string {
	return `<p:sp><p:nvSpPr><p:cNvPr id="2" name="s"><a:hlinkClick r:id="" action="` + act + `"/></p:cNvPr><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:p><a:r><a:t>click</a:t></a:r></a:p></p:txBody></p:sp>`
}

// 附三.7: the functions of the standard list are allowed (the whole of ECMA-376 18.17.7 is in testdata/xlsx_must_allow.txt only in part).
func TestTheFunctionsOfTheStandardListThatWereMissingAreAllowed(t *testing.T) {
	for _, f := range []string{"ISOMITTED(A1)", "MUNIT(3)", "USDOLLAR(1.5,2)", "ECMA.CEILING(2.5,1)", "_xlfn.ISOMITTED(A1)", "AVERAGEA(A1:A3)", "DOLLAR(1)", "NUMBERVALUE(\"1\")", "_xlfn.XLOOKUP(1,A:A,B:B)", "ROMAN(5)", "BITAND(1,2)", "T(A1)", "PROPER(\"a\")"} {
		f := f
		t.Run(f, func(t *testing.T) { okFull(t, "xlsx", xlsx(fcell("A1", f), xo{})) })
	}
}

func csvOf(cells ...string) []byte { return []byte("a,b\n" + strings.Join(cells, ",") + "\n") }

func TestCsvNumbersWithASignAreNotFormulas(t *testing.T) {
	for _, c := range []string{"+86 138 0013 8000", "-$5.00", "-5", "+1.2e3", "-1,234.50", "-(5)", "+¥1,200", "-€ 5,00", "-12%", "+(86) 138", "-"} {
		c := c
		t.Run("ok "+c, func(t *testing.T) { okFull(t, "csv", []byte("name,v\nx,\""+strings.ReplaceAll(c, `"`, `""`)+"\"\n")) })
	}
	for _, c := range []string{"=1+1", "@SUM(A1)", "+cmd|' /c calc'!A0", "-2+3", "+HYPERLINK(\"http://x\")", "- done", "\t=1", "\r+1", "\t@x", "=cmd", "-a1"} {
		c := c
		t.Run("refused "+c, func(t *testing.T) {
			refused(t, "csv", []byte("name,v\nx,\""+strings.ReplaceAll(c, `"`, `""`)+"\"\n"), "active_content", "csv.formula")
		})
	}
}

func TestMarkdownCodeIsScannedLikeTheRest(t *testing.T) {
	// 附四.2 (it reverses 附三.7): code is not taken out before the HTML check. CommonMark reads a raw tag before a code span, and an HTML block, a list
	// item and an info string each have rules of their own: two parsers that differ on where code ends differ on what is HTML. Code is text, and it is
	// looked at as text: an .md whose code shows active HTML is refused (a known false refusal; the model is told to deliver a .txt or use document_export).
	for name, s := range map[string]string{
		"a fenced script example":              "# How to embed\n\n```html\n<script src=\"app.js\"></script>\n```\n",
		"an inline code span with a script":    "Use `<script>` carefully.\n",
		"a tilde fence with an iframe":         "~~~\n<iframe src=\"x\"></iframe>\n~~~\n",
		"an attribute with a backtick":         "Look: <img alt=\"`\" src=\"x\" onerror=\"alert(1)\" title=\"`\">\n",
		"an attribute with a backtick, remote": "Look: <img alt=\"`\" src=\"https://evil.example/p.png\" title=\"`\">\n",
		"a backtick fence closed by a tilde":   "```\n<script>alert(1)</script>\n~~~\n",
		"a tilde fence closed by a backtick":   "~~~\n<script>alert(1)</script>\n```\n",
		"code inside a div block":              "<div>\n```\n<script>alert(1)</script>\n```\n</div>\n",
		"a span inside a div block":            "<div>\n`<script>alert(1)</script>`\n</div>\n",
		"a backtick in the info string":        "``` x`\n<script>alert(1)</script>\n```\n",
		"a fence ended by its list item":       "1. Step one:\n   ```\n   npm install\n<script>alert(1)</script>\n```\n",
		"a script after a fence in a list":     "- item\n\n  ```\n  code\n  ```\n<script>alert(1)</script>\n",
		"what is outside the code":             "```\nx\n```\n<script>alert(1)</script>\n",
		"a tag after a span":                   "`a` <iframe src=x>\n",
		"an unclosed fence after a script":     "<script>x</script>\n```\ncode\n",
	} {
		name, s := name, s
		t.Run(name, func(t *testing.T) { refused(t, "md", []byte(s), "active_content", "md.") })
	}
	t.Run("code that is not HTML is delivered, and its text is in the form", func(t *testing.T) {
		o := okFull(t, "md", []byte("# Install\n\n```sh\nnpm install --save x\n```\n\nUse `a < b` and &lt;script&gt; written as text.\n"))
		if !o.has("npm install --save x") || !o.has("a < b") {
			t.Errorf("the code is not in the form: %q", o.segs())
		}
	})
}

func TestMarkdownThatHidesSomethingInAnInputOrAnAltIsRefused(t *testing.T) {
	refused(t, "md", []byte("<input type=\"image\" src=\"https://evil.example/p.png\">\n"), "active_content", "md.element")
	refused(t, "md", []byte("<input value=x>\n"), "active_content", "md.element")
	refused(t, "md", []byte("# t\n\n![chart [2024]](https://evil.example/p.png)\n"), "active_content", "md.url")
	refused(t, "md", []byte("![a [b [c]] d](//evil.example/p.png \"title\")\n"), "active_content", "md.url")
	refused(t, "md", []byte("![alt][r]\n\n[r]: https://evil.example/p.png\n"), "active_content", "md.url")
	refused(t, "md", []byte("[a [b]](javascript:alert(1))\n"), "active_content", "md.url")
	okFull(t, "md", []byte("![chart [2024]](data:image/png;base64,AAAA)\n\n[docs [v2]](https://example.com/a_(b))\n"))
}

// 附三.8: text that was missing from the form
func TestMoreTextIsInTheForm(t *testing.T) {
	t.Run("the literal name of a chart series", func(t *testing.T) {
		chart := xmlH + `<c:chartSpace xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart"><c:chart><c:plotArea><c:barChart><c:ser><c:idx val="0"/><c:order val="0"/><c:tx><c:v>SERIESNAME</c:v></c:tx><c:val><c:numRef><c:f>S!$A$1</c:f></c:numRef></c:val></c:ser></c:barChart></c:plotArea></c:chart></c:chartSpace>`
		d := pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"xl/worksheets/sheet1.xml", ctSheet}, {"xl/charts/chart1.xml", "application/vnd.openxmlformats-officedocument.drawingml.chart+xml"}}, "",
			kv{"xl/workbook.xml", wbXML()}, kv{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.xml", false))},
			kv{"xl/worksheets/sheet1.xml", xmlH + `<worksheet ` + nsXlPlain + `><sheetData/></worksheet>`}, kv{"xl/charts/chart1.xml", chart})
		if o := okFull(t, "xlsx", d); !o.hasSeg("SERIESNAME") {
			t.Errorf("%q", o.segs())
		}
	})
	t.Run("the caption and the description of a table", func(t *testing.T) {
		body := `<w:tbl><w:tblPr><w:tblCaption w:val="TABCAPTION"/><w:tblDescription w:val="TABDESCRIPTION"/></w:tblPr><w:tr><w:tc>` + para(run1("cell")) + `</w:tc></w:tr></w:tbl>`
		o := okFull(t, "docx", docx(body, nil))
		if !o.hasSeg("TABCAPTION") || !o.hasSeg("TABDESCRIPTION") {
			t.Errorf("%q", o.segs())
		}
	})
	t.Run("the authors of modern comments", func(t *testing.T) {
		authors := xmlH + `<p188:authorLst xmlns:p188="http://schemas.microsoft.com/office/powerpoint/2018/8/main"><p188:author id="{0A0B0C0D-0000-0000-0000-000000000001}" name="MODERNAUTHOR" initials="MA" userId="S::x@y.z::guid" providerId="AD"/></p188:authorLst>`
		d := pptx(shape(2, "s", "t"), nil, kv{"ppt/authors.xml", authors})
		if o := okFull(t, "pptx", d); !o.hasSeg("MODERNAUTHOR") || o.has("S::x") || o.has("0A0B0C0D") {
			t.Errorf("%q", o.segs())
		}
	})
	t.Run("the names in a pivot table", func(t *testing.T) {
		pt := xmlH + `<pivotTableDefinition ` + nsXlPlain + ` name="PIVOTNAME"><pivotFields count="1"><pivotField name="PIVOTFIELD" axis="axisRow"><items count="1"><item n="PIVOTITEM" x="0"/></items></pivotField></pivotFields><dataFields count="1"><dataField name="PIVOTDATA" fld="0"/></dataFields></pivotTableDefinition>`
		d := xlsx(`<row r="1"><c r="A1"><v>1</v></c></row>`, xo{extras: []kv{{"xl/pivotTables/pivotTable1.xml", pt}}})
		d = withOverride(d, "xl/pivotTables/pivotTable1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.pivotTable+xml")
		o := okFull(t, "xlsx", d)
		for _, w := range []string{"PIVOTNAME", "PIVOTFIELD", "PIVOTITEM", "PIVOTDATA"} {
			if !o.hasSeg(w) {
				t.Errorf("%s is not in the form: %q", w, o.segs())
			}
		}
	})
	t.Run("the shared items of a pivot cache, whatever its path", func(t *testing.T) {
		pc := xmlH + `<pivotCacheDefinition ` + nsXlPlain + `><cacheFields count="1"><cacheField name="CACHEFIELD"><sharedItems count="1"><s v="CACHEITEM"/></sharedItems></cacheField></cacheFields></pivotCacheDefinition>`
		d := pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"xl/pc/def1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.pivotCacheDefinition+xml"}}, "",
			kv{"xl/workbook.xml", wbXML()}, kv{"xl/pc/def1.xml", pc})
		o := okFull(t, "xlsx", d)
		if !o.hasSeg("CACHEFIELD") || !o.hasSeg("CACHEITEM") {
			t.Errorf("%q", o.segs())
		}
	})
}

// withOverride adds a content type override to a package of the helpers.
func withOverride(pkg []byte, part, ct string) []byte {
	m := unzipKV(pkg)
	for i := range m {
		if m[i].name == "[Content_Types].xml" {
			m[i].body = strings.Replace(m[i].body, "</Types>", `<Override PartName="/`+part+`" ContentType="`+ct+`"/></Types>`, 1)
		}
	}
	return zipOf(m...)
}

// 附三.9: B1 gaps
func TestFormulasThatHideAnAddInFunctionAreRefused(t *testing.T) {
	refused(t, "xlsx", xlsx(`<row r="1"><c r="A1"><f>_xlfn.LAMBDA(_xlpm._xll.EVIL,1)(0)</f><v>1</v></c><c r="B1"><f>_xll.EVIL("x")</f><v>1</v></c></row>`, xo{}), "active_content", "xlsx.function")
	refused(t, "xlsx", xlsx(`<row r="1"><c r="A1"><f>_xll.EVIL("x")</f><v>1</v></c></row>`, xo{}), "active_content", "xlsx.function")
	refused(t, "xlsx", xlsx(`<row r="1"><c r="A1"><f>_xlpm._xlfn.WEBSERVICE("http://x")</f></c></row>`, xo{}), "active_content", "xlsx.function")
	refused(t, "xlsx", xlsx(`<row r="1"><c r="A1"><f>_xlpm._xludf.X(1)</f></c></row>`, xo{}), "active_content", "xlsx.function")
	// a defined name that is an add-in name does not whitelist a call
	refused(t, "xlsx", xlsx(`<row r="1"><c r="A1"><f>_xll.EVIL("x")</f></c></row>`, xo{defined: `<definedName name="_xll.EVIL">1</definedName>`}), "active_content", "xlsx.function")
	// a LAMBDA with ordinary parameters still works
	okFull(t, "xlsx", xlsx(`<row r="1"><c r="A1"><f>_xlfn.LAMBDA(_xlpm.x,_xlpm.x*2)(3)</f><v>6</v></c></row>`, xo{}))
}

func TestPivotFormulasAreChecked(t *testing.T) {
	pc := func(attr string) []byte {
		x := xmlH + `<pivotCacheDefinition ` + nsXlPlain + `><cacheFields count="1"><cacheField name="Calc" numFmtId="0" ` + attr + ` databaseField="0"/></cacheFields></pivotCacheDefinition>`
		return pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"xl/pivotCache/pivotCacheDefinition1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.pivotCacheDefinition+xml"}}, "",
			kv{"xl/workbook.xml", wbXML()}, kv{"xl/pivotCache/pivotCacheDefinition1.xml", x})
	}
	refused(t, "xlsx", pc(`formula="WEBSERVICE(&quot;http://evil.example&quot;)"`), "active_content", "xlsx.function")
	okFull(t, "xlsx", pc(`formula="Sales*2"`))
	item := xmlH + `<pivotTableDefinition ` + nsXlPlain + ` name="p"><pivotFields count="1"><pivotField><items count="1"><item x="0"/></items></pivotField></pivotFields><calculatedItems count="1"><calculatedItem formula="WEBSERVICE(&quot;http://evil.example&quot;)"/></calculatedItems></pivotTableDefinition>`
	d := pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"xl/pivotTables/p1.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.pivotTable+xml"}}, "", kv{"xl/workbook.xml", wbXML()}, kv{"xl/pivotTables/p1.xml", item})
	refused(t, "xlsx", d, "active_content", "xlsx.function")
}

// 附三.7: a sheet of 110000 x 10 is read, and what a too-big form is answered with is too_large and not unreadable
func TestABigSheetIsRead(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	var sb strings.Builder
	for r := 1; r <= 110000; r++ {
		sb.WriteString(fmt.Sprintf(`<row r="%d">`, r))
		for c := 0; c < 10; c++ {
			sb.WriteString(fmt.Sprintf(`<c r="%c%d"><v>%d</v></c>`, 'A'+c, r, r*c))
		}
		sb.WriteString(`</row>`)
	}
	d := pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"xl/worksheets/sheet1.xml", ctSheet}}, "", kv{"xl/workbook.xml", wbXML()}, kv{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.xml", false))},
		kv{"xl/worksheets/sheet1.xml", xmlH + `<worksheet ` + nsXlPlain + `><sheetData>` + sb.String() + `</sheetData></worksheet>`})
	o := okFull(t, "xlsx", d)
	if o.Checked != "text" {
		t.Errorf("checked %q", o.Checked)
	}
}

func TestATextFormOver4MiBIsTooLargeNotUnreadable(t *testing.T) {
	var sb strings.Builder
	for r := 1; r <= 60000; r++ {
		sb.WriteString(fmt.Sprintf(`<row r="%d"><c r="A%d" t="inlineStr"><is><t>%s</t></is></c></row>`, r, r, strings.Repeat("字", 30)))
	}
	d := xlsx(sb.String(), xo{})
	refused(t, "xlsx", d, "too_large", "text.size")
}

// 附三.14: the object count includes the objects inside object streams
func TestPdfObjectsInObjectStreamsAreCounted(t *testing.T) {
	const n = 210000
	var hdr, body bytes.Buffer
	for i := 0; i < n; i++ {
		fmt.Fprintf(&hdr, "%d %d ", 10+i, i*5)
		body.WriteString("null ")
	}
	first := hdr.Len()
	ostm := append(hdr.Bytes(), body.Bytes()...)
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n%\xe2\xe3\xcf\xd3\n")
	offs := map[int]int{}
	obj := func(num int, s string) { offs[num] = b.Len(); fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", num, s) }
	obj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	obj(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj(3, "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 9 9] >>")
	offs[4] = b.Len()
	fmt.Fprintf(&b, "4 0 obj\n<< /Type /ObjStm /N %d /First %d /Length %d >>\nstream\n", n, first, len(ostm))
	b.Write(ostm)
	b.WriteString("\nendstream\nendobj\n")
	xnum := 10 + n
	xoff := b.Len()
	var x bytes.Buffer
	ent := func(t byte, a uint32, c uint16) {
		x.WriteByte(t)
		_ = binary.Write(&x, binary.BigEndian, a)
		_ = binary.Write(&x, binary.BigEndian, c)
	}
	ent(0, 0, 65535)
	for i := 1; i < 10; i++ {
		if o, ok := offs[i]; ok {
			ent(1, uint32(o), 0)
		} else {
			ent(0, 0, 0)
		}
	}
	for i := 0; i < n; i++ {
		ent(2, 4, uint16(i%65535))
	}
	ent(1, uint32(xoff), 0)
	fmt.Fprintf(&b, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", xnum, xnum+1, x.Len())
	b.Write(x.Bytes())
	fmt.Fprintf(&b, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", xoff)
	refused(t, "pdf", b.Bytes(), "too_large", "pdf.objects")
}

func unzipKV(b []byte) []kv {
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		panic(err)
	}
	var out []kv
	for _, f := range zr.File {
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		out = append(out, kv{f.Name, string(data)})
	}
	return out
}

// 附二.2: what an application writes into the properties of a document for itself is not text of the member's
func TestNumbersAndIdsOfTheApplicationAreNotInTheForm(t *testing.T) {
	prop := func(name, v string) string {
		return `<property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="2" name="` + name + `"><vt:lpwstr>` + v + `</vt:lpwstr></property>`
	}
	custom := xmlH + `<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/custom-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">` +
		prop("KSOProductBuildVer", "2052-12.1.0.17827") + prop("ICV", "F3A9C1D27B8E4A6F9C0D5E71B2A34C86") + prop("KSOTemplateDocerSaveRecord", "eyJoZGlkIjoiMTIzNDU2NzgifQ==") +
		prop("ContentTypeId", "0x010100A1B2C3D4E5F6") +
		prop("MSIP_Label_6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11_SiteId", "72f988bf-86f1-41af-91ab-2d7cd011db47") + prop("MSIP_Label_6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11_ActionId", "0f1e2d3c-0000-1111-2222-333344445555") +
		prop("MSIP_Label_6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11_SetDate", "2026-12-16T08:30:00Z") + prop("MSIP_Label_6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11_ContentBits", "0") +
		prop("MSIP_Label_6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11_Method", "Privileged") + prop("MSIP_Label_6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11_Name", "Confidential") + prop("项目", "项目词") +
		`<property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="9" name="n"><vt:i4>13800138000</vt:i4></property><property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="10" name="d"><vt:filetime>2026-12-16T08:30:00Z</vt:filetime></property></Properties>`
	app := xmlH + `<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes"><Application>Microsoft Office Word</Application><AppVersion>16.0000</AppVersion><Pages>3</Pages><Words>1200</Words><Company>公司词</Company><Manager>经理词</Manager><TitlesOfParts><vt:vector size="1" baseType="lpstr"><vt:lpstr>部件标题词</vt:lpstr></vt:vector></TitlesOfParts></Properties>`
	o := okFull(t, "docx", docx(para(run1("正文")), nil, kv{"docProps/custom.xml", custom}, kv{"docProps/app.xml", app}))
	for _, w := range []string{"2052-12", "F3A9C1D2", "eyJoZGlk", "0x0101", "72f988bf", "0f1e2d3c", "2026-12-16", "Privileged", "13800138000", "Microsoft Office Word", "16.0000", "部件标题词"} {
		if o.has(w) {
			t.Errorf("%q is in the form: %q", w, o.segs())
		}
	}
	for _, w := range []string{"Confidential", "项目词", "公司词", "经理词"} {
		if !o.has(w) {
			t.Errorf("%q is not in the form: %q", w, o.segs())
		}
	}
}

// 附三.14: the linearization check does not allocate what a hostile cross-reference stream says it has
func TestAnXrefStreamIndexCannotMakeTheLinearizationCheckAllocate(t *testing.T) {
	build := func(index string) []byte {
		mk := func(L int) []byte {
			var b bytes.Buffer
			b.WriteString("%PDF-1.5\n")
			fmt.Fprintf(&b, "1 0 obj\n<< /Linearized 1 /L %07d /H [0 0] /O 3 /E 0 /N 1 /T 0000000 >>\nendobj\n", L)
			x1 := b.Len()
			fmt.Fprintf(&b, "2 0 obj\n<< /Type /XRef /Index %s /Size 9 /W [1 1 1] /Prev 0000099 /Root 3 0 R /Length 4 >>\nstream\nabcd\nendstream\nendobj\nstartxref\n0\n%%%%EOF\n", index)
			fmt.Fprintf(&b, "3 0 obj\n<< /Type /Catalog >>\nendobj\nstartxref\n%07d\n%%%%EOF\n", x1)
			return b.Bytes()
		}
		return mk(len(mk(0)))
	}
	for _, idx := range []string{"[0 4000000000]", "[0 9999999999999]", "[1000000000000 5]"} {
		done := make(chan xout, 1)
		go func() { done <- run(t, "pdf", build(idx)) }()
		select {
		case o := <-done:
			if o.Verdict == "ok" {
				t.Errorf("index %s: ok", idx)
			}
		case <-time.After(60 * time.Second):
			t.Fatalf("index %s: the check did not end", idx)
		}
	}
}

// 附三.7: the whole of the standard list of functions (ECMA-376 18.17.7 and the functions of the later versions, minus those that reach out) is allowed
func TestEveryFunctionOfTheStandardListIsAllowed(t *testing.T) {
	b, err := os.ReadFile("testdata/xlsx_standard_list.txt")
	if err != nil {
		t.Fatal(err)
	}
	var rows strings.Builder
	n := 0
	for _, f := range strings.Fields(string(b)) {
		n++
		fmt.Fprintf(&rows, `<row r="%d"><c r="A%d"><f>%s(1)</f></c></row>`, n, n, xesc(f))
	}
	if n < 400 {
		t.Fatalf("only %d functions in the list", n)
	}
	okFull(t, "xlsx", xlsx(rows.String(), xo{}))
	// the ones that reach out are not on it
	for _, f := range []string{"WEBSERVICE", "FILTERXML", "IMAGE", "RTD", "CALL", "REGISTER.ID", "STOCKHISTORY", "TRANSLATE", "DETECTLANGUAGE", "PY", "COPILOT", "SQL.REQUEST", "CUBEVALUE"} {
		refused(t, "xlsx", xlsx(fcell("A1", f+"(1)"), xo{}), "active_content", "xlsx.function.denied")
	}
}

// 附三.1: the properties of a document are known by their content type as well: an extended-properties part at another path is read as one
func TestPropertiesAreKnownByTheirContentTypeNotTheirPath(t *testing.T) {
	app := xmlH + `<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"><Pages>3</Pages><Words>1200</Words><Company>公司词</Company></Properties>`
	d := withOverride(docx(para(run1("正文")), nil, kv{"meta/app2.xml", app}), "meta/app2.xml", "application/vnd.openxmlformats-officedocument.extended-properties+xml")
	o := okFull(t, "docx", d)
	if !o.has("公司词") || o.has("1200") {
		t.Errorf("%q", o.segs())
	}
	// and an application's properties that are called application/xml are text nodes of an unknown part, as the standard says of such parts
	d = docx(para(run1("正文")), nil, kv{"docProps/app.xml", app})
	o = okFull(t, "docx", d)
	if !o.has("公司词") {
		t.Errorf("%q", o.segs())
	}
}

// 附四.1: names and content types correspond one to one (one table, in Go and in Python), and no part is skipped because of how it is called or typed.
func TestAPartWhoseNameAndTypeDisagreeIsRefused(t *testing.T) {
	hdrCT := "application/vnd.openxmlformats-officedocument.wordprocessingml.header+xml"
	ctRels := "application/vnd.openxmlformats-package.relationships+xml"
	ctVML := "application/vnd.openxmlformats-officedocument.vmlDrawing"
	hdr := xmlH + `<w:hdr ` + nsDoc + `>` + ddeBody() + `</w:hdr>`
	docBody := kv{"word/document.xml", docPart(para(run1("x")))}
	docPkg := func(part, ct, body string, defaults string) []byte {
		return pkgx("word/document.xml", ctDocMain, [][2]string{{part, ct}}, defaults, docBody, kv{part, body})
	}
	for name, d := range map[string][]byte{
		"a header called .rels, typed as a header":      docPkg("word/header1.rels", hdrCT, hdr, ""),
		"a .rels outside _rels, typed as relationships": docPkg("word/header1.rels", ctRels, rels(rel("rId1", "hyperlink", "https://example.com", true)), ""),
		"a header typed as relationships":               docPkg("word/header1.xml", ctRels, hdr, ""),
		"a header typed as VML":                         docPkg("word/header1.xml", ctVML, hdr, ""),
		"a .vml typed as a header":                      docPkg("word/drawings/v.vml", hdrCT, "<xml/>", ""),
		"an .odttf typed as xml":                        docPkg("word/fonts/font1.odttf", "application/xml", "fontbytes", ""),
		"an .fntdata typed as a header":                 docPkg("ppt/fonts/font1.fntdata", hdrCT, "fontbytes", ""),
		"a png typed as xml":                            docPkg("word/media/image1.png", "application/xml", string(png()), ""),
	} {
		d := d
		t.Run(name, func(t *testing.T) { refused(t, "docx", d, "active_content", "ooxml.content_type") })
	}
	sheetCT := ctSheet
	t.Run("a worksheet called .rels, typed as a worksheet", func(t *testing.T) {
		d := pkgx("xl/workbook.xml", ctXlMain, [][2]string{{"xl/worksheets/sheet1.rels", sheetCT}}, "",
			kv{"xl/workbook.xml", wbXML()}, kv{"xl/_rels/workbook.xml.rels", rels(rel("rId1", "worksheet", "worksheets/sheet1.rels", false))},
			kv{"xl/worksheets/sheet1.rels", wsWith(`_xlfn.WEBSERVICE("http://evil.example/x")`)})
		refused(t, "xlsx", d, "active_content", "ooxml.content_type")
	})
	t.Run("the right pairs are fine", func(t *testing.T) {
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{"word/header1.xml", hdrCT}}, "",
			docBody, kv{"word/header1.xml", xmlH + `<w:hdr ` + nsDoc + `>` + para(run1("页眉")) + `</w:hdr>`},
			kv{"word/_rels/header1.xml.rels", rels(rel("rId1", "hyperlink", "https://example.com", true))})
		if o := okFull(t, "docx", d); !o.has("页眉") {
			t.Errorf("%q", o.segs())
		}
	})
	t.Run("the part inside a .rels name is read as the XML it is when the table is not what saves it", func(t *testing.T) {
		// a header that is typed as a header and sits in a _rels directory under a name that is not .rels is an ordinary XML part, and is checked
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{"word/_rels/h.xml", hdrCT}}, "", docBody, kv{"word/_rels/h.xml", hdr})
		refused(t, "docx", d, "active_content", "docx.field.DDEAUTO")
	})
}

// 附四.1: the table of extensions and content types is the same in Go (internal/files/parttypes.go) and in Python (PART_TYPES, TYPE_ONLY_EXT).
func TestPartTypesTablesAreTheSameInGoAndPython(t *testing.T) {
	fcSkipIfNoPython(t)
	cmd := exec.Command("python3", "-I", "-B", fcScript(t), "--part-types")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v", err)
	}
	var py struct {
		PartTypes   map[string][]string `json:"part_types"`
		TypeOnlyExt map[string]string   `json:"type_only_ext"`
	}
	if err := json.Unmarshal(out, &py); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !reflect.DeepEqual(py.PartTypes, files.PartExtTypes) {
		t.Errorf("the extension table differs:\n python %v\n go     %v", py.PartTypes, files.PartExtTypes)
	}
	if !reflect.DeepEqual(py.TypeOnlyExt, files.TypeOnlyExt) {
		t.Errorf("the type table differs:\n python %v\n go     %v", py.TypeOnlyExt, files.TypeOnlyExt)
	}
}

// the fix of the last review: the producers' image aliases are fine, and parameters of a content type do not hide it
func TestImageTypeAliasesAndParametersInTheExtractor(t *testing.T) {
	hdrCT := "application/vnd.openxmlformats-officedocument.wordprocessingml.header+xml"
	hdr := xmlH + `<w:hdr ` + nsDoc + `>` + para(run1("页眉")) + `</w:hdr>`
	docBody := kv{"word/document.xml", docPart(para(run1("x")))}
	for _, ct := range []string{"image/x-png", "IMAGE/PNG", "image/png; charset=binary"} {
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{"word/media/image1.png", ct}}, "", docBody, kv{"word/media/image1.png", string(png())})
		okFull(t, "docx", d)
	}
	for _, c := range [][2]string{{"word/media/image1.jpg", "image/jpg"}, {"word/media/image1.jpeg", "image/pjpeg"}} {
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{c[0], c[1]}}, "", docBody, kv{c[0], string(jpeg())})
		okFull(t, "docx", d)
	}
	d := pkgx("word/document.xml", ctDocMain, [][2]string{{"word/media/image1.png", "image/gif"}}, "", docBody, kv{"word/media/image1.png", string(png())})
	refused(t, "docx", d, "active_content", "ooxml.content_type")
	for _, ct := range []string{"application/vnd.openxmlformats-package.relationships+xml; charset=utf-8", "Application/Vnd.Openxmlformats-Package.Relationships+XML ;x=y"} {
		d := pkgx("word/document.xml", ctDocMain, [][2]string{{"word/header1.xml", ct}}, "", docBody, kv{"word/header1.xml", hdr})
		refused(t, "docx", d, "active_content", "ooxml.content_type")
	}
	_ = hdrCT
}
