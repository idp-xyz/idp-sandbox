package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-sandbox/internal/files"
	"idp-sandbox/internal/mcp"
	"idp-sandbox/internal/sandbox"
)

type recMetrics struct {
	mu   sync.Mutex
	seen []string
}

func (r *recMetrics) Observe(tool, outcome string, _ time.Duration) {
	r.mu.Lock()
	r.seen = append(r.seen, tool+"/"+outcome)
	r.mu.Unlock()
}

// The platform's kind run sees the extractor only through a log line and a metric: each check is one line with the verdict, what was checked, the size and
// the time, and nothing of the file (not its name, not its text), and one count by verdict.
func TestEveryCheckLeavesALineAndACountWithNoTextOfTheFile(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	be := newExpBE()
	cfg := sandbox.DefaultConfig("py", "sh")
	cfg.StagedDelivery, cfg.FilecheckImage = true, "filecheck-img"
	m, err := sandbox.New(context.Background(), cfg, be, log)
	if err != nil {
		t.Fatal(err)
	}
	m.SetCheckRunner(func(_ context.Context, _, s string, _ []byte) ([]byte, error) {
		return []byte(`{"v":1,"sha256":"` + s + `","verdict":"ok","detail":"","checked":"text","full":"SECRET-TEXT-OF-THE-FILE"}`), nil
	})
	met := &recMetrics{}
	ws := &workspaceFiles{}
	wts := httptest.NewServer(ws)
	ts := httptest.NewServer(mcp.New("t", "1", "", NewWithFiles(m, log, met, files.NewClient(wts.URL, 25<<20))))
	defer ts.Close()
	defer wts.Close()
	r := &exportRig{ts: ts, be: be, ws: ws, m: m, cfg: cfg}
	id := r.workspace(t, "bob")
	r.put(id, "SECRET-NAME.txt", []byte("SECRET-TEXT-OF-THE-FILE"))
	r.put(id, "b.docx", validDocx(t, map[string]string{"word/vbaProject.bin": "x"}))
	staged(t, r.stageFile(t, "bob", id, "SECRET-NAME.txt", "SECRET-NAME.txt", nil))
	staged(t, r.stageFile(t, "bob", id, "b.docx", "b.docx", nil))
	var lines []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(l), &rec) == nil && rec["msg"] == "check" {
			lines = append(lines, rec)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("%d check lines in %s", len(lines), logs.String())
	}
	if lines[0]["verdict"] != "ok" || lines[0]["checked"] != "text" || lines[0]["size"] != float64(23) || lines[0]["ms"] == nil ||
		lines[1]["verdict"] != "active_content" || lines[1]["detail"] != "ooxml.macro" {
		t.Errorf("%v", lines)
	}
	for _, l := range lines {
		if b, _ := json.Marshal(l); strings.Contains(string(b), "SECRET") {
			t.Errorf("the file is in the line: %s", b)
		}
	}
	if strings.Contains(logs.String(), "SECRET-TEXT") {
		t.Error("the text of the file is in the log")
	}
	met.mu.Lock()
	defer met.mu.Unlock()
	if strings.Join(met.seen, " ") != "sandbox_create/ok check/ok sandbox_export_file/ok check/active_content sandbox_export_file/ok" && !(contains(met.seen, "check/ok") && contains(met.seen, "check/active_content")) {
		t.Errorf("metrics %v", met.seen)
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}
