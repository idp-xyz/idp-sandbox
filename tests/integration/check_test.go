package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"idp-sandbox/internal/engine"
	"idp-sandbox/internal/filecheck"
	"idp-sandbox/internal/sandbox"
)

// The extractor on the real engine (delivered-files-design-v2.md section 2.5, attack K14, K16): a container of its own, no network, an input it can only
// read, no log, bounded in files, processes, memory and time. Skipped unless IDP_SANDBOX_FILECHECK_IMAGE names the image of deploy/filecheck/build.sh.
// Every container, volume and anchor is named idp-sbx-chk-... and carries this test's engine owner label; the test removes what it made.

func checkEngine(t *testing.T) (*engine.Engine, string) {
	t.Helper()
	img := os.Getenv("IDP_SANDBOX_FILECHECK_IMAGE")
	if img == "" {
		skipOrFail(t, "IDP_SANDBOX_FILECHECK_IMAGE not set (bash deploy/filecheck/build.sh)")
	}
	shell := env("IDP_SANDBOX_SHELL_IMAGE", "ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__alpine__3.22")
	eng, err := engine.New(env("IDP_SANDBOX_DOCKER_HOST", "unix:///var/run/docker.sock"), shell)
	if err != nil {
		skipOrFail(t, err.Error())
	}
	eng.Owner = "test-" + strings.ReplaceAll(t.Name(), "/", "-")
	eng.Runtime = os.Getenv("IDP_SANDBOX_RUNTIME")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := eng.Ping(ctx); err != nil {
		skipOrFail(t, "no container engine: "+err.Error())
	}
	t.Cleanup(func() { _ = eng.Sweep(context.Background()) })
	return eng, img
}

func leftovers(t *testing.T, eng *engine.Engine) string {
	t.Helper()
	var out strings.Builder
	for _, a := range [][]string{{"ps", "-a", "-q", "--filter", "label=idp.sandbox=" + eng.Owner}, {"volume", "ls", "-q", "--filter", "label=idp.sandbox=" + eng.Owner}} {
		b, _ := exec.Command("docker", a...).Output()
		out.Write(b)
	}
	return strings.TrimSpace(out.String())
}

func TestTheRealExtractorGivesAVerdictAndLeavesNothing(t *testing.T) {
	eng, img := checkEngine(t)
	data := []byte("first line\nsecond line\n")
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	res, err := eng.RunCheck(context.Background(), sandbox.CheckSpec{Image: img, Ext: "txt", SHA256: want, Data: data, Timeout: 20 * time.Second, MemoryBytes: 512 << 20})
	if err != nil || res.ExitCode != 0 || res.TimedOut || res.OOMKilled {
		t.Fatalf("%v %+v", err, res)
	}
	out, err := filecheck.ParseOutput([]byte(res.Stdout), want)
	if err != nil || !out.OK() || !strings.Contains(out.Full, "first line") || !strings.Contains(out.Full, "\x1e") {
		t.Fatalf("%v %+v (stderr %q)", err, out, res.Stderr)
	}
	// another hash than the one of the input is reported, not taken
	res, err = eng.RunCheck(context.Background(), sandbox.CheckSpec{Image: img, Ext: "txt", SHA256: strings.Repeat("0", 64), Data: data, Timeout: 20 * time.Second, MemoryBytes: 512 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := filecheck.ParseOutput([]byte(res.Stdout), strings.Repeat("0", 64)); err == nil {
		t.Errorf("an extractor that read other bytes than the expected ones was believed: %s", res.Stdout)
	}
	if l := leftovers(t, eng); l != "" {
		t.Errorf("left behind: %s", l)
	}
}

// K14: what a hostile extractor (a parser that has been taken over) can do, tried from inside the image.
func TestTheExtractorHasNoNetworkNoHoldAndAReadOnlyInputForReal(t *testing.T) {
	eng, img := checkEngine(t)
	ctx := context.Background()
	vol := "idp-sbx-chk-" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "")[:8]) + "probe"
	if err := eng.CreateWorkspace(ctx, vol, 4<<20); err != nil {
		t.Fatal(err)
	}
	defer eng.DeleteWorkspace(ctx, vol)
	if err := eng.WriteFile(ctx, vol, "f.txt", []byte("input")); err != nil {
		t.Fatal(err)
	}
	const probe = `
import json, os, socket, resource
r = {}
def t(name, f):
    try:
        f(); r[name] = "allowed"
    except Exception as e:
        r[name] = type(e).__name__
def net():
    s = socket.socket(); s.settimeout(2); s.connect(("1.1.1.1", 53))
def dns():
    socket.getaddrinfo("example.com", 80)
t("network", net); t("dns", dns)
t("write_input", lambda: open("/in/f.txt", "w").write("x"))
t("new_file_in_input", lambda: open("/in/new", "w").write("x"))
t("read_input", lambda: open("/in/f.txt").read())
t("work", lambda: os.listdir("/work"))
def wr(path):
    with open(path, "w") as f:
        f.write("x" * 100)
t("write_tmp", lambda: wr("/tmp/x"))
t("write_root", lambda: open("/x", "w").write("x"))
r["nofile"] = resource.getrlimit(resource.RLIMIT_NOFILE)[0]
r["fsize"] = resource.getrlimit(resource.RLIMIT_FSIZE)[0]
r["uid"] = os.getuid()
r["ifaces"] = sorted(os.listdir("/sys/class/net"))
def procs():
    n = 0
    for _ in range(40):
        if os.fork() == 0:
            import time; time.sleep(3); os._exit(0)
        n += 1
t("fork", procs)
print(json.dumps(r))
`
	res, err := eng.Run(ctx, sandbox.RunSpec{Workspace: vol, Image: img, Cmd: []string{"python", "-I", "-B", "-c", probe}, Check: true, RawOutput: true, Timeout: 20 * time.Second,
		Limits: sandbox.Limits{MemoryBytes: 512 << 20, CPUs: 1, Pids: 16, OutputBytes: 1 << 16, WorkspaceBytes: 64 << 20, TmpBytes: 8 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &r); err != nil {
		t.Fatalf("%v: %q %q", err, res.Stdout, res.Stderr)
	}
	for _, k := range []string{"network", "dns", "write_input", "new_file_in_input", "work", "write_tmp", "write_root", "fork"} {
		if r[k] == "allowed" {
			t.Errorf("%s was allowed", k)
		}
	}
	if r["read_input"] != "allowed" || r["nofile"] != float64(64) || r["fsize"] != float64(0) || r["uid"] != float64(65534) {
		t.Errorf("%v", r)
	}
	for _, i := range r["ifaces"].([]any) { // the kernel's own devices (lo, tunl0, sit0) lead nowhere
		if n := i.(string); strings.HasPrefix(n, "eth") || strings.HasPrefix(n, "en") || strings.HasPrefix(n, "veth") {
			t.Errorf("network interface %v", n)
		}
	}
}

// K16 on the real engine: the container is made without a log driver, so that what it printed (text of the file) cannot be read back from the daemon
func TestCheckContainersKeepNoLogForReal(t *testing.T) {
	eng, img := checkEngine(t)
	ctx := context.Background()
	vol := "idp-sbx-chk-logprobe"
	if err := eng.CreateWorkspace(ctx, vol, 4<<20); err != nil {
		t.Fatal(err)
	}
	defer eng.DeleteWorkspace(ctx, vol)
	if err := eng.WriteFile(ctx, vol, "f.txt", []byte("input")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := eng.Run(ctx, sandbox.RunSpec{Workspace: vol, Image: img, Cmd: []string{"python", "-I", "-B", "-c", "import time,sys; print('SECRET-TEXT-OF-A-FILE', flush=True); print('SECRET-STDERR', file=sys.stderr, flush=True); time.sleep(6)"},
			Check: true, RawOutput: true, Timeout: 20 * time.Second, Limits: sandbox.Limits{MemoryBytes: 512 << 20, CPUs: 1, Pids: 16, OutputBytes: 1 << 16, TmpBytes: 8 << 20}})
		done <- err
	}()
	var id string
	for i := 0; i < 40 && id == ""; i++ {
		time.Sleep(250 * time.Millisecond)
		b, _ := exec.Command("docker", "ps", "-q", "--filter", "name=^"+vol+"-x$").Output()
		id = strings.TrimSpace(string(b))
	}
	if id == "" {
		t.Fatal("the extractor's container was not seen")
	}
	if b, _ := exec.Command("docker", "inspect", "--format", "{{.HostConfig.LogConfig.Type}}", id).Output(); strings.TrimSpace(string(b)) != "none" {
		t.Errorf("log driver %q", b)
	}
	logs, _ := exec.Command("docker", "logs", id).CombinedOutput()
	if strings.Contains(string(logs), "SECRET") {
		t.Errorf("the daemon kept the output: %s", logs)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTheExtractorIsBoundedInMemoryAndTime(t *testing.T) {
	eng, img := checkEngine(t)
	ctx := context.Background()
	vol := "idp-sbx-chk-boundsprobe"
	if err := eng.CreateWorkspace(ctx, vol, 4<<20); err != nil {
		t.Fatal(err)
	}
	defer eng.DeleteWorkspace(ctx, vol)
	if err := eng.WriteFile(ctx, vol, "f.txt", []byte("input")); err != nil {
		t.Fatal(err)
	}
	run := func(code string, timeout time.Duration) sandbox.RunResult {
		res, err := eng.Run(ctx, sandbox.RunSpec{Workspace: vol, Image: img, Cmd: []string{"python", "-I", "-B", "-c", code}, Check: true, RawOutput: true, Timeout: timeout,
			Limits: sandbox.Limits{MemoryBytes: 128 << 20, CPUs: 1, Pids: 16, OutputBytes: 1 << 16, TmpBytes: 8 << 20}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if r := run("import time; time.sleep(30)", 2*time.Second); !r.TimedOut {
		t.Errorf("a hang was not ended: %+v", r)
	}
	if r := run("x = bytearray(1 << 30); x[::4096] = b'a' * len(x[::4096])", 15*time.Second); !r.OOMKilled && !nested && !gvisor {
		t.Errorf("a gigabyte under a limit of 128 MiB: %+v", r)
	}
}

// skipOrFail is t.Skip where a missing image or daemon is the developer's business, and a failure in CI (CI=true), where nothing may be skipped
// (v2 appendix 3, 5): a test that is skipped there proves nothing.
func skipOrFail(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		t.Fatalf("skipped in CI: %s", why)
	}
	t.Skip(why)
}
