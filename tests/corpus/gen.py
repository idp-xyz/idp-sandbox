#!/usr/bin/env python3
"""The false-refusal corpus of delivered files (platform delivered-files design v2 section 8.1).

    python3 -I -B tests/corpus/gen.py OUTDIR

Writes the files an office assistant really delivers, each from a text skeleton zipped here (nothing binary is committed), and
OUTDIR/manifest.json: [{"case": ..., "name": ..., "ext": ..., "format": ...}]. Every file must get B1 ok and a text form; with the
redaction on (e-mail, phone, card, \\d{17}[\\dXx]) none of its segments may hit (internal/filecheck/corpus_test.go).
The skeletons imitate what officecli, python-docx, openpyxl, python-pptx, md2pdf (reportlab) and matplotlib write. Files made by
the real tools in the office image are checked by a second, optional test of the same package.
"""
import io
import json
import os
import struct
import sys
import zipfile
import zlib

XH = '<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n'
RELNS = "http://schemas.openxmlformats.org/package/2006/relationships"
RT = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"
NS_R = 'xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"'
NS_W = 'xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"'
NS_DOC = (NS_W + " " + NS_R + ' xmlns:wp="http://schemas.openxmlformats.org/drawingml/2006/wordprocessingDrawing"'
          ' xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"'
          ' xmlns:pic="http://schemas.openxmlformats.org/drawingml/2006/picture"'
          ' xmlns:mc="http://schemas.openxmlformats.org/markup-compatibility/2006"'
          ' xmlns:w14="http://schemas.microsoft.com/office/word/2010/wordml"'
          ' xmlns:w15="http://schemas.microsoft.com/office/word/2012/wordml"'
          ' xmlns:asvg="http://schemas.microsoft.com/office/drawing/2016/SVG/main"'
          ' xmlns:v="urn:schemas-microsoft-com:vml" xmlns:o="urn:schemas-microsoft-com:office:office"')
NS_X = 'xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" ' + NS_R
NS_P = ('xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" '
        + NS_R)
CT = ('<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">'
      '<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>'
      '<Default Extension="xml" ContentType="application/xml"/><Default Extension="png" ContentType="image/png"/>'
      '<Default Extension="svg" ContentType="image/svg+xml"/><Default Extension="vml" ContentType="application/vnd.openxmlformats-officedocument.vmlDrawing"/>'
      '<Override PartName="%s" ContentType="%s"/></Types>')
MAIN = {
    "docx": ("/word/document.xml", "application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"),
    "xlsx": ("/xl/workbook.xml", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"),
    "pptx": ("/ppt/presentation.xml", "application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"),
}


def zipped(parts):
    """the package as a zip; a part of a kind a producer declares by content type gets the override a producer writes for it (infer_ct)"""
    parts = list(parts)
    names = [n for n, _ in parts]
    fixed = []
    for name, body in parts:
        if name == "[Content_Types].xml":
            text = body if isinstance(body, str) else body.decode("utf-8")
            more = "".join('<Override PartName="/%s" ContentType="%s"/>' % (n, infer_ct(n)) for n in names
                           if infer_ct(n) and ('PartName="/%s"' % n) not in text)
            body = text.replace("</Types>", more + "</Types>")
        fixed.append((name, body))
    b = io.BytesIO()
    with zipfile.ZipFile(b, "w", zipfile.ZIP_DEFLATED) as z:
        for name, body in fixed:
            zi = zipfile.ZipInfo(name, (2026, 12, 16, 8, 30, 0))
            zi.compress_type = zipfile.ZIP_DEFLATED
            z.writestr(zi, body.encode("utf-8") if isinstance(body, str) else body)
    return b.getvalue()


def rels(*rs):
    return XH + '<Relationships xmlns="%s">%s</Relationships>' % (RELNS, "".join(rs))


def rel(rid, typ, target, ext=False):
    t = typ if typ.startswith("http") else RT + typ
    return '<Relationship Id="%s" Type="%s" Target="%s"%s/>' % (rid, t, target, ' TargetMode="External"' if ext else "")


OFD = "application/vnd.openxmlformats-officedocument."
# What a producer of Office files declares for each part: the extractor tells what a part is by this, not by its path (附三.1).
INFER_CT = [
    (r"^docProps/core\.xml$", "application/vnd.openxmlformats-package.core-properties+xml"),
    (r"^docProps/app\.xml$", OFD + "extended-properties+xml"), (r"^docProps/custom\.xml$", OFD + "custom-properties+xml"),
    (r"^docMetadata/LabelInfo\.xml$", "application/vnd.ms-office.classificationlabels+xml"),
    (r"^word/(header|footer)\d*\.xml$", None), (r"^word/footnotes\.xml$", OFD + "wordprocessingml.footnotes+xml"),
    (r"^word/comments\.xml$", OFD + "wordprocessingml.comments+xml"), (r"^word/commentsExtended\.xml$", "application/vnd.openxmlformats-officedocument.wordprocessingml.commentsExtended+xml"),
    (r"^word/people\.xml$", "application/vnd.openxmlformats-officedocument.wordprocessingml.people+xml"),
    (r"^word/styles\.xml$", OFD + "wordprocessingml.styles+xml"), (r"^word/settings\.xml$", OFD + "wordprocessingml.settings+xml"),
    (r"^(word|ppt)/theme/theme\d+\.xml$", OFD + "theme+xml"),
    (r"^xl/worksheets/sheet\d+\.xml$", OFD + "spreadsheetml.worksheet+xml"), (r"^xl/sharedStrings\.xml$", OFD + "spreadsheetml.sharedStrings+xml"),
    (r"^xl/styles\.xml$", OFD + "spreadsheetml.styles+xml"), (r"^xl/comments\d*\.xml$", OFD + "spreadsheetml.comments+xml"),
    (r"^xl/tables/table\d+\.xml$", OFD + "spreadsheetml.table+xml"), (r"^xl/drawings/drawing\d+\.xml$", OFD + "drawing+xml"),
    (r"^(xl|ppt|word)/charts/chart\d+\.xml$", OFD + "drawingml.chart+xml"),
    (r"^ppt/slides/slide\d+\.xml$", OFD + "presentationml.slide+xml"), (r"^ppt/slideMasters/slideMaster\d+\.xml$", OFD + "presentationml.slideMaster+xml"),
    (r"^ppt/slideLayouts/slideLayout\d+\.xml$", OFD + "presentationml.slideLayout+xml"), (r"^ppt/notesSlides/notesSlide\d+\.xml$", OFD + "presentationml.notesSlide+xml"),
    (r"^ppt/commentAuthors\.xml$", OFD + "presentationml.commentAuthors+xml"), (r"^ppt/comments/comment\d+\.xml$", OFD + "presentationml.comments+xml"),
]


def infer_ct(name):
    import re as _re
    for pat, ctype in INFER_CT:
        if _re.match(pat, name):
            if ctype is None:
                return OFD + "wordprocessingml.%s+xml" % ("header" if "header" in name else "footer")
            return ctype
    return None


def package(kind, main_xml, main_rels=(), extras=()):
    main, ctype = MAIN[kind]
    top = {"docx": "word", "xlsx": "xl", "pptx": "ppt"}[kind]
    ct = CT % (main, ctype)
    parts = [("[Content_Types].xml", XH + ct), ("_rels/.rels", rels(rel("rId1", "officeDocument", main[1:])))]
    parts.append((main[1:], main_xml))
    if main_rels:
        parts.append((top + "/_rels/" + main.split("/")[-1] + ".rels", rels(*main_rels)))
    return zipped(parts + list(extras))


CORE = (XH + '<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" '
        'xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><dc:title>%s</dc:title><dc:creator>%s</dc:creator>'
        '<cp:lastModifiedBy>%s</cp:lastModifiedBy><dcterms:created xsi:type="dcterms:W3CDTF">2026-12-16T08:30:00Z</dcterms:created>'
        '<dcterms:modified xsi:type="dcterms:W3CDTF">2026-12-16T09:00:00Z</dcterms:modified></cp:coreProperties>')
APP = (XH + '<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">'
       '<Application>%s</Application><DocSecurity>0</DocSecurity><Pages>3</Pages><Words>1200</Words><Company>%s</Company><AppVersion>16.0000</AppVersion></Properties>')
THEME = XH + '<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Office"><a:themeElements><a:fontScheme name="Office"><a:majorFont><a:latin typeface="Calibri"/></a:majorFont></a:fontScheme></a:themeElements></a:theme>'


def e(s):
    return s.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


# ------------------------------------------------------------------ DOCX

def wp(*runs, style=None, extra=""):
    ppr = '<w:pPr><w:pStyle w:val="%s"/></w:pPr>' % style if style else ""
    return "<w:p %s>%s%s</w:p>" % (extra, ppr, "".join(runs)) if extra else "<w:p>%s%s</w:p>" % (ppr, "".join(runs))


def wr(t):
    return '<w:r><w:t xml:space="preserve">%s</w:t></w:r>' % e(t)


def field(instr, result, tag="instrText"):
    return ('<w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:%s xml:space="preserve"> %s </w:%s></w:r><w:r><w:fldChar w:fldCharType="separate"/></w:r>%s'
            '<w:r><w:fldChar w:fldCharType="end"/></w:r>' % (tag, instr, tag, wr(result)))


def table(rows, header=True):
    out = ['<w:tbl><w:tblPr><w:tblW w:w="0" w:type="auto"/></w:tblPr>']
    for r in rows:
        out.append("<w:tr>" + "".join("<w:tc><w:tcPr><w:tcW w:w=\"2000\" w:type=\"dxa\"/></w:tcPr>%s</w:tc>" % wp(wr(c)) for c in r) + "</w:tr>")
    out.append("</w:tbl>")
    return "".join(out)


def docx(body, rl=(), extras=(), title="", creator="", app="Microsoft Office Word", company=""):
    xml = XH + '<w:document %s><w:body>%s<w:sectPr><w:pgSz w:w="11906" w:h="16838"/></w:sectPr></w:body></w:document>' % (NS_DOC, body)
    ex = [("docProps/core.xml", CORE % (e(title), e(creator), e(creator))), ("docProps/app.xml", APP % (e(app), e(company))),
          ("word/theme/theme1.xml", THEME),
          ("word/settings.xml", XH + '<w:settings %s><w:zoom w:percent="100"/><w:rsids><w:rsidRoot w:val="00A1B2C3"/><w:rsid w:val="00A1B2C3"/></w:rsids></w:settings>' % NS_W),
          ("word/styles.xml", XH + '<w:styles %s><w:docDefaults/><w:style w:type="paragraph" w:styleId="Heading1"><w:name w:val="heading 1"/></w:style></w:styles>' % NS_W)]
    return package("docx", xml, rl, ex + list(extras))


def png_chunk(typ, data):
    return struct.pack(">I", len(data)) + typ + data + struct.pack(">I", zlib.crc32(typ + data) & 0xFFFFFFFF)


def make_png(w=1, h=1, chunks=(), color=0, gradient=False):
    raw = b""
    for y in range(h):
        raw += b"\x00" + bytes(((x * 7 + y * 3) % 256) if gradient else 128 for x in range(w * (3 if color == 2 else 1)))
    ihdr = struct.pack(">IIBBBBB", w, h, 8, color, 0, 0, 0)
    return (b"\x89PNG\r\n\x1a\n" + png_chunk(b"IHDR", ihdr) + b"".join(chunks) + png_chunk(b"IDAT", zlib.compress(raw)) + png_chunk(b"IEND", b""))


def jseg(m, d):
    return bytes([0xFF, m]) + struct.pack(">H", len(d) + 2) + d


def make_jpeg(extra=(), w=8, h=8):
    dqt = jseg(0xDB, b"\x00" + bytes([1] * 64))
    sof = jseg(0xC0, struct.pack(">BHHB", 8, h, w, 1) + b"\x01\x11\x00")
    dht = jseg(0xC4, b"\x00" + bytes([0, 1, 5, 1, 1, 1, 1, 1, 1] + [0] * 7) + bytes(range(12)))
    sos = jseg(0xDA, b"\x01\x01\x00\x00\x3f\x00") + b"\x3f\xc0\x00\x00"
    jfif = jseg(0xE0, b"JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
    return b"\xff\xd8" + jfif + b"".join(extra) + dqt + sof + dht + sos + b"\xff\xd9"


def docx_cases():
    c = {}
    c["docx_report"] = docx(
        wp(wr("2026 年第四季度经营分析报告"), style="Heading1") + wp(wr("本报告汇总了各业务线的收入、成本与利润情况。联系人：张经理，部门邮箱以公司通讯录为准。")) +
        table([["业务线", "收入（万元）", "成本（万元）", "利润（万元）"], ["华东", "1,280.50", "960.25", "320.25"], ["华南", "980.00", "720.40", "259.60"], ["合计", "2,260.50", "1,680.65", "579.85"]]) +
        wp(wr("同比增长 12.5%，环比增长 3.2%。")) + wp(wr("页码："), *[field("PAGE", "1")]),
        title="季度经营分析", creator="财务部", company="示例公司",
        extras=[("word/header1.xml", XH + '<w:hdr %s>%s</w:hdr>' % (NS_DOC, wp(wr("内部资料")))),
                ("word/footer1.xml", XH + '<w:ftr %s>%s</w:ftr>' % (NS_DOC, wp(wr("第 "), field("PAGE", "1"), wr(" 页，共 "), field("NUMPAGES", "3"), wr(" 页"))))])
    toc = (wp(field('TOC \\o "1-3" \\h \\z \\u', "目录"), style="TOC1") +
           wp('<w:bookmarkStart w:id="0" w:name="_Toc185402761"/>' + wr("第一章 概述") + '<w:bookmarkEnd w:id="0"/>', style="Heading1") +
           wp(wr("正文内容。")) +
           wp('<w:bookmarkStart w:id="1" w:name="_Toc185402762"/>' + wr("第二章 方案") + '<w:bookmarkEnd w:id="1"/>', style="Heading1") +
           wp(field("PAGEREF _Toc185402761 \\h", "1"), wr(" "), field('HYPERLINK \\l "_Toc185402762"', "跳转到第二章")))
    c["docx_toc"] = docx(toc, title="带目录的文档", creator="办公助手")
    c["docx_date_field"] = docx(
        wp(wr("报告日期："), field('DATE \\@ "yyyy年M月d日"', "2026年12月16日")) +
        wp(wr("创建日期："), field('CREATEDATE \\@ "yyyy-MM-dd"', "2026-12-16")) +
        wp(wr("编号："), field("SEQ 编号 \\* ARABIC", "1")),
        title="日期域")
    c["docx_paraids"] = docx(
        '<w:p w14:paraId="1A2B3C4D" w14:textId="77777777" w:rsidR="00A1B2C3" w:rsidRDefault="00A1B2C3">%s</w:p>' % wr("带段落编号的段落。") +
        '<w:p w14:paraId="5E6F7A8B" w14:textId="77777777">%s</w:p>' % wr("第二段，编号只在属性里，不在文字里。"),
        title="段落编号")
    people = (XH + '<w15:people %s><w15:person w15:author="张三"><w15:presenceInfo w15:providerId="AD" w15:userId="S::zhangsan@example.com::0123-4567-89ab-cdef"/></w15:person>'
              '<w15:person w15:author="李四"><w15:presenceInfo w15:providerId="Windows Live" w15:userId="a1b2c3d4e5f60789"/></w15:person></w15:people>' % NS_DOC)
    comments = (XH + '<w:comments %s><w:comment w:id="0" w:author="张三" w:date="2026-12-16T08:00:00Z" w:initials="ZS">%s</w:comment></w:comments>' %
                (NS_DOC, '<w:p w14:paraId="0A0B0C0D">%s</w:p>' % wr("这里的数字需要核对。")))
    cext = (XH + '<w15:commentsEx %s><w15:commentEx w15:paraId="0A0B0C0D" w15:done="0"/></w15:commentsEx>' % NS_DOC)
    c["docx_m365_comments"] = docx(
        wp('<w:commentRangeStart w:id="0"/>' + wr("需要核对的句子。") + '<w:commentRangeEnd w:id="0"/><w:r><w:commentReference w:id="0"/></w:r>'),
        rl=[rel("rId5", "comments", "comments.xml"), rel("rId6", "http://schemas.microsoft.com/office/2011/relationships/people", "people.xml"),
            rel("rId7", "http://schemas.microsoft.com/office/2011/relationships/commentsExtended", "commentsExtended.xml")],
        extras=[("word/comments.xml", comments), ("word/people.xml", people), ("word/commentsExtended.xml", cext)], title="批注")
    svg = ('<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="96" height="96" viewBox="0 0 96 96">'
           '<defs><linearGradient id="a" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="#0078d4"/><stop offset="1" stop-color="#50e6ff"/></linearGradient>'
           '<clipPath id="b"><rect width="96" height="96"/></clipPath></defs><g clip-path="url(#b)"><path d="M48 8 L88 88 H8 Z" fill="url(#a)" style="fill-opacity:.9"/>'
           '<circle cx="48" cy="56" r="10" fill="#fff"/><use xlink:href="#b" display="none"/></g></svg>')
    blip = ('<a:blip r:embed="rId8"><a:extLst><a:ext uri="{96DAC541-7B7A-43D3-8B79-37D633B846F1}"><asvg:svgBlip r:embed="rId9"/></a:ext></a:extLst></a:blip>')
    drawing = ('<w:r><w:drawing><wp:inline distT="0" distB="0" distL="0" distR="0"><wp:extent cx="914400" cy="914400"/><wp:docPr id="1" name="Graphic 1" descr="信息图标"/>'
               '<a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture"><pic:pic><pic:nvPicPr><pic:cNvPr id="0" name="Graphic 1"/><pic:cNvPicPr/></pic:nvPicPr>'
               '<pic:blipFill>%s<a:stretch><a:fillRect/></a:stretch></pic:blipFill></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>' % blip)
    c["docx_svg_icon"] = docx(wp(wr("图标示例："), drawing), rl=[rel("rId8", "image", "media/image1.png"), rel("rId9", "image", "media/image2.svg")],
                              extras=[("word/media/image1.png", make_png(16, 16, gradient=True)), ("word/media/image2.svg", svg)], title="图标")
    label = (XH + '<clbl:labelList xmlns:clbl="http://schemas.microsoft.com/office/2020/mipLabelMetadata"><clbl:label id="{6dd78a3e-0d3b-4f6b-bf33-1c4a1b1f4a11}" enabled="1" '
             'method="Privileged" siteId="{72f988bf-86f1-41af-91ab-2d7cd011db47}" contentBits="0" removed="0"/></clbl:labelList>')
    c["docx_sensitivity"] = docx(wp(wr("内部：本文件带有敏感度标签。")), extras=[("docMetadata/LabelInfo.xml", label)],
                                 rl=[], title="敏感度标签")
    wps_custom = (XH + '<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/custom-properties" xmlns:vt="http://schemas.openxmlformats.org/officeDocument/2006/docPropsVTypes">'
                  '<property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="2" name="KSOProductBuildVer"><vt:lpwstr>2052-12.1.0.17827</vt:lpwstr></property>'
                  '<property fmtid="{D5CDD505-2E9C-101B-9397-08002B2CF9AE}" pid="3" name="ICV"><vt:lpwstr>F3A9C1D27B8E4A6F9C0D5E71B2A34C86</vt:lpwstr></property></Properties>')
    wps_item = XH + '<s:customData xmlns:s="http://www.wps.cn/officeDocument/2013/wpsCustomData"><s:customDataItem id="1" key="wpsdoc">1</s:customDataItem></s:customData>'
    c["docx_wps"] = docx(wp(wr("由 WPS 文字保存的文档。")), extras=[("docProps/custom.xml", wps_custom), ("customXml/item1.xml", wps_item),
                                                                  ("customXml/_rels/item1.xml.rels", rels())], app="WPS Office", title="WPS 文档", creator="用户")
    ff = ('<w:p><w:r><w:fldChar w:fldCharType="begin"><w:ffData><w:name w:val="姓名"/><w:enabled/><w:textInput><w:default w:val="请输入姓名"/></w:textInput>'
          '<w:statusText w:type="text" w:val="填写姓名"/><w:helpText w:type="text" w:val="姓名帮助"/></w:ffData></w:fldChar></w:r><w:r><w:instrText> FORMTEXT </w:instrText></w:r>'
          '<w:r><w:fldChar w:fldCharType="separate"/></w:r>%s<w:r><w:fldChar w:fldCharType="end"/></w:r></w:p>' % wr("张三"))
    sdt = ('<w:sdt><w:sdtPr><w:alias w:val="项目名称"/><w:tag w:val="proj"/><w:id w:val="-1859254287"/></w:sdtPr><w:sdtContent>%s</w:sdtContent></w:sdt>' % wp(wr("示例项目")))
    c["docx_forms"] = docx(ff + sdt + wp(wr("脚注引用"), '<w:r><w:footnoteReference w:id="2"/></w:r>'),
                           extras=[("word/footnotes.xml", XH + '<w:footnotes %s><w:footnote w:id="2">%s</w:footnote></w:footnotes>' % (NS_DOC, wp(wr("这是一条脚注。"))))], title="表单")
    c["docx_card_like_table"] = docx(
        table([["季度", "A", "B", "C", "D"], ["Q1", "4111", "1111", "1111", "1111"], ["Q2", "13800", "13800", "138", "00"], ["Q3", "6222", "0202", "0001", "2345"]]) +
        wp(wr("以上为分栏数字，不是证件号。")), title="数字表")
    meta_png = make_png(8, 8, chunks=[png_chunk(b"tEXt", b"Software\x00Matplotlib version3.9.0, https://matplotlib.org/"), png_chunk(b"pHYs", struct.pack(">IIB", 2835, 2835, 1))], gradient=True)
    pic = ('<w:r><w:drawing><wp:inline><wp:extent cx="100" cy="100"/><wp:docPr id="2" name="图 2" descr="折线图"/><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/picture">'
           '<pic:pic><pic:nvPicPr><pic:cNvPr id="0" name="chart.png"/><pic:cNvPicPr/></pic:nvPicPr><pic:blipFill><a:blip r:embed="rId8"/></pic:blipFill></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>')
    c["docx_image"] = docx(wp(wr("插图："), pic), rl=[rel("rId8", "image", "media/chart.png")], extras=[("word/media/chart.png", meta_png)], title="带图")
    c["docx_hyperlinks"] = docx(
        wp('<w:hyperlink r:id="rId8" w:tooltip="官网"><w:r><w:t>公司官网</w:t></w:r></w:hyperlink>') + wp('<w:hyperlink w:anchor="_Toc1"><w:r><w:t>内部跳转</w:t></w:r></w:hyperlink>') +
        wp(field('HYPERLINK "https://www.example.com/a?b=1&amp;c=2"', "示例链接")), rl=[rel("rId8", "hyperlink", "https://www.example.com/", True)], title="链接")
    return c


# ------------------------------------------------------------------ XLSX

def xrow(r, *cells):
    return '<row r="%d">%s</row>' % (r, "".join(cells))


def xs(ref, idx):
    return '<c r="%s" t="s"><v>%d</v></c>' % (ref, idx)


def xn(ref, v, s=None):
    return '<c r="%s"%s><v>%s</v></c>' % (ref, ' s="%d"' % s if s is not None else "", v)


def xf(ref, f, v="0", t=None, s=None):
    return '<c r="%s"%s%s><f>%s</f><v>%s</v></c>' % (ref, ' t="%s"' % t if t else "", ' s="%d"' % s if s is not None else "", e(f), e(v))


def sst(*strings):
    return XH + '<sst %s count="%d" uniqueCount="%d">%s</sst>' % (NS_X, len(strings), len(strings), "".join("<si><t>%s</t></si>" % e(s) for s in strings))


STYLES = (XH + '<styleSheet %s><numFmts count="3"><numFmt numFmtId="164" formatCode="#,##0&quot;元&quot;"/><numFmt numFmtId="165" formatCode="000000000000000000"/>'
          '<numFmt numFmtId="166" formatCode="0.00%%"/></numFmts><fonts count="1"><font><sz val="11"/><name val="Calibri"/></font></fonts><fills count="1"><fill><patternFill patternType="none"/></fill></fills>'
          '<borders count="1"><border/></borders><cellStyleXfs count="1"><xf/></cellStyleXfs><cellXfs count="4"><xf numFmtId="0"/><xf numFmtId="164" applyNumberFormat="1"/><xf numFmtId="165" applyNumberFormat="1"/><xf numFmtId="166" applyNumberFormat="1"/></cellXfs></styleSheet>' % NS_X)


def xlsx(rows, strings=(), tail="", defined="", sheet_rels=(), extras=(), sheetname="Sheet1", title="", creator="", app="Microsoft Excel"):
    wbrels = [rel("rId1", "worksheet", "worksheets/sheet1.xml"), rel("rId2", "styles", "styles.xml"), rel("rId3", "sharedStrings", "sharedStrings.xml")]
    wb = XH + '<workbook %s><sheets><sheet name="%s" sheetId="1" r:id="rId1"/></sheets>%s</workbook>' % (NS_X, e(sheetname), "<definedNames>%s</definedNames>" % defined if defined else "")
    ws = XH + '<worksheet %s><sheetData>%s</sheetData>%s</worksheet>' % (NS_X, rows, tail)
    parts = [("[Content_Types].xml", XH + CT % MAIN["xlsx"]), ("_rels/.rels", rels(rel("rId1", "officeDocument", "xl/workbook.xml"),
                                                                                   rel("rId2", "http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties", "docProps/core.xml"))),
             ("xl/workbook.xml", wb), ("xl/_rels/workbook.xml.rels", rels(*wbrels)), ("xl/worksheets/sheet1.xml", ws), ("xl/styles.xml", STYLES),
             ("xl/sharedStrings.xml", sst(*strings)), ("docProps/core.xml", CORE % (e(title), e(creator), e(creator))), ("docProps/app.xml", APP % (e(app), ""))]
    if sheet_rels:
        parts.append(("xl/worksheets/_rels/sheet1.xml.rels", rels(*sheet_rels)))
    return zipped(parts + list(extras))


def xlsx_cases():
    c = {}
    c["xlsx_sum_if"] = xlsx(
        xrow(1, xs("A1", 0), xs("B1", 1), xs("C1", 2)) + xrow(2, xs("A2", 3), xn("B2", 1280.5, 1), xf("C2", 'IF(B2>1000,"达标","未达标")', "达标", "str")) +
        xrow(3, xs("A3", 4), xn("B3", 980, 1), xf("C3", 'IF(B3>1000,"达标","未达标")', "未达标", "str")) + xrow(4, xs("A4", 5), xf("B4", "SUM(B2:B3)", "2260.5", s=1)) +
        xrow(5, xs("A5", 6), xn("B5", 13800138000), xn("C5", 110105194912310021)),
        strings=["业务线", "收入", "评价", "华东", "华南", "合计", "联系电话（数字格式）"],
        tail='<headerFooter><oddHeader>&amp;C内部资料</oddHeader><oddFooter>&amp;C第 &amp;P 页，共 &amp;N 页</oddFooter></headerFooter>', title="季度收入", creator="财务部")
    c["xlsx_amp_formula"] = xlsx(
        xrow(1, xs("A1", 0), xn("B1", 100)) + xrow(2, xs("A2", 1), xn("B2", 250)) +
        xrow(3, xf("A3", '"合计："&SUM(B1:B2)', "合计：350", "str"), xf("B3", "SUM(B1:B2)", "350")) +
        xrow(4, xf("A4", '"第"&ROW()&"行 | 备注:"&TEXT(B3,"#,##0")', "第4行 | 备注:350", "str")), strings=["项目一", "项目二"], title="拼接公式")
    link_f = xf("B2", 'HYPERLINK("https://www.example.com/report?id=7","打开报告")', "打开报告", "str")
    c["xlsx_hyperlink"] = xlsx(
        xrow(1, xs("A1", 0)) + xrow(2, xs("A2", 1), link_f), strings=["网址", "报告"],
        tail='<hyperlinks><hyperlink ref="A2" r:id="rId1" display="官网" tooltip="打开官网"/><hyperlink ref="A3" location="Sheet1!A1" display="回到顶部"/></hyperlinks>',
        sheet_rels=[rel("rId1", "hyperlink", "https://www.example.com/", True)], title="链接")
    c["xlsx_header_codes"] = xlsx(
        xrow(1, xs("A1", 0)) + xrow(2, xn("A2", 1)),
        strings=["打印设置"],
        tail=('<headerFooter><oddHeader>&amp;L&amp;A&amp;C&amp;F&amp;R&amp;KFF0000&amp;"微软雅黑,Bold"&amp;12机密</oddHeader>'
              '<oddFooter>&amp;L&amp;D &amp;T&amp;C第&amp;P页&amp;R&amp;Z&amp;F</oddFooter></headerFooter>'), title="打印")
    c["xlsx_number_formats"] = xlsx(
        xrow(1, xs("A1", 0), xs("B1", 1)) + xrow(2, xn("A2", 123456789012345678, 2), xn("B2", 0.125, 3)) + xrow(3, xn("A3", 1234567, 1), xn("B3", 0.5, 3)),
        strings=["18 位编号", "占比"], title="数字格式")
    vml = ('<xml xmlns:v="urn:schemas-microsoft-com:vml" xmlns:o="urn:schemas-microsoft-com:office:office" xmlns:x="urn:schemas-microsoft-com:office:excel">\n'
           '<v:shapetype id="_x0000_t202" coordsize="21600,21600" o:spt="202" path="m,l,21600r21600,l21600,xe"><v:stroke joinstyle="miter"/><v:path gradientshapeok="t" o:connecttype="rect"/></v:shapetype>\n'
           '<v:shape id="_x0000_s1025" type="#_x0000_t202" style=\'position:absolute;margin-left:59.25pt;margin-top:1.5pt;width:108pt;height:59.25pt;z-index:1;visibility:hidden\' fillcolor="#ffffe1" o:insetmode="auto">'
           '<v:fill color2="#ffffe1"/><v:shadow on="t" color="black" obscured="t"/><v:path o:connecttype="none"/><v:textbox style=\'mso-direction-alt:auto\'><div style=\'text-align:left\'></div></v:textbox>'
           '<x:ClientData ObjectType="Note"><x:MoveWithCells/><x:SizeWithCells/><x:Anchor>\n1, 15, 0, 2, 3, 15, 4, 16</x:Anchor><x:AutoFill>False</x:AutoFill><x:Row>0</x:Row><x:Column>0</x:Column></x:ClientData></v:shape></xml>')
    vml_br = vml.replace("<div style='text-align:left'></div>", "<div style='text-align:left'>批注文字<br>第二行<br></div>")
    comments = (XH + '<comments %s><authors><author>张三</author></authors><commentList><comment ref="A1" authorId="0"><text><r><rPr><b/></rPr><t>张三:</t></r><r><t>请核对此处。</t></r></text></comment></commentList></comments>' % NS_X)
    c["xlsx_comments_vml"] = xlsx(
        xrow(1, xs("A1", 0)), strings=["带批注的单元格"], tail='<legacyDrawing r:id="rId2"/>',
        sheet_rels=[rel("rId1", "comments", "../comments1.xml"), rel("rId2", "vmlDrawing", "../drawings/vmlDrawing1.vml")],
        extras=[("xl/comments1.xml", comments), ("xl/drawings/vmlDrawing1.vml", vml_br)], title="批注")
    table_xml = (XH + '<table xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" id="1" name="Table1" displayName="Table1" ref="A1:C3" totalsRowShown="0">'
                 '<autoFilter ref="A1:C3"/><tableColumns count="3"><tableColumn id="1" name="产品"/><tableColumn id="2" name="销量"/><tableColumn id="3" name="含税"><calculatedColumnFormula>Table1[[#This Row],[销量]]*1.13</calculatedColumnFormula></tableColumn></tableColumns></table>')
    c["xlsx_table"] = xlsx(
        xrow(1, xs("A1", 0), xs("B1", 1), xs("C1", 2)) + xrow(2, xs("A2", 3), xn("B2", 10), xf("C2", "Table1[[#This Row],[销量]]*1.13", "11.3")) +
        xrow(3, xs("A3", 4), xn("B3", 20), xf("C3", "[@销量]*1.13", "22.6")) + xrow(4, xs("A4", 5), xf("B4", "SUM(Table1[销量])", "30")),
        strings=["产品", "销量", "含税", "苹果", "香蕉", "合计"], tail='<tableParts count="1"><tablePart r:id="rId1"/></tableParts>',
        sheet_rels=[rel("rId1", "table", "../tables/table1.xml")], extras=[("xl/tables/table1.xml", table_xml)], title="表格")
    c["xlsx_names_lambda"] = xlsx(
        xrow(1, xs("A1", 0), xn("B1", 5)) + xrow(2, xf("A2", "ADD2(B1)", "7")) + xrow(3, xf("A3", "LET(x,B1,f,LAMBDA(y,y*2),f(x))", "10")) +
        xrow(4, xf("A4", "_xlfn.XLOOKUP(5,B1:B1,B1:B1)", "5"), xf("B4", "_xlfn.TEXTJOIN(\",\",TRUE,A1:A2)", "a,b")),
        strings=["输入"], defined='<definedName name="ADD2">LAMBDA(n,n+2)</definedName><definedName name="税率">Sheet1!$B$1</definedName><definedName name="_xlnm.Print_Area" localSheetId="0">Sheet1!$A$1:$B$4</definedName>',
        title="命名公式")
    chart = (XH + '<c:chartSpace xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><c:chart>'
             '<c:title><c:tx><c:rich><a:bodyPr/><a:p><a:r><a:t>销量对比</a:t></a:r></a:p></c:rich></c:tx></c:title><c:plotArea><c:barChart><c:ser><c:idx val="0"/><c:tx><c:strRef><c:f>Sheet1!$B$1</c:f>'
             '<c:strCache><c:ptCount val="1"/><c:pt idx="0"><c:v>销量</c:v></c:pt></c:strCache></c:strRef></c:tx><c:cat><c:strRef><c:f>Sheet1!$A$2:$A$3</c:f><c:strCache><c:ptCount val="2"/>'
             '<c:pt idx="0"><c:v>苹果</c:v></c:pt><c:pt idx="1"><c:v>香蕉</c:v></c:pt></c:strCache></c:strRef></c:cat><c:val><c:numRef><c:f>Sheet1!$B$2:$B$3</c:f><c:numCache><c:formatCode>General</c:formatCode>'
             '<c:ptCount val="2"/><c:pt idx="0"><c:v>13800138000</c:v></c:pt><c:pt idx="1"><c:v>20</c:v></c:pt></c:numCache></c:numRef></c:val></c:ser></c:barChart></c:plotArea></c:chart></c:chartSpace>')
    drawing = (XH + '<xdr:wsDr xmlns:xdr="http://schemas.openxmlformats.org/drawingml/2006/spreadsheetDrawing" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" '
               'xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart" %s><xdr:twoCellAnchor><xdr:from><xdr:col>3</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>1</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:from>'
               '<xdr:to><xdr:col>9</xdr:col><xdr:colOff>0</xdr:colOff><xdr:row>15</xdr:row><xdr:rowOff>0</xdr:rowOff></xdr:to><xdr:graphicFrame macro=""><xdr:nvGraphicFramePr><xdr:cNvPr id="2" name="图表 1" descr="销量柱状图"/>'
               '<xdr:cNvGraphicFramePr/></xdr:nvGraphicFramePr><xdr:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/></xdr:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/chart"><c:chart r:id="rId1"/></a:graphicData></a:graphic></xdr:graphicFrame><xdr:clientData/></xdr:twoCellAnchor></xdr:wsDr>' % NS_R)
    c["xlsx_chart"] = xlsx(
        xrow(1, xs("A1", 0), xs("B1", 1)) + xrow(2, xs("A2", 2), xn("B2", 10)) + xrow(3, xs("A3", 3), xn("B3", 20)), strings=["产品", "销量", "苹果", "香蕉"],
        tail='<drawing r:id="rId1"/>', sheet_rels=[rel("rId1", "drawing", "../drawings/drawing1.xml")],
        extras=[("xl/drawings/drawing1.xml", drawing), ("xl/drawings/_rels/drawing1.xml.rels", rels(rel("rId1", "chart", "../charts/chart1.xml"))), ("xl/charts/chart1.xml", chart)], title="图表")
    c["xlsx_inline_rich"] = xlsx(
        xrow(1, '<c r="A1" t="inlineStr"><is><t>行内字符串</t></is></c>', '<c r="B1" t="inlineStr"><is><r><t>富</t></r><r><t>文本</t></r></is></c>') +
        xrow(2, xs("A2", 0), '<c r="B2" t="b"><v>1</v></c>', '<c r="C2" t="e"><v>#DIV/0!</v></c>'), strings=["普通"], title="多种类型")
    cf = ('<conditionalFormatting sqref="A1:A3"><cfRule type="expression" dxfId="0" priority="1"><formula>AND(A1&gt;10,ISNUMBER(A1))</formula></cfRule></conditionalFormatting>'
          '<dataValidations count="1"><dataValidation type="list" allowBlank="1" showInputMessage="1" showErrorMessage="1" errorTitle="错误" error="请选择列表中的值" promptTitle="提示" prompt="选择状态" sqref="B1"><formula1>"进行中,已完成,暂停"</formula1></dataValidation></dataValidations>')
    c["xlsx_validation_cf"] = xlsx(xrow(1, xn("A1", 5), xs("B1", 0)) + xrow(2, xf("A2", "A1*2", "10", s=None), xf("B2", "IFERROR(VLOOKUP(A1,A1:B1,2,FALSE),\"无\")", "无", "str")),
                                   strings=["进行中"], tail=cf, title="校验")
    return c


# ------------------------------------------------------------------ PPTX

def pptx(shapes, rl=(), extras=(), title="", creator=""):
    xml = XH + '<p:sld %s><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/>%s</p:spTree></p:cSld></p:sld>' % (NS_P, shapes)
    pres = XH + '<p:presentation %s><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId2"/></p:sldMasterIdLst><p:sldIdLst><p:sldId id="256" r:id="rId1"/></p:sldIdLst><p:sldSz cx="9144000" cy="6858000"/></p:presentation>' % NS_P
    master = (XH + '<p:sldMaster %s><p:cSld><p:spTree><p:sp><p:nvSpPr><p:cNvPr id="2" name="标题占位符 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr/>'
              '<p:txBody><a:bodyPr/><a:p><a:r><a:rPr lang="zh-CN"/><a:t>单击此处编辑母版标题样式</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sldMaster>' % NS_P)
    parts = [("[Content_Types].xml", XH + CT % MAIN["pptx"]), ("_rels/.rels", rels(rel("rId1", "officeDocument", "ppt/presentation.xml"))),
             ("ppt/presentation.xml", pres), ("ppt/_rels/presentation.xml.rels", rels(rel("rId1", "slide", "slides/slide1.xml"), rel("rId2", "slideMaster", "slideMasters/slideMaster1.xml"))),
             ("ppt/slides/slide1.xml", xml), ("ppt/slideMasters/slideMaster1.xml", master), ("ppt/theme/theme1.xml", THEME),
             ("docProps/core.xml", CORE % (e(title), e(creator), e(creator))), ("docProps/app.xml", APP % ("Microsoft Office PowerPoint", ""))]
    if rl:
        parts.append(("ppt/slides/_rels/slide1.xml.rels", rels(*rl)))
    return zipped(parts + list(extras))


def sp(i, name, *paras, ph=""):
    ps = "".join("<a:p>%s</a:p>" % "".join('<a:r><a:rPr lang="zh-CN"/><a:t>%s</a:t></a:r>' % e(t) for t in (p if isinstance(p, tuple) else (p,))) for p in paras)
    return ('<p:sp><p:nvSpPr><p:cNvPr id="%d" name="%s"/><p:cNvSpPr/><p:nvPr>%s</p:nvPr></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/>%s</p:txBody></p:sp>' % (i, e(name), ph, ps))


def pptx_cases():
    c = {}
    notes = (XH + '<p:notes %s><p:cSld><p:spTree><p:sp><p:nvSpPr><p:cNvPr id="2" name="备注占位符 1"/><p:cNvSpPr/><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr/>'
             '<p:txBody><a:bodyPr/><a:p><a:r><a:t>演讲备注：先讲背景，再讲数据，联系电话以名片为准。</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:notes>' % NS_P)
    c["pptx_notes"] = pptx(sp(2, "标题 1", "2026 年度回顾", ph='<p:ph type="title"/>') + sp(3, "内容占位符 2", "收入增长 12.5%", "利润率 25.6%", "客户满意度 98%"),
                           rl=[rel("rId5", "notesSlide", "../notesSlides/notesSlide1.xml")], extras=[("ppt/notesSlides/notesSlide1.xml", notes)], title="年度回顾", creator="战略部")
    cid = ('<a:extLst><a:ext uri="{FF2B5EF4-FFF2-40B4-BE49-F238E27FC236}"><a16:creationId xmlns:a16="http://schemas.microsoft.com/office/drawing/2014/main" id="{6F1B6B0A-3C4D-4E5F-8A9B-0123456789AB}"/></a:ext></a:extLst>')
    c["pptx_creation_id"] = pptx(
        '<p:sp><p:nvSpPr><p:cNvPr id="2" name="标题 1">%s</p:cNvPr><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:p><a:r><a:t>保存时带创建编号</a:t></a:r></a:p></p:txBody></p:sp>' % cid +
        '<p:extLst><p:ext uri="{BB962C8B-B14F-4D97-AF65-F5344CB8AC3E}"><p14:creationId xmlns:p14="http://schemas.microsoft.com/office/powerpoint/2010/main" val="3801380013"/></p:ext></p:extLst>', title="创建编号")
    c["pptx_hyperlinks"] = pptx(
        '<p:sp><p:nvSpPr><p:cNvPr id="2" name="链接"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:p><a:r><a:rPr><a:hlinkClick r:id="rId5" tooltip="官网"/></a:rPr><a:t>官网</a:t></a:r></a:p></p:txBody></p:sp>'
        '<p:sp><p:nvSpPr><p:cNvPr id="3" name="下一页"><a:hlinkClick r:id="" action="ppaction://hlinkshowjump?jump=nextslide"/></p:cNvPr><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr/><p:txBody><a:bodyPr/><a:p><a:r><a:t>下一页</a:t></a:r></a:p></p:txBody></p:sp>',
        rl=[rel("rId5", "hyperlink", "https://www.example.com/", True)], title="链接")
    tbl = ('<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="4" name="表格 3"/><p:cNvGraphicFramePr/><p:nvPr/></p:nvGraphicFramePr><p:xfrm><a:off x="0" y="0"/><a:ext cx="1" cy="1"/></p:xfrm>'
           '<a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblGrid><a:gridCol w="1000"/><a:gridCol w="1000"/></a:tblGrid>'
           '<a:tr h="100"><a:tc><a:txBody><a:bodyPr/><a:p><a:r><a:t>季度</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:bodyPr/><a:p><a:r><a:t>4111</a:t></a:r></a:p></a:txBody></a:tc></a:tr>'
           '<a:tr h="100"><a:tc><a:txBody><a:bodyPr/><a:p><a:r><a:t>Q1</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:bodyPr/><a:p><a:r><a:t>1111</a:t></a:r></a:p></a:txBody></a:tc></a:tr></a:tbl></a:graphicData></a:graphic></p:graphicFrame>')
    c["pptx_table"] = pptx(sp(2, "标题 1", "数据表") + tbl, title="表格")
    cm = (XH + '<p:cmLst xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cm authorId="0" dt="2026-12-16T08:00:00.000" idx="1"><p:pos x="10" y="10"/><p:text>这一页的图需要更新。</p:text></p:cm></p:cmLst>')
    au = (XH + '<p:cmAuthorLst xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cmAuthor id="0" name="王五" initials="WW" lastIdx="1" clrIdx="0"/></p:cmAuthorLst>')
    c["pptx_comments"] = pptx(sp(2, "标题 1", "带评论的幻灯片"), rl=[rel("rId5", "comments", "../comments/comment1.xml")],
                              extras=[("ppt/comments/comment1.xml", cm), ("ppt/commentAuthors.xml", au)], title="评论")
    pic = ('<p:pic><p:nvPicPr><p:cNvPr id="5" name="图片 4" descr="公司标志"/><p:cNvPicPr/><p:nvPr/></p:nvPicPr><p:blipFill><a:blip r:embed="rId6"/></p:blipFill><p:spPr/></p:pic>')
    c["pptx_picture"] = pptx(sp(2, "标题 1", "带图的幻灯片") + pic, rl=[rel("rId6", "image", "../media/image1.png")],
                             extras=[("ppt/media/image1.png", make_png(8, 8, chunks=[png_chunk(b"tEXt", b"Comment\x00Created with python-pptx")], gradient=True))], title="图片")
    c["pptx_two_paragraphs"] = pptx(sp(2, "文本框 1", ("第一段的", "两个片段"), "第二段 共 3801 项"), title="多段")
    return c


# ------------------------------------------------------------------ PDF

class PDF:
    def __init__(self):
        self.objs = {}
        self.n = 0

    def add(self, body, num=None):
        if num is None:
            self.n += 1
            num = self.n
        self.n = max(self.n, num)
        self.objs[num] = body
        return num

    def stream(self, d, data):
        if isinstance(data, str):
            data = data.encode("latin-1")
        return b"<< " + d.encode() + b" /Length %d >>\nstream\n" % len(data) + data + b"\nendstream"

    def build(self, root, info=None, extra_trailer=""):
        out = bytearray(b"%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
        off = {}
        for n in range(1, max(self.objs) + 1):
            if n not in self.objs:
                continue
            off[n] = len(out)
            body = self.objs[n]
            out += b"%d 0 obj\n" % n + (body if isinstance(body, bytes) else body.encode("latin-1")) + b"\nendobj\n"
        x = len(out)
        size = max(self.objs) + 1
        out += b"xref\n0 %d\n0000000000 65535 f \n" % size
        for n in range(1, size):
            out += (b"%010d 00000 n \n" % off[n]) if n in off else b"0000000000 65535 f \n"
        tr = "/Size %d /Root %d 0 R" % (size, root) + (" /Info %d 0 R" % info if info else "") + " " + extra_trailer
        out += ("trailer\n<< %s >>\nstartxref\n%d\n%%%%EOF\n" % (tr, x)).encode()
        return bytes(out)


def pdf_text(s):
    return "<FEFF" + "".join("%04X" % u for u in struct.unpack(">%dH" % (len(s.encode("utf-16-be")) // 2), s.encode("utf-16-be"))) + ">"


def esc(s):
    return s.replace("\\", "\\\\").replace("(", "\\(").replace(")", "\\)")


def simple_pdf(content, info="", catalog="", page_extra="", extra=None, fonts=None, pages=1):
    p = PDF()
    p.add("<< /Type /Catalog /Pages 2 0 R %s >>" % catalog, 1)
    kids = " ".join("%d 0 R" % (10 + i) for i in range(pages))
    p.add("<< /Type /Pages /Kids [%s] /Count %d >>" % (kids, pages), 2)
    fontres = fonts or "/F1 5 0 R"
    for i in range(pages):
        cn = 100 + i
        c = content if isinstance(content, str) else content[i]
        p.add("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents %d 0 R /Resources << /Font << %s >> >> %s >>" % (cn, fontres, page_extra), 10 + i)
        p.add(p.stream("", c), cn)
    p.add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>", 5)
    ino = None
    if info:
        ino = p.add("<< %s >>" % info, 6)
    for k, v in (extra or {}).items():
        p.add(v, k)
    return p.build(1, ino)


def lines_content(lines, x=72, y=780, size=12, lead=16):
    s = "BT /F1 %d Tf %d TL %d %d Td\n" % (size, lead, x, y)
    for l in lines:
        s += "(%s) Tj T*\n" % esc(l)
    return s + "ET"


def table_content(rows, xs_, y=700, size=10, lead=16):
    s = "BT /F1 %d Tf\n" % size
    for r, row in enumerate(rows):
        for x, cell in zip(xs_, row):
            s += "1 0 0 1 %d %d Tm (%s) Tj\n" % (x, y - lead * r, esc(cell))
    return s + "ET"


def matplotlib_pdf():
    """what matplotlib's pdf backend writes: Type3 fonts with CharProcs and a Differences encoding, Info with Creator and Producer"""
    p = PDF()
    p.add("<< /Type /Catalog /Pages 2 0 R >>", 1)
    p.add("<< /Type /Pages /Kids [3 0 R] /Count 1 >>", 2)
    p.add("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 460.8 345.6] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> /ExtGState << /A1 << /CA 1 /ca 1 >> >> >> >>", 3)
    chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
    names = {c: c for c in chars}
    names.update({" ": "space", ".": "period", "-": "hyphen"})
    glyphs = [(ord(c), n) for c, n in names.items()]
    glyphs.sort()
    first, last = glyphs[0][0], glyphs[-1][0]
    diffs = " ".join("%d /%s" % (code, n) for code, n in glyphs)
    cps = " ".join("/%s %d 0 R" % (n, 20 + i) for i, (code, n) in enumerate(glyphs))
    have = {code for code, _ in glyphs}
    widths = " ".join("500" if k in have else "0" for k in range(first, last + 1))
    p.add("<< /Type /Font /Subtype /Type3 /Name /DejaVuSans /FontBBox [-1021 -463 1793 1232] /FontMatrix [0.001 0 0 0.001 0 0] /CharProcs << %s >> "
          "/Encoding << /Type /Encoding /Differences [%s] >> /FirstChar %d /LastChar %d /Widths [%s] >>" % (cps, diffs, first, last, widths), 5)
    for i, _ in enumerate(glyphs):
        p.add(p.stream("", "500 0 0 0 500 700 d1\n0 0 500 700 re\nf"), 20 + i)
    content = ("1 0 0 1 0 0 cm\nBT\n/F1 12 Tf\n1 0 0 1 100 300 Tm\n(Sales 2026) Tj\nET\nBT\n/F1 10 Tf\n1 0 0 1 100 200 Tm\n(Q1) Tj\nET\nBT\n/F1 10 Tf\n1 0 0 1 200 200 Tm\n(Q2) Tj\nET\n"
               "0 0 0 RG\n100 100 m 300 100 l S")
    p.add(p.stream("", content), 4)
    info = p.add("<< /Producer (Matplotlib pdf backend v3.9.0) /Creator (Matplotlib v3.9.0, https://matplotlib.org) /CreationDate (D:20261216083000+00'00') >>", 9)
    return p.build(1, info)


def pdf_cases():
    c = {}
    c["pdf_matplotlib"] = matplotlib_pdf()
    xs_ = [72, 180, 290, 400]
    rows = [["Quarter", "A", "B", "C"], ["Q1", "4111", "1111", "1111"], ["Q2", "13800", "13800", "138"], ["Q3", "2260.50", "1680.65", "579.85"], ["Q4", "110105", "19491231", "002X"]]
    c["pdf_number_table"] = simple_pdf(table_content(rows, xs_), info="/Title (Number table) /Producer (ReportLab PDF Library - www.reportlab.com) /CreationDate (D:20261216083000+00'00')")
    c["pdf_report"] = simple_pdf(lines_content(["Quarterly report 2026 Q4", "", "Revenue grew 12.5% over the previous quarter.", "Contact the finance department for details.", "Page 1 of 1"]),
                                 info="/Title (Quarterly report) /Author (Finance) /Producer (md2pdf) /CreationDate (D:20261216083000Z)")
    c["pdf_outline_links"] = simple_pdf(
        lines_content(["Chapter one", "See the website."]), catalog="/Outlines 20 0 R /PageMode /UseOutlines", page_extra="/Annots [22 0 R]",
        extra={20: "<< /Type /Outlines /First 21 0 R /Last 21 0 R /Count 1 >>", 21: "<< /Title %s /Parent 20 0 R /Dest [10 0 R /Fit] >>" % pdf_text("第一章"),
               22: "<< /Type /Annot /Subtype /Link /Rect [72 760 200 780] /Border [0 0 0] /A << /S /URI /URI (https://www.example.com/a?b=1) >> >>"},
        info="/Title (Links) /Producer (ReportLab PDF Library)")
    c["pdf_pages_labels"] = simple_pdf([lines_content(["Page one text"]), lines_content(["Page two text"])], catalog="/PageLabels << /Nums [0 << /S /D /St 1 >>] >>", pages=2)
    xmp = ('<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?><x:xmpmeta xmlns:x="adobe:ns:meta/"><rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/" '
           'xmlns:xmp="http://ns.adobe.com/xap/1.0/"><rdf:Description rdf:about=""><dc:title><rdf:Alt><rdf:li xml:lang="x-default">Report</rdf:li></rdf:Alt></dc:title><xmp:CreatorTool>LaTeX with hyperref</xmp:CreatorTool></rdf:Description></rdf:RDF></x:xmpmeta><?xpacket end="w"?>')
    pp = simple_pdf(lines_content(["Document with XMP"]), catalog="/Metadata 30 0 R", extra={30: PDF().stream("/Type /Metadata /Subtype /XML", xmp)},
                    info="/Producer (pdfTeX-1.40.25) /Creator (LaTeX with hyperref) /Title (Report)")
    c["pdf_xmp"] = pp
    form = simple_pdf(lines_content(["Form with a text field"]), catalog="/AcroForm << /Fields [40 0 R] /NeedAppearances true /DA (/Helv 0 Tf 0 g) >>", page_extra="/Annots [40 0 R]",
                      extra={40: "<< /Type /Annot /Subtype /Widget /FT /Tx /T (name) /V (Zhang) /Rect [72 700 200 720] /F 4 /P 10 0 R >>"}, info="/Title (Form)")
    c["pdf_form"] = form
    c["pdf_text_annotation"] = simple_pdf(lines_content(["A note is attached."]), page_extra="/Annots [50 0 R]",
                                          extra={50: "<< /Type /Annot /Subtype /Text /Rect [72 700 90 718] /Contents (Please check the figures.) /T (Reviewer) /Open false >>"})
    c["pdf_linearized"] = linearized_pdf()
    return c


def linearized_pdf():
    offs = {}
    out = b""
    for _ in range(5):
        out, offs = _lin_layout(len(out), offs)
    return out


def _lin_layout(total, inn):
    b = bytearray(b"%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
    got = {}

    def obj(n, body):
        got[n] = len(b)
        b.extend(("%s 0 obj\n%s\nendobj\n" % (n, body)).encode("latin-1"))

    obj("6", "<< /Linearized 1 /L %010d /H [0 0] /O 8 /E 0 /N 1 /T 0 >>" % total)
    got["firstX"] = len(b)
    b.extend(("xref\n6 4\n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \n%010d 00000 n \ntrailer\n<< /Size 10 /Root 7 0 R /Prev %010d >>\nstartxref\n0\n%%%%EOF\n" %
              (got["6"], inn.get("7", 0), inn.get("8", 0), inn.get("9", 0), inn.get("mainX", 0))).encode())
    obj("7", "<< /Type /Catalog /Pages 2 0 R >>")
    obj("8", "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 9 0 R /Resources << /Font << /F1 5 0 R >> >> >>")
    c = lines_content(["A linearized (fast web view) document"]).encode()
    obj("9", (b"<< /Length %d >>\nstream\n" % len(c) + c + b"\nendstream").decode("latin-1"))
    obj("2", "<< /Type /Pages /Kids [8 0 R] /Count 1 >>")
    obj("5", "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
    got["mainX"] = len(b)
    b.extend(b"xref\n0 6\n0000000000 65535 f \n0000000000 65535 f \n")
    b.extend(b"%010d 00000 n \n" % got["2"] + b"0000000000 65535 f \n0000000000 65535 f \n" + b"%010d 00000 n \n" % got["5"])
    b.extend(("trailer\n<< /Size 10 /Root 7 0 R >>\nstartxref\n%d\n%%%%EOF\n" % inn.get("firstX", 0)).encode())
    return bytes(b), got


# ------------------------------------------------------------------ text, CSV, Markdown, images

def text_cases():
    c = {}
    c["md_report"] = ("# 季度报告\n\n本季度收入 **1,280.50** 万元，同比增长 12.5%。\n\n| 渠道 | 价格 | 数量 |\n|---|---:|---:|\n| 空运 | 12.5 | 4111 |\n| 海运 | 8.2 | 1111 |\n\n"
                      "- 要点一：联系人张经理\n- 要点二：下周评审\n\n> 引用：数据来自财务部。\n").encode()
    c["md_html_plain"] = ("# 说明\n\n<p align=\"center\"><b>加粗</b> 和 <i>斜体</i></p>\n\n<table><tr><td>单元格</td></tr></table>\n\n<details><summary>更多</summary>内容</details>\n\n"
                          "[官网](https://www.example.com/a?b=1) 与 [锚点](#top)\n\n![内嵌图](data:image/png;base64,iVBORw0KGgo=)\n\n![本地图](images/a.png)\n").encode()
    c["md_code"] = "# 代码示例\n\n```python\nprint('hello')\nx = 1 + 1\n```\n\n行内 `code` 与 &lt;script&gt; 的转义写法。\n".encode()
    c["md_numbers"] = "# 数据\n\n| 季度 | A | B | C |\n|---|---|---|---|\n| Q1 | 4111 | 1111 | 1111 |\n| Q2 | 13800 | 13800 | 138 |\n\n订单号 20261216-0001。\n".encode()
    c["md_front_matter"] = "---\ntitle: 季度报告\nauthor: 办公助手\n---\n\n# 正文\n\n第一段。\n\n第二段。\n".encode()
    c["md_links_refs"] = "# 参考\n\n见 [官网][site] 与 [文档][docs]。\n\n[site]: https://www.example.com/\n[docs]: https://docs.example.com/guide \"指南\"\n".encode()
    c["txt_notes"] = "会议记录\n\n时间：2026年12月16日\n地点：三楼会议室\n\n议题一：预算\n议题二：排期\n".encode()
    c["txt_crlf"] = "第一行\r\n第二行\r\n\r\n第四行\r\n".encode()
    c["txt_bom"] = "﻿带字节顺序标记的文本\n第二行\n".encode()
    c["txt_numbers"] = "订单 20261216-0001\n金额 1,280.50\n编号 4111 1111\n".encode()
    c["txt_wide"] = ("很长的一行：" + "内容" * 500 + "\n").encode()
    c["csv_basic"] = "名称,数量,单价\r\n苹果,10,3.5\r\n香蕉,20,2.25\r\n".encode()
    c["csv_bom_negative"] = "﻿项目,金额,备注\r\n收入,\"1,280.50\",\"含税, 已核对\"\r\n支出,-960.25,x-y\r\n差额,+320.25,\"他说\"\"好\"\"\"\r\n".encode()
    c["csv_quoted_newline"] = "编号,说明\n1,\"第一行\n第二行\"\n2,普通\n".encode()
    c["csv_numbers"] = "季度,A,B,C\nQ1,4111,1111,1111\nQ2,13800,13800,138\nQ3,-5,-1234.50,+1.2e3\nQ4,12%,-3.5%,-\n".encode()
    c["csv_dates"] = "日期,事件\n2026-12-16,发布\n2026/12/17,复盘\n".encode()
    c["csv_semicolon_text"] = "a;b\nplain text; more text\n".encode()
    return c


def image_cases():
    c = {}
    c["png_plain"] = make_png(1, 1)
    c["png_gradient"] = make_png(32, 32, color=2, gradient=True)
    c["png_text_chunk"] = make_png(8, 8, chunks=[png_chunk(b"tEXt", b"Software\x00Matplotlib version3.9.0, https://matplotlib.org/")], gradient=True)
    c["png_phys_gamma"] = make_png(16, 16, chunks=[png_chunk(b"gAMA", struct.pack(">I", 45455)), png_chunk(b"pHYs", struct.pack(">IIB", 2835, 2835, 1))], gradient=True)
    c["png_ztxt"] = make_png(8, 8, chunks=[png_chunk(b"zTXt", b"Comment\x00\x00" + zlib.compress(b"Created by a chart tool"))], gradient=True)
    c["jpg_jfif"] = make_jpeg()
    c["jpg_comment"] = make_jpeg([jseg(0xFE, "拍摄于办公室".encode())])
    exif = b"Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
    c["jpg_exif_orientation"] = make_jpeg([jseg(0xE1, exif)])
    c["jpg_adobe"] = make_jpeg([jseg(0xEE, b"Adobe\x00\x64\x00\x00\x00\x00\x01")])
    c["jpg_larger"] = make_jpeg(w=640, h=480)
    return c


def all_cases():
    out = []
    for fmt, fn in (("docx", docx_cases), ("xlsx", xlsx_cases), ("pptx", pptx_cases), ("pdf", pdf_cases), ("text", text_cases), ("image", image_cases)):
        for case, data in fn().items():
            ext = case.split("_")[0]
            out.append((case, ext, data))
    return out


def main(argv):
    if len(argv) != 2:
        sys.stderr.write("usage: gen.py OUTDIR\n")
        return 2
    os.makedirs(argv[1], exist_ok=True)
    manifest = []
    for case, ext, data in all_cases():
        name = case + "." + ext
        with open(os.path.join(argv[1], name), "wb") as f:
            f.write(data)
        manifest.append({"case": case, "name": name, "ext": ext})
    with open(os.path.join(argv[1], "manifest.json"), "w") as f:
        json.dump(manifest, f, indent=1, sort_keys=True)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
