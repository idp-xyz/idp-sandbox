package integration

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"idp-sandbox/internal/sandbox"
)

// document_export's run on the real engine (ADR-0001 D26): Manager.RunExport in the office image, the fixed command, no
// network, a workspace of its own that is gone afterwards, and a document that backtracks without end ends by the run's
// time limit with no PDF (passed 2026-12-03 against idp-sandbox-office:dev with this md2pdf copied in). Skipped unless IDP_SANDBOX_OFFICE_IMAGE names an image whose md2pdf has --export (D29): an image
// built before that has to be rebuilt (bash deploy/office/build.sh). Like every test here, it removes only what its own
// engine owner label (test-<name>) created.
func TestDocumentExportInTheOfficeProfile(t *testing.T) {
	img := os.Getenv("IDP_SANDBOX_OFFICE_IMAGE")
	if img == "" {
		t.Skip("IDP_SANDBOX_OFFICE_IMAGE not set (bash deploy/office/build.sh)")
	}
	if out, err := exec.Command("docker", "run", "--rm", "--network", "none", img, "md2pdf", "--help").CombinedOutput(); err != nil || !strings.Contains(string(out), "--export") {
		t.Skip("the image's md2pdf has no --export: rebuild it")
	}
	m := setup(t, func(c *sandbox.Config) {
		c.Languages["office"] = sandbox.OfficeLanguage(img)
		c.Limits.Timeout, c.Limits.MemoryBytes = 6*time.Second, 256<<20
		c.Limits.OutputBytes = 64 << 10
	})
	ctx := context.Background()
	res, err := m.RunExport(ctx, owner, "pdf", []byte("---\ntitle: 报价\n---\n\n# 报价单\n\n| 项目 | 价格 |\n|---|---|\n| 住宿 | 600 |\n\n![x](/etc/passwd)\n"))
	if err != nil || res.Run.ExitCode != 0 || !bytes.HasPrefix(res.Data, []byte("%PDF-")) {
		t.Fatalf("%v %+v", err, res.Run)
	}
	// what once backtracked for minutes (D33) is read in pieces now: a refusal or a PDF, inside the limit
	slow, err := m.RunExport(ctx, owner, "pdf", []byte(strings.Repeat("[a](", 60000)+"\n"))
	if err != nil || slow.Run.TimedOut {
		t.Fatalf("%v %+v", err, slow.Run)
	}
	md, err := m.RunExport(ctx, owner, "md", []byte("![x](/etc/passwd) [a](javascript:alert(1)) <img src=x>\n"))
	if err != nil || md.Run.ExitCode != 0 || strings.Contains(string(md.Data), "passwd") || strings.Contains(string(md.Data), "javascript") || strings.Contains(string(md.Data), "<img") {
		t.Fatalf("%v %+v %q", err, md.Run, md.Data)
	}
	if n := m.Count(); n != 0 {
		t.Fatalf("%d workspaces counted", n)
	}
}
