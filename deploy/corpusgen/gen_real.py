#!/usr/bin/env python3
"""The corpus of real producers (delivered-files-design-v2.md 附三.13): the files the office assistant's own tools write, made when the test
runs, never kept in the repository. It runs in the image of deploy/corpusgen with no network and writes OUT/<case>.<ext> and OUT/manifest.json
({case, name, ext, producer}). A case that cannot be made stops the run: a corpus with a hole in it would only look like a pass.

    python gen_real.py OUT
"""
import io
import os
import re
import sys
import json
import zipfile
import struct
import zlib

OUT = sys.argv[1]
os.makedirs(OUT, exist_ok=True)
MANIFEST = []
os.environ.setdefault("SOURCE_DATE_EPOCH", "1765872000")  # 2025-12-16: what carries a date is the same on every run
os.environ.setdefault("MPLBACKEND", "Agg")
os.environ.setdefault("MPLCONFIGDIR", "/tmp/mpl")


def add(case, ext, data, producer):
    name = "%s.%s" % (case, ext)
    with open(os.path.join(OUT, name), "wb") as f:
        f.write(data)
    MANIFEST.append({"case": case, "name": name, "ext": ext, "producer": producer})


def inject(pkg, parts=(), types=(), root_rels=(), rels_of=()):
    """a package with more parts: parts [(name, bytes)], content types [(Default ext | Override /part, type)], relationships of the package
    [(Id, Type, Target)], and relationships of other parts {part: [(Id, Type, Target)]}"""
    zin = zipfile.ZipFile(io.BytesIO(pkg))
    items = {i.filename: zin.read(i.filename) for i in zin.infolist()}
    order = [i.filename for i in zin.infolist()]
    ct = items["[Content_Types].xml"].decode("utf-8")
    add_ct = ""
    for key, typ in types:
        if key.startswith("/"):
            add_ct += '<Override PartName="%s" ContentType="%s"/>' % (key, typ)
        else:
            add_ct += '<Default Extension="%s" ContentType="%s"/>' % (key, typ)
    add_ct = "".join(c for c in re.findall(r"<(?:Default|Override)[^>]*/>", add_ct) if c not in ct)
    ct = ct.replace("</Types>", add_ct + "</Types>") if "</Types>" in ct else ct
    items["[Content_Types].xml"] = ct.encode("utf-8")

    def addrels(name, rs):
        old = items.get(name, b"").decode("utf-8")
        rs = [r for r in rs if 'Target="%s"' % r[2] not in old]  # a relationship the package has is not made twice
        if not rs:
            return
        cur = items.get(name, b'<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"></Relationships>').decode("utf-8")
        cur = cur.replace("</Relationships>", "".join('<Relationship Id="%s" Type="%s" Target="%s"/>' % r for r in rs) + "</Relationships>")
        if name not in items:
            order.append(name)
        items[name] = cur.encode("utf-8")

    if root_rels:
        addrels("_rels/.rels", root_rels)
    for part, rs in dict(rels_of).items():
        d, b = os.path.split(part)
        addrels((d + "/" if d else "") + "_rels/" + b + ".rels", rs)
    for n, b in parts:
        if n not in items:
            order.append(n)
        items[n] = b  # a part the package has is replaced
    out = io.BytesIO()
    with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
        for n in order:
            zi = zipfile.ZipInfo(n, (2025, 12, 16, 0, 0, 0))
            zi.compress_type = zipfile.ZIP_DEFLATED
            z.writestr(zi, items[n])
    return out.getvalue()


def ttf_bytes():
    import matplotlib
    with open(os.path.join(matplotlib.get_data_path(), "fonts", "ttf", "DejaVuSans.ttf"), "rb") as f:
        return f.read()


def png_bytes(w=64, h=48, text=None):
    from PIL import Image, PngImagePlugin
    im = Image.new("RGB", (w, h))
    px = im.load()
    for y in range(h):
        for x in range(w):
            px[x, y] = ((x * 4) % 256, (y * 5) % 256, ((x + y) * 3) % 256)
    b = io.BytesIO()
    info = None
    if text:
        info = PngImagePlugin.PngInfo()
        for k, v in text.items():
            info.add_text(k, v)
    im.save(b, "PNG", pnginfo=info)
    return b.getvalue()


def jpeg_bytes(w=64, h=48, exif_desc=None, quality=80):
    from PIL import Image
    im = Image.new("RGB", (w, h))
    px = im.load()
    for y in range(h):
        for x in range(w):
            px[x, y] = ((x * 3) % 256, (y * 6) % 256, ((x * y) % 256))
    b = io.BytesIO()
    kw = {}
    if exif_desc:
        ex = Image.Exif()
        ex[0x010E] = exif_desc
        kw["exif"] = ex.tobytes()
    im.save(b, "JPEG", quality=quality, **kw)
    return b.getvalue()


# ============================================================== python-docx
def docx_cases():
    from docx import Document
    from docx.shared import Inches, Pt
    from docx.oxml import OxmlElement
    from docx.oxml.ns import qn

    def save(d):
        b = io.BytesIO()
        d.save(b)
        return b.getvalue()

    def fld_runs(par, instr, result):
        for typ, extra in (("begin", None), (None, instr), ("separate", None), (None, result), ("end", None)):
            r = par.add_run()
            if typ:
                c = OxmlElement("w:fldChar")
                c.set(qn("w:fldCharType"), typ)
                r._r.append(c)
            elif extra is instr:
                it = OxmlElement("w:instrText")
                it.set(qn("xml:space"), "preserve")
                it.text = " %s " % instr
                r._r.append(it)
            else:
                r.text = result

    def core(d, title, author):
        d.core_properties.title = title
        d.core_properties.author = author
        d.core_properties.last_modified_by = author
        d.core_properties.comments = ""

    d = Document()
    core(d, "季度经营分析", "财务部")
    d.add_heading("2026 年第四季度经营分析报告", 1)
    d.add_paragraph("本报告汇总了各业务线的收入、成本与利润情况。联系人：张经理，部门邮箱以公司通讯录为准。")
    t = d.add_table(rows=4, cols=4)
    t.style = "Table Grid"
    for i, row in enumerate([["业务线", "收入（万元）", "成本（万元）", "利润（万元）"], ["华东", "1,280.50", "960.25", "320.25"], ["华南", "980.00", "720.40", "259.60"], ["合计", "2,260.50", "1,680.65", "579.85"]]):
        for j, v in enumerate(row):
            t.cell(i, j).text = v
    d.add_paragraph("同比增长 12.5%，环比增长 3.2%。")
    d.sections[0].header.paragraphs[0].text = "内部资料"
    fp = d.sections[0].footer.paragraphs[0]
    fp.add_run("第 ")
    fld_runs(fp, "PAGE", "1")
    fp.add_run(" 页")
    add("docx_pd_report", "docx", save(d), "python-docx")

    d = Document()
    core(d, "数字表", "办公助手")
    t = d.add_table(rows=4, cols=5)
    for i, row in enumerate([["季度", "A", "B", "C", "D"], ["Q1", "4111", "1111", "1111", "1111"], ["Q2", "13800", "13800", "138", "00"], ["Q3", "6222", "0202", "0001", "2345"]]):
        for j, v in enumerate(row):
            t.cell(i, j).text = v
    d.add_paragraph("以上为分栏数字，不是证件号。订单号 20261216-0001。")
    add("docx_pd_number_table", "docx", save(d), "python-docx")

    d = Document()
    core(d, "超链接", "办公助手")
    p = d.add_paragraph("参见 ")
    rid = d.part.relate_to("https://example.com/report?id=7&lang=zh", "http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink", is_external=True)
    h = OxmlElement("w:hyperlink")
    h.set(qn("r:id"), rid)
    r = OxmlElement("w:r")
    tt = OxmlElement("w:t")
    tt.text = "在线报告"
    r.append(tt)
    h.append(r)
    p._p.append(h)
    rid2 = d.part.relate_to("#_Toc185402761", "http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink", is_external=True)
    h2 = OxmlElement("w:hyperlink")
    h2.set(qn("r:id"), rid2)
    r2 = OxmlElement("w:r")
    t2 = OxmlElement("w:t")
    t2.text = "回到目录"
    r2.append(t2)
    h2.append(r2)
    p._p.append(h2)
    add("docx_pd_hyperlinks", "docx", save(d), "python-docx")

    # must be refused with phone redaction on (golden `expect`): a real mainland mobile number, in a paragraph and in a cell
    d = Document()
    core(d, "联系方式", "办公助手")
    d.add_paragraph("请致电 13812345678 联系张经理。")
    t = d.add_table(rows=1, cols=2)
    t.cell(0, 0).text, t.cell(0, 1).text = "手机", "13912345678"
    add("docx_pd_mobile_number", "docx", save(d), "python-docx")

    # must be refused with card redaction on (golden `expect`): a Luhn-valid number of a known issuer (UnionPay 62), grouped by four
    d = Document()
    core(d, "付款信息", "办公助手")
    d.add_paragraph("银行卡：6222 0212 3456 7894")
    add("docx_pd_card_number", "docx", save(d), "python-docx")

    d = Document()
    core(d, "带目录的文档", "办公助手")
    p = d.add_paragraph()
    fld_runs(p, 'TOC \\o "1-3" \\h \\z \\u', "目录")
    for i, (txt, bm) in enumerate([("第一章 概述", "_Toc185402761"), ("第二章 方案", "_Toc185402762")]):
        h = d.add_heading(txt, 1)
        s = OxmlElement("w:bookmarkStart")
        s.set(qn("w:id"), str(i))
        s.set(qn("w:name"), bm)
        e = OxmlElement("w:bookmarkEnd")
        e.set(qn("w:id"), str(i))
        h._p.insert(0, s)
        h._p.append(e)
        d.add_paragraph("正文内容。")
    p = d.add_paragraph()
    fld_runs(p, "PAGEREF _Toc185402761 \\h", "1")
    add("docx_pd_toc", "docx", save(d), "python-docx")

    d = Document()
    core(d, "日期域", "办公助手")
    p = d.add_paragraph("报告日期：")
    fld_runs(p, 'DATE \\@ "yyyy年M月d日"', "2026年12月16日")
    p = d.add_paragraph("编号：")
    fld_runs(p, "SEQ 编号 \\* ARABIC", "1")
    add("docx_pd_date_field", "docx", save(d), "python-docx")

    d = Document()
    core(d, "图片与列表", "办公助手")
    d.add_paragraph("要点一", style="List Bullet")
    d.add_paragraph("要点二", style="List Bullet")
    d.add_paragraph("步骤一", style="List Number")
    d.add_paragraph("步骤二", style="List Number")
    d.add_picture(io.BytesIO(png_bytes(96, 64, {"Comment": "示例图"})), width=Inches(2))
    d.add_page_break()
    d.add_paragraph("第二页的段落。")
    add("docx_pd_picture_lists", "docx", save(d), "python-docx")

    base = save(Document())
    d = Document()
    core(d, "内嵌字体", "办公助手")
    d.add_paragraph("文档里内嵌了一个 TrueType 字体。")
    ft = inject(save(d), parts=[("word/fonts/font1.ttf", ttf_bytes())], types=[("ttf", "application/x-font-ttf")],
                rels_of={"word/fontTable.xml": [("rIdF1", "http://schemas.openxmlformats.org/officeDocument/2006/relationships/font", "fonts/font1.ttf")]})
    add("docx_pd_embedded_ttf", "docx", ft, "python-docx")

    d = Document()
    core(d, "缩略图", "办公助手")
    d.add_paragraph("带缩略图的文档，缩略图后面补了 0 字节（在 Mac 上写出的文件）。")
    th = inject(save(d), parts=[("docProps/thumbnail.jpeg", jpeg_bytes(64, 48) + b"\x00" * 37)], types=[("jpeg", "image/jpeg")],
                root_rels=[("rIdT1", "http://schemas.openxmlformats.org/package/2006/relationships/metadata/thumbnail", "docProps/thumbnail.jpeg")])
    add("docx_pd_thumbnail_nul", "docx", th, "python-docx")

    d = Document()
    core(d, "共享库", "办公助手")
    d.add_paragraph("文档库里的文档带一个 SharePoint 的自定义 XML 部件。")
    pi = ('<?xml version="1.0" encoding="UTF-8" standalone="yes"?>\n<?mso-contentType?>'
          '<FormTemplates xmlns="http://schemas.microsoft.com/sharepoint/v3/contenttype/forms"><Display>DocumentLibraryForm</Display><Edit>DocumentLibraryForm</Edit>'
          '<New>DocumentLibraryForm</New></FormTemplates>').encode("utf-8")
    sp = inject(save(d), parts=[("customXml/item7.xml", pi)], rels_of={"word/document.xml": [("rIdS1", "http://schemas.openxmlformats.org/officeDocument/2006/relationships/customXml", "../customXml/item7.xml")]})
    add("docx_pd_sharepoint_pi", "docx", sp, "python-docx")


# ============================================================== openpyxl
def xlsx_cases():
    import openpyxl
    from openpyxl.comments import Comment
    from openpyxl.worksheet.datavalidation import DataValidation
    from openpyxl.worksheet.hyperlink import Hyperlink
    from openpyxl.worksheet.table import Table, TableStyleInfo
    from openpyxl.workbook.defined_name import DefinedName
    from openpyxl.chart import BarChart, Reference, Series
    from openpyxl.drawing.image import Image as XImage

    def save(wb):
        b = io.BytesIO()
        wb.save(b)
        return b.getvalue()

    def props(wb, title):
        wb.properties.title = title
        wb.properties.creator = "财务部"
        wb.properties.lastModifiedBy = "财务部"

    wb = openpyxl.Workbook()
    props(wb, "季度收入")
    ws = wb.active
    ws.title = "汇总"
    ws.append(["业务线", "收入", "成本", "利润"])
    for r in [("华东", 1280.5, 960.25), ("华南", 980, 720.4), ("华北", 760.75, 540.1)]:
        ws.append(list(r) + ["=B%d-C%d" % (ws.max_row + 1, ws.max_row + 1)])
    ws.append(["合计", "=SUM(B2:B4)", "=SUM(C2:C4)", "=SUM(D2:D4)"])
    ws["F1"] = '=IF(B5>2000,"达标","未达标")'
    for c in ("B", "C", "D"):
        for r in range(2, 6):
            ws["%s%d" % (c, r)].number_format = '#,##0"元"'
    ws.oddHeader.center.text = "第 &P 页"
    ws.oddFooter.left.text = "&A"
    ws.oddFooter.center.text = "&F"
    ws.oddFooter.right.text = "&KFF0000内部&K000000资料"
    add("xlsx_op_numbers", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook()
    props(wb, "连接公式")
    ws = wb.active
    ws["A1"], ws["B1"] = "项目", 100
    ws["B2"] = 250
    ws["A3"] = '="合计："&SUM(B1:B2)'
    ws["A4"] = '=CONCATENATE("共 ",COUNT(B1:B2)," 项")'
    ws["A5"] = '=TEXT(B1,"0.00")&" 元"'
    ws["A6"] = '=IFERROR(VLOOKUP("项目",A1:B2,2,FALSE),"无")'
    add("xlsx_op_concat_formula", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook()
    props(wb, "超链接")
    ws = wb.active
    ws.title = "Sheet1"
    wb.create_sheet("Sheet2")["A1"] = "第二页"
    ws["A1"], ws["A1"].hyperlink = "外部链接", "https://example.com/a?x=1&y=2"
    ws["A2"], ws["A2"].hyperlink = "工作簿内的链接", "#Sheet2!A1"
    ws["A3"] = "位置链接"
    ws["A3"].hyperlink = Hyperlink(ref="A3", location="Sheet2!A1", display="位置链接")
    ws["A4"] = '=HYPERLINK("https://example.com/b","公式链接")'
    add("xlsx_op_inworkbook_hyperlink", "xlsx", save(wb), "openpyxl")

    # must be refused when email redaction is on (golden `expect`): a mailto link carries an address
    wb = openpyxl.Workbook()
    props(wb, "邮件链接")
    ws = wb.active
    ws["A1"], ws["A1"].hyperlink = "联系我们", "mailto:a@example.com"
    add("xlsx_op_mailto_hyperlink", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook()
    props(wb, "图表")
    ws = wb.active
    ws.append(["月", "收入"])
    for i, v in enumerate([120, 135, 150, 142], 1):
        ws.append(["%d 月" % i, v])
    ch = BarChart()
    ch.title = "月收入"
    s = Series(Reference(ws, min_col=2, min_row=2, max_row=5), title="系列一")
    ch.series.append(s)
    ch.set_categories(Reference(ws, min_col=1, min_row=2, max_row=5))
    ws.add_chart(ch, "D2")
    add("xlsx_op_chart_literal_title", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook()
    props(wb, "批注与校验")
    ws = wb.active
    ws["A1"], ws["B1"] = "数量", 5
    ws["A1"].comment = Comment("请核对这个数字。", "审核人")
    dv = DataValidation(type="whole", operator="between", formula1="1", formula2="10", showInputMessage=True, promptTitle="提示标题", prompt="请输入 1 到 10", showErrorMessage=True, errorTitle="错误", error="超出范围")
    ws.add_data_validation(dv)
    dv.add("B1")
    wb.defined_names["税率"] = DefinedName("税率", attr_text="Sheet!$B$1")
    ws.append(["名称", "金额"])
    ws.append(["甲", 10])
    ws.append(["乙", 20])
    tab = Table(displayName="金额表", ref="A2:B4")
    tab.tableStyleInfo = TableStyleInfo(name="TableStyleMedium9", showRowStripes=True)
    ws.add_table(tab)
    add("xlsx_op_comments_validation", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook()
    props(wb, "带图片")
    ws = wb.active
    ws["A1"] = "图片在下面"
    im = XImage(io.BytesIO(png_bytes(80, 60)))
    ws.add_image(im, "A3")
    add("xlsx_op_image", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook()
    props(wb, "多行文字")
    ws = wb.active
    ws.append(["编号", "说明", "负责人"])
    for i in range(1, 801):
        ws.append([i, "第 %d 项的说明文字，含中文和 English words" % i, "负责人%d" % (i % 17)])
    add("xlsx_op_text_rows", "xlsx", save(wb), "openpyxl")

    wb = openpyxl.Workbook(write_only=True)
    ws = wb.create_sheet("大表")
    for r in range(1, 110001):
        ws.append([r * c for c in range(10)])
    add("xlsx_op_big_sheet_110k", "xlsx", save(wb), "openpyxl")


# ============================================================== python-pptx
def pptx_cases():
    from pptx import Presentation
    from pptx.util import Inches, Pt
    from pptx.chart.data import CategoryChartData
    from pptx.enum.chart import XL_CHART_TYPE
    from pptx.oxml.ns import qn

    def set_action(shape, action):  # python-pptx has no setter for these two kinds of action: the element is what PowerPoint writes
        c = shape._element.xpath(".//p:cNvPr")[0]
        c.append(c.makeelement(qn("a:hlinkClick"), {qn("r:id"): "", "action": action}))

    def save(p):
        b = io.BytesIO()
        p.save(b)
        return b.getvalue()

    def core(p, title):
        p.core_properties.title = title
        p.core_properties.author = "办公助手"
        p.core_properties.last_modified_by = "办公助手"

    p = Presentation()
    core(p, "演示文稿")
    s = p.slides.add_slide(p.slide_layouts[0])
    s.shapes.title.text = "2026 年度总结"
    s.placeholders[1].text = "财务部 · 报告人 张经理"
    s2 = p.slides.add_slide(p.slide_layouts[1])
    s2.shapes.title.text = "要点"
    tf = s2.placeholders[1].text_frame
    tf.text = "收入同比增长 12.5%"
    tf.add_paragraph().text = "成本控制在预算内"
    s2.notes_slide.notes_text_frame.text = "备注：数据来自财务系统，口径见附件。"
    add("pptx_pp_deck_notes", "pptx", save(p), "python-pptx")

    p = Presentation()
    core(p, "数字表")
    s = p.slides.add_slide(p.slide_layouts[5])
    s.shapes.title.text = "渠道数据"
    t = s.shapes.add_table(3, 3, Inches(0.5), Inches(1.5), Inches(8), Inches(2)).table
    for i, row in enumerate([["渠道", "价格", "数量"], ["空运", "12.5", "4111"], ["海运", "8.2", "1111"]]):
        for j, v in enumerate(row):
            t.cell(i, j).text = v
    add("pptx_pp_number_table", "pptx", save(p), "python-pptx")

    p = Presentation()
    core(p, "图片")
    s = p.slides.add_slide(p.slide_layouts[6])
    pic = s.shapes.add_picture(io.BytesIO(png_bytes(120, 80)), Inches(1), Inches(1), Inches(3))
    pic._element.nvPicPr.cNvPr.set("descr", "示例图片")
    add("pptx_pp_picture", "pptx", save(p), "python-pptx")

    p = Presentation()
    core(p, "图表")
    s = p.slides.add_slide(p.slide_layouts[5])
    s.shapes.title.text = "季度收入"
    cd = CategoryChartData()
    cd.categories = ["Q1", "Q2", "Q3", "Q4"]
    cd.add_series("收入", (120, 135, 150, 142))
    cd.add_series("成本", (90, 95, 100, 98))
    s.shapes.add_chart(XL_CHART_TYPE.COLUMN_CLUSTERED, Inches(0.5), Inches(1.5), Inches(8), Inches(4.5), cd)
    add("pptx_pp_chart_embedded_workbook", "pptx", save(p), "python-pptx")

    p = Presentation()
    core(p, "链接")
    s1 = p.slides.add_slide(p.slide_layouts[1])
    s1.shapes.title.text = "第一页"
    r = s1.placeholders[1].text_frame.paragraphs[0].add_run()
    r.text = "外部链接"
    r.hyperlink.address = "https://example.com/deck?id=1"
    s2 = p.slides.add_slide(p.slide_layouts[1])
    s2.shapes.title.text = "第二页"
    s2.shapes.title.click_action.target_slide = s1
    s3 = p.slides.add_slide(p.slide_layouts[1])
    s3.shapes.title.text = "第三页"
    set_action(s3.shapes.title, "ppaction://hlinkshowjump?jump=nextslide")
    s4 = p.slides.add_slide(p.slide_layouts[1])
    s4.shapes.title.text = "第四页"
    set_action(s4.shapes.title, "ppaction://noaction")
    add("pptx_pp_hyperlinks_jumps", "pptx", save(p), "python-pptx")

    p = Presentation()
    core(p, "内嵌字体")
    s = p.slides.add_slide(p.slide_layouts[0])
    s.shapes.title.text = "内嵌字体"
    f = inject(save(p), parts=[("ppt/fonts/font1.ttf", ttf_bytes())], types=[("ttf", "application/x-font-ttf")],
               rels_of={"ppt/presentation.xml": [("rIdF1", "http://schemas.openxmlformats.org/officeDocument/2006/relationships/font", "fonts/font1.ttf")]})
    add("pptx_pp_embedded_ttf", "pptx", f, "python-pptx")


# ============================================================== matplotlib, Pillow
def matplotlib_cases():
    import matplotlib
    matplotlib.use("Agg")
    import matplotlib.pyplot as plt

    def fig(kind):
        f, ax = plt.subplots(figsize=(4, 3))
        xs = list(range(1, 9))
        if kind == "line":
            ax.plot(xs, [x * x for x in xs], label="squares")
            ax.set_title("Quarterly revenue")
            ax.legend()
        elif kind == "bar":
            ax.bar(["Q1", "Q2", "Q3", "Q4"], [120, 135, 150, 142])
            ax.set_ylabel("revenue")
        elif kind == "scatter":
            ax.scatter(xs, [3 * x + (x % 3) for x in xs])
            ax.set_xlabel("x")
        elif kind == "pie":
            ax.pie([40, 30, 20, 10], labels=["a", "b", "c", "d"], autopct="%1.1f%%")
        else:
            ax.hist([1, 2, 2, 3, 3, 3, 4, 4, 5], bins=5)
        return f

    for i, kind in enumerate(["line", "bar", "scatter", "pie", "hist"]):
        for ft in (3, 42):
            if ft == 42 and kind not in ("line", "bar"):
                continue
            matplotlib.rcParams["pdf.fonttype"] = ft
            f = fig(kind)
            b = io.BytesIO()
            f.savefig(b, format="pdf", metadata={"Title": "Chart %s" % kind, "Author": "matplotlib", "CreationDate": None, "ModDate": None})
            plt.close(f)
            add("pdf_mpl_%s_type%d" % (kind, ft), "pdf", b.getvalue(), "matplotlib")
    for kind in ["line", "bar", "scatter", "pie"]:
        f = fig(kind)
        b = io.BytesIO()
        f.savefig(b, format="png", dpi=60)
        plt.close(f)
        add("png_mpl_%s" % kind, "png", b.getvalue(), "matplotlib")
    for kind in ["line", "bar", "pie"]:
        f = fig(kind)
        b = io.BytesIO()
        f.savefig(b, format="jpg", dpi=60)
        plt.close(f)
        add("jpg_mpl_%s" % kind, "jpg", b.getvalue(), "matplotlib")


def pillow_cases():
    add("png_pil_plain", "png", png_bytes(64, 48), "Pillow")
    add("png_pil_text_chunks", "png", png_bytes(64, 48, {"Comment": "示例注释", "Author": "办公助手", "Description": "带文字块的 PNG"}), "Pillow")
    add("png_pil_large", "png", png_bytes(800, 600), "Pillow")
    add("jpg_pil_plain", "jpg", jpeg_bytes(64, 48), "Pillow")
    add("jpg_pil_exif", "jpg", jpeg_bytes(64, 48, exif_desc="拍摄于办公室"), "Pillow")
    add("jpg_pil_quality", "jpg", jpeg_bytes(320, 240, quality=95), "Pillow")


# ============================================================== reportlab, pypdf
def reportlab_cases():
    from reportlab import rl_config
    rl_config.invariant = 1
    from reportlab.lib.pagesizes import A4
    from reportlab.pdfgen import canvas
    from reportlab.pdfbase import pdfmetrics
    from reportlab.pdfbase.cidfonts import UnicodeCIDFont
    from reportlab.platypus import SimpleDocTemplate, Table, Paragraph, Spacer
    from reportlab.lib.styles import getSampleStyleSheet
    pdfmetrics.registerFont(UnicodeCIDFont("STSong-Light"))

    def cv(draw, title="Report"):
        b = io.BytesIO()
        c = canvas.Canvas(b, pagesize=A4, pageCompression=1)
        c.setTitle(title)
        c.setAuthor("办公助手")
        c.setSubject("测试")
        draw(c)
        c.save()
        return b.getvalue()

    def basic(c):
        c.setFont("Helvetica", 14)
        c.drawString(72, 760, "Quarterly report 2026")
        c.setFont("Helvetica", 11)
        for i, line in enumerate(["Revenue grew 12.5% year on year.", "Costs stayed within the budget.", "Order 20261216-0001 shipped."]):
            c.drawString(72, 730 - 16 * i, line)
        c.showPage()

    add("pdf_rl_basic", "pdf", cv(basic), "reportlab")

    def cjk(c):
        c.setFont("STSong-Light", 14)
        c.drawString(72, 760, "2026 年第四季度经营分析报告")
        c.drawString(72, 736, "收入 1,280.50 万元，同比增长 12.5%。")
        c.showPage()

    add("pdf_rl_cjk", "pdf", cv(cjk, "经营分析"), "reportlab")

    def bookmarks(c):
        for i, name in enumerate(["第一章 概述", "第二章 方案", "第三章 预算"]):
            key = "ch%d" % i
            c.bookmarkPage(key)
            c.addOutlineEntry(name, key, level=0)
            c.setFont("STSong-Light", 14)
            c.drawString(72, 760, name)
            c.showPage()

    add("pdf_rl_bookmarks", "pdf", cv(bookmarks, "书签"), "reportlab")

    def links(c):
        c.setFont("Helvetica", 12)
        c.drawString(72, 740, "See the online report")
        c.linkURL("https://example.com/report?id=7", (72, 735, 250, 752), relative=0)
        c.showPage()

    add("pdf_rl_links", "pdf", cv(links), "reportlab")

    b = io.BytesIO()
    doc = SimpleDocTemplate(b, pagesize=A4, title="Numbers")
    st = getSampleStyleSheet()
    data = [["Quarter", "A", "B", "C", "D"], ["Q1", "4111", "1111", "1111", "1111"], ["Q2", "13800", "13800", "138", "00"], ["Q3", "6222", "0202", "0001", "2345"], ["Total", "1,280.50", "960.25", "320.25", "2260.50"]]
    doc.build([Paragraph("Number table", st["Title"]), Spacer(1, 12), Table(data)])
    add("pdf_rl_number_table", "pdf", b.getvalue(), "reportlab")

    def form(c):
        c.setFont("Helvetica", 12)
        c.drawString(72, 740, "Name:")
        c.acroForm.textfield(name="name", tooltip="Name", x=120, y=730, width=200, height=20, value="Zhang San")
        c.showPage()

    add("pdf_rl_acroform", "pdf", cv(form), "reportlab")


def pypdf_cases():
    from pypdf import PdfReader, PdfWriter
    from pypdf.annotations import Link
    from reportlab import rl_config
    rl_config.invariant = 1
    from reportlab.pdfgen import canvas

    def page_pdf(n, text):
        b = io.BytesIO()
        c = canvas.Canvas(b)
        for i in range(n):
            c.setFont("Helvetica", 14)
            c.drawString(72, 750, "%s %d" % (text, i + 1))
            c.showPage()
        c.save()
        return PdfReader(io.BytesIO(b.getvalue()))

    def out(w):
        b = io.BytesIO()
        w.write(b)
        return b.getvalue()

    w = PdfWriter()
    w.append(page_pdf(3, "Chapter"))
    w.add_outline_item("Chapter one", 0)
    w.add_outline_item("Chapter two", 1)
    w.add_metadata({"/Title": "Two bookmarks", "/Author": "pypdf"})
    add("pdf_py_two_bookmarks", "pdf", out(w), "pypdf")

    w = PdfWriter()
    w.append(page_pdf(4, "Section"))
    p1 = w.add_outline_item("Part", 0)
    w.add_outline_item("Part A", 1, parent=p1)
    w.add_outline_item("Part B", 2, parent=p1)
    w.add_outline_item("Appendix", 3)
    add("pdf_py_nested_outline", "pdf", out(w), "pypdf")

    w = PdfWriter()
    w.append(page_pdf(2, "First"))
    w.append(page_pdf(2, "Second"))
    w.add_metadata({"/Title": "Merged", "/Subject": "merge"})
    add("pdf_py_merge", "pdf", out(w), "pypdf")

    w = PdfWriter()
    w.append(page_pdf(1, "Links"))
    w.add_annotation(page_number=0, annotation=Link(rect=(70, 740, 200, 760), url="https://example.com/doc"))
    add("pdf_py_link", "pdf", out(w), "pypdf")

    w = PdfWriter()
    w.append(page_pdf(2, "Compressed"))
    w.compress_identical_objects()
    for pg in w.pages:
        pg.compress_content_streams()
    add("pdf_py_compressed", "pdf", out(w), "pypdf")


def main():
    for fn in (docx_cases, xlsx_cases, pptx_cases, matplotlib_cases, pillow_cases, reportlab_cases, pypdf_cases):
        fn()
    with open(os.path.join(OUT, "manifest.json"), "w") as f:
        json.dump(MANIFEST, f, ensure_ascii=False, indent=1)
    print(len(MANIFEST), "files")


if __name__ == "__main__":
    main()
