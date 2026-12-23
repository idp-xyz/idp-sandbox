package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Staged delivery on Kubernetes (delivered-files-design-v2.md sections 2.5, 9): the extractor's pods are cut off like a run's, and the runs namespace
// holds the pieces of two inputs at once. The single replica is checked by TestSandboxIsOneReplica... in manifests_test.go and, in CI, by tools/k8s_check.py.

func TestCheckPodsAreCutOffFromTheNetworkLikeRuns(t *testing.T) {
	m := loadAll(t)
	p := m.find("NetworkPolicy", runsNS, "run-pods-no-network")
	if p == nil {
		t.Fatal("no policy that cuts run pods off")
	}
	roles := ""
	for _, e := range list(p, "spec", "podSelector", "matchExpressions") {
		if str(e, "key") == "idp.sandbox/role" {
			roles = strings.Join(strs(list(e, "values")), ",")
		}
	}
	if roles != "check,file,run" {
		t.Errorf("the roles the policy cuts off: %q", roles)
	}
	if len(list(p, "spec", "ingress")) != 0 || len(list(p, "spec", "egress")) != 0 {
		t.Error("the policy lets something through")
	}
}

func TestTheRunsNamespaceHoldsTheConfigMapsOfTwoChecks(t *testing.T) {
	m := loadAll(t)
	q := m.find("ResourceQuota", runsNS, "idp-sandbox-runs")
	n, err := strconv.Atoi(str(q, "spec", "hard", "configmaps"))
	if err != nil {
		t.Fatal(err)
	}
	// two checks of 25 MiB (26 pieces each), a transfer of that size, and the small ones of the runs
	if n < 2*26+26+20 {
		t.Errorf("%d ConfigMaps are not enough for two checks and a transfer of 25 MiB", n)
	}
}

// 附三.4 and RUNBOOK section 8: the service holds eight stages of 25 MiB, the input of two checks (twice over), and what each structural check keeps
// (up to 48 MiB), so 256 MiB is not enough; the Deployment is given what the RUNBOOK says.
func TestTheDeploymentHoldsTheHoldArea(t *testing.T) {
	m := loadAll(t)
	var mem string
	for _, d := range m.byKind["Deployment"] {
		if ns(d) == svcNS {
			for _, c := range list(d, "spec", "template", "spec", "containers") {
				mem = str(c, "resources", "limits", "memory")
			}
		}
	}
	n, err := strconv.Atoi(strings.TrimSuffix(mem, "Mi"))
	if err != nil || !strings.HasSuffix(mem, "Mi") {
		t.Fatalf("the memory limit is %q", mem)
	}
	if need := 8*25 + 2*2*25 + 2*48; n < need {
		t.Errorf("a limit of %d Mi cannot hold the hold area and two checks (%d Mi)", n, need)
	}
}

// 附四.4: every base image is the mirror's (whose digest the platform pins), in the FROM lines, the ARG defaults and the BASE defaults of the build scripts
func TestEveryBaseImageIsTheMirrorsAndTheCheckSeesAFloatingOne(t *testing.T) {
	run := func(dir string) (string, error) {
		out, err := exec.Command("bash", "../../deploy/check-images.sh", dir).CombinedOutput()
		return string(out), err
	}
	if out, err := run("../.."); err != nil {
		t.Fatalf("the repository names a base that is not the mirror's:\n%s", out)
	}
	for name, files := range map[string]map[string]string{
		"a floating FROM":                         {"Dockerfile": "FROM python:3.12-slim\n"},                                   // mirror:upstream: a case the check must refuse
		"a source FROM":                           {"d/Dockerfile.x": "FROM public.ecr.aws/docker/library/python:3.12-slim\n"}, // mirror:upstream: a case the check must refuse
		"a floating ARG default":                  {"Dockerfile": "ARG BASE=python:3.12-slim\nFROM ${BASE}\n"},
		"a floating BASE":                         {"build.sh": "BASE=\"${BASE:-python:3.12-slim}\"\n"},
		"a bare FROM":                             {"Dockerfile": "FROM alpine\n"},
		"a bare FROM with AS":                     {"Dockerfile": "FROM python AS build\n"},
		"a stage nobody declared":                 {"Dockerfile": "FROM build AS final\n"},
		"a bare ARG default":                      {"Dockerfile": "ARG BASE=python\nFROM ${BASE}\n"},
		"an ARG with a digit":                     {"Dockerfile": "ARG BASE2=python:3.12-slim\nFROM ${BASE2}\n"}, // mirror:upstream: a case the check must refuse
		"an ARG with a bare default used by FROM": {"Dockerfile": "ARG IMG=alpine\nFROM $IMG\n"},
		"another variable in a script":            {"build.sh": "IMG=\"${IMG:-python:3.12-slim}\"\ndocker run \"$IMG\"\n"},
		"a bare default in a script":              {"build.sh": "IMG=\"${IMG:-alpine}\"\n"},
		"a build-arg in a script":                 {"build.sh": "docker build --build-arg BASE=python:3.12-slim -t x .\n"}, // mirror:upstream: a case the check must refuse
		"a build-arg of another name":             {"Dockerfile": "ARG FOO\nFROM ${FOO}\n", "build.sh": "docker build --build-arg FOO=python:3.12 .\n"},
	} {
		dir := t.TempDir()
		for f, c := range files {
			p := filepath.Join(dir, f)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, []byte(c), 0o644)
		}
		if out, err := run(dir); err == nil {
			t.Errorf("%s was not seen: %s", name, out)
		}
	}
	ok := t.TempDir()
	_ = os.WriteFile(filepath.Join(ok, "Dockerfile"), []byte("ARG BASE=ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim\nFROM ${BASE} AS build\nFROM scratch\nFROM build\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ok, "ok.sh"), []byte("docker build --build-arg BASE=\"ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim\" --build-arg V=1 .\nIMG=\"${IMG:-idp-sandbox-office:dev}\"\nX=\"${LOAD_IMAGES:-0}\"\ndocker run \"${B:-$BASE}\"\n"), 0o644)
	if out, err := run(ok); err != nil {
		t.Errorf("the mirror's name was refused: %s", out)
	}
}
