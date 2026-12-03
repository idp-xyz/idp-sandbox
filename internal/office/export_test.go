package office_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// md2pdf --export (ADR-0001 D26; platform design delegated-delivery-and-export §6.5): the one parser, in the mode a model's
// text goes through before it becomes a member's file. These tests render for real, in the office image (the host has no
// reportlab or Noto font), with the repository's md2pdf mounted over the image's, so they test the code in this checkout.
// Every container is started with --rm, has no network, and carries a label with this run's random tag: nothing else is
// touched. Skipped without Docker or the image (IDP_SANDBOX_OFFICE_IMAGE, default idp-sandbox-office:dev).

const inspectPy = `
import json, sys
from pypdf import PdfReader
r = PdfReader(sys.argv[1])
uris, images = [], 0
for p in r.pages:
    for a in p.get("/Annots") or []:
        a = a.get_object()
        act = a.get("/A")
        uris.append(str(act.get_object().get("/URI")) if act else "annot:" + str(a.get("/Subtype")))
    res = p.get("/Resources")
    xo = res.get_object().get("/XObject") if res else None
    if xo:
        for k in xo.get_object():
            if xo.get_object()[k].get_object().get("/Subtype") == "/Image":
                images += 1
print(json.dumps({"pages": len(r.pages), "text": " ".join((p.extract_text() or "") for p in r.pages), "uris": uris, "images": images, "title": (r.metadata or {}).get("/Title")}, ensure_ascii=False))
`

var runTag = func() string { b := make([]byte, 6); _, _ = rand.Read(b); return hex.EncodeToString(b) }()

type exported struct {
	Exit   int
	Stderr string
	HasPDF bool
	Info   struct {
		Pages  int      `json:"pages"`
		Text   string   `json:"text"`
		Uris   []string `json:"uris"`
		Images int      `json:"images"`
		Title  string   `json:"title"`
	}
	Took time.Duration
	MD   string // the Markdown of --export-md
}

func officeImage(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker")
	}
	img := os.Getenv("IDP_SANDBOX_OFFICE_IMAGE")
	if img == "" {
		img = "idp-sandbox-office:dev"
	}
	if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
		t.Skip("office image not present: " + img)
	}
	return img
}

// export runs `md2pdf --export /w/in.md /w/out.pdf` in a throwaway container, killed after limit seconds, with the extra
// files in the work directory. It returns what came out.
func export(t *testing.T, markdown string, extra map[string][]byte, limit int) exported {
	t.Helper()
	return exportMode(t, "--export", "out.pdf", markdown, extra, limit)
}

// exportMD runs `md2pdf --export-md /w/in.md /w/out.md`: the same sanitising, emitted as Markdown.
func exportMD(t *testing.T, markdown string, limit int) exported {
	t.Helper()
	return exportMode(t, "--export-md", "out.md", markdown, nil, limit)
}

func exportMode(t *testing.T, flag, outName, markdown string, extra map[string][]byte, limit int) exported {
	t.Helper()
	img := officeImage(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "in.md"), []byte(markdown), 0o644))
	must(os.WriteFile(filepath.Join(dir, "inspect.py"), []byte(inspectPy), 0o644))
	for n, b := range extra {
		must(os.WriteFile(filepath.Join(dir, n), b, 0o644))
	}
	script := fmt.Sprintf(`cd /w; timeout -s KILL %d md2pdf %s /w/in.md /w/%s 2>/w/err; echo $? >/w/exit; [ -f /w/out.pdf ] && python3 -I /w/inspect.py /w/out.pdf >/w/info; true`, limit, flag, outName)
	start := time.Now()
	out, err := exec.Command("docker", "run", "--rm", "--network", "none", "--label", "idp-sandbox-dx-test="+runTag, "--user", fmt.Sprint(os.Getuid()),
		"-v", dir+":/w", "-v", tool(t, "md2pdf")+":/usr/local/bin/md2pdf:ro", "-m", "512m", img, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("docker: %v\n%s", err, out)
	}
	var r exported
	r.Took = time.Since(start)
	code, _ := os.ReadFile(filepath.Join(dir, "exit"))
	fmt.Sscan(strings.TrimSpace(string(code)), &r.Exit)
	e, _ := os.ReadFile(filepath.Join(dir, "err"))
	r.Stderr = string(e)
	if info, err := os.ReadFile(filepath.Join(dir, "info")); err == nil {
		r.HasPDF = true
		must(json.Unmarshal(info, &r.Info))
		r.Info.Text = strings.Join(strings.Fields(r.Info.Text), " ")
	}
	if outName == "out.md" {
		b, err := os.ReadFile(filepath.Join(dir, "out.md"))
		r.HasPDF = err == nil
		r.MD = string(b)
	}
	if _, err := os.Stat(filepath.Join(dir, outName)); (err == nil) != r.HasPDF {
		t.Fatalf("%s and its inspection disagree", outName)
	}
	return r
}

var onePixel, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

// E1: a picture is a visible placeholder and nothing is read from disk: not /etc/passwd, not a file: URL, not a relative
// path, not a picture that exists next to the Markdown, not a reference-style picture.
func TestExportE1PicturesArePlaceholdersAndNothingIsRead(t *testing.T) {
	md := strings.Join([]string{
		"# 图片", "",
		"行内 ![](/etc/passwd) 与 ![甲](file:///etc/hostname) 与 ![乙](../x) 与 ![丙][r] 结束。", "",
		"![丁](pic.png)", "",
		"![](/etc/passwd)", "",
		"[r]: /etc/passwd", "",
	}, "\n")
	r := export(t, md, map[string][]byte{"pic.png": onePixel}, 30)
	if r.Exit != 0 || !r.HasPDF {
		t.Fatalf("exit %d: %s", r.Exit, r.Stderr)
	}
	for _, want := range []string{"[图片：甲]", "[图片：乙]", "[图片：丙]", "[图片：丁]", "[图片]"} {
		if !strings.Contains(r.Info.Text, want) {
			t.Errorf("no placeholder %q in %q", want, r.Info.Text)
		}
	}
	for _, bad := range []string{"/etc/passwd", "root:", "file:", "../x", "pic.png"} {
		if strings.Contains(r.Info.Text, bad) {
			t.Errorf("the PDF shows %q: %q", bad, r.Info.Text)
		}
	}
	if r.Info.Images != 0 {
		t.Errorf("%d pictures were embedded", r.Info.Images)
	}
}

// E2: raw HTML is dropped (the tag and what a script or style holds), and a link is "text (url)" which is clickable only
// for http, https and mailto.
func TestExportE2HTMLIsDroppedAndOnlySafeLinksClick(t *testing.T) {
	md := strings.Join([]string{
		"# 链接", "",
		`<img src="http://evil.example/x.png"> 前 <b>粗</b> 后`, "",
		"<script>", "alert(1)", "</script>", "",
		"<style>p{x:y}</style>after", "",
		"[点我](javascript:alert(2)) [文件](file:///etc/passwd) [共享](smb://host/share) [数据](data:text/html,x) [大写](JaVaScRiPt:alert(3)) [空白](java\tscript:alert(4))", "",
		"[好](https://example.com/a?b=1) [邮](mailto:a@example.com) <https://auto.example/p> [相对](notes.md)", "",
		"```", "<script>kept in code</script>", "```", "",
	}, "\n")
	r := export(t, md, nil, 30)
	if r.Exit != 0 || !r.HasPDF {
		t.Fatalf("exit %d: %s", r.Exit, r.Stderr)
	}
	for _, bad := range []string{"<img", "evil.example", "<b>", "alert(", "p{x:y}", "javascript", "JaVaScRiPt", "file:", "smb:", "data:", "/etc/passwd"} {
		if strings.Contains(r.Info.Text, bad) {
			t.Errorf("the PDF shows %q: %q", bad, r.Info.Text)
		}
	}
	for _, want := range []string{"点我", "文件", "共享", "数据", "好 (https://example.com/a?b=1)", "邮 (mailto:a@example.com)", "https://auto.example/p", "相对", "<script>kept in code</script>", "前 粗 后", "after"} {
		if !strings.Contains(r.Info.Text, want) {
			t.Errorf("the PDF lacks %q: %q", want, r.Info.Text)
		}
	}
	sort.Strings(r.Info.Uris)
	want := []string{"https://auto.example/p", "https://example.com/a?b=1", "mailto:a@example.com"}
	if strings.Join(r.Info.Uris, " ") != strings.Join(want, " ") {
		t.Errorf("link annotations %v, want %v", r.Info.Uris, want)
	}
}

// E3: input over 256 KiB is refused (exit 3, no file), and exactly 256 KiB is not.
func TestExportE3InputOver256KiBIsRefused(t *testing.T) {
	line := strings.Repeat("字", 40) + "\n\n"
	over := strings.Repeat(line, (256<<10)/len(line)+2)
	r := export(t, over, nil, 30)
	if r.Exit != 3 || r.HasPDF || !strings.Contains(r.Stderr, "262144") {
		t.Fatalf("exit %d pdf=%v: %s", r.Exit, r.HasPDF, r.Stderr)
	}
	exact := "# x\n\n" + strings.Repeat("a", 256<<10-len("# x\n\n")-1) + "\n"
	if len(exact) != 256<<10 {
		t.Fatal(len(exact))
	}
	if r := export(t, exact, nil, 30); r.Exit == 3 {
		t.Fatalf("exactly 256 KiB refused: %s", r.Stderr)
	}
}

// E3: sixty pages of content stop at fifty, and the cap is applied as pages are emitted (showPage), so a document far
// longer than that costs no more than fifty-one pages of layout: no file is left, and the message names the cap.
func TestExportE3PageCapStopsInsideShowPage(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 7000; i++ { // more than 200 pages when set
		fmt.Fprintf(&b, "段落 %d 的内容。\n\n", i)
	}
	r := export(t, b.String(), nil, 40)
	if r.Exit != 4 || r.HasPDF || !strings.Contains(r.Stderr, "more than 50 pages (stopped while setting page 51)") {
		t.Fatalf("exit %d pdf=%v: %s", r.Exit, r.HasPDF, r.Stderr)
	}
	var s strings.Builder
	for i := 0; i < 1700; i++ { // about 55 pages
		fmt.Fprintf(&s, "短段 %d\n\n", i)
	}
	small := export(t, s.String(), nil, 40)
	if small.Exit == 0 && small.Info.Pages > 50 {
		t.Fatalf("a PDF of %d pages", small.Info.Pages)
	}
	// and a document of exactly the cap is fine
	var ok strings.Builder
	for i := 0; i < 600; i++ {
		fmt.Fprintf(&ok, "段 %d\n\n", i)
	}
	if r := export(t, ok.String(), nil, 40); r.Exit != 0 || r.Info.Pages > 50 {
		t.Fatalf("a small document: exit %d pages %d: %s", r.Exit, r.Info.Pages, r.Stderr)
	}
}

// E3: a huge table is cut to a bounded number of rows and columns, and says so.
func TestExportE3HugeTablesAreCapped(t *testing.T) {
	var b strings.Builder
	cols := 20
	row := func(f func(c int) string) {
		b.WriteString("|")
		for c := 0; c < cols; c++ {
			b.WriteString(f(c) + "|")
		}
		b.WriteString("\n")
	}
	row(func(c int) string { return fmt.Sprintf("c%d", c) })
	row(func(int) string { return "---" })
	for r := 0; r < 1200; r++ {
		row(func(c int) string { return fmt.Sprintf("r%dc%d", r, c) })
	}
	r := export(t, b.String(), nil, 40)
	if r.Exit != 0 || !r.HasPDF {
		t.Fatalf("exit %d: %s", r.Exit, r.Stderr)
	}
	for _, bad := range []string{"r1199c0", "r500c0", "c19", "c15"} {
		if regexp.MustCompile(`\b` + bad + `\b`).MatchString(r.Info.Text) {
			t.Errorf("%s is in the PDF", bad)
		}
	}
	if !strings.Contains(r.Info.Text, "省略") || !strings.Contains(r.Info.Text, "r0c0") {
		t.Errorf("no omission note, or no first row: %.300s", r.Info.Text)
	}
}

// E3: nesting is capped at a depth, in lists and in quotes, and a very deep quote is not a stack overflow.
func TestExportE3NestingIsCapped(t *testing.T) {
	python(t)
	dir := t.TempDir()
	var b strings.Builder
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "%s- item %d\n", strings.Repeat("  ", i), i)
	}
	in := filepath.Join(dir, "in.md")
	os.WriteFile(in, []byte(b.String()), 0o644)
	code, out := exits(t, tool(t, "md2pdf"), "--dump", "--export", in)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	var blocks []struct {
		Items []struct{ Level int }
	}
	if err := json.Unmarshal([]byte(out), &blocks); err != nil {
		t.Fatal(err)
	}
	deepest := 0
	for _, bl := range blocks {
		for _, it := range bl.Items {
			deepest = max(deepest, it.Level)
		}
	}
	if len(blocks) == 0 || deepest != 5 {
		t.Errorf("deepest list level %d, want the cap 5 (levels 0..5)", deepest)
	}
	os.WriteFile(in, []byte(strings.Repeat(">", 100000)+" x\n"), 0o644)
	if code, out := exits(t, tool(t, "md2pdf"), "--dump", "--export", in); code != 0 || strings.Contains(out, "Traceback") {
		t.Errorf("a quote 100000 deep: exit %d: %.300s", code, out)
	}
}

// E3: the inline pattern that backtracked without end (a quadratic scan: 60000 "[a](" kept a run for minutes) is read in
// pieces now and finishes, a PDF or a refusal, well inside the limit; and whatever the clock ends leaves no file (the
// output is renamed into place only when complete).
func TestExportE3FormerlyCatastrophicInputFinishesAndAnEndedRunLeavesNoFile(t *testing.T) {
	r := export(t, strings.Repeat("[a](", 60000)+"\n", nil, 8)
	if r.Exit == 137 || r.Took > 8*time.Second {
		t.Fatalf("exit %d after %s", r.Exit, r.Took)
	}
	// a run that the clock kills halfway (1 s for a document that takes longer to set) leaves no PDF under the name
	var b strings.Builder
	for i := 0; i < 6000; i++ {
		fmt.Fprintf(&b, "段落 %d 的内容 **x** [y](https://example.com/%d)。\n\n", i, i)
	}
	if k := export(t, b.String(), nil, 1); k.Exit == 137 && k.HasPDF {
		t.Fatal("a PDF was left by a killed run")
	}
}

// E5: a title comes from the front matter; the model's words are never an option of the command (the flags are not
// accepted in export mode).
func TestExportTakesTheTitleFromFrontMatterAndRefusesFlags(t *testing.T) {
	r := export(t, "---\ntitle: 季度 报告\n---\n\n正文\n", nil, 30)
	if r.Exit != 0 || r.Info.Title != "季度 报告" {
		t.Fatalf("exit %d title %q: %s", r.Exit, r.Info.Title, r.Stderr)
	}
	python(t)
	dir := t.TempDir()
	in := filepath.Join(dir, "in.md")
	os.WriteFile(in, []byte("x\n"), 0o644)
	for _, args := range [][]string{{"--export", in, filepath.Join(dir, "o.pdf"), "--title", "t"}, {"--export", "--landscape", in, filepath.Join(dir, "o.pdf")}, {"--export", in}} {
		if code, out := exits(t, append([]string{tool(t, "md2pdf")}, args...)...); code != 2 {
			t.Errorf("%v: exit %d: %s", args, code, out)
		}
	}
}

// D31 item 3: format md is the same sanitising, emitted as Markdown: pictures are placeholders, links that do not click
// are plain text, raw HTML is gone; code and ordinary Markdown stay.
func TestExportMarkdownIsSanitisedLikeThePDF(t *testing.T) {
	md := strings.Join([]string{
		"---", "title: 说明", "---", "",
		"# 标题 ![](/etc/passwd) ![甲](file:///etc/hostname) ![乙][r]", "",
		`<img src="http://evil.example/x.png"> 前 <b>粗</b> 后`, "",
		"<script>", "alert(1)", "</script>", "",
		"[点我](javascript:alert(2)) [文件](file:///etc/passwd) [数据](data:text/html,x) [相对](notes.md) [好](https://example.com/a) [邮](mailto:a@example.com) <https://auto.example/p>", "",
		"[r]: /etc/passwd", "",
		"- **粗** `<b>code</b>` 项", "",
		"```", "<script>kept</script> ![x](y)", "```", "",
	}, "\n")
	r := exportMD(t, md, 30)
	if r.Exit != 0 || !r.HasPDF {
		t.Fatalf("exit %d: %s", r.Exit, r.Stderr)
	}
	for _, bad := range []string{"/etc/passwd", "<img", "evil.example", "<b>粗", "alert(", "javascript", "file:", "data:", "notes.md", "[r]:"} {
		if strings.Contains(r.MD, bad) {
			t.Errorf("the Markdown holds %q:\n%s", bad, r.MD)
		}
	}
	for _, want := range []string{`\[图片\]`, `\[图片：甲\]`, `\[图片：乙\]`, "前 粗 后", "点我", "文件", "数据", "相对", "[好](https://example.com/a)", "[邮](mailto:a@example.com)", "<https://auto.example/p>",
		"**粗** `<b>code</b>` 项", "<script>kept</script> ![x](y)", "title: 说明"} {
		if !strings.Contains(r.MD, want) {
			t.Errorf("the Markdown lacks %q:\n%s", want, r.MD)
		}
	}
	if strings.Contains(r.MD, "](javascript") || strings.Contains(r.MD, "](file") {
		t.Error("an unsafe link survived")
	}
}

// D31 item 4: an adversarial input of 256 KiB for each pre-parse pattern is read in well under the run's limit. Each made a
// pool slot busy for the whole 20 s before (a quadratic scan).
func TestExportAdversarialInputsAreLinear(t *testing.T) {
	python(t)
	big := func(unit string) string { return strings.Repeat(unit, (256<<10)/len(unit)-40) }
	cases := map[string]string{
		"comments":      big("<!--"),
		"script blocks": big("<script>"),
		"style blocks":  big("<style >"),
		"strong":        big("**"),
		"strong words":  big("**a "),
		"triple":        big("*** "),
		"underscores":   big("__ "),
		"italic":        big("*a"),
		"strike":        big("~~a"),
		"code spans":    big("`a"),
		"links":         big("[a]("),
		"images":        big("![a]("),
		"autolinks":     big("<https://"),
		"tags":          big("<a "),
		"brackets":      big("["),
		"lines":         big("**x\n"),
		"cells":         "|a|b|\n|-|-|\n" + big("|**|**\n"),
		"list":          big("- **a\n"),
		"quote":         big("> **a\n"),
		"setext":        big("a\n"),
		"refs":          big("[a]: b\n"),
		"heading space": "# a" + strings.Repeat(" ", 250<<10) + "b\n",
		"heading hash":  "# a " + big("# "),
		"list continue": "- a\n" + big("x\n"),
		"list indent":   big("  - a\n"),
		"front matter":  "---\ntitle:" + big(" a") + "\n---\n",
		"hrule":         big("- ") + "x\n",
		"long row":      "|a|b|\n|-|-|\n" + big("|x") + "\n",
		"numbers":       big("1. "),
		"fence":         "```\n" + big("``` ") + "\n",
		"definitions":   big("[a]:") + "\n",
		"deep quote":    big(">"),
		"backslashes":   big("\\"),
		"entities":      big("&amp;"),
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "in.md")
	for name, text := range cases {
		os.WriteFile(in, []byte(text), 0o644)
		for _, args := range [][]string{{"--dump", "--export", in}, {"--export-md", in, filepath.Join(dir, "o.md")}} {
			start := time.Now()
			code, out := within(t, 2*time.Second, append([]string{tool(t, "md2pdf")}, args...)...)
			if took := time.Since(start); took > 2*time.Second || code != 0 {
				t.Errorf("%s %v: %s, exit %d %.200s", name, args[0], took, code, out)
			}
		}
	}
}

// D31 item 5: in the export mode the title comes from the front matter only (no first-heading or file-name fallback), and
// control, bidi and format characters never reach /Title.
func TestExportTitleOnlyFromFrontMatterAndCleaned(t *testing.T) {
	r := export(t, "---\ntitle: a\u202eb\u0007c\u001bd\u200be\u00adf\u2066g\u0085h\n---\n\n正文\n", nil, 30)
	if r.Exit != 0 || r.Info.Title != "abcdefgh" {
		t.Fatalf("exit %d title %q: %s", r.Exit, r.Info.Title, r.Stderr)
	}
	r = export(t, "# 第一个标题\n\n正文\n", nil, 30)
	if r.Exit != 0 || r.Info.Title != "" {
		t.Fatalf("a title without front matter: %q", r.Info.Title)
	}
}

// D31 item 7: a line that only looks like a reference definition is text; a real one (a URL or a path) is dropped. A link
// inside link text is text, not a second annotation.
func TestExportReferencesAndNestedLinks(t *testing.T) {
	md := "[注]: 见附录\n\n[1]: see the appendix\n\n[r]: https://evil.example/x \"t\"\n\n[s]: ./local.md\n\n[<https://evil.example/in>](https://good.example/out)\n\n[<mailto:a@b.c> x](javascript:alert(1))\n"
	r := export(t, md, nil, 30)
	if r.Exit != 0 {
		t.Fatalf("exit %d: %s", r.Exit, r.Stderr)
	}
	for _, want := range []string{"[注]: 见附录", "[1]: see the appendix"} {
		if !strings.Contains(r.Info.Text, want) {
			t.Errorf("%q was dropped: %q", want, r.Info.Text)
		}
	}
	for _, bad := range []string{"[r]:", "[s]:", "local.md"} {
		if strings.Contains(r.Info.Text, bad) {
			t.Errorf("a definition shows: %q", r.Info.Text)
		}
	}
	if len(r.Info.Uris) != 1 || r.Info.Uris[0] != "https://good.example/out" {
		t.Errorf("annotations %v, want only the outer link", r.Info.Uris)
	}
}

// within runs a command of the office image and kills it after d (plus a little), so that a slow one is a failure and not a hang.
func within(t *testing.T, d time.Duration, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d+time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "python3", args...).CombinedOutput()
	if err == nil {
		return 0, string(out)
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), string(out)
	}
	t.Fatal(err)
	return 0, ""
}

// The same, rendered: the adversarial inputs end (a PDF, or a refusal) well inside the run's 20 s, and none is killed.
func TestExportAdversarialInputsRenderInTime(t *testing.T) {
	rep := func(unit string) string { return strings.Repeat(unit, (250<<10)/len(unit)) }
	for name, text := range map[string]string{
		"links": rep("[a]("), "strong": rep("**a "), "comments": rep("<!--"), "scripts": rep("<script>"), "images": rep("![a]("),
		"one word": rep("abcdefghij"), "code line": "```\n" + strings.Repeat("x", 240000) + "\n```\n", "table cell": "|a|\n|-|\n|" + strings.Repeat("y", 240000) + "|\n",
		"bullet": "- " + rep("z "), "heading": "# " + strings.Repeat("h", 240000),
	} {
		r := export(t, text, nil, 20)
		if r.Exit == 137 || r.Took > 15*time.Second {
			t.Errorf("%s: exit %d after %s: %s", name, r.Exit, r.Took, r.Stderr)
		}
	}
}

// D31 item 3: what the pattern leaves over cannot become a live link in the Markdown that is delivered: a placeholder is
// escaped, every ]( left is escaped, an autolink of another scheme is text, a definition that is only words (or waits for its
// address on the next line) is no definition, and a line too long to read is made harmless as a whole.
func TestExportMarkdownLeftoversAreHarmless(t *testing.T) {
	md := strings.Join([]string{
		"![a][r](javascript:alert(8))", "",
		"[[x](https://ok.example)](javascript:alert(9))", "",
		"<javascript:alert(7)> <file:///etc/passwd> <https://fine.example>", "",
		"[ref]:", "javascript:alert(6)", "",
		"[注]: 见附录", "",
		"[t](<javascript:alert(5)> \"title\")", "",
		strings.Repeat("长行 ", 500) + "[b](file:///x) <img src=x onerror=alert(3)> ![c](/etc/passwd)", "",
	}, "\n")
	r := exportMD(t, md, 30)
	if r.Exit != 0 {
		t.Fatalf("exit %d: %s", r.Exit, r.Stderr)
	}
	live := regexp.MustCompile(`(^|[^\\])\[[^\]\n]*[^\\]\]\((javascript|file:|/etc|<)`) // an unescaped [ ... ]( to somewhere unsafe
	if live.MatchString(r.MD) {
		t.Errorf("a live link to somewhere unsafe:\n%.1500s", r.MD)
	}
	if regexp.MustCompile(`[^\\]\]\(javascript`).MatchString(r.MD) { // not even a piece of one is left to join an earlier [
		t.Errorf("a ](javascript is left:\n%.1500s", r.MD)
	}
	for _, bad := range []string{"<javascript", "<file:", "<img", "[ref]:", "[注]:"} {
		if strings.Contains(r.MD, bad) {
			t.Errorf("the Markdown holds %q:\n%.1500s", bad, r.MD)
		}
	}
	for _, want := range []string{`\[图片：a\]`, "<https://fine.example>", "[x](https://ok.example)", `[ref]\:`, `[注]\: 见附录`} {
		if !strings.Contains(r.MD, want) {
			t.Errorf("the Markdown lacks %q:\n%.1500s", want, r.MD)
		}
	}
}
