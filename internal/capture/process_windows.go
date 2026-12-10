//go:build windows

package capture

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xiaotianxt/tg/internal/dict"
)

type winModuleInfo struct {
	base uintptr
	size uint32
	path string
}

// winProcessIdentity pins the target Windows desktop client process and its
// loaded engine DLL so the attach step verifies nothing was swapped between
// discovery and attach.
type winProcessIdentity struct {
	pid        uint32
	parentPID  uint32
	createTime windows.Filetime
	exePath    string
	engineDLL  string
	module     winModuleInfo
}

func (p *winProcessIdentity) verify() error {
	ct, exePath, ok := inspectUserProcess(p.pid, nil)
	if !ok {
		return fmt.Errorf("Desktop client process (pid %d) exited during capture setup; retry.", p.pid)
	}
	if ct != p.createTime || !strings.EqualFold(exePath, p.exePath) {
		return fmt.Errorf("Desktop client process changed during capture setup; retry.")
	}
	mod, err := findLoadedModule(p.pid, p.engineDLL)
	if err != nil {
		return err
	}
	if mod.base != p.module.base || !strings.EqualFold(mod.path, p.module.path) {
		return fmt.Errorf("Desktop client engine module changed during capture setup; retry.")
	}
	return nil
}

// enableDebugPrivilege enables SeDebugPrivilege when present on the current
// token (for example in an elevated terminal). A standard user token debugging
// its own desktop client does not have or need this privilege, so errors are
// ignored.
func enableDebugPrivilege() {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return
	}
	defer token.Close()

	privName, err := windows.UTF16PtrFromString("SeDebugPrivilege")
	if err != nil {
		return
	}
	var luid windows.LUID
	if err := windows.LookupPrivilegeValue(nil, privName, &luid); err != nil {
		return
	}
	tp := windows.Tokenprivileges{
		PrivilegeCount: 1,
		Privileges: [1]windows.LUIDAndAttributes{{
			Luid:       luid,
			Attributes: windows.SE_PRIVILEGE_ENABLED,
		}},
	}
	_ = windows.AdjustTokenPrivileges(token, false, &tp, 0, nil, nil)
}

func currentProcessUserSID() *windows.SID {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || tu == nil {
		return nil
	}
	return tu.User.Sid
}

type clientPickKind int

const (
	clientPickMissing clientPickKind = iota
	clientPickNoEngine
	clientPickAmbiguous
	clientPickReady
)

// clientPick is the pure result of choosing one desktop client from a scan.
type clientPick struct {
	kind    clientPickKind
	process *winProcessIdentity
	count   int
}

// findCurrentUserMainProcess locates the single running desktop client process
// owned by the current user that has loaded the database engine DLL.
func findCurrentUserMainProcess(processName, engineDLL string) (*winProcessIdentity, error) {
	procs, err := scanDesktopClients(processName, engineDLL)
	if err != nil {
		return nil, err
	}
	switch pick := selectDesktopClient(procs, 0, windows.Filetime{}); pick.kind {
	case clientPickMissing:
		return nil, fmt.Errorf("%s is not running; open %s first and retry.", dict.AppDisplayName, dict.AppDisplayName)
	case clientPickNoEngine:
		return nil, fmt.Errorf("%s is running, but its engine module (%s) is not loaded yet; wait for the window to appear and retry.", dict.AppDisplayName, engineDLL)
	case clientPickAmbiguous:
		return nil, fmt.Errorf("Found %d independent %s processes; close extra instances and retry.", pick.count, dict.AppDisplayName)
	default:
		return pick.process, nil
	}
}

// scanDesktopClients lists this user's desktop client processes. A process whose
// engine DLL is not loaded yet has an empty module path.
func scanDesktopClients(processName, engineDLL string) ([]*winProcessIdentity, error) {
	enableDebugPrivilege()
	userSID := currentProcessUserSID()

	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("Cannot enumerate Windows processes: %w", err)
	}
	defer windows.CloseHandle(snap)

	var raw []*winProcessIdentity
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snap, &entry); err == nil; err = windows.Process32Next(snap, &entry) {
		name := windows.UTF16ToString(entry.ExeFile[:])
		if !strings.EqualFold(name, processName) {
			continue
		}
		ct, exePath, ok := inspectUserProcess(entry.ProcessID, userSID)
		if !ok {
			continue
		}
		raw = append(raw, &winProcessIdentity{
			pid:        entry.ProcessID,
			parentPID:  entry.ParentProcessID,
			createTime: ct,
			exePath:    exePath,
			engineDLL:  engineDLL,
		})
	}
	if err != nil && !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, fmt.Errorf("Cannot scan Windows processes: %w", err)
	}
	for _, c := range raw {
		mod, merr := findLoadedModule(c.pid, engineDLL)
		if merr == nil {
			c.module = mod
		}
	}
	return raw, nil
}

// selectDesktopClient picks the one independent client that has the engine DLL
// loaded. skipPID/skipCreated excludes a process that just exited (a reused pid
// has a different creation time and is not excluded). Roots — processes whose
// parent is not another client process — win over their children.
func selectDesktopClient(procs []*winProcessIdentity, skipPID uint32, skipCreated windows.Filetime) clientPick {
	filtered := make([]*winProcessIdentity, 0, len(procs))
	for _, p := range procs {
		if skipPID != 0 && p.pid == skipPID && p.createTime == skipCreated {
			continue
		}
		filtered = append(filtered, p)
	}
	if len(filtered) == 0 {
		return clientPick{kind: clientPickMissing}
	}

	pids := make(map[uint32]bool, len(filtered))
	for _, c := range filtered {
		pids[c.pid] = true
	}
	var withEngine []*winProcessIdentity
	var roots []*winProcessIdentity
	for _, c := range filtered {
		if c.module.path == "" {
			continue
		}
		withEngine = append(withEngine, c)
		if !pids[c.parentPID] {
			roots = append(roots, c)
		}
	}
	selected := roots
	if len(selected) == 0 {
		selected = withEngine
	}
	if len(selected) == 0 {
		return clientPick{kind: clientPickNoEngine, count: len(filtered)}
	}
	if len(selected) > 1 {
		return clientPick{kind: clientPickAmbiguous, count: len(selected)}
	}
	return clientPick{kind: clientPickReady, process: selected[0]}
}

func processAlive(pid uint32) bool {
	_, _, ok := inspectUserProcess(pid, nil)
	return ok
}

func inspectUserProcess(pid uint32, expectedSID *windows.SID) (windows.Filetime, string, bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return windows.Filetime{}, "", false
	}
	defer windows.CloseHandle(h)

	if expectedSID != nil {
		var tok windows.Token
		if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err == nil {
			tu, terr := tok.GetTokenUser()
			tok.Close()
			if terr == nil && tu != nil && tu.User.Sid != nil && !tu.User.Sid.Equals(expectedSID) {
				return windows.Filetime{}, "", false
			}
		}
	}

	var createTime, exitTime, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(h, &createTime, &exitTime, &kernelTime, &userTime); err != nil {
		return windows.Filetime{}, "", false
	}

	buf := make([]uint16, windows.MAX_PATH*4)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return windows.Filetime{}, "", false
	}
	return createTime, windows.UTF16ToString(buf[:size]), true
}

func findLoadedModule(pid uint32, dllName string) (winModuleInfo, error) {
	var snap windows.Handle
	var err error
	// CreateToolhelp32Snapshot(TH32CS_SNAPMODULE) returns ERROR_BAD_LENGTH
	// transiently while the target process is loading or unloading a module.
	for range 16 {
		snap, err = windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPMODULE|windows.TH32CS_SNAPMODULE32, pid)
		if !errors.Is(err, windows.ERROR_BAD_LENGTH) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		return winModuleInfo{}, fmt.Errorf("Cannot inspect loaded modules of pid %d: %w", pid, err)
	}
	defer windows.CloseHandle(snap)

	var me windows.ModuleEntry32
	me.Size = uint32(unsafe.Sizeof(me))
	for err = windows.Module32First(snap, &me); err == nil; err = windows.Module32Next(snap, &me) {
		modName := windows.UTF16ToString(me.Module[:])
		modPath := windows.UTF16ToString(me.ExePath[:])
		if strings.EqualFold(modName, dllName) || strings.EqualFold(filepath.Base(modPath), dllName) {
			return winModuleInfo{
				base: me.ModBaseAddr,
				size: me.ModBaseSize,
				path: modPath,
			}, nil
		}
	}
	if err != nil && !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return winModuleInfo{}, fmt.Errorf("Cannot enumerate modules of pid %d: %w", pid, err)
	}
	return winModuleInfo{}, fmt.Errorf("Module %s is not loaded in pid %d", dllName, pid)
}
