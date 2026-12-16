package filecheck

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func sheetFormula(f string) []byte { return xlsx(fcell("A1", f), xo{}) }

// K24 (v2 §3 X1, X2; §6): active functions, unknown names, external workbook references and DDE are refused; the
// control rows must pass.
func TestActiveFunctionsAndExternalReferencesAreRefused(t *testing.T) {
	refuseF := map[string]string{
		"WEBSERVICE":     `WEBSERVICE("http://x/")`,
		"STOCKHISTORY":   `STOCKHISTORY("MSFT",TODAY()-30,TODAY())`,
		"PY":             `_xlws.PY("1+1")`,
		"COPILOT":        `_xlfn.COPILOT("x")`,
		"CUBEVALUE":      `CUBEVALUE("c","m")`,
		"CUBEMEMBER":     `CUBEMEMBER("c","m")`,
		"xludf":          `_xludf.MyFn(1)`,
		"FILTERXML":      `FILTERXML("<a/>","//a")`,
		"IMAGE":          `_xlfn.IMAGE("http://x/a.png")`,
		"RTD":            `RTD("prog","","t")`,
		"CALL":           `CALL("kernel32","Beep","JJ",1)`,
		"REGISTER":       `REGISTER("a.dll","f","A")`,
		"REGISTER.ID":    `REGISTER.ID("a.dll","f")`,
		"TRANSLATE":      `_xlfn.TRANSLATE("x","en")`,
		"DETECTLANG":     `_xlfn.DETECTLANGUAGE("x")`,
		"SQL.REQUEST":    `SQL.REQUEST("c")`,
		"unknown":        `FOOBAR(1)`,
		"mixed case":     `webservice("http://x/")`,
		"nested":         `IF(1,SUM(2,WEBSERVICE("u")),0)`,
		"hyperlink var":  `HYPERLINK(B1,"x")`,
		"hyperlink file": `HYPERLINK("file:///c:/x.exe","x")`,
		"external [1]":   `[1]Sheet1!A1`,
		"external [2]":   `SUM([2]Sheet1!A1:B2)`,
		"external unc":   `'\\srv\s\[a.xlsx]S'!A1`,
		"external path":  `'C:\dir\[a.xlsx]S'!A1`,
		"external http":  `'http://h/[a.xlsx]S'!A1`,
		"external name":  `[book.xlsx]Sheet1!A1`,
		"dde":            `cmd|' /c calc'!A0`,
		"dde no slash":   `soffice|'topic'!A0`,
	}
	for name, f := range refuseF {
		t.Run(name, func(t *testing.T) { refused(t, "xlsx", sheetFormula(f), "active_content", "xlsx.") })
	}
	t.Run("lambda name hides WEBSERVICE", func(t *testing.T) {
		d := xlsx(fcell("A1", `MYF("u")`), xo{defined: `<definedName name="MYF">LAMBDA(x,WEBSERVICE(x))</definedName>`})
		refused(t, "xlsx", d, "active_content", "xlsx.function")
	})
	t.Run("defined name with external reference", func(t *testing.T) {
		refused(t, "xlsx", xlsx(fcell("A1", "1"), xo{defined: `<definedName name="X">[1]Sheet1!$A$1</definedName>`}), "active_content", "xlsx.external")
	})
	for _, n := range []string{"Auto_Open", "_xlnm.Auto_Open", "auto_close", "Auto_Activate", "Auto_Deactivate"} {
		t.Run("defined name "+n, func(t *testing.T) {
			refused(t, "xlsx", xlsx(fcell("A1", "1"), xo{defined: `<definedName name="` + n + `">Sheet1!$A$1</definedName>`}), "active_content", "xlsx.autoopen")
		})
	}
	t.Run("conditional format and validation formulas are checked", func(t *testing.T) {
		tail := `<conditionalFormatting sqref="A1"><cfRule type="expression" priority="1"><formula>WEBSERVICE("u")</formula></cfRule></conditionalFormatting>`
		refused(t, "xlsx", xlsx(fcell("A1", "1"), xo{tail: tail}), "active_content", "xlsx.function")
		tail = `<dataValidations count="1"><dataValidation type="custom" sqref="A1"><formula1>[1]S!A1</formula1></dataValidation></dataValidations>`
		refused(t, "xlsx", xlsx(fcell("A1", "1"), xo{tail: tail}), "active_content", "xlsx.external")
	})
	t.Run("a shared formula body is checked", func(t *testing.T) {
		rows := `<row r="1"><c r="A1"><f t="shared" ref="A1:A2" si="0">WEBSERVICE("u")</f></c><c r="A2"><f t="shared" si="0"/></c></row>`
		refused(t, "xlsx", xlsx(rows, xo{}), "active_content", "xlsx.function")
	})
	t.Run("a chart reference is checked", func(t *testing.T) {
		chart := xmlH + `<c:chartSpace xmlns:c="http://schemas.openxmlformats.org/drawingml/2006/chart"><c:chart><c:plotArea><c:barChart><c:ser><c:val><c:numRef><c:f>[1]Sheet1!$A$1:$A$3</c:f></c:numRef></c:val></c:ser></c:barChart></c:plotArea></c:chart></c:chartSpace>`
		refused(t, "xlsx", xlsx(fcell("A1", "1"), xo{extras: []kv{{"xl/charts/chart1.xml", chart}}}), "active_content", "xlsx.external")
	})
	// the controls: none of these may be refused
	ok := []string{
		`SUM(A2:A9)`, `IF(A2>0,"yes","no")`, `="合计："&SUM(B2:B9)`, `Sheet1!A2+'My Sheet'!B3`, `[0]!A1`,
		`SUM(Table1[销量])`, `[@销量]*2`, `Table1[[#This Row],[销量]]`, `SUM(Table1[[#Data],[a]:[b]])`,
		`HYPERLINK("https://example.com/a","x")`, `HYPERLINK("mailto:a@b.c")`, `"a|b"`, `{1,2;3,4}`, `LET(f,LAMBDA(x,x+1),f(2))`,
		`_xlfn.CONCAT("a","b")`, `_xlfn.STDEV.S(A1:A5)`, `_xlfn._xlws.SORT(A1:A5)`, `TEXT(A1,"yyyy-mm-dd")`, `A1&"|"&B1`,
		`COUNTIF(A:A,"<>")`, `$A$1+$B$2`, `1E3+5%`, `#REF!`, `IFERROR(1/0,"n/a")`, `'a|b'!A1`,
	}
	for _, f := range ok {
		t.Run("ok "+f, func(t *testing.T) { okFull(t, "xlsx", sheetFormula(f)) })
	}
	t.Run("a defined LAMBDA is callable when its body is clean", func(t *testing.T) {
		okFull(t, "xlsx", xlsx(fcell("A1", `MYF(2)`), xo{defined: `<definedName name="MYF">LAMBDA(x,x*2)</definedName>`}))
	})
}

// K24 (v2 appendix 1): every function the recheck lists is allowed.
func TestEveryFunctionTheRecheckListsIsAllowed(t *testing.T) {
	b, err := os.ReadFile("testdata/xlsx_must_allow.txt")
	if err != nil {
		t.Fatal(err)
	}
	names := strings.Fields(string(b))
	if len(names) < 90 {
		t.Fatalf("the list has %d names", len(names))
	}
	var rows strings.Builder
	for i, n := range names {
		fmt.Fprintf(&rows, `<row r="%d"><c r="A%d"><f>%s(1)</f></c></row>`, i+1, i+1, n)
	}
	// the new functions of Excel are stored with the prefix; both writings must pass
	o := okFull(t, "xlsx", xlsx(rows.String(), xo{}))
	_ = o
	var pre strings.Builder
	for i, n := range names {
		switch n {
		case "CONCAT", "TEXTJOIN", "IFS", "SWITCH", "MAXIFS", "MINIFS", "XLOOKUP", "XMATCH", "UNIQUE", "SORT", "SORTBY", "FILTER", "SEQUENCE", "LET", "LAMBDA", "RANK.EQ", "STDEV.S":
			n = "_xlfn." + n
		}
		fmt.Fprintf(&pre, `<row r="%d"><c r="A%d"><f>%s(1)</f></c></row>`, i+1, i+1, n)
	}
	okFull(t, "xlsx", xlsx(pre.String(), xo{}))
	// and one at a time, so that a refusal names the function
	for _, n := range names {
		o := run(t, "xlsx", sheetFormula(n+"(1)"))
		if o.Verdict != "ok" {
			t.Errorf("%s is refused: %s %s", n, o.Verdict, o.Detail)
		}
	}
}

// R7 (v2 §6, §10 "没取的数据"): a phone number stored as a number is delivered and is not in the form.
func TestResidualNumericCellsAreNotRedacted(t *testing.T) {
	rows := `<row r="1"><c r="A1"><v>13800138000</v></c><c r="B1" t="n"><v>11010519491231002X</v></c><c r="C1" t="b"><v>1</v></c><c r="D1" t="e"><v>#DIV/0!</v></c></row>`
	o := okFull(t, "xlsx", xlsx(rows, xo{}))
	if strings.Contains(o.Full, "13800138000") || strings.Contains(o.Full, "1101051949") {
		t.Errorf("a number-typed value is in the form: %q", o.Full)
	}
}

// K24/X2 + K35 (v2 §4): only text-typed values are in the form; the formula literals are, each its own segment.
func TestXlsxTextValuesAndFormulaLiterals(t *testing.T) {
	rows := `<row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1" t="str"><f>"x"&amp;"y"</f><v>计算结果</v></c><c r="C1" t="inlineStr"><is><t>行内</t><r><t>文字</t></r></is></c><c r="D1"><f>"J2BL"&amp;"OCK"</f><v>1</v></c></row>`
	o := okFull(t, "xlsx", xlsx(rows, xo{sst: `<si><t>共享</t></si>`}))
	for _, w := range []string{"共享", "计算结果", "行内文字", "J2BL", "OCK", "x", "y"} {
		if !o.hasSeg(w) {
			t.Errorf("segment %q missing in %q", w, o.segs())
		}
	}
}

// the header and footer codes are taken out, each section is a segment (v2 §4 XLSX)
func TestXlsxHeaderFooterCodesAreRemovedPerSection(t *testing.T) {
	tail := `<headerFooter><oddHeader>&amp;L&amp;"微软雅黑,Bold"&amp;12机密&amp;C第 &amp;P 页&amp;R&amp;A &amp;F &amp;KFF0000&amp;D</oddHeader><oddFooter>&amp;C100&amp;&amp;200</oddFooter></headerFooter>`
	o := okFull(t, "xlsx", xlsx(fcell("A1", "1"), xo{tail: tail}))
	for _, w := range []string{"机密", "第  页", "100&200"} {
		if !o.hasSeg(w) {
			t.Errorf("segment %q missing in %q", w, o.segs())
		}
	}
	if o.has("&P") || o.has("FF0000") || o.has("微软雅黑") {
		t.Errorf("a code is in the form: %q", o.segs())
	}
}

// formatCode contributes its literal parts only (v2 §4; appendix 2)
func TestXlsxFormatCodeLiteralsOnly(t *testing.T) {
	styles := xmlH + `<styleSheet ` + nsX + `><numFmts count="4"><numFmt numFmtId="164" formatCode="#,##0&quot;元&quot;"/><numFmt numFmtId="165" formatCode="000000000000000000"/><numFmt numFmtId="166" formatCode="[$USD-409]#,##0.00;[Red]\(0.00\)\x"/><numFmt numFmtId="167" formatCode="@&quot;OCK&quot;"/></numFmts></styleSheet>`
	o := okFull(t, "xlsx", xlsx(fcell("A1", "1"), xo{extras: []kv{{"xl/styles.xml", styles}}}))
	for _, w := range []string{"元", "USD", "x", "OCK"} {
		if !o.has(w) {
			t.Errorf("literal %q missing in %q", w, o.segs())
		}
	}
	if o.has("000000") || o.has("#,##0") || o.has("Red") {
		t.Errorf("a placeholder or a condition is in the form: %q", o.segs())
	}
}
