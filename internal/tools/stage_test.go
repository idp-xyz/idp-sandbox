package tools

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"idp-sandbox/internal/filecheck"
	"idp-sandbox/internal/files"
	"idp-sandbox/internal/sandbox"
)

// Staged delivery through the tools (delivered-files-design-v2.md sections 2.2, 6, 7), written before the code.

func stagedRig(t *testing.T, tweak func(*sandbox.Config)) *exportRig {
	t.Helper()
	r := newRig(t, true, func(c *sandbox.Config) {
		c.StagedDelivery, c.FilecheckImage = true, "filecheck-img"
		if tweak != nil {
			tweak(c)
		}
	})
	r.m.SetCheckRunner(func(_ context.Context, _ string, s string, _ []byte) ([]byte, error) {
		b, _ := json.Marshal(map[string]any{"v": 1, "sha256": s, "verdict": "ok", "detail": "", "checked": "text", "full": "line one\x1eline two"})
		return b, nil
	})
	return r
}

func (r *exportRig) workspace(t *testing.T, who string) string {
	t.Helper()
	return callAs(t, r.ts, who, "sandbox_create", nil)["structuredContent"].(map[string]any)["workspaceId"].(string)
}

func (r *exportRig) put(id, p string, data []byte) { r.be.files["idp-sbx-"+id+"/"+p] = data }

func (r *exportRig) stageFile(t *testing.T, who, id, p, name string, args map[string]any) map[string]any {
	t.Helper()
	a := map[string]any{"workspaceId": id, "path": p, "target": "output"}
	if name != "" {
		a["name"] = name
	}
	for k, v := range args {
		a[k] = v
	}
	return callAs(t, r.ts, who, "sandbox_export_file", a)
}

func staged(t *testing.T, res map[string]any) map[string]any {
	t.Helper()
	sd, _ := res["structuredContent"].(map[string]any)["stagedDelivery"].(map[string]any)
	if sd == nil {
		t.Fatalf("no stagedDelivery in %v", res)
	}
	return sd
}

func (r *exportRig) commit(t *testing.T, who string, sd map[string]any, tweak func(map[string]any)) map[string]any {
	t.Helper()
	a := map[string]any{"stage": sd["stage"], "sha256": sd["sha256"], "name": sd["name"], "target": ticket("acme", who, "write")}
	if tweak != nil {
		tweak(a)
	}
	return callAs(t, r.ts, who, "sandbox_delivery_commit", a)
}

func sum(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

// a package the structural check takes: content types, relationships and a main part
func validDocx(t *testing.T, extra map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(n, d string) {
		w, _ := zw.Create(n)
		_, _ = w.Write([]byte(d))
	}
	const hdr = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"
	add("[Content_Types].xml", hdr+`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`)
	add("_rels/.rels", hdr+`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`)
	add("word/document.xml", hdr+`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>hi</w:t></w:r></w:p></w:body></w:document>`)
	for n, d := range extra {
		add(n, d)
	}
	_ = zw.Close()
	return buf.Bytes()
}

// a one-revision PDF with its xref table right
func validPDF() []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	var offs []int
	for _, o := range []string{"1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n", "2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n", "3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 9 9] >>\nendobj\n"} {
		offs = append(offs, b.Len())
		b.WriteString(o)
	}
	x := b.Len()
	b.WriteString("xref\n0 4\n0000000000 65535 f \n")
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", x)
	return b.Bytes()
}

// M12: the flag off, the catalogues are what they were.
func TestStagedDeliveryOffKeepsTheCatalogueAsItWas(t *testing.T) {
	for _, g := range []string{"testdata/catalog_plain.json", "testdata/catalog_office_files.json"} {
		want, err := os.ReadFile(g)
		if err != nil {
			t.Fatal(err)
		}
		var got string
		if strings.Contains(g, "plain") {
			got = toolNames(t, server(t, &fake{files: map[string][]byte{}}))
		} else {
			got = toolNames(t, newRig(t, false, func(c *sandbox.Config) { c.StagedDelivery = false; c.FilecheckImage = "x" }).ts)
		}
		if got != string(want) {
			t.Errorf("%s changed:\n got %s", g, got)
		}
	}
	// with the document export on and the flag off: no stage tools, and the tools as before
	l := toolNames(t, newRig(t, true, nil).ts)
	for _, n := range []string{"sandbox_delivery_commit", "sandbox_delivery_discard"} {
		if strings.Contains(l, n) {
			t.Errorf("%s is offered with the flag off", n)
		}
	}
}

// The catalogue of an instance that stages is pinned too: a change in it is a drift the gateway blocks.
func TestTheStagedCatalogueIsPinned(t *testing.T) {
	got := toolNames(t, stagedRig(t, nil).ts)
	var l struct {
		Result struct{ Tools []map[string]any } `json:"result"`
	}
	if err := json.Unmarshal([]byte(got), &l); err != nil {
		t.Fatal(err)
	}
	names := map[string]map[string]any{}
	for _, x := range l.Result.Tools {
		names[x["name"].(string)] = x
	}
	for _, n := range []string{"sandbox_delivery_commit", "sandbox_delivery_discard", "sandbox_export_file", "document_export"} {
		if names[n] == nil {
			t.Fatalf("%s is not offered", n)
		}
	}
	const golden = "testdata/catalog_staged.json"
	if os.Getenv("IDP_UPDATE_GOLDEN") == "1" {
		_ = os.WriteFile(golden, []byte(got), 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("the staged catalogue changed:\n got %s", got)
	}
	// the commit tool: stage and target carry their markers, nothing else is accepted
	commit, _ := json.Marshal(names["sandbox_delivery_commit"]["inputSchema"])
	want2 := `{"additionalProperties":false,"properties":{"name":{"maxLength":200,"minLength":1,"type":"string"},"sha256":{"pattern":"^[0-9a-f]{64}$","type":"string"},"stage":{"format":"idp-delivery-commit","pattern":"^[0-9a-f]{32}$","type":"string"},"target":{"description":"The run's write ticket.","format":"idp-delivery","maxLength":8192,"minLength":1,"type":"string"}},"required":["stage","sha256","name","target"],"type":"object"}`
	if string(commit) != want2 {
		t.Errorf("commit schema:\n got %s\nwant %s", commit, want2)
	}
	discard, _ := json.Marshal(names["sandbox_delivery_discard"]["inputSchema"])
	if string(discard) != `{"additionalProperties":false,"properties":{"stage":{"format":"idp-delivery-discard","pattern":"^[0-9a-f]{32}$","type":"string"}},"required":["stage"],"type":"object"}` {
		t.Errorf("discard schema: %s", discard)
	}
	// the two export tools take what they took
	for _, n := range []string{"sandbox_export_file", "document_export"} {
		props := names[n]["inputSchema"].(map[string]any)["properties"].(map[string]any)
		if props["target"].(map[string]any)["format"] != "idp-delivery" {
			t.Errorf("%s: target is not marked idp-delivery", n)
		}
	}
	if !strings.Contains(names["sandbox_export_file"]["description"].(string), "checked") {
		t.Errorf("the description does not say the file is checked")
	}
}

// removal row: the stage delivers nothing, and what is delivered is what was staged, whatever the workspace holds by then (K5)
func TestAStageDeliversNothingAndTheCommitDeliversTheStagedBytes(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	orig := []byte("the checked text\n")
	r.put(id, "out/a.txt", orig)
	res := r.stageFile(t, "bob", id, "out/a.txt", "a.txt", nil)
	if res["isError"] != nil {
		t.Fatalf("%v", res)
	}
	sd := staged(t, res)
	if r.ws.delivered != nil || r.ws.name != "" {
		t.Fatal("staging delivered")
	}
	if sd["verdict"] != "ok" || sd["name"] != "a.txt" || sd["sha256"] != sum(orig) || sd["size"] != float64(len(orig)) || sd["mediaType"] != "text/plain" || sd["checked"] != "text" ||
		!regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(sd["stage"].(string)) {
		t.Fatalf("%v", sd)
	}
	if forms, _ := sd["forms"].(map[string]any); forms["full"] != "line one\x1eline two" || len(forms) != 1 {
		t.Fatalf("forms %v", sd["forms"])
	}
	for _, k := range []string{"stage", "sha256", "name", "size", "mediaType", "verdict", "forms", "checked"} {
		if _, ok := sd[k]; !ok {
			t.Errorf("stagedDelivery has no %s", k)
		}
	}
	if _, ok := sd["detail"]; ok { // HOST's contract: a detail is 1 to 64 characters when it is there
		t.Errorf("an empty detail is written: %v", sd)
	}
	if len(sd) != 8 {
		t.Errorf("stagedDelivery has unexpected fields: %v", sd)
	}
	if textOf(res) != fmt.Sprintf("staged %d bytes for checking", len(orig)) {
		t.Errorf("text %q", textOf(res))
	}
	// the member's run changes the file after the check
	r.put(id, "out/a.txt", []byte("changed after the check\n"))
	c := r.commit(t, "bob", sd, nil)
	if c["isError"] != nil {
		t.Fatalf("%v", c)
	}
	if !bytes.Equal(r.ws.delivered, orig) || r.ws.name != "a.txt" {
		t.Fatalf("delivered %q as %q", r.ws.delivered, r.ws.name)
	}
	d := c["structuredContent"].(map[string]any)["deliveredFile"].(map[string]any)
	if d["ref"] != "file-out" || d["name"] != "a.txt" || d["size"] != float64(len(orig)) || d["mediaType"] != "text/plain" {
		t.Fatalf("%v", d)
	}
	if !strings.HasPrefix(textOf(c), "delivered a.txt (") {
		t.Errorf("text %q", textOf(c))
	}
}

// K8: an old HOST puts a ticket into target; the stage tools take the literal output only
func TestAStageToolRefusesATicketAsTarget(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	for name, target := range map[string]string{"a write ticket": ticket("acme", "bob", "write"), "a read ticket": ticket("acme", "bob", "read")} {
		res := r.stageFile(t, "bob", id, "a.txt", "a.txt", map[string]any{"target": target})
		if res["isError"] != true || codeOf(res) != "needs_staged_host" {
			t.Errorf("%s: %v", name, res)
		}
		res = callAs(t, r.ts, "bob", "document_export", map[string]any{"markdown": "x", "name": "n.pdf", "target": target})
		if res["isError"] != true || codeOf(res) != "needs_staged_host" {
			t.Errorf("document_export, %s: %v", name, res)
		}
	}
	if res := r.stageFile(t, "bob", id, "a.txt", "a.txt", map[string]any{"target": "elsewhere"}); res["isError"] != true || codeOf(res) != "invalid_input" {
		t.Errorf("another target: %v", res)
	}
	if r.ws.delivered != nil || r.be.runCount() != 0 {
		t.Error("something was done for a ticket-shaped target")
	}
}

// a name the cleaning would change is refused when staging as it is when delivering (D257)
func TestStagedExportStillRefusesAMemberNameTheCleaningWouldChange(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	for _, n := range []string{"J2BL​OCK.txt", "../x.txt", "x.txt ", ".x.txt"} {
		if res := r.stageFile(t, "bob", id, "a.txt", n, nil); res["isError"] != true {
			t.Errorf("%q: %v", n, res)
		}
	}
	if res := r.stageFile(t, "bob", id, "a.txt", "", nil); res["isError"] != nil || staged(t, res)["name"] != "a.txt" {
		t.Errorf("a derived name: %v", res)
	}
}

// B1 refusals are results the HOST reads (a verdict), not errors; nothing of the file's own names comes out (K12); nothing is kept
func TestARefusalIsAVerdictWithAWordOfTheClosedList(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "out/a.docx", validDocx(t, map[string]string{"word/SECRET-NAME-J2BLOCK.dat": "x"}))
	res := r.stageFile(t, "bob", id, "out/a.docx", "a.docx", nil)
	if res["isError"] != nil {
		t.Fatalf("a refusal of the content is an error: %v", res)
	}
	sd := staged(t, res)
	if sd["verdict"] != "active_content" || sd["detail"] != "ooxml.part.unknown" || sd["forms"] != nil || sd["checked"] != nil {
		t.Fatalf("%v", sd)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "J2BLOCK") {
		t.Fatalf("the file's name is in the answer: %s", raw)
	}
	if c := r.commit(t, "bob", sd, nil); c["isError"] != true || codeOf(c) != "stage_gone" {
		t.Errorf("a refused file can be committed: %v", c)
	}
	// the extractor's refusal likewise, and a detail it makes up is "other"
	r.m.SetCheckRunner(func(_ context.Context, _ string, s string, _ []byte) ([]byte, error) {
		return []byte(`{"v":1,"sha256":"` + s + `","verdict":"active_content","detail":"the member's own file name J2BLOCK.docx"}`), nil
	})
	r.put(id, "b.txt", []byte("x"))
	sd = staged(t, r.stageFile(t, "bob", id, "b.txt", "b.txt", nil))
	if sd["verdict"] != "active_content" || sd["detail"] != "other" {
		t.Errorf("%v", sd)
	}
}

// K10: what is encoded stays under 6 MiB, escaped characters counted; the text itself under 4 MiB
func TestEncodedFormsAreBounded(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	run := func(full string) map[string]any {
		r.m.SetCheckRunner(func(_ context.Context, _ string, s string, _ []byte) ([]byte, error) {
			// as the extractor writes it: "<" and every other printable character raw, a control character as \u00XX
			var b strings.Builder
			for _, c := range full {
				if c < 0x20 {
					fmt.Fprintf(&b, "\\u%04x", c)
				} else {
					b.WriteRune(c)
				}
			}
			return []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text","full":"` + b.String() + `"}`), nil
		})
		return staged(t, r.stageFile(t, "bob", id, "a.txt", "a.txt", nil))
	}
	// 4 MiB of "<": one byte each as the extractor writes it, six once Go escapes them: 24 MiB on the wire
	if sd := run(strings.Repeat("<", 4<<20)); sd["verdict"] != "too_large" || sd["forms"] != nil {
		t.Errorf("an encoding of 24 MiB: %v", sd["verdict"])
	}
	// the text over 4 MiB
	if sd := run(strings.Repeat("a", 4<<20+1)); sd["verdict"] != "too_large" {
		t.Errorf("text over 4 MiB: %v", sd["verdict"])
	}
	// control characters are six bytes each in both encodings: 1.2 million of them are 7.2 MB written and 7.2 MB again, over both bounds
	if sd := run(strings.Repeat("\x01", 1100000)); sd["verdict"] != "too_large" {
		t.Errorf("1.1 million control characters: %v", sd["verdict"])
	}
	// and the answer is what Go's json.Marshal gives, under 6 MiB
	sd := run(strings.Repeat("a", 4<<20))
	if sd["verdict"] != "ok" {
		t.Fatalf("4 MiB of plain text: %v", sd["verdict"])
	}
	if b, _ := json.Marshal(sd); len(b) > 6<<20 {
		t.Errorf("%d bytes", len(b))
	}
}

// K4 through the tools: another member's stage is gone, and the answer does not say whether it exists
func TestAStageOfAnotherMemberIsGone(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	sd := staged(t, r.stageFile(t, "bob", id, "a.txt", "a.txt", nil))
	c := r.commit(t, "eve", sd, nil)
	missing := r.commit(t, "eve", map[string]any{"stage": strings.Repeat("0", 32), "sha256": sd["sha256"], "name": "a.txt"}, nil)
	if c["isError"] != true || codeOf(c) != "stage_gone" || textOf(c) != textOf(missing) {
		t.Fatalf("%v / %v", c, missing)
	}
	if r.ws.delivered != nil {
		t.Fatal("delivered")
	}
}

// K6, K7 through the tools, with the codes the HOST keys on
func TestCommitCodes(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	sd := staged(t, r.stageFile(t, "bob", id, "a.txt", "a.txt", nil))
	if c := r.commit(t, "bob", sd, func(a map[string]any) { a["target"] = "output" }); c["isError"] != true || codeOf(c) != "no_delivery" {
		t.Errorf("without a ticket: %v", c)
	}
	if c := r.commit(t, "bob", sd, func(a map[string]any) { a["target"] = ticket("acme", "eve", "write") }); c["isError"] != true || codeOf(c) != "no_delivery" {
		t.Errorf("another's ticket: %v", c)
	}
	first := r.commit(t, "bob", sd, nil)
	again := r.commit(t, "bob", sd, nil)
	if first["isError"] != nil || again["isError"] != nil || fmt.Sprint(first["structuredContent"]) != fmt.Sprint(again["structuredContent"]) {
		t.Fatalf("%v / %v", first, again)
	}
	// another hash voids
	id2 := r.workspace(t, "bob")
	r.put(id2, "b.txt", []byte("y"))
	sd2 := staged(t, r.stageFile(t, "bob", id2, "b.txt", "b.txt", nil))
	if c := r.commit(t, "bob", sd2, func(a map[string]any) { a["sha256"] = strings.Repeat("b", 64) }); c["isError"] != true || codeOf(c) != "stage_mismatch" {
		t.Errorf("another hash: %v", c)
	}
	if c := r.commit(t, "bob", sd2, nil); c["isError"] != true || codeOf(c) != "stage_gone" {
		t.Errorf("after a mismatch: %v", c)
	}
	// strict arguments: nothing else is accepted
	if res := callAs(t, r.ts, "bob", "sandbox_delivery_commit", map[string]any{"stage": sd["stage"], "sha256": sd["sha256"], "name": "a.txt", "target": ticket("acme", "bob", "write"), "extra": 1}); res["isError"] != true {
		t.Errorf("an extra property: %v", res)
	}
}

// the discard: idempotent, never an error, a commit after it finds nothing
func TestDiscardIsIdempotentAndTheCommitAfterItIsGone(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	sd := staged(t, r.stageFile(t, "bob", id, "a.txt", "a.txt", nil))
	for i := 0; i < 2; i++ {
		if d := callAs(t, r.ts, "bob", "sandbox_delivery_discard", map[string]any{"stage": sd["stage"]}); d["isError"] != nil {
			t.Fatalf("%v", d)
		}
	}
	if d := callAs(t, r.ts, "bob", "sandbox_delivery_discard", map[string]any{"stage": strings.Repeat("1", 32)}); d["isError"] != nil {
		t.Fatalf("an unknown stage: %v", d)
	}
	if c := r.commit(t, "bob", sd, nil); codeOf(c) != "stage_gone" {
		t.Fatalf("%v", c)
	}
}

// document_export stages as well; its render is charged once, not twice
func TestDocumentExportStagesAndIsChargedOnce(t *testing.T) {
	r := stagedRig(t, func(c *sandbox.Config) { c.MaxStagesPerOwner = 20; c.MaxStages = 20 })
	pdf := validPDF()
	r.be.run = func(s sandbox.RunSpec, b *expBE) (sandbox.RunResult, error) {
		b.mu.Lock()
		b.files[s.Workspace+"/out.pdf"] = pdf
		b.mu.Unlock()
		return sandbox.RunResult{Stdout: "wrote", Duration: time.Millisecond}, nil
	}
	exp := func(who string) map[string]any {
		return callAs(t, r.ts, who, "document_export", map[string]any{"markdown": "# t", "name": "报告.pdf", "target": "output"})
	}
	res := exp("bob")
	if res["isError"] != nil {
		t.Fatalf("%v", res)
	}
	sd := staged(t, res)
	if sd["name"] != "报告.pdf" || sd["mediaType"] != "application/pdf" || sd["sha256"] != sum(pdf) || sd["verdict"] != "ok" || r.ws.delivered != nil {
		t.Fatalf("%v delivered=%v", sd, r.ws.delivered != nil)
	}
	if c := r.commit(t, "bob", sd, nil); c["isError"] != nil || !bytes.Equal(r.ws.delivered, pdf) || r.ws.name != "报告.pdf" {
		t.Fatalf("%v", c)
	}
	for i := 1; i < 6; i++ {
		if res := exp("bob"); res["isError"] != nil {
			t.Fatalf("export %d: %v", i+1, res)
		}
	}
	if res := exp("bob"); res["isError"] != true || codeOf(res) != "rate_limited" {
		t.Fatalf("the seventh: %v", res)
	}
	// a name the HOST did not make the way ExportName does is refused as it was
	if res := callAs(t, r.ts, "eve", "document_export", map[string]any{"markdown": "x", "name": "no extension", "target": "output"}); res["isError"] != true || codeOf(res) != "invalid_input" {
		t.Errorf("%v", res)
	}
}

// the same capacity codes the HOST's loop guard keys on
func TestStageCapacityAndRateCodes(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	staged(t, r.stageFile(t, "bob", id, "a.txt", "a.txt", nil))
	staged(t, r.stageFile(t, "bob", id, "a.txt", "b.txt", nil))
	if res := r.stageFile(t, "bob", id, "a.txt", "c.txt", nil); res["isError"] != true || codeOf(res) != "capacity" {
		t.Errorf("a third stage: %v", res)
	}
}

// M12 and the import: a file that comes in is not held to the rules of a file that goes out
func TestImportIsNotHeldToTheDeliveryRules(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	in := docx(t, "an old-style package with no content types") // the import takes it
	if _, ref := files.CheckDelivery("in.docx", in); ref == nil {
		t.Fatal("the delivery rules take a package without content types")
	}
	r.ws.in, r.ws.inName = in, "in.docx"
	res := callAs(t, r.ts, "bob", "sandbox_import_file", map[string]any{"workspaceId": id, "source": ticket("acme", "bob", "read"), "path": "in/in.docx"})
	if res["isError"] != nil {
		t.Fatalf("%v", res)
	}
}

// the detail in every answer is of the closed vocabulary
func TestARefusalDetailInTheResultIsOfTheClosedList(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	known := map[string]bool{}
	for _, d := range filecheck.Vocabulary() {
		known[d] = true
	}
	for name, data := range map[string][]byte{"a.docx": []byte("PK\x03\x04 broken"), "b.pdf": []byte("%PDF-1.4 x"), "c.png": []byte("\x89PNG\r\n\x1a\nxx"), "d.exe": []byte("MZ"), "e.txt": []byte("a\x00b")} {
		r.put(id, name, data)
		res := r.stageFile(t, "bob", id, name, name, nil)
		if res["isError"] == true && codeOf(res) == "capacity" {
			continue
		}
		sd := staged(t, res)
		if d, _ := sd["detail"].(string); !known[d] {
			t.Errorf("%s: detail %q is not in the vocabulary", name, d)
		}
	}
}

// 附二.7: the whole of a staging call has a deadline, inside the 60 s the HOST gives it; past it the answer is the verdict check_timeout
func TestAStagingCallHasADeadlineOfItsOwn(t *testing.T) {
	r := stagedRig(t, func(c *sandbox.Config) { c.StageDeadline = 150 * time.Millisecond })
	r.m.SetCheckRunner(func(ctx context.Context, _, _ string, _ []byte) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	id := r.workspace(t, "bob")
	r.put(id, "a.txt", []byte("x"))
	t0 := time.Now()
	res := r.stageFile(t, "bob", id, "a.txt", "a.txt", nil)
	if time.Since(t0) > 3*time.Second {
		t.Fatalf("the call took %v", time.Since(t0))
	}
	if res["isError"] == true {
		t.Fatalf("%v", res)
	}
	sd := staged(t, res)
	if sd["verdict"] != "check_timeout" || sd["forms"] != nil {
		t.Fatalf("%v", sd)
	}
	// the shape the HOST's contract wants (v2 appendix 4, 5): the name and the size filled in, no stage, a hash when it is known
	if _, ok := sd["stage"]; ok || sd["name"] != "a.txt" || sd["size"] != float64(1) || sd["mediaType"] != "text/plain" {
		t.Fatalf("a timeout that is not shaped as the contract says: %v", sd)
	}
	// the document export too: a render that outlives the deadline
	r.be.run = func(s sandbox.RunSpec, b *expBE) (sandbox.RunResult, error) {
		time.Sleep(400 * time.Millisecond)
		return sandbox.RunResult{}, context.DeadlineExceeded
	}
	res = callAs(t, r.ts, "bob", "document_export", map[string]any{"markdown": "x", "name": "n.pdf", "target": "output"})
	if sd := staged(t, res); sd["verdict"] != "check_timeout" || sd["name"] != "n.pdf" || sd["mediaType"] != "application/pdf" || sd["size"] != float64(0) || sd["stage"] != nil {
		t.Fatalf("%v", res)
	}
}

// 附二.4: the real staging results, as a golden for the HOST's contract test: text that passes, an image, a refused content, a text too large
func TestTheStageResultsGolden(t *testing.T) {
	r := stagedRig(t, nil)
	id := r.workspace(t, "bob")
	png := []byte("\x89PNG\r\n\x1a\n")
	png = append(png, 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 2, 0, 0, 0, 2, 8, 2, 0, 0, 0)
	png = append(png, crcBytes("IHDR", png[16:29])...)
	z := bytes.NewBuffer(nil)
	zw := zlibW(z)
	_, _ = zw.Write([]byte{0, 1, 2, 3})
	_ = zw.Close()
	png = append(png, chunk("IDAT", z.Bytes())...)
	png = append(png, chunk("IEND", nil)...)
	type c struct {
		name, file string
		data       []byte
		runner     func(s string) string
	}
	okText := func(s string) string {
		return `{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text","full":"季度报告\x1e第一段\x1e第二段"}`
	}
	cases := []c{
		{"ok_text", "report.txt", []byte("季度报告\n第一段\n第二段\n"), func(s string) string { return strings.Replace(okText(s), `\x1e`, `\u001e`, -1) }},
		{"ok_image", "chart.png", png, func(s string) string {
			return `{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"image"}`
		}},
		{"refused_content", "report.docx", validDocx(t, map[string]string{"word/vbaProject.bin": "x"}), nil},
		{"too_large", "big.txt", []byte("a\n"), func(s string) string {
			return `{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text","full":"` + strings.Repeat("<", 4<<20) + `"}`
		}},
	}
	var out []map[string]any
	for _, k := range cases {
		k := k
		r.m.SetCheckRunner(func(_ context.Context, _, s string, _ []byte) ([]byte, error) { return []byte(k.runner(s)), nil })
		if k.runner == nil {
			r.m.SetCheckRunner(func(_ context.Context, _, _ string, _ []byte) ([]byte, error) {
				t.Fatal("the extractor ran")
				return nil, nil
			})
		}
		r.put(id, k.file, k.data)
		res := r.stageFile(t, "bob", id, k.file, k.file, nil)
		sd := staged(t, res)
		realStage := sd["stage"].(string)
		sd["stage"] = strings.Repeat("0", 32) // the id is random: the golden has a fixed one of the right shape
		out = append(out, map[string]any{"name": k.name, "isError": res["isError"] == true, "text": textOf(res), "structuredContent": map[string]any{"stagedDelivery": sd}})
		r.m.Discard("acme/bob", "", realStage)
	}
	// a check that ran out of the deadline: in a sandbox that gives a call 150 ms
	slow := stagedRig(t, func(c *sandbox.Config) { c.StageDeadline = 150 * time.Millisecond })
	slow.m.SetCheckRunner(func(ctx context.Context, _, _ string, _ []byte) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() })
	sid := slow.workspace(t, "bob")
	slow.put(sid, "slow.txt", []byte("季度报告\n"))
	tres := slow.stageFile(t, "bob", sid, "slow.txt", "slow.txt", nil)
	out = append(out, map[string]any{"name": "check_timeout", "isError": tres["isError"] == true, "text": textOf(tres), "structuredContent": map[string]any{"stagedDelivery": staged(t, tres)}})
	got, _ := json.MarshalIndent(map[string]any{"results": out}, "", "  ")
	got = append(got, '\n')
	const golden = "../../tests/corpus/stage_results.json"
	if os.Getenv("IDP_UPDATE_GOLDEN") == "1" {
		_ = os.WriteFile(golden, got, 0o644)
	}
	want, err := os.ReadFile(golden)
	if err != nil || string(want) != string(got) {
		t.Fatalf("the stage results differ from %s (IDP_UPDATE_GOLDEN=1 rewrites it):\n%s", golden, got)
	}
}

func crcBytes(typ string, body []byte) []byte {
	h := crc32.ChecksumIEEE(append([]byte(typ), body...))
	return []byte{byte(h >> 24), byte(h >> 16), byte(h >> 8), byte(h)}
}

func chunk(typ string, body []byte) []byte {
	n := len(body)
	b := []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
	b = append(b, typ...)
	b = append(b, body...)
	return append(b, crcBytes(typ, body)...)
}

func zlibW(w io.Writer) *zlib.Writer { return zlib.NewWriter(w) }

// 附四.2: a Markdown file with active HTML in it is refused, in code as well; the refusal says what to do instead
func TestAMarkdownRefusalSaysToDeliverTheCodeAsTextOrAPdf(t *testing.T) {
	r := stagedRig(t, nil)
	r.m.SetCheckRunner(func(_ context.Context, _, s string, _ []byte) ([]byte, error) {
		return []byte(`{"v":1,"sha256":"` + s + `","verdict":"active_content","detail":"md.element"}`), nil
	})
	id := r.workspace(t, "bob")
	r.put(id, "a.md", []byte("```html\n<script src=x></script>\n```\n"))
	r.put(id, "b.txt", []byte("x"))
	res := r.stageFile(t, "bob", id, "a.md", "a.md", nil)
	if sd := staged(t, res); sd["verdict"] != "active_content" || !strings.Contains(textOf(res), ".txt") || !strings.Contains(textOf(res), "document_export") {
		t.Fatalf("%q %v", textOf(res), sd)
	}
	if res := r.stageFile(t, "bob", id, "b.txt", "b.txt", nil); strings.Contains(textOf(res), "document_export") {
		t.Errorf("the hint is on a file that is not Markdown: %q", textOf(res))
	}
}
