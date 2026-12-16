package deploy

import (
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
