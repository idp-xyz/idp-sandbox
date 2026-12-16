package kube

// The extractor's Job (delivered-files-design-v2.md section 2.5): the file is the pieces of ConfigMaps mounted read only at /in (the extractor puts them
// together and hashes them), there is no workspace, the pod runs under the RuntimeClass of the extractor (gVisor), the wrapper sets limits and
// keeps the command's stderr in a pipe rather than in a file, and the Job, its pod and the ConfigMaps are deleted as soon as the output is read.

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"idp-sandbox/internal/sandbox"
)

// checkRole is the role label of the extractor's pods and ConfigMaps (the runs namespace's NetworkPolicy selects it, like run and file).
const checkRole = "check"

// wrapCheck is wrap for the extractor. The limits are set first and a failure to set one ends the run (fail closed): no core file, at most 64 open
// files, and no file may be written at all (the input is read, the output is a pipe). The command's stdout goes where the container's does, and
// its stderr into a pipe that is read into memory, so that it is never on a disk (the wrap of runs puts it in /tmp/idp-stderr, which a file size
// limit of 0 would kill); after a marker the code cannot know, the first bytes of it are printed behind the output. The exit status is the command's.
func wrapCheck(marker string, outputBytes int, cmd []string) []string {
	script := fmt.Sprintf(`ulimit -c 0 && ulimit -n 64 && ulimit -f 0 || exit 126
exec 3>&1
e=$("$@" 2>&1 >&3 3>&-); c=$?
printf '\n--IDP-STDERR-%s--\n'; printf '%%s' "$e" | head -c %d; exit $c`, marker, outputBytes+1)
	return append([]string{"sh", "-c", script, "sh"}, cmd...)
}

// RunCheck runs the extractor on spec.Data (sandbox.CheckBackend). Its stdout is the result's Stdout.
func (k *Kube) RunCheck(ctx context.Context, spec sandbox.CheckSpec) (sandbox.RunResult, error) {
	var chunks [][]byte
	for off := 0; off < len(spec.Data) || off == 0; off += chunkIn {
		chunks = append(chunks, spec.Data[off:min(off+chunkIn, len(spec.Data))])
	}
	if len(chunks) > 4 {
		big.Lock() // many ConfigMaps at once: the runs namespace has a quota of them
		defer big.Unlock()
	}
	file := "f." + spec.Ext
	return k.execute(ctx, jobSpec{role: checkRole, noWorkspace: true, image: spec.Image, chunks: chunks,
		userCmd: []string{"python", "-I", "-B", "/usr/local/bin/filecheck", spec.SHA256, "/in/" + file},
		limits:  sandbox.Limits{MemoryBytes: spec.MemoryBytes, CPUs: 1, Pids: 16, Timeout: spec.Timeout, OutputBytes: 7<<20 + 1, WorkspaceBytes: 0, TmpBytes: 8 << 20}}, spec.Timeout)
}

type aged struct {
	Metadata struct {
		Name              string    `json:"name"`
		CreationTimestamp time.Time `json:"creationTimestamp"`
	} `json:"metadata"`
}

// ReapChecks deletes the Jobs and ConfigMaps of an extractor that are older than olderThan: what a delete that failed left behind.
func (k *Kube) ReapChecks(ctx context.Context, olderThan time.Duration) (int, error) {
	n, cutoff := 0, time.Now().Add(-olderThan)
	sel := url.Values{"labelSelector": {LabelKey + "=" + k.cfg.Owner + "," + RoleLabel + "=" + checkRole}}
	for _, res := range []string{"jobs", "configmaps"} {
		var l struct {
			Items []aged `json:"items"`
		}
		if err := k.c.json(ctx, http.MethodGet, k.ns(res), sel, nil, &l); err != nil {
			return n, err
		}
		for _, it := range l.Items {
			if it.Metadata.CreationTimestamp.IsZero() || it.Metadata.CreationTimestamp.After(cutoff) {
				continue
			}
			if err := k.delete(ctx, res, it.Metadata.Name); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}

var _ sandbox.CheckBackend = (*Kube)(nil)
