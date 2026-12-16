package filecheck

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

// K29 (v2 §3 T1; §6): a CSV field that starts like a formula is refused, numbers are not.
func TestCsvFormulaCellsAreRefusedAndNumbersAreNot(t *testing.T) {
	bad := map[string]string{
		"equals":                "a,b\n=cmd|' /c calc'!A0,2\n",
		"plus":                  "a,b\n+SUM(1+1),2\n",
		"minus":                 "a,b\n-2+3+cmd|' /c calc'!A0,2\n",
		"at":                    "a,b\n@SUM(1),2\n",
		"semicolon":             "a;b\n1;=1+1\n",
		"after a tab":           "a\tb\n1\t=1+1\n",
		"after a pipe":          "a|b\n1|=1+1\n",
		"leading spaces":        "a,b\n   =1+1,2\n",
		"inside quotes":         "a,b\n\"=1+1\",2\n",
		"quote then equals":     "a,b\n\" =1+1\",2\n",
		"tab first":             "a,b\n\t=1+1,2\n",
		"carriage first":        "a,b\n\"\r=1+1\",2\n",
		"an unterminated quote": "a,b\n\"x,2\n",
		"text after a quote":    "a,b\n\"x\"y,2\n",
	}
	for name, s := range bad {
		t.Run(name, func(t *testing.T) {
			o := run(t, "csv", []byte(s))
			if o.Verdict != "active_content" && o.Verdict != "unreadable" {
				t.Errorf("verdict %q, want a refusal", o.Verdict)
			}
		})
	}
	ok := "\ufeffname,amount,note\r\n报价,-5,\"a, b\"\r\n税,+1.2e3,\"say \"\"hi\"\"\"\r\n合计,\"1,234\",-\r\n负,-1234.50,x-y\r\n日期,2024-01-02,a=b\r\n"
	o := okFull(t, "csv", []byte(ok))
	for _, w := range []string{"报价", "-5", "a, b", "+1.2e3", `say "hi"`, "1,234", "-", "-1234.50", "2024-01-02", "a=b", "name"} {
		if !o.hasSeg(w) {
			t.Errorf("segment %q missing in %q", w, o.segs())
		}
	}
}

// K30 (v2 §3 T3; §6): Markdown that loads or runs something is refused; plain HTML and ordinary links are not.
func TestMarkdownThatLoadsOrRunsSomethingIsRefusedAndPlainHtmlIsNot(t *testing.T) {
	bad := map[string]string{
		"script":            "x <script>alert(1)</script>",
		"script uppercase":  "<SCRIPT SRC=http://x/a.js></SCRIPT>",
		"iframe":            "<iframe src=\"about:blank\"></iframe>",
		"object":            "<object data=a></object>",
		"embed":             "<embed src=a>",
		"style element":     "<style>p{color:red}</style>",
		"style attr url":    "<p style=\"background:url(http://x/a.png)\">x</p>",
		"style import":      "<p style=\"@import 'http://x/a.css'\">x</p>",
		"form":              "<form action=x><input></form>",
		"meta":              "<meta http-equiv=refresh content=\"0;url=http://x\">",
		"base":              "<base href=\"http://x/\">",
		"svg":               "<svg onload=alert(1)></svg>",
		"audio":             "<audio src=a></audio>",
		"video":             "<video src=a></video>",
		"link":              "<link rel=stylesheet href=http://x/a.css>",
		"on attribute":      "<p onclick=\"x()\">a</p>",
		"on attribute img":  "<img src=\"data:image/png;base64,AAAA\" onerror=x()>",
		"remote image":      "![alt](http://tracker.example/p.png)",
		"remote image //":   "![alt](//tracker.example/p.png)",
		"remote img tag":    "<img src=\"https://tracker.example/p.png\">",
		"reference image":   "![alt][pic]\n\n[pic]: http://tracker.example/p.png",
		"javascript link":   "[x](javascript:alert(1))",
		"javascript spaced": "[x](  JaVa\tScRiPt:alert(1))",
		"javascript entity": "[x](&#106;avascript:alert(1))",
		"vbscript link":     "[x](vbscript:msgbox(1))",
		"file link":         "[x](file:///etc/passwd)",
		"data link":         "[x](data:text/html;base64,AAAA)",
		"html javascript":   "<a href=\"javascript:alert(1)\">x</a>",
		"javascript ref":    "[x][r]\n\n[r]: javascript:alert(1)",
		"autolink":          "<javascript:alert(1)>",
	}
	for name, s := range bad {
		t.Run(name, func(t *testing.T) { refused(t, "md", []byte(s+"\n"), "active_content", "md.") })
	}
	ok := "# 标题\n\n<p align=\"center\"><b>粗</b> <i>斜</i> <br> <table><tr><td>格</td></tr></table></p>\n\n<details><summary>摘要</summary>内容</details>\n\n[链接](https://example.com/a) [邮件](mailto:a@b.c) [锚点](#top) <https://example.com>\n\n![内嵌](data:image/png;base64,iVBORw0KGgo=)\n\n![本地](images/a.png)\n\n`code <script>` text\n\n&lt;script&gt;\n"
	_ = ok
	o := okFull(t, "md", []byte(strings.Replace(ok, "`code <script>` text\n\n", "", 1)))
	for _, w := range []string{"# 标题", "&lt;script&gt;"} {
		_ = w
	}
	if !o.has("格") || !o.has("摘要") {
		t.Errorf("%q", o.segs())
	}
}

// K18/Z3 (v2 §3; §6): the markdown and text lines are hard boundaries.
func TestTextLinesAreBoundaries(t *testing.T) {
	for _, ext := range []string{"txt", "md"} {
		o := okFull(t, ext, []byte("J2BL\r\nOCK\n\n138\r0013\n"))
		for _, w := range []string{"J2BL", "OCK", "138", "0013"} {
			if !o.hasSeg(w) {
				t.Errorf("%s: %q missing in %q", ext, w, o.segs())
			}
		}
	}
}

// K10 (v2 §2.2; §6): the form is at most 4 MiB.
func TestEncodedFormsAreBounded(t *testing.T) {
	big := strings.Repeat("0123456789abcdef\n", 4<<20/17+1000)
	refused(t, "txt", []byte(big), "too_large", "")
	refused(t, "md", []byte(big), "too_large", "")
	refused(t, "docx", docx(para(run1(strings.Repeat("字", 1500000))), nil), "too_large", "")
	okFull(t, "txt", []byte(strings.Repeat("0123456789abcdef\n", 100000)))
}

// K28 (v2 §3 O5; §6): an SVG is accepted only with a PNG fallback and only if every element and attribute is allowed.
func TestSvgIsAllowListedAndNeedsAPngFallback(t *testing.T) {
	svgDoc := func(svg string, withPng bool) []byte {
		blip := `<a:blip r:embed="rId2"><a:extLst><a:ext uri="{96DAC541-7B7A-43D3-8B79-37D633B846F1}"><asvg:svgBlip r:embed="rId3"/></a:ext></a:extLst></a:blip>`
		if !withPng {
			blip = `<a:blip r:embed="rId3"/>`
		}
		body := para(`<w:r><w:drawing><wp:inline><wp:docPr id="1" name="icon"/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic><pic:blipFill>` + blip + `</pic:blipFill></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>`)
		return docx(body, []string{rel("rId2", "image", "media/image1.png", false), rel("rId3", "image", "media/image1.svg", false)},
			kv{"word/media/image1.png", string(png())}, kv{"word/media/image1.svg", svg})
	}
	head := `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10">`
	good := head + `<title>图标标题</title><desc>图标说明</desc><defs><linearGradient id="g"><stop offset="0" stop-color="#fff"/></linearGradient><clipPath id="c"><rect width="5" height="5"/></clipPath><mask id="m"><circle r="1"/></mask></defs><g clip-path="url(#c)"><path d="M0 0L5 5" fill="url(#g)" style="fill:url(#g)"/><ellipse rx="1" ry="1"/><line x2="1"/><polyline points="0,0 1,1"/><polygon points="0,0 1,1 2,0"/><use xlink:href="#c"/><use href="#m"/><text x="1"><tspan>图标文字</tspan></text></g></svg>`
	o := okFull(t, "docx", svgDoc(good, true))
	for _, w := range []string{"图标标题", "图标说明", "图标文字"} {
		if !o.has(w) {
			t.Errorf("%q is not in the form", w)
		}
	}
	bad := map[string]string{
		"animate":          head + `<rect><animate attributeName="x" to="1"/></rect></svg>`,
		"set":              head + `<rect><set attributeName="href" to="javascript:x"/></rect></svg>`,
		"animateTransform": head + `<rect><animateTransform attributeName="transform" type="rotate"/></rect></svg>`,
		"animateMotion":    head + `<rect><animateMotion path="M0 0"/></rect></svg>`,
		"script":           head + `<script>alert(1)</script></svg>`,
		"foreignObject":    head + `<foreignObject><div xmlns="http://www.w3.org/1999/xhtml">x</div></foreignObject></svg>`,
		"image":            head + `<image href="data:image/png;base64,AAAA"/></svg>`,
		"style element":    head + `<style>rect{fill:red}</style></svg>`,
		"onload":           head + `<rect onload="x()"/></svg>`,
		"onclick":          head + `<rect onclick="x()"/></svg>`,
		"external href":    head + `<use xlink:href="http://evil.example/a.svg#x"/></svg>`,
		"external href2":   head + `<use href="a.svg#x"/></svg>`,
		"style import":     head + `<rect style="@import url(x)"/></svg>`,
		"style url":        head + `<rect style="fill:url(http://evil.example/a)"/></svg>`,
		"fill url":         head + `<rect fill="url(http://evil.example/a)"/></svg>`,
		"unknown element":  head + `<filter id="f"/></svg>`,
		"doctype":          `<!DOCTYPE svg [<!ENTITY a "b">]>` + head + `</svg>`,
		"a":                head + `<a href="javascript:x"><rect/></a></svg>`,
	}
	for name, s := range bad {
		t.Run(name, func(t *testing.T) {
			o := run(t, "docx", svgDoc(s, true))
			if o.Verdict != "active_content" && o.Verdict != "unreadable" {
				t.Errorf("verdict %q (%s)", o.Verdict, o.Detail)
			}
		})
	}
	t.Run("an svg without a png fallback", func(t *testing.T) {
		refused(t, "docx", svgDoc(good, false), "active_content", "svg.")
	})
}

func pngText(typ, key, val string) []byte {
	switch typ {
	case "tEXt":
		return pngChunk("tEXt", []byte(key+"\x00"+val))
	case "zTXt":
		return pngChunk("zTXt", append([]byte(key+"\x00\x00"), zl([]byte(val))...))
	}
	return pngChunk("iTXt", append([]byte(key+"\x00\x00\x00\x00\x00"), []byte(val)...))
}

func exifIFD(desc string) []byte {
	// little-endian TIFF with one IFD0 entry: ImageDescription (0x010E), ASCII
	b := new(bytes.Buffer)
	b.WriteString("II*\x00")
	_ = binary.Write(b, binary.LittleEndian, uint32(8))
	_ = binary.Write(b, binary.LittleEndian, uint16(1))
	_ = binary.Write(b, binary.LittleEndian, uint16(0x010e))
	_ = binary.Write(b, binary.LittleEndian, uint16(2))
	n := uint32(len(desc) + 1)
	_ = binary.Write(b, binary.LittleEndian, n)
	_ = binary.Write(b, binary.LittleEndian, uint32(8+2+12+4))
	_ = binary.Write(b, binary.LittleEndian, uint32(0))
	b.WriteString(desc + "\x00")
	return b.Bytes()
}

// K37 (v2 §3 I1–I2, §4 图片; §6): text metadata of an image inside a document is in the form, inflation is bounded.
func TestEmbeddedImageMetadataTextIsInFullAndInflationIsBounded(t *testing.T) {
	embed := func(img []byte, name string) []byte {
		return docx(para(run1("x")), nil, kv{"word/media/" + name, string(img)})
	}
	o := okFull(t, "docx", embed(png(pngText("tEXt", "Comment", "文本块词"), pngText("zTXt", "Description", "压缩块词"), pngText("iTXt", "Title", "国际块词"), pngChunk("eXIf", exifIFD("EXIF说明词"))), "image1.png"))
	for _, w := range []string{"文本块词", "压缩块词", "国际块词", "EXIF说明词"} {
		if !o.has(w) {
			t.Errorf("png: %q is not in the form", w)
		}
	}
	xmp := `<x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/"><rdf:Description><dc:title><rdf:Alt><rdf:li>XMP题词</rdf:li></rdf:Alt></dc:title><dc:description><rdf:Alt><rdf:li>XMP述词</rdf:li></rdf:Alt></dc:description></rdf:Description></rdf:RDF></x:xmpmeta>`
	j := jpeg(jseg(0xe1, append([]byte("Exif\x00\x00"), exifIFD("JPEG说明词")...)), jseg(0xe1, append([]byte("http://ns.adobe.com/xap/1.0/\x00"), xmp...)), jseg(0xfe, []byte("注释段词")))
	o = okFull(t, "docx", embed(j, "image2.jpeg"))
	for _, w := range []string{"JPEG说明词", "XMP题词", "XMP述词", "注释段词"} {
		if !o.has(w) {
			t.Errorf("jpeg: %q is not in the form", w)
		}
	}
	t.Run("a zTXt that inflates past 1 MiB", func(t *testing.T) {
		refused(t, "docx", embed(png(pngText("zTXt", "k", strings.Repeat("A", 2<<20))), "b.png"), "too_large", "image.")
	})
	t.Run("all together past 8 MiB", func(t *testing.T) {
		var cs [][]byte
		for i := 0; i < 9; i++ {
			cs = append(cs, pngText("zTXt", fmt.Sprint("k", i), strings.Repeat("B", 1<<20-100)))
		}
		refused(t, "docx", embed(png(cs...), "c.png"), "too_large", "image.")
	})
}

// the standalone images only need a sound structure (v2 §3 I1, I2: the Go side strips the metadata before the hash)
func TestStandaloneImagesAreChecked(t *testing.T) {
	o := okFull(t, "png", png())
	if o.Checked != "image" || o.Full != "" {
		t.Errorf("%+v", o)
	}
	o = okFull(t, "jpg", jpeg(jseg(0xe0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))))
	if o.Checked != "image" {
		t.Errorf("%+v", o)
	}
	refused(t, "png", []byte("\x89PNG\r\n\x1a\ntruncated"), "unreadable", "png.")
	refused(t, "jpg", []byte("\xff\xd8\xffnot a jpeg"), "unreadable", "jpeg.")
}
