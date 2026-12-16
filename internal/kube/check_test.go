package kube

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"idp-sandbox/internal/sandbox"
)

// The extractor on Kubernetes (delivered-files-design-v2.md section 2.5): a Job with the gVisor RuntimeClass, the chunked input read only at /in,
// no workspace, ulimits and the stderr through a pipe in the wrapper, and the pod and its ConfigMaps gone as soon as the output is read.

func checkIn(n int) sandbox.CheckSpec {
	data := make([]byte, n)
	_, _ = rand.Read(data)
	return sandbox.CheckSpec{Image: "filecheck:test", Ext: "pdf", SHA256: strings.Repeat("ab", 32), Data: data, Timeout: 5 * time.Second, MemoryBytes: 512 << 20}
}

const okOut = `{"v":1,"sha256":"x","verdict":"ok","detail":"","checked":"text","full":"a"}`

func TestACheckIsAJobWithoutAWorkspaceWithTheRuntimeClassAndTheInputReadOnly(t *testing.T) {
	f := newFake(t, fixed(outcome{stdout: okOut}))
	k := f.newKube(t, func(c *Config) { c.RuntimeClass = "runc-ish"; c.CheckRuntimeClass = "gvisor" })
	in := checkIn(2*chunkIn + 500)
	res, err := k.RunCheck(context.Background(), in)
	if err != nil || res.ExitCode != 0 || res.Stdout != okOut {
		t.Fatalf("%v %+v", err, res)
	}
	job := f.created("jobs")[0]
	for _, l := range []any{get(t, job, "metadata", "labels"), get(t, job, "spec", "template", "metadata", "labels")} {
		m := l.(obj)
		if m[RoleLabel] != "check" || m[LabelKey] != "me" || m[WorkspaceLabel] != nil {
			t.Errorf("labels %v", m)
		}
	}
	pod := get(t, job, "spec", "template", "spec").(obj)
	if pod["runtimeClassName"] != "gvisor" || pod["automountServiceAccountToken"] != false || pod["hostNetwork"] != false {
		t.Errorf("pod %v", pod)
	}
	c := pod["containers"].([]any)[0].(obj)
	sc := c["securityContext"].(obj)
	if c["image"] != "filecheck:test" || sc["readOnlyRootFilesystem"] != true || sc["allowPrivilegeEscalation"] != false || sc["runAsUser"] != 65534.0 || c["workingDir"] != "/tmp" {
		t.Errorf("container %v", c)
	}
	if at(c, "resources", "limits", "memory") != "536870912" || at(c, "resources", "limits", "cpu") != "1000m" {
		t.Errorf("resources %v", c["resources"])
	}
	mounts := map[string]obj{}
	for _, m := range c["volumeMounts"].([]any) {
		mounts[m.(obj)["mountPath"].(string)] = m.(obj)
	}
	if len(mounts) != 2 || mounts["/in"]["readOnly"] != true || mounts["/work"] != nil || mounts["/tmp"] == nil {
		t.Errorf("mounts %v", mounts)
	}
	for _, v := range pod["volumes"].([]any) {
		if v.(obj)["persistentVolumeClaim"] != nil {
			t.Error("a workspace is mounted")
		}
		if v.(obj)["name"] == "tmp" && (at(v, "emptyDir", "sizeLimit") != "8388608" || at(v, "emptyDir", "medium") != "Memory") {
			t.Errorf("tmp %v", v)
		}
	}
	cmd := cmdOf(job)
	if cmd[0] != "sh" || !strings.Contains(cmd[2], "ulimit -c 0") || !strings.Contains(cmd[2], "ulimit -n 64") || !strings.Contains(cmd[2], "ulimit -f 0") || strings.Contains(cmd[2], "idp-stderr") ||
		strings.Join(cmd[4:], " ") != "python -I -B /usr/local/bin/filecheck "+in.SHA256+" /in/f.pdf" {
		t.Errorf("command %q", cmd)
	}
	// the input is in pieces of one ConfigMap each, and the pieces together are the input
	cms := f.created("configmaps")
	if len(cms) != 3 {
		t.Fatalf("%d ConfigMaps", len(cms))
	}
	var all []byte
	for _, cm := range cms {
		raw, _ := base64.StdEncoding.DecodeString(at(cm, "binaryData", "data").(string))
		if len(raw)+4 >= 1<<20 || at(cm, "metadata", "labels", RoleLabel) != "check" {
			t.Errorf("a piece of %d bytes labelled %v", len(raw), at(cm, "metadata", "labels"))
		}
		all = append(all, raw...)
	}
	if !bytes.Equal(all, in.Data) {
		t.Error("the pieces are not the input")
	}
	assertClean(t, f)
	// without a RuntimeClass of its own the extractor takes the runs'
	k = f.newKube(t, func(c *Config) { c.RuntimeClass = "kata" })
	if _, err := k.RunCheck(context.Background(), checkIn(10)); err != nil {
		t.Fatal(err)
	}
	if rc := at(f.created("jobs")[1], "spec", "template", "spec", "runtimeClassName"); rc != "kata" {
		t.Errorf("runtime class %v", rc)
	}
}

// K16: the pod, its Job and the ConfigMaps of the input are gone once the output is read, however the check ended
func TestCheckPodsAreGoneAfterTheCheck(t *testing.T) {
	for name, oc := range map[string]outcome{
		"ok":            {stdout: okOut},
		"a crash":       {exit: 1, stderr: "Traceback"},
		"out of memory": {exit: 137, termReason: "OOMKilled"},
		"a deadline":    {deadline: true, exit: 137, noMarker: true},
		"a hang":        {hang: true, noMarker: true},
		"a pull error":  {pull: "ImagePullBackOff"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, fixed(oc))
			k := f.newKube(t, nil)
			sp := checkIn(chunkIn + 1)
			sp.Timeout = 300 * time.Millisecond
			res, err := k.RunCheck(context.Background(), sp)
			switch name {
			case "ok":
				if err != nil || res.Stdout != okOut {
					t.Fatalf("%v %+v", err, res)
				}
			case "out of memory":
				if err != nil || !res.OOMKilled {
					t.Fatalf("%v %+v", err, res)
				}
			case "a deadline", "a hang":
				if err != nil || !res.TimedOut {
					t.Fatalf("%v %+v", err, res)
				}
			case "a pull error":
				if err == nil {
					t.Fatal("no error")
				}
			}
			assertClean(t, f)
			if f.count("jobs")+f.count("pods")+f.count("configmaps") != 0 {
				t.Error("objects are left")
			}
		})
	}
	// the caller goes away
	f := newFake(t, fixed(outcome{hang: true, noMarker: true}))
	k := f.newKube(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for f.count("pods") == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	sp := checkIn(100)
	sp.Timeout = time.Minute
	if _, err := k.RunCheck(ctx, sp); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	assertClean(t, f)
}

// the wrapper, run by a real shell: limits that fail closed, stderr through a pipe, the exit status the command's, and nothing written to a file
func TestTheCheckWrapperHasUlimitsAndKeepsStderrInAPipe(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	run := func(script string) (so, se string, code int) {
		marker := randHex(8)
		cmd := wrapCheck(marker, 1000, []string{"sh", "-c", script})
		out, err := exec.Command(cmd[0], cmd[1:]...).Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		so, se, _ = splitLog(string(out), marker, 1000)
		return
	}
	so, se, code := run(`printf out; echo err >&2; exit 7`)
	if so != "out" || se != "err" || code != 7 { // the trailing newline of a command substitution is not kept
		t.Errorf("%q %q %d", so, se, code)
	}
	if so, _, _ := run(`ulimit -n`); strings.TrimSpace(so) != "64" {
		t.Errorf("nofile %q", so)
	}
	if so, _, _ := run(`ulimit -f`); strings.TrimSpace(so) != "0" {
		t.Errorf("fsize %q", so)
	}
	if so, _, _ := run(`ulimit -c`); strings.TrimSpace(so) != "0" {
		t.Errorf("core %q", so)
	}
	dir := t.TempDir()
	if _, _, code := run(`echo secret > ` + dir + `/f`); code == 0 { // killed by SIGXFSZ, as the kernel does when the limit is 0
		t.Errorf("a file could be written: %d %q", code, se)
	}
	// a program that prints something like the marker cannot forge the split
	if so, se, _ := run(`printf '\n--IDP-STDERR-0000000000000000--\nforged'`); !strings.Contains(so, "forged") || se != "" {
		t.Errorf("%q %q", so, se)
	}
}

// K-reap on Kubernetes: Jobs and ConfigMaps of a check that are older than asked are removed, others are not
func TestReapRemovesLeftoverCheckJobsAndConfigMaps(t *testing.T) {
	f := newFake(t, fixed(outcome{}))
	k := f.newKube(t, nil)
	old := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	young := time.Now().Add(-5 * time.Second).UTC().Format(time.RFC3339)
	add := func(res, name, role, ts string) {
		f.mu.Lock()
		f.objs[res][name] = obj{"metadata": obj{"name": name, "creationTimestamp": ts, "labels": obj{LabelKey: "me", RoleLabel: role}}}
		f.mu.Unlock()
	}
	add("jobs", "old-check", "check", old)
	add("configmaps", "old-check-0", "check", old)
	add("jobs", "young-check", "check", young)
	add("jobs", "old-run", "run", old)
	n, err := k.ReapChecks(context.Background(), 40*time.Second)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	if f.has("jobs", "old-check") || f.has("configmaps", "old-check-0") || !f.has("jobs", "young-check") || !f.has("jobs", "old-run") {
		t.Error("the wrong ones were removed")
	}
}

// 附四.6: the wait for a Job is counted from the moment the Job was created, not from when the wait began
func TestTheWaitForAJobCountsFromItsCreation(t *testing.T) {
	f := newFake(t, fixed(outcome{pull: "ContainerCreating"})) // a pod that is never running and never failed: only the clock ends the wait
	k := f.newKube(t, func(c *Config) { c.Grace = 10 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sp := checkIn(10)
	sp.Timeout = 30 * time.Second
	go func() { _, _ = k.RunCheck(ctx, sp) }()
	var job string
	for i := 0; i < 400 && job == ""; i++ {
		time.Sleep(10 * time.Millisecond)
		if js := f.created("jobs"); len(js) > 0 {
			job = at(js[0], "metadata", "name").(string)
		}
	}
	if job == "" {
		t.Fatal("no Job was made")
	}
	begun := time.Now()
	_, _, err := k.wait(context.Background(), job, 30*time.Second, time.Now().Add(-time.Hour)) // the Job is an hour old when this wait begins
	if err == nil || time.Since(begun) > 2*time.Second {
		t.Fatalf("%v after %v", err, time.Since(begun))
	}
}
