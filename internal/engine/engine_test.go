package engine

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"idp-sandbox/internal/sandbox"
)

func lim() sandbox.Limits {
	return sandbox.Limits{MemoryBytes: 512 << 20, CPUs: 1, Pids: 16, Timeout: 20 * time.Second, OutputBytes: 7 << 20, WorkspaceBytes: 64 << 20, TmpBytes: 8 << 20}
}

func checkSpec() sandbox.RunSpec {
	return sandbox.RunSpec{Workspace: "idp-sbx-chk-abc", Image: "filecheck-img", Cmd: []string{"python", "-I", "-B", "/usr/local/bin/filecheck", "x", "/in/f.pdf"},
		Limits: lim(), Timeout: 20 * time.Second, Check: true, RawOutput: true}
}

func host(cfg map[string]any) map[string]any { return cfg["HostConfig"].(map[string]any) }

func mountsOf(cfg map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range host(cfg)["Mounts"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

// K16: the text of a file a container read must not stay in a log.
func TestCheckContainersKeepNoLog(t *testing.T) {
	e := &Engine{Owner: "t"}
	cfg := e.containerConfig(checkSpec(), "none", nil)
	lc := host(cfg)["LogConfig"].(map[string]any)
	if lc["Type"] != "none" {
		t.Fatalf("LogConfig %v", lc)
	}
	// a run keeps its bounded log as it did
	run := e.containerConfig(sandbox.RunSpec{Workspace: "ws", Image: "i", Cmd: []string{"x"}, Limits: lim()}, "none", nil)
	if host(run)["LogConfig"].(map[string]any)["Type"] != "json-file" {
		t.Errorf("a run's log changed: %v", host(run)["LogConfig"])
	}
}

// K14: the extractor has no network, nothing of the hold, no workspace, and its input is read only.
func TestTheExtractorHasNoNetworkNoHoldAndAReadOnlyInput(t *testing.T) {
	e := &Engine{Owner: "t", Runtime: "runsc"}
	cfg := e.containerConfig(checkSpec(), "none", []string{"HOME=/tmp"})
	h := host(cfg)
	if h["NetworkMode"] != "none" || cfg["NetworkDisabled"] != true {
		t.Errorf("network %v %v", h["NetworkMode"], cfg["NetworkDisabled"])
	}
	ms := mountsOf(cfg)
	if len(ms) != 1 || ms[0]["Target"] != "/in" || ms[0]["ReadOnly"] != true || ms[0]["Type"] != "volume" || ms[0]["Source"] != "idp-sbx-chk-abc" {
		t.Fatalf("mounts %v", ms)
	}
	if cfg["WorkingDir"] == "/work" {
		t.Error("the working directory is /work")
	}
	for _, k := range []string{"Binds", "Devices", "Links", "VolumesFrom"} {
		if h[k] != nil {
			t.Errorf("%s is set", k)
		}
	}
	if h["ReadonlyRootfs"] != true || h["Privileged"] != false || h["IpcMode"] != "private" || h["Runtime"] != "runsc" || cfg["User"] != "65534:65534" {
		t.Errorf("hardening %v", h)
	}
	if fmt.Sprint(h["CapDrop"]) != "[ALL]" || fmt.Sprint(h["SecurityOpt"]) != "[no-new-privileges]" {
		t.Errorf("caps %v %v", h["CapDrop"], h["SecurityOpt"])
	}
	if h["Memory"] != int64(512<<20) || h["MemorySwap"] != int64(512<<20) || h["NanoCpus"] != int64(1e9) || h["PidsLimit"] != int64(16) {
		t.Errorf("limits %v %v %v %v", h["Memory"], h["MemorySwap"], h["NanoCpus"], h["PidsLimit"])
	}
	ul := map[string]int64{}
	for _, u := range h["Ulimits"].([]map[string]any) {
		ul[u["Name"].(string)] = u["Soft"].(int64)
		if u["Soft"] != u["Hard"] {
			t.Errorf("ulimit %v", u)
		}
	}
	if ul["nofile"] != 64 || ul["fsize"] != 0 || ul["core"] != 0 {
		t.Errorf("ulimits %v", ul)
	}
	if tm := h["Tmpfs"].(map[string]string)["/tmp"]; tm != "rw,noexec,nosuid,nodev,size=8388608" {
		t.Errorf("/tmp %q", tm)
	}
	if lbl := cfg["Labels"].(map[string]string); lbl[LabelKey] != "t" {
		t.Errorf("labels %v", lbl)
	}
	// a run of code still mounts the workspace at /work, writable
	run := e.containerConfig(sandbox.RunSpec{Workspace: "ws", Image: "i", Cmd: []string{"x"}, Limits: lim()}, "none", nil)
	if ms := mountsOf(run); len(ms) != 1 || ms[0]["Target"] != "/work" || ms[0]["ReadOnly"] != nil {
		t.Errorf("a run's mounts %v", ms)
	}
}

// the Engine's answers to the questions of the reap, as a fake daemon
type fakeDocker struct {
	mu         sync.Mutex
	containers []map[string]any
	volumes    []map[string]any
	removedC   []string
	removedV   []string
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/v1.43")
	switch {
	case r.Method == http.MethodGet && p == "/containers/json":
		_ = json.NewEncoder(w).Encode(f.containers)
	case r.Method == http.MethodGet && p == "/volumes":
		_ = json.NewEncoder(w).Encode(map[string]any{"Volumes": f.volumes})
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/containers/"):
		f.removedC = append(f.removedC, strings.TrimPrefix(p, "/containers/"))
	case r.Method == http.MethodDelete && strings.HasPrefix(p, "/volumes/"):
		f.removedV = append(f.removedV, strings.TrimPrefix(p, "/volumes/"))
	default:
		http.NotFound(w, r)
	}
}

// the periodic reap: an extractor, its input volume and the anchor of it that a failed delete left are removed once they are old enough, and
// nothing else is
func TestReapRemovesLeftoverCheckContainers(t *testing.T) {
	now := time.Now()
	f := &fakeDocker{
		containers: []map[string]any{
			{"Id": "old-extractor", "Names": []string{"/idp-sbx-chk-aaa-x"}, "Created": now.Add(-5 * time.Minute).Unix()},
			{"Id": "old-anchor", "Names": []string{"/idp-sbx-chk-aaa-anchor"}, "Created": now.Add(-5 * time.Minute).Unix()},
			{"Id": "young-extractor", "Names": []string{"/idp-sbx-chk-bbb-x"}, "Created": now.Add(-5 * time.Second).Unix()},
			{"Id": "a-workspace-anchor", "Names": []string{"/idp-sbx-0123-anchor"}, "Created": now.Add(-time.Hour).Unix()},
		},
		volumes: []map[string]any{
			{"Name": "idp-sbx-chk-aaa", "CreatedAt": now.Add(-5 * time.Minute).UTC().Format(time.RFC3339)},
			{"Name": "idp-sbx-chk-bbb", "CreatedAt": now.Add(-5 * time.Second).UTC().Format(time.RFC3339)},
			{"Name": "idp-sbx-0123", "CreatedAt": now.Add(-time.Hour).UTC().Format(time.RFC3339)},
		},
	}
	srv := httptest.NewServer(f)
	defer srv.Close()
	e, err := New("tcp://"+strings.TrimPrefix(srv.URL, "http://"), "helper")
	if err != nil {
		t.Fatal(err)
	}
	n, err := e.ReapChecks(t.Context(), 40*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.removedC, " ")
	if !strings.Contains(got, "old-extractor") || !strings.Contains(got, "old-anchor") || strings.Contains(got, "young") || strings.Contains(got, "a-workspace") || strings.Contains(got, "idp-sbx-0123") ||
		fmt.Sprint(f.removedV) != "[idp-sbx-chk-aaa]" || n != 3 {
		t.Errorf("removed containers %v volumes %v (n=%d)", f.removedC, f.removedV, n)
	}
}
