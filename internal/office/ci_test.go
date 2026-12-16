package office_test

import (
	"os"
	"testing"
)

// skipOrFail is t.Skip where a missing tool is the developer's business, and a failure in CI (CI=true): a test that is skipped there proves nothing
// (delivered-files-design-v2.md appendix 4, 4).
func skipOrFail(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("CI") == "true" {
		t.Fatalf("skipped in CI: %s", why)
	}
	t.Skip(why)
}
