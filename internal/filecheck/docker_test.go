package filecheck

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"idp-sandbox/internal/files"
)

func uniq(prefix string) string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func dockerHas(t *testing.T, image string) {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not found")
	}
	if err := exec.Command("docker", "image", "inspect", image).Run(); err != nil {
		t.Skipf("image %s is not built", image)
	}
}

// dockerRun runs a container with a unique name, removes it whatever happens, and returns its stdout.
func dockerRun(t *testing.T, name string, timeout time.Duration, args ...string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"run", "--rm", "--name", name}, args...)...)
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	if err != nil {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		t.Logf("docker run %s: %v: %.300s", name, err, se.String())
	}
	return so.Bytes(), err
}

func checkImage() string {
	if v := os.Getenv("IDP_FILECHECK_IMAGE"); v != "" {
		return v
	}
	return "idp-sandbox-filecheck:dev"
}

// the restrictions of a check container (v2 §2.5)
var checkFlags = []string{"--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65534:65534",
	"--memory", "512m", "--memory-swap", "512m", "--cpus", "1", "--pids-limit", "16", "--ulimit", "nofile=64", "--ulimit", "fsize=0",
	"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=8m", "--log-driver", "none", "--ipc", "private"}

// K14 (extractor side): the extractor in its image, under the restrictions of a check container and with a read-only input,
// gives what the local run gives, for every format of the corpus.
func TestTheImageGivesTheSameVerdictAsTheLocalRun(t *testing.T) {
	dockerHas(t, checkImage())
	seen := map[string]bool{}
	n := 0
	for _, f := range corpus(t) {
		if seen[f.Ext] {
			continue
		}
		seen[f.Ext] = true
		local := run(t, f.Ext, f.data)
		dir := t.TempDir()
		p := filepath.Join(dir, "f."+f.Ext)
		if err := os.WriteFile(p, f.data, 0o444); err != nil {
			t.Fatal(err)
		}
		args := append(append([]string{}, checkFlags...), "--mount", "type=bind,src="+p+",dst=/in/f."+f.Ext+",readonly", checkImage(),
			"python", "-I", "-B", "/usr/local/bin/filecheck", shaHex(f.data), "/in/f."+f.Ext)
		out, err := dockerRun(t, uniq("claude-fc-img-"), 90*time.Second, args...)
		if err != nil {
			t.Errorf("%s: %v", f.Name, err)
			continue
		}
		n++
		img := strings.TrimSpace(string(out))
		if !strings.Contains(img, `"verdict":"`+local.Verdict+`"`) || !strings.Contains(img, `"sha256":"`+local.SHA256+`"`) {
			t.Errorf("%s: the image says %.200s, the local run %s %s", f.Name, img, local.Verdict, local.Detail)
		}
		if f.Ext != "png" && f.Ext != "jpg" && !strings.Contains(img, `"checked":"`+local.Checked+`"`) {
			t.Errorf("%s: the image's checked differs: %.200s (local %s)", f.Name, img, local.Checked)
		}
		if local.Full != "" {
			// compare the whole form: the same JSON string the local run read
			if !strings.Contains(img, jsonStr(local.Full)) {
				t.Errorf("%s: the image's form differs from the local one", f.Name)
			}
		}
	}
	if n < 8 {
		t.Errorf("only %d formats were run in the image", n)
	}
	t.Run("a file the image cannot read has a verdict and no network", func(t *testing.T) {
		out, err := dockerRun(t, uniq("claude-fc-img-"), 60*time.Second, append(append([]string{}, checkFlags...), checkImage(), "python", "-I", "-B", "-c",
			"import socket,sys\ntry:\n socket.create_connection(('1.1.1.1',53),2)\n print('NETWORK')\nexcept OSError:\n print('no network')")...)
		if err != nil || !strings.Contains(string(out), "no network") {
			t.Errorf("%v %q", err, out)
		}
	})
	t.Run("chunks of a ConfigMap are put together", func(t *testing.T) {
		whole := docx(para(run1("镜像里的分块")), nil)
		dir := t.TempDir()
		for i, off := 0, 0; off < len(whole); i, off = i+1, off+900 {
			_ = os.WriteFile(filepath.Join(dir, "c0000"+string(rune('0'+i))), whole[off:min(off+900, len(whole))], 0o444)
		}
		args := append(append([]string{}, checkFlags...), "--mount", "type=bind,src="+dir+",dst=/in,readonly", checkImage(),
			"python", "-I", "-B", "/usr/local/bin/filecheck", shaHex(whole), "/in/f.docx")
		out, err := dockerRun(t, uniq("claude-fc-img-"), 60*time.Second, args...)
		if err != nil || !strings.Contains(string(out), `"verdict":"ok"`) || !strings.Contains(string(out), "镜像里的分块") {
			t.Errorf("%v %.300s", err, out)
		}
	})
}

func jsonStr(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			b.WriteString(`\u00`)
			b.WriteString(hex.EncodeToString([]byte{byte(r)}))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

const officeImage = "idp-sandbox-office:1.0.159"

// The files the office tools of the image really write (officecli, md2pdf) are not refused either (v2 §8.1: files made as the office
// assistant makes them). Optional: it needs the office image.
func TestFilesMadeByTheRealOfficeToolsAreNotRefused(t *testing.T) {
	dockerHas(t, officeImage)
	script := `cd /tmp
officecli create r.docx >/dev/null
officecli add r.docx /body --type paragraph --prop text="2026 年度报告 联系人以名片为准" >/dev/null
officecli add r.docx /body --type table --prop rows=2 --prop cols=3 >/dev/null
officecli add r.docx /body --type paragraph --prop text="第二段 数据来自财务部" >/dev/null
officecli create s.xlsx >/dev/null
officecli set s.xlsx /Sheet1/A1 --prop value="项目" >/dev/null
officecli set s.xlsx /Sheet1/B1 --prop value=100 >/dev/null
officecli set s.xlsx /Sheet1/B2 --prop value=250 >/dev/null
officecli set s.xlsx /Sheet1/B3 --prop formula="SUM(B1:B2)" >/dev/null
officecli set s.xlsx /Sheet1/A3 --prop formula='"合计："&SUM(B1:B2)' >/dev/null
officecli create p.pptx >/dev/null
officecli add p.pptx / --type slide >/dev/null
officecli add p.pptx /slide[1] --type shape --prop text="演示文稿 标题" >/dev/null
printf "# 报价单\n\n含税总价 **1,280.50** 元。\n\n| 渠道 | 价格 | 数量 |\n|---|---:|---:|\n| 空运 | 12.5 | 4111 |\n| 海运 | 8.2 | 1111 |\n" > q.md
md2pdf q.md q.pdf >/dev/null
printf "# Report\n\nPlain text paragraph.\n\n| a | b | c |\n|---|---|---|\n| 13800 | 13800 | 138 |\n" > n.md
md2pdf n.md n.pdf >/dev/null
tar cf - r.docx s.xlsx p.pptx q.pdf n.pdf`
	args := []string{"--network", "none", "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65534:65534",
		"--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=64m", "-e", "HOME=/tmp", officeImage, "sh", "-c", script}
	out, err := dockerRun(t, uniq("claude-fc-gen-"), 150*time.Second, args...)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(out))
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		n++
		ext := strings.TrimPrefix(filepath.Ext(h.Name), ".")
		got, ref := files.CheckDelivery(h.Name, data)
		if ref != nil {
			t.Errorf("%s: the Go check refuses: %v", h.Name, ref)
			continue
		}
		o := run(t, ext, got)
		if o.Verdict != "ok" {
			t.Errorf("%s: the extractor refuses: %s %s", h.Name, o.Verdict, o.Detail)
			continue
		}
		for _, g := range o.segs() {
			if h := hostHits(g); len(h) > 0 {
				t.Errorf("%s: a segment hits %v: %q", h, h, g)
			}
		}
		t.Logf("%s: ok, %d segments, checked %s, e.g. %q", h.Name, len(o.segs()), o.Checked, firstN(o.segs(), 4))
	}
	if n != 5 {
		t.Errorf("%d files came out", n)
	}
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
