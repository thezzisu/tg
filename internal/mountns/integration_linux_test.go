//go:build linux && integration

package mountns

import (
	"os"
	"testing"
)

// This test requires procfs. Use the test's own PID so concurrent runs are safe.
func TestCurrentProcessMounts(t *testing.T) {
	table, err := ForPID(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if got, ok := table.HostPath(dir); !ok || got != dir {
		t.Fatalf("HostPath(%q) = (%q, %v), want same path", dir, got, ok)
	}
}
