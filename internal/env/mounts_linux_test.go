//go:build linux

package env

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/thezzisu/tg/v2/internal/mountns"
)

func TestClientViewSharesLazyMissAcrossCopies(t *testing.T) {
	var calls atomic.Int32
	e := Env{Home: t.TempDir(), mapClientPath: lazyPathMapper(func() *mountns.Table {
		calls.Add(1)
		return nil
	})}
	copyEnv := e
	view := e.ClientPaths()
	e.RefreshClientMounts()
	if calls.Load() != 0 {
		t.Fatal("creating or replacing a view loaded the snapshot")
	}
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() { view.AccountFilesDirs() })
		group.Go(func() { copyEnv.ClientPaths().KVCommDirs("") })
	}
	group.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("old views performed %d lookups, want one", got)
	}
}
