package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"idp-sandbox/internal/files"
	"idp-sandbox/internal/mcp"
	"idp-sandbox/internal/sandbox"
)

type binfake struct{ *fake }

func (binfake) BinaryFiles() bool { return true }

func ticket(tenant, sub, kind string) string {
	b, _ := json.Marshal(map[string]string{"tenant_id": tenant, "sub": sub, "kind": kind})
	return "eyJhbGciOiJFUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(b) + ".c2ln"
}

func docx(t *testing.T, text string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte("<w:document>" + text + "</w:document>"))
	_ = zw.Close()
	return buf.Bytes()
}

// workspaceFiles is the Workspace's internal file endpoint as the sandbox sees it: a read ticket gets one file, a write
// ticket delivers one.
type workspaceFiles struct {
	in        []byte
	inName    string
	delivered []byte
	name      string
	reads     int  // how often a read ticket was presented
	once      bool // a read ticket works once, as the Workspace's do (idp-workspace D27)
}

func (w *workspaceFiles) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	c, err := files.Peek(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if err != nil {
		http.Error(rw, "", http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && c.Kind == "read":
		if w.reads++; w.once && w.reads > 1 {
			rw.Header().Set("Content-Type", "application/json")
			rw.WriteHeader(http.StatusConflict)
			_, _ = rw.Write([]byte(`{"error":{"code":"TICKET_SPENT","message":"this attachment was already copied into a workspace; keep working on the file you imported"}}`))
			return
		}
		rw.Header().Set("Content-Disposition", `attachment; filename="`+w.inName+`"`)
		rw.Header().Set("Idp-File-Ref", "file-in")
		_, _ = rw.Write(w.in)
	case r.Method == http.MethodPost && c.Kind == "write":
		w.delivered, _ = io.ReadAll(r.Body)
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Disposition"))
		w.name = params["filename"]
		_ = json.NewEncoder(rw).Encode(files.File{Ref: "file-out", Name: w.name, Size: int64(len(w.delivered)), MediaType: r.Header.Get("Content-Type"), SHA256: "00ff"})
	default:
		http.Error(rw, "", http.StatusForbidden)
	}
}

func transferServer(t *testing.T, be sandbox.Backend, ws *workspaceFiles) (*httptest.Server, *httptest.Server) {
	t.Helper()
	m, err := sandbox.New(context.Background(), sandbox.DefaultConfig("py", "sh"), be, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	wts := httptest.NewServer(ws)
	return httptest.NewServer(mcp.New("t", "1", "", NewWithFiles(m, slog.New(slog.DiscardHandler), nometrics{}, files.NewClient(wts.URL, 25<<20)))), wts
}

func toolNames(t *testing.T, ts *httptest.Server) string {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": map[string]any{"_meta": map[string]any{"io.modelcontextprotocol/protocolVersion": "2026-07-28", "io.modelcontextprotocol/clientCapabilities": map[string]any{}}}})
	req, _ := http.NewRequest(http.MethodPost, ts.URL, bytes.NewReader(b))
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/list")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return string(raw)
}

func TestFilesComeInAndGoOutByteForByte(t *testing.T) {
	f := &fake{files: map[string][]byte{}}
	in := docx(t, "报价 \x00\xff")
	ws := &workspaceFiles{in: in, inName: "quote.docx"}
	ts, wts := transferServer(t, binfake{f}, ws)
	defer ts.Close()
	defer wts.Close()
	if l := toolNames(t, ts); !strings.Contains(l, "sandbox_import_file") || !strings.Contains(l, "sandbox_export_file") || !strings.Contains(l, `"format":"idp-attachment"`) || !strings.Contains(l, `"format":"idp-delivery"`) || !strings.Contains(l, `"format":"idp-file-name"`) {
		t.Fatalf("the transfer tools are not offered: %s", l)
	}
	id := callAs(t, ts, "bob", "sandbox_create", nil)["structuredContent"].(map[string]any)["workspaceId"].(string)
	r := callAs(t, ts, "bob", "sandbox_import_file", map[string]any{"workspaceId": id, "source": ticket("acme", "bob", "read"), "path": "in/quote.docx"})
	if r["isError"] != nil {
		t.Fatalf("%v", r)
	}
	if got := f.files["idp-sbx-"+id+"/in/quote.docx"]; !bytes.Equal(got, in) {
		t.Fatalf("the imported bytes differ: %d vs %d", len(got), len(in))
	}
	out := docx(t, "修订版")
	f.files["idp-sbx-"+id+"/out/quote-v2.docx"] = out
	r = callAs(t, ts, "bob", "sandbox_export_file", map[string]any{"workspaceId": id, "path": "out/quote-v2.docx", "target": ticket("acme", "bob", "write"), "name": "报价单-修订.docx"})
	if r["isError"] != nil {
		t.Fatalf("%v", r)
	}
	if !bytes.Equal(ws.delivered, out) {
		t.Fatalf("the delivered bytes differ")
	}
	d := r["structuredContent"].(map[string]any)["deliveredFile"].(map[string]any)
	if d["ref"] != "file-out" || d["size"] != float64(len(out)) || ws.name != "报价单-修订.docx" {
		t.Fatalf("%v", d)
	}
}

func TestTransfersRefuseOthersTicketsAndForbiddenFiles(t *testing.T) {
	f := &fake{files: map[string][]byte{}}
	ws := &workspaceFiles{in: docx(t, "x"), inName: "macro.docm"}
	ts, wts := transferServer(t, binfake{f}, ws)
	defer ts.Close()
	defer wts.Close()
	id := callAs(t, ts, "bob", "sandbox_create", nil)["structuredContent"].(map[string]any)["workspaceId"].(string)
	text := func(r map[string]any) string { return r["content"].([]any)[0].(map[string]any)["text"].(string) }
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"sandbox_import_file", map[string]any{"workspaceId": id, "source": "attachment:1", "path": "a.docx"}, "not valid"},
		{"sandbox_import_file", map[string]any{"workspaceId": id, "source": ticket("acme", "alice", "read"), "path": "a.docx"}, "someone else"},
		{"sandbox_import_file", map[string]any{"workspaceId": id, "source": ticket("acme", "bob", "write"), "path": "a.docx"}, "not valid"},
		{"sandbox_import_file", map[string]any{"workspaceId": id, "source": ticket("acme", "bob", "read"), "path": "a.docx"}, "macros"},
		{"sandbox_export_file", map[string]any{"workspaceId": id, "path": "x.docx", "target": ticket("acme", "bob", "read")}, "not valid"},
		{"sandbox_export_file", map[string]any{"workspaceId": id, "path": "missing.docx", "target": ticket("acme", "bob", "write")}, "no such file"},
	} {
		r := callAs(t, ts, "bob", c.tool, c.args)
		if r["isError"] != true || !strings.Contains(text(r), c.want) {
			t.Errorf("%s %v: %v", c.tool, c.args["source"], r)
		}
	}
	f.files["idp-sbx-"+id+"/run.sh"] = []byte("#!/bin/sh")
	r := callAs(t, ts, "bob", "sandbox_export_file", map[string]any{"workspaceId": id, "path": "run.sh", "target": ticket("acme", "bob", "write")})
	if r["isError"] != true || ws.delivered != nil {
		t.Fatalf("a script was delivered: %v", r)
	}
	f.files["idp-sbx-"+id+"/fake.docx"] = []byte("plain text")
	r = callAs(t, ts, "bob", "sandbox_export_file", map[string]any{"workspaceId": id, "path": "fake.docx", "target": ticket("acme", "bob", "write")})
	if r["isError"] != true || ws.delivered != nil {
		t.Fatalf("a file that is not what its name says was delivered: %v", r)
	}
}

func TestTransferToolsNeedABinaryBackendAndAnEndpoint(t *testing.T) {
	f := &fake{files: map[string][]byte{}}
	ts, wts := transferServer(t, f, &workspaceFiles{}) // the plain fake does not move bytes unchanged
	defer ts.Close()
	defer wts.Close()
	if l := toolNames(t, ts); strings.Contains(l, "sandbox_import_file") {
		t.Fatal("transfer tools on a backend that cannot move bytes unchanged")
	}
	plain := server(t, &fake{files: map[string][]byte{}})
	defer plain.Close()
	if l := toolNames(t, plain); strings.Contains(l, "sandbox_export_file") {
		t.Fatal("transfer tools without the Workspace's endpoint")
	}
}

// A read ticket is good for one use (idp-workspace D27). The sandbox therefore does not present it for an import that
// could not land, and tells the agent what the Workspace says when it is presented a second time.
func TestAnImportSpendsTheTicketOnlyWhenTheFileCanLand(t *testing.T) {
	f := &fake{files: map[string][]byte{}}
	ws := &workspaceFiles{in: docx(t, "v1"), inName: "q.docx", once: true}
	ts, wts := transferServer(t, binfake{f}, ws)
	defer ts.Close()
	defer wts.Close()
	said := func(r map[string]any) string { return r["content"].([]any)[0].(map[string]any)["text"].(string) }
	id := callAs(t, ts, "bob", "sandbox_create", nil)["structuredContent"].(map[string]any)["workspaceId"].(string)
	read := ticket("acme", "bob", "read")
	for name, args := range map[string]map[string]any{
		"a workspace that does not exist": {"workspaceId": strings.Repeat("0", 32), "source": read, "path": "in/q.docx"},
		"a path outside the workspace":    {"workspaceId": id, "source": read, "path": "../q.docx"},
		"a reserved path":                 {"workspaceId": id, "source": read, "path": ".idp/q.docx"},
	} {
		if r := callAs(t, ts, "bob", "sandbox_import_file", args); r["isError"] == nil {
			t.Errorf("%s: imported: %v", name, r)
		}
	}
	if ws.reads != 0 {
		t.Fatalf("the ticket was presented %d times for imports that could not land", ws.reads)
	}
	if r := callAs(t, ts, "bob", "sandbox_import_file", map[string]any{"workspaceId": id, "source": read, "path": "in/q.docx"}); r["isError"] != nil || ws.reads != 1 {
		t.Fatalf("%v (presented %d times)", r, ws.reads)
	}
	r := callAs(t, ts, "bob", "sandbox_import_file", map[string]any{"workspaceId": id, "source": read, "path": "in/again.docx"})
	if r["isError"] == nil || !strings.Contains(said(r), "already copied") || f.files["idp-sbx-"+id+"/in/again.docx"] != nil {
		t.Fatalf("a second import: %v", r)
	}
	if !bytes.Equal(f.files["idp-sbx-"+id+"/in/q.docx"], ws.in) {
		t.Fatal("the first import is no longer there")
	}
}

// D41: the sandbox does not deliver a file under a name its character filter would change, one it was given or one it derives from the path: the name
// the HOST checked is the name the member sees, or the file is not delivered.
func TestAnExportNameTheFilterWouldChangeIsRefused(t *testing.T) {
	f := &fake{files: map[string][]byte{}}
	ws := &workspaceFiles{in: docx(t, "x"), inName: "quote.docx"}
	ts, wts := transferServer(t, binfake{f}, ws)
	defer ts.Close()
	defer wts.Close()
	id := callAs(t, ts, "bob", "sandbox_create", nil)["structuredContent"].(map[string]any)["workspaceId"].(string)
	out := docx(t, "x")
	for _, p := range []string{"out/a.docx", "out/J2BL\u200bOCK.docx", `out/J2BL"OCK.docx`} {
		f.files["idp-sbx-"+id+"/"+p] = out
	}
	deliver := func(path, name string) map[string]any {
		args := map[string]any{"workspaceId": id, "path": path, "target": ticket("acme", "bob", "write")}
		if name != "" {
			args["name"] = name
		}
		ws.delivered, ws.name = nil, ""
		return callAs(t, ts, "bob", "sandbox_export_file", args)
	}
	for name, c := range map[string][2]string{
		"a name with a quote":                  {"out/a.docx", `J2BL"OCK.docx`},
		"a name with a zero-width space":       {"out/a.docx", "J2BL\u200bOCK.docx"},
		"a name with a bidi override":          {"out/a.docx", "J2BL\u202eOCK.docx"},
		"a derived name with a zero-width one": {"out/J2BL\u200bOCK.docx", ""},
		"a derived name with a quote":          {`out/J2BL"OCK.docx`, ""},
		"a name with a variation selector":     {"out/a.docx", "J2BL\uFE0FOCK.docx"},
		"a name with a directory part":         {"out/a.docx", "../x.docx"},
		"a name with a space at the end":       {"out/a.docx", "x.docx "},
		"a name with a dot at the start":       {"out/a.docx", ".x.docx"},
		"a name of 201 bytes":                  {"out/a.docx", strings.Repeat("a", 196) + ".docx"},
	} {
		r := deliver(c[0], c[1])
		if r["isError"] != true || ws.delivered != nil {
			t.Errorf("%s: %v (delivered %d bytes)", name, r, len(ws.delivered))
		}
	}
	// a name the filter leaves alone is delivered as it is, a directory part cut off as before
	if r := deliver("out/a.docx", "报价单 (2).docx"); r["isError"] != nil || ws.name != "报价单 (2).docx" {
		t.Fatalf("%v %q", r, ws.name)
	}
	if r := deliver("out/a.docx", ""); r["isError"] != nil || ws.name != "a.docx" {
		t.Fatalf("%v %q", r, ws.name)
	}
}
