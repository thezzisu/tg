//go:build windows

package capture

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestSelectDesktopClient(t *testing.T) {
	engine := func(pid, parent uint32) *winProcessIdentity {
		return &winProcessIdentity{
			pid:        pid,
			parentPID:  parent,
			createTime: windows.Filetime{LowDateTime: pid},
			module:     winModuleInfo{base: uintptr(pid) << 12, path: `C:\client\engine.dll`},
		}
	}
	bare := func(pid, parent uint32) *winProcessIdentity {
		return &winProcessIdentity{
			pid:        pid,
			parentPID:  parent,
			createTime: windows.Filetime{LowDateTime: pid},
		}
	}

	root := engine(10, 1)
	child := engine(11, 10)
	other := engine(12, 2)
	starting := bare(13, 1)

	tests := []struct {
		name    string
		procs   []*winProcessIdentity
		skipPID uint32
		kind    clientPickKind
		pid     uint32
		count   int
	}{
		{name: "none", kind: clientPickMissing},
		{name: "starting", procs: []*winProcessIdentity{starting}, kind: clientPickNoEngine, count: 1},
		{name: "one", procs: []*winProcessIdentity{root}, kind: clientPickReady, pid: 10},
		{name: "child of client", procs: []*winProcessIdentity{root, child}, kind: clientPickReady, pid: 10},
		{name: "two roots", procs: []*winProcessIdentity{root, other}, kind: clientPickAmbiguous, count: 2},
		{name: "skip exited root", procs: []*winProcessIdentity{root, child}, skipPID: 10, kind: clientPickReady, pid: 11},
		{name: "only exited", procs: []*winProcessIdentity{root}, skipPID: 10, kind: clientPickMissing},
		{name: "reused pid", procs: []*winProcessIdentity{{
			pid:        10,
			parentPID:  1,
			createTime: windows.Filetime{LowDateTime: 99},
			module:     winModuleInfo{path: `C:\client\engine.dll`},
		}}, skipPID: 10, kind: clientPickReady, pid: 10},
		{name: "engine child of bare parent", procs: []*winProcessIdentity{starting, child}, kind: clientPickReady, pid: 11},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := selectDesktopClient(tc.procs, tc.skipPID, windows.Filetime{LowDateTime: tc.skipPID})
			if got.kind != tc.kind {
				t.Fatalf("kind = %d, want %d", got.kind, tc.kind)
			}
			if tc.kind == clientPickReady {
				if got.process == nil || got.process.pid != tc.pid {
					t.Fatalf("pid = %v, want %d", got.process, tc.pid)
				}
			}
			if tc.count != 0 && got.count != tc.count {
				t.Fatalf("count = %d, want %d", got.count, tc.count)
			}
		})
	}
}
