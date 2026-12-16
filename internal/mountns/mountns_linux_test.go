//go:build linux

package mountns

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseMountInfoUnescapesPaths(t *testing.T) {
	data := []byte("1244 757 0:123 / / rw - tmpfs tmpfs rw\n" +
		"1581 1244 252:0 /home/alice/My\\040Data/x /home/alice/x rw - xfs /dev/root rw\n" +
		"1582 1244 252:0 /back\\134slash /mnt/a\\011b rw - xfs /dev/root rw\n" +
		"1583 1244 252:0 /literal\\134040 /mnt/a\\012b rw - xfs /dev/root rw\n")
	mounts, err := parseMountInfo(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != 4 {
		t.Fatalf("parsed %d mounts, want 4", len(mounts))
	}
	if got := mounts[1]; got.root != "/home/alice/My Data/x" || got.mountPoint != "/home/alice/x" {
		t.Fatalf("escaped spaces parsed as %+v", got)
	}
	if got := mounts[2]; got.root != `/back\slash` || got.mountPoint != "/mnt/a\tb" {
		t.Fatalf("escaped backslash/tab parsed as %+v", got)
	}
	if got := mounts[3]; got.root != `/literal\040` || got.mountPoint != "/mnt/a\nb" {
		t.Fatalf("literal escape/newline parsed as %+v", got)
	}
}

func TestBestMountUsesLongestPathBoundaryAndOvermounts(t *testing.T) {
	table := &Table{mounts: []mount{
		{root: "/", mountPoint: "/"},
		{root: "/host/data", mountPoint: "/home/alice/data"},
		{root: "/host/data2", mountPoint: "/home/alice/data"},
		{root: "/host/other", mountPoint: "/home/alice/data-extra"},
	}}
	for path, want := range map[string]string{
		"/home/alice/data/file":       "/host/data2",
		"/home/alice/data-extra/file": "/host/other",
		"/home/alice/database/file":   "/",
	} {
		m, ok := table.bestMount(path)
		if !ok || m.root != want {
			t.Fatalf("bestMount(%q) = (%+v, %v), want root %q", path, m, ok, want)
		}
	}
}

func TestHostPathMapsBindMountByInode(t *testing.T) {
	base := t.TempDir()
	host := filepath.Join(base, "host", "xwechat_files")
	procRoot := filepath.Join(base, "proc", "root")
	live := filepath.Join(procRoot, "home", "alice", "xwechat_files")
	for _, dir := range []string{host, live} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hostFile := filepath.Join(host, "state.txt")
	if err := os.WriteFile(hostFile, []byte("same inode"), 0o600); err != nil {
		t.Fatal(err)
	}
	liveFile := filepath.Join(live, "state.txt")
	if err := os.Link(hostFile, liveFile); err != nil {
		t.Fatal(err)
	}
	table := &Table{
		procRoot: procRoot,
		mounts: []mount{
			{root: "/", mountPoint: "/"},
			{root: host, mountPoint: "/home/alice/xwechat_files"},
		},
	}
	got, ok := table.HostPath("/home/alice/xwechat_files/state.txt")
	if !ok || got != hostFile {
		t.Fatalf("HostPath = (%q, %v), want (%q, true)", got, ok, hostFile)
	}
	if live, ok := table.LivePath("/home/alice/xwechat_files/state.txt"); !ok || live != liveFile {
		t.Fatalf("LivePath = (%q, %v), want (%q, true)", live, ok, liveFile)
	}
	if _, ok := table.HostPath("/home/alice/xwechat_files/missing"); ok {
		t.Fatal("missing sandbox file must not map")
	}
}

func TestHostPathRequiresMatchingInode(t *testing.T) {
	base := t.TempDir()
	procRoot := filepath.Join(base, "proc")
	mountRoot := filepath.Join(base, "backing")
	clean := filepath.Join(t.TempDir(), "data")
	liveFile := procRoot + clean
	hostFile := clean
	backingFile := filepath.Join(mountRoot, filepath.Base(clean))
	for _, path := range []string{liveFile, hostFile, backingFile} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	table := &Table{
		procRoot: procRoot,
		mounts: []mount{
			{root: "/", mountPoint: "/"},
			{root: mountRoot, mountPoint: filepath.Dir(clean)},
		},
	}
	if _, ok := table.HostPath(clean); ok {
		t.Fatal("HostPath accepted a sandbox path whose host and backing files have different inodes")
	}
}

func TestParseMountInfoSkipsMalformedLines(t *testing.T) {
	broken := "truncated\n1 2 0:3 / / rw bad no separator here\n2 3 0:4 / relative rw - tmpfs tmpfs rw\n"
	if _, err := parseMountInfo([]byte(broken)); err == nil {
		t.Fatal("accepted a table without usable entries")
	}
	data := broken + "3 4 0:5 / /volume rw shared:1 master:2 - tmpfs tmpfs rw\n"
	got, err := parseMountInfo([]byte(data))
	if err != nil || len(got) != 1 || got[0].mountPoint != "/volume" {
		t.Fatalf("mixed table = %+v, %v", got, err)
	}
}
