//go:build windows && amd64

package capture

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/xiaotianxt/tg/internal/dict"
	"github.com/xiaotianxt/tg/internal/keys"
	"github.com/xiaotianxt/tg/internal/logx"
)

var (
	kernel32DLL                   = windows.NewLazySystemDLL("kernel32.dll")
	procDebugActiveProcess        = kernel32DLL.NewProc("DebugActiveProcess")
	procDebugActiveProcessStop    = kernel32DLL.NewProc("DebugActiveProcessStop")
	procDebugSetProcessKillOnExit = kernel32DLL.NewProc("DebugSetProcessKillOnExit")
	procWaitForDebugEvent         = kernel32DLL.NewProc("WaitForDebugEvent")
	procContinueDebugEvent        = kernel32DLL.NewProc("ContinueDebugEvent")
	procGetThreadContext          = kernel32DLL.NewProc("GetThreadContext")
	procSetThreadContext          = kernel32DLL.NewProc("SetThreadContext")
	procSuspendThread             = kernel32DLL.NewProc("SuspendThread")
)

const (
	winPollIntervalMs = 200

	// Debug event codes (minwinbase.h).
	exceptionDebugEvent     = 1
	createThreadDebugEvent  = 2
	createProcessDebugEvent = 3
	exitThreadDebugEvent    = 4
	exitProcessDebugEvent   = 5
	loadDLLDebugEvent       = 6

	// ContinueDebugEvent statuses.
	dbgContinue            uint32 = 0x00010002
	dbgExceptionNotHandled uint32 = 0x80010001

	// Exception codes.
	statusBreakpoint uint32 = 0x80000003
	statusSingleStep uint32 = 0x80000004
	statusWX86Break  uint32 = 0x4000001f
	statusWX86Step   uint32 = 0x4000001e

	// AMD64 CONTEXT flags (winnt.h).
	contextAMD64          uint32 = 0x00100000
	contextControl        uint32 = contextAMD64 | 0x00000001
	contextInteger        uint32 = contextAMD64 | 0x00000002
	contextDebugRegisters uint32 = contextAMD64 | 0x00000010
	contextInspectHit     uint32 = contextControl | contextInteger | contextDebugRegisters

	// x86 EFLAGS Resume Flag (bit 16): suppresses instruction-breakpoint #DB
	// faults for the single instruction at RIP and self-clears on retirement.
	eflagsResumeFlag uint32 = 0x00010000

	// DR7 bits for DR0: bit 0 enables DR0 locally, bits 16..19 select execute
	// (00) and 1-byte length (00).
	dr7DR0ClearMask uint64 = 0x000f0003
	dr7DR0Exec1Byte uint64 = 0x00000001

	threadDebugAccess uint32 = windows.THREAD_GET_CONTEXT | windows.THREAD_SET_CONTEXT | windows.THREAD_SUSPEND_RESUME | windows.THREAD_QUERY_INFORMATION

	sqlcipherPageSize      = 4096
	sqlcipher4Version      = 4
	sqlcipher3Version      = 3
	unsafeDataBufferOffset = 0x08
	unsafeDataSizeOffset   = 0x10
)

// winCaptureState models the Windows hardware-breakpoint capture lifecycle.
type winCaptureState int

const (
	winStateInit winCaptureState = iota
	winStateAttached
	winStateArmed
	winStateCaptured
)

func (s winCaptureState) String() string {
	switch s {
	case winStateInit:
		return "init"
	case winStateAttached:
		return "attached"
	case winStateArmed:
		return "armed"
	case winStateCaptured:
		return "captured"
	default:
		return "unknown"
	}
}

// m128a is a 128-bit XMM slot inside AMD64 CONTEXT.
type m128a struct {
	Low  uint64
	High int64
}

// amd64Context matches Windows x64 CONTEXT (winnt.h, 1232 bytes = 0x4d0).
// Instances passed to GetThreadContext/SetThreadContext must be 16-byte aligned
// via newAlignedAMD64Context.
type amd64Context struct {
	P1Home               uint64
	P2Home               uint64
	P3Home               uint64
	P4Home               uint64
	P5Home               uint64
	P6Home               uint64
	ContextFlags         uint32
	MxCsr                uint32
	SegCs                uint16
	SegDs                uint16
	SegEs                uint16
	SegFs                uint16
	SegGs                uint16
	SegSs                uint16
	EFlags               uint32
	Dr0                  uint64
	Dr1                  uint64
	Dr2                  uint64
	Dr3                  uint64
	Dr6                  uint64
	Dr7                  uint64
	Rax                  uint64
	Rcx                  uint64
	Rdx                  uint64
	Rbx                  uint64
	Rsp                  uint64
	Rbp                  uint64
	Rsi                  uint64
	Rdi                  uint64
	R8                   uint64
	R9                   uint64
	R10                  uint64
	R11                  uint64
	R12                  uint64
	R13                  uint64
	R14                  uint64
	R15                  uint64
	Rip                  uint64
	FltSave              [512]byte
	VectorRegister       [26]m128a
	VectorControl        uint64
	DebugControl         uint64
	LastBranchToRip      uint64
	LastBranchFromRip    uint64
	LastExceptionToRip   uint64
	LastExceptionFromRip uint64
}

func newAlignedAMD64Context() (*amd64Context, []byte) {
	backing := make([]byte, unsafe.Sizeof(amd64Context{})+16)
	misalign := uintptr(unsafe.Pointer(&backing[0])) & 15
	offset := (16 - misalign) & 15
	return (*amd64Context)(unsafe.Pointer(&backing[offset])), backing
}

// debugEvent matches Windows x64 DEBUG_EVENT (176 bytes = 0xb0).
type debugEvent struct {
	Code      uint32
	ProcessID uint32
	ThreadID  uint32
	_         uint32
	U         [160]byte
}

type exceptionDebugInfo struct {
	ExceptionCode        uint32
	ExceptionFlags       uint32
	ExceptionRecord      uintptr
	ExceptionAddress     uintptr
	NumberParameters     uint32
	_                    uint32
	ExceptionInformation [15]uintptr
	FirstChance          uint32
}

type createProcessDebugInfo struct {
	File        windows.Handle
	Process     windows.Handle
	Thread      windows.Handle
	BaseOfImage uintptr
}

type loadDLLDebugInfo struct {
	File      windows.Handle
	BaseOfDLL uintptr
}

type winCaptureRequest struct {
	identity        *winProcessIdentity
	hookRVA         uint32
	codeFingerprint [hookFingerprintLen]byte
	timeout         int
	validate        func(*[32]byte) bool
}

// hwBreakpointCapture attaches to the running client without modifying any
// code or memory in the target process, arms a DR0 hardware execution
// breakpoint at the cipher-key configuration entry across all client threads,
// reads the 32-byte account material on login, clears DR0/DR7, and detaches.
//
// Logout exits that process. Capture keeps waiting until the timeout and arms
// the same breakpoint on the replacement process, whether the old process
// spawned it or the user opened the client again.
func hwBreakpointCapture(ctx context.Context, req winCaptureRequest) (*keys.Material, error) {
	// Win32 debug objects live on the calling OS thread's TEB; keep the entire
	// attach -> wait -> detach lifecycle pinned to one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	s := &winDebugSession{
		processName:     filepath.Base(req.identity.exePath),
		engineDLL:       req.identity.engineDLL,
		hookRVA:         req.hookRVA,
		codeFingerprint: req.codeFingerprint,
		threads:         make(map[uint32]trackedThread),
		procs:           make(map[uint32]*debuggedProc),
		state:           winStateInit,
		seenCandidates:  make(map[[capturedMaterialLen]byte]bool),
		validate:        req.validate,
	}
	defer s.close()

	if err := s.attachInitial(req.identity); err != nil {
		return nil, err
	}
	return s.loop(ctx, req.timeout)
}

// debuggedProc is one process this thread is debugging. A logout replacement
// is often a child of the process we attached to, so it arrives as its own
// debuggee and must be armed separately.
type debuggedProc struct {
	handle     windows.Handle
	hookVA     uintptr
	createTime windows.Filetime
	armed      bool
	broke      bool // initial breakpoint already continued
	client     bool
}

type trackedThread struct {
	handle windows.Handle
	pid    uint32
}

type winDebugSession struct {
	processName     string
	engineDLL       string
	hookRVA         uint32
	codeFingerprint [hookFingerprintLen]byte
	threads         map[uint32]trackedThread
	procs           map[uint32]*debuggedProc
	state           winCaptureState
	ignoredHits     int
	seenCandidates  map[[capturedMaterialLen]byte]bool
	stashed         [][capturedMaterialLen]byte
	validate        func(*[32]byte) bool
	// exitedPID/exitedCreated exclude a process that just died from the next
	// scan. A reused pid has a different creation time and is not excluded.
	exitedPID     uint32
	exitedCreated windows.Filetime
	sawTargetExit bool
	lastPoll      time.Time
	pollNote      string
	// initialBreak records a first breakpoint for a pid we are not tracking as
	// a client, so it is continued once and does not enter procs.
	initialBreak map[uint32]bool
}

func (s *winDebugSession) attachInitial(id *winProcessIdentity) error {
	h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_INFORMATION, false, id.pid)
	if err != nil {
		return fmt.Errorf("Cannot open desktop client process (pid %d): %w", id.pid, err)
	}
	hookVA := id.module.base + uintptr(s.hookRVA)
	if err := verifyRemoteCode(h, hookVA, s.codeFingerprint); err != nil {
		_ = windows.CloseHandle(h)
		return err
	}
	if err := debugActiveProcess(id.pid); err != nil {
		_ = windows.CloseHandle(h)
		return fmt.Errorf("Cannot attach to desktop client (pid %d): %w", id.pid, err)
	}
	// Guarantee that an unexpected exit, cancellation, or Ctrl-C never kills
	// the user's desktop client. This applies to every process this thread
	// debugs, including a replacement the client spawns on logout.
	_ = debugSetProcessKillOnExit(false)
	s.procs[id.pid] = &debuggedProc{
		handle:     h,
		hookVA:     hookVA,
		createTime: id.createTime,
		armed:      true,
		client:     true,
	}
	s.armProcessThreads(id.pid, hookVA)
	s.state = winStateArmed
	logx.Debugf("Armed Windows DR0 capture on pid %d at %#x (RVA %#x).", id.pid, hookVA, s.hookRVA)
	return nil
}

func verifyRemoteCode(proc windows.Handle, hookVA uintptr, fingerprint [hookFingerprintLen]byte) error {
	var live [hookFingerprintLen]byte
	if err := readRemoteBytes(proc, hookVA, live[:]); err != nil {
		return fmt.Errorf("Cannot read desktop client hook code at %#x: %w", hookVA, err)
	}
	if live != fingerprint {
		return fmt.Errorf("Desktop client code at %#x did not match the PE fingerprint; retry.", hookVA)
	}
	return nil
}

func (s *winDebugSession) hasArmedClient() bool {
	for _, p := range s.procs {
		if p.armed {
			return true
		}
	}
	return false
}

func (s *winDebugSession) armProcessThreads(pid uint32, hookVA uintptr) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return
	}
	defer windows.CloseHandle(snap)

	var te windows.ThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID != pid {
			continue
		}
		s.trackAndArmThread(te.ThreadID, pid, hookVA, true)
	}
}

func (s *winDebugSession) trackAndArmThread(tid, pid uint32, hookVA uintptr, suspend bool) {
	if hookVA == 0 {
		return
	}
	th, ok := s.threads[tid]
	if !ok {
		opened, err := windows.OpenThread(threadDebugAccess, false, tid)
		if err != nil {
			return
		}
		th = trackedThread{handle: opened, pid: pid}
		s.threads[tid] = th
	}
	_ = setThreadHardwareBreak(th.handle, hookVA, suspend)
}

func (s *winDebugSession) untrackThread(tid uint32) {
	if th, ok := s.threads[tid]; ok {
		_ = windows.CloseHandle(th.handle)
		delete(s.threads, tid)
	}
}

func (s *winDebugSession) dropProcess(pid uint32) {
	for tid, th := range s.threads {
		if th.pid == pid {
			_ = windows.CloseHandle(th.handle)
			delete(s.threads, tid)
		}
	}
	p := s.procs[pid]
	if p == nil {
		return
	}
	if p.handle != 0 {
		_ = windows.CloseHandle(p.handle)
	}
	delete(s.procs, pid)
}

func (s *winDebugSession) close() {
	for i := range s.stashed {
		clear(s.stashed[i][:])
	}
	for _, th := range s.threads {
		// A thread of an already-exited process cannot be suspended; trying
		// anyway can stall cleanup and keep the client's singleton held.
		if processAlive(th.pid) {
			_ = clearThreadHardwareBreak(th.handle, true)
		}
		_ = windows.CloseHandle(th.handle)
	}
	s.threads = nil
	for pid, p := range s.procs {
		_ = debugActiveProcessStop(pid)
		if p.handle != 0 {
			_ = windows.CloseHandle(p.handle)
		}
	}
	s.procs = nil
}

func (s *winDebugSession) loop(ctx context.Context, timeoutSecs int) (*keys.Material, error) {
	var deadline time.Time
	if timeoutSecs > 0 {
		deadline = time.Now().Add(time.Duration(timeoutSecs) * time.Second)
	}
	var ev debugEvent
	for {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("Login key capture was canceled")
		default:
		}

		if mat := s.recheckStashed(); mat != nil {
			s.state = winStateCaptured
			return mat, nil
		}

		waitMs := uint32(winPollIntervalMs)
		if !deadline.IsZero() {
			rem := time.Until(deadline)
			if rem <= 0 {
				if len(s.stashed) > 0 {
					// Return the newest captured 32-byte key material so the
					// caller can run final storage validation and diagnostics.
					last := s.stashed[len(s.stashed)-1]
					s.state = winStateCaptured
					return keys.MaterialFromBytes(last), nil
				}
				if s.sawTargetExit && !s.hasArmedClient() {
					return nil, fmt.Errorf("Login key capture timed out after %d seconds; the desktop client exited before account key material was captured.", timeoutSecs)
				}
				return nil, fmt.Errorf("Login key capture timed out after %d seconds (%d non-matching hit(s)).", timeoutSecs, s.ignoredHits)
			}
			if ms := rem.Milliseconds(); ms >= 0 && uint32(ms)+1 < waitMs {
				waitMs = uint32(ms) + 1
			}
		}

		if !s.hasArmedClient() && time.Since(s.lastPoll) >= time.Duration(winPollIntervalMs)*time.Millisecond {
			s.lastPoll = time.Now()
			s.pollForClient()
		}

		if len(s.procs) == 0 {
			timer := time.NewTimer(time.Duration(waitMs) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, fmt.Errorf("Login key capture was canceled")
			case <-timer.C:
			}
			continue
		}

		ok, err := waitForDebugEvent(&ev, waitMs)
		if !ok {
			if errors.Is(err, windows.ERROR_SEM_TIMEOUT) || errors.Is(err, windows.WAIT_TIMEOUT) {
				continue
			}
			// The last debuggee can disappear between the check above and the
			// wait. Keep polling until the timeout instead of failing the login.
			if !s.hasArmedClient() {
				s.notePoll(err.Error())
				time.Sleep(time.Duration(waitMs) * time.Millisecond)
				continue
			}
			return nil, fmt.Errorf("WaitForDebugEvent failed: %w", err)
		}

		mat, done, loopErr := s.handleEvent(&ev)
		if loopErr != nil {
			return nil, loopErr
		}
		if done {
			s.state = winStateCaptured
			return mat, nil
		}
	}
}

func (s *winDebugSession) pollForClient() {
	procs, err := scanDesktopClients(s.processName, s.engineDLL)
	if err != nil {
		s.notePoll(err.Error())
		return
	}
	pick := selectDesktopClient(procs, s.exitedPID, s.exitedCreated)
	switch pick.kind {
	case clientPickReady:
		s.attachDiscovered(pick.process)
	case clientPickNoEngine:
		s.notePoll("engine not loaded")
	case clientPickAmbiguous:
		s.notePoll(fmt.Sprintf("%d clients", pick.count))
	default:
		s.notePoll("not running")
	}
}

func (s *winDebugSession) notePoll(msg string) {
	if msg == s.pollNote {
		return
	}
	s.pollNote = msg
	logx.Debugf("Waiting for desktop client: %s", msg)
}

func (s *winDebugSession) attachDiscovered(id *winProcessIdentity) {
	if id == nil || !processAlive(id.pid) {
		return
	}
	if p := s.procs[id.pid]; p != nil {
		if !p.armed {
			s.armModule(id.pid, p, id.module.base, id.module.path)
		}
		return
	}
	h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_INFORMATION, false, id.pid)
	if err != nil {
		s.notePoll(err.Error())
		return
	}
	if err := debugActiveProcess(id.pid); err != nil {
		_ = windows.CloseHandle(h)
		s.notePoll(err.Error())
		return
	}
	_ = debugSetProcessKillOnExit(false)
	p := &debuggedProc{handle: h, client: true, createTime: id.createTime}
	s.procs[id.pid] = p
	s.armModule(id.pid, p, id.module.base, id.module.path)
}

// armModule sets DR0 on a process whose engine DLL is loaded at base.
// modulePath lets a restarted client with a different build retarget the hook.
func (s *winDebugSession) armModule(pid uint32, p *debuggedProc, base uintptr, modulePath string) {
	if p == nil || base == 0 {
		return
	}
	if p.handle == 0 {
		h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_INFORMATION, false, pid)
		if err != nil {
			logx.Debugf("Cannot open desktop client pid %d: %v", pid, err)
			return
		}
		p.handle = h
	}
	if p.createTime == (windows.Filetime{}) {
		p.createTime = processCreateTime(p.handle)
	}
	hookVA := base + uintptr(s.hookRVA)
	if p.armed && p.hookVA == hookVA {
		return
	}
	if err := verifyRemoteCode(p.handle, hookVA, s.codeFingerprint); err != nil {
		va, ok := s.retargetHook(p.handle, base, modulePath)
		if !ok {
			logx.Debugf("Not arming pid %d at %#x: %v", pid, hookVA, err)
			return
		}
		hookVA = va
	}
	replaced := s.sawTargetExit
	for otherID, other := range s.procs {
		if otherID != pid && other.armed {
			replaced = true
			break
		}
	}
	p.hookVA = hookVA
	p.client = true
	p.armed = true
	s.armProcessThreads(pid, hookVA)
	if replaced {
		logx.Infof("已重新附加到%s,请完成登录。", dict.AppLocalizedName)
	}
	logx.Debugf("Armed Windows DR0 capture on pid %d at %#x (RVA %#x).", pid, hookVA, s.hookRVA)
}

func (s *winDebugSession) retargetHook(proc windows.Handle, base uintptr, modulePath string) (uintptr, bool) {
	modulePath = trimDevicePrefix(modulePath)
	if modulePath == "" {
		return 0, false
	}
	hook, err := findPEHook(modulePath)
	if err != nil {
		return 0, false
	}
	hookVA := base + uintptr(hook.rva)
	if err := verifyRemoteCode(proc, hookVA, hook.codeFingerprint); err != nil {
		return 0, false
	}
	s.hookRVA = hook.rva
	s.codeFingerprint = hook.codeFingerprint
	return hookVA, true
}

func (s *winDebugSession) recheckStashed() *keys.Material {
	if s.validate == nil || len(s.stashed) == 0 {
		return nil
	}
	for i := len(s.stashed) - 1; i >= 0; i-- {
		cand := s.stashed[i]
		if s.validate(&cand) {
			return keys.MaterialFromBytes(cand)
		}
	}
	return nil
}

func (s *winDebugSession) handleEvent(ev *debugEvent) (*keys.Material, bool, error) {
	switch ev.Code {
	case createProcessDebugEvent:
		info := (*createProcessDebugInfo)(unsafe.Pointer(&ev.U[0]))
		if info.File != 0 {
			_ = windows.CloseHandle(info.File)
		}
		// A logout replacement is created by the process we are debugging.
		// DebugActiveProcess only follows that process, but a child created
		// while it is debuggee still reports here when Windows delivers the
		// event. Either way the new process stays suspended until this event
		// is continued, so record it before letting it run.
		s.noteCreatedProcess(ev.ProcessID, info.Process)
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		return nil, false, nil

	case createThreadDebugEvent:
		if p := s.procs[ev.ProcessID]; p != nil && p.armed {
			s.trackAndArmThread(ev.ThreadID, ev.ProcessID, p.hookVA, false)
		}
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		return nil, false, nil

	case exitThreadDebugEvent:
		s.untrackThread(ev.ThreadID)
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		return nil, false, nil

	case loadDLLDebugEvent:
		info := (*loadDLLDebugInfo)(unsafe.Pointer(&ev.U[0]))
		path := ""
		if info.File != 0 {
			path = pathFromFileHandle(info.File)
			_ = windows.CloseHandle(info.File)
		}
		if p := s.procs[ev.ProcessID]; p != nil {
			s.noteLoadedModule(ev.ProcessID, p, info.BaseOfDLL, path)
		}
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		return nil, false, nil

	case exitProcessDebugEvent:
		// Continue first. Kernel teardown of the exiting process, including
		// release of its single-instance mutex, waits on this call.
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		p := s.procs[ev.ProcessID]
		client := p != nil && p.client
		if client {
			s.sawTargetExit = true
			s.exitedPID = ev.ProcessID
			s.exitedCreated = p.createTime
			if mat := s.recheckStashed(); mat != nil {
				s.dropProcess(ev.ProcessID)
				return mat, true, nil
			}
		}
		// The process is already gone. DebugActiveProcessStop on a dead pid
		// can poison the next WaitForDebugEvent, so just drop our handles.
		s.dropProcess(ev.ProcessID)
		if client && !s.hasArmedClient() {
			logx.Infof("%s已退出,继续等待它重新打开并登录。", dict.AppLocalizedName)
		}
		return nil, false, nil

	case exceptionDebugEvent:
		return s.handleException(ev)

	default:
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		return nil, false, nil
	}
}

func (s *winDebugSession) noteCreatedProcess(pid uint32, eventProc windows.Handle) {
	if s.procs[pid] != nil {
		return
	}
	path := ""
	if eventProc != 0 {
		path = processImagePath(eventProc)
	}
	if path == "" {
		_, path, _ = inspectUserProcess(pid, nil)
	}
	if s.processName == "" || !strings.EqualFold(filepath.Base(path), s.processName) {
		return
	}
	p := &debuggedProc{client: true}
	h, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_INFORMATION, false, pid)
	if err == nil {
		p.handle = h
		p.createTime = processCreateTime(h)
	}
	s.procs[pid] = p
	logx.Debugf("Desktop client spawned pid %d.", pid)
}

func (s *winDebugSession) noteLoadedModule(pid uint32, p *debuggedProc, base uintptr, path string) {
	if p == nil || base == 0 {
		return
	}
	if s.isEngine(path) {
		s.armModule(pid, p, base, path)
		return
	}
	if path != "" || p.armed {
		return
	}
	// Attach replays LOAD_DLL before the initial breakpoint, and the engine
	// event sometimes has no file name. Match it by base address instead.
	mod, err := findLoadedModule(pid, s.engineDLL)
	if err != nil || mod.base != base {
		return
	}
	s.armModule(pid, p, mod.base, mod.path)
}

func (s *winDebugSession) consumeInitialBreak(pid uint32, p *debuggedProc) bool {
	if p != nil {
		if p.broke {
			return false
		}
		p.broke = true
		return true
	}
	if s.initialBreak[pid] {
		return false
	}
	if s.initialBreak == nil {
		s.initialBreak = make(map[uint32]bool)
	}
	s.initialBreak[pid] = true
	return true
}

func (s *winDebugSession) isEngine(path string) bool {
	path = trimDevicePrefix(path)
	return path != "" && s.engineDLL != "" && strings.EqualFold(filepath.Base(path), s.engineDLL)
}

func (s *winDebugSession) handleException(ev *debugEvent) (*keys.Material, bool, error) {
	info := (*exceptionDebugInfo)(unsafe.Pointer(&ev.U[0]))
	p := s.procs[ev.ProcessID]

	// Each new debuggee gets one initial breakpoint. Continuing it as
	// not-handled kills that process, which is what used to take down the
	// client the moment logout spawned a replacement.
	if (info.ExceptionCode == statusBreakpoint || info.ExceptionCode == statusWX86Break) && s.consumeInitialBreak(ev.ProcessID, p) {
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)
		return nil, false, nil
	}

	if p == nil || !p.armed || (info.ExceptionCode != statusSingleStep && info.ExceptionCode != statusWX86Step) {
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgExceptionNotHandled)
		return nil, false, nil
	}

	th, ok := s.threads[ev.ThreadID]
	h := th.handle
	if !ok {
		opened, err := windows.OpenThread(threadDebugAccess, false, ev.ThreadID)
		if err != nil {
			_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgExceptionNotHandled)
			return nil, false, nil
		}
		h = opened
		s.threads[ev.ThreadID] = trackedThread{handle: h, pid: ev.ProcessID}
	}

	ctx, backing := newAlignedAMD64Context()
	defer clear(backing)
	ctx.ContextFlags = contextInspectHit
	if err := getThreadContext(h, ctx); err != nil {
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgExceptionNotHandled)
		return nil, false, nil
	}

	if uintptr(ctx.Rip) != p.hookVA && info.ExceptionAddress != p.hookVA {
		_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgExceptionNotHandled)
		return nil, false, nil
	}

	// Sample the arguments at function entry before resuming the thread:
	//   RCX = Database* this
	//   RDX = const UnsafeData* cipherKey ([RDX+0x08] = ptr, [RDX+0x10] = len)
	//   R8D = int cipherPageSize (4096)
	//   R9D = CipherVersion (4 for SQLCipher 4)
	unsafeDataAddr := uintptr(ctx.Rdx)
	pageSize := uint32(ctx.R8)
	cipherVer := uint32(ctx.R9)

	// Set EFLAGS.RF so the instruction at hookVA executes without re-faulting
	// on DR0, while keeping DR0 armed for any subsequent calls.
	ctx.EFlags |= eflagsResumeFlag
	ctx.Dr6 = 0
	ctx.ContextFlags = contextControl | contextDebugRegisters
	_ = setThreadContext(h, ctx)

	var candidate [capturedMaterialLen]byte
	haveCandidate := false
	procHandle := p.handle
	if procHandle == 0 {
		if opened, err := windows.OpenProcess(windows.PROCESS_VM_READ|windows.PROCESS_QUERY_INFORMATION, false, ev.ProcessID); err == nil {
			procHandle = opened
			p.handle = opened
		}
	}
	if procHandle != 0 && unsafeDataAddr != 0 && pageSize == sqlcipherPageSize && (cipherVer == sqlcipher4Version || cipherVer == sqlcipher3Version) {
		var header [16]byte
		if err := readRemoteBytes(procHandle, unsafeDataAddr+unsafeDataBufferOffset, header[:]); err == nil {
			bufPtr := uintptr(binary.LittleEndian.Uint64(header[0:8]))
			bufLen := binary.LittleEndian.Uint64(header[8:16])
			if bufPtr != 0 && bufLen == capturedMaterialLen {
				if err := readRemoteBytes(procHandle, bufPtr, candidate[:]); err == nil {
					haveCandidate = true
				}
			}
		}
	}

	// Resume the client thread immediately (<50us pause) before doing any KDF
	// validation on the captured 32-byte candidate.
	_ = continueDebugEvent(ev.ProcessID, ev.ThreadID, dbgContinue)

	if !haveCandidate {
		s.ignoredHits++
		return nil, false, nil
	}
	defer clear(candidate[:])

	if s.seenCandidates[candidate] {
		return nil, false, nil
	}
	s.seenCandidates[candidate] = true

	if s.validate == nil || s.validate(&candidate) {
		return keys.MaterialFromBytes(candidate), true, nil
	}

	// Stash SQLCipher 4 32-byte candidates in case this is a brand-new login
	// whose first database page is flushed right after setCipherKey returns.
	if cipherVer == sqlcipher4Version {
		s.stashed = append(s.stashed, candidate)
	} else {
		s.ignoredHits++
	}
	return nil, false, nil
}

func setThreadHardwareBreak(thread windows.Handle, hookVA uintptr, suspend bool) error {
	if suspend {
		if prev, err := suspendThread(thread); err != nil || prev == ^uint32(0) {
			return err
		}
		defer windows.ResumeThread(thread)
	}
	ctx, backing := newAlignedAMD64Context()
	defer clear(backing)
	ctx.ContextFlags = contextDebugRegisters
	if err := getThreadContext(thread, ctx); err != nil {
		return err
	}
	ctx.Dr0 = uint64(hookVA)
	ctx.Dr6 = 0
	ctx.Dr7 = (ctx.Dr7 &^ dr7DR0ClearMask) | dr7DR0Exec1Byte
	ctx.ContextFlags = contextDebugRegisters
	return setThreadContext(thread, ctx)
}

func clearThreadHardwareBreak(thread windows.Handle, suspend bool) error {
	if suspend {
		if prev, err := suspendThread(thread); err != nil || prev == ^uint32(0) {
			return err
		}
		defer windows.ResumeThread(thread)
	}
	ctx, backing := newAlignedAMD64Context()
	defer clear(backing)
	ctx.ContextFlags = contextDebugRegisters
	if err := getThreadContext(thread, ctx); err != nil {
		return err
	}
	ctx.Dr0 = 0
	ctx.Dr6 = 0
	ctx.Dr7 &^= dr7DR0ClearMask
	ctx.ContextFlags = contextDebugRegisters
	return setThreadContext(thread, ctx)
}

func processCreateTime(h windows.Handle) windows.Filetime {
	var create, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &create, &exit, &kernel, &user); err != nil {
		return windows.Filetime{}
	}
	return create
}

func processImagePath(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_PATH*4)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil || size == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}

func pathFromFileHandle(h windows.Handle) string {
	buf := make([]uint16, windows.MAX_PATH*4)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil || n == 0 || int(n) > len(buf) {
		return ""
	}
	return trimDevicePrefix(windows.UTF16ToString(buf[:n]))
}

func trimDevicePrefix(path string) string {
	const unc = `\\?\UNC\`
	if strings.HasPrefix(path, unc) {
		return `\\` + path[len(unc):]
	}
	return strings.TrimPrefix(path, `\\?\`)
}

func readRemoteBytes(proc windows.Handle, addr uintptr, dst []byte) error {
	if len(dst) == 0 {
		return nil
	}
	var read uintptr
	if err := windows.ReadProcessMemory(proc, addr, &dst[0], uintptr(len(dst)), &read); err != nil {
		return err
	}
	if read != uintptr(len(dst)) {
		return fmt.Errorf("short ReadProcessMemory (%d/%d bytes)", read, len(dst))
	}
	return nil
}

func debugActiveProcess(pid uint32) error {
	r1, _, e1 := procDebugActiveProcess.Call(uintptr(pid))
	if r1 == 0 {
		return e1
	}
	return nil
}

func debugActiveProcessStop(pid uint32) error {
	r1, _, e1 := procDebugActiveProcessStop.Call(uintptr(pid))
	if r1 == 0 {
		return e1
	}
	return nil
}

func debugSetProcessKillOnExit(killOnExit bool) error {
	var flag uintptr
	if killOnExit {
		flag = 1
	}
	r1, _, e1 := procDebugSetProcessKillOnExit.Call(flag)
	if r1 == 0 {
		return e1
	}
	return nil
}

func waitForDebugEvent(ev *debugEvent, timeoutMs uint32) (bool, error) {
	r1, _, e1 := procWaitForDebugEvent.Call(uintptr(unsafe.Pointer(ev)), uintptr(timeoutMs))
	if r1 == 0 {
		return false, e1
	}
	return true, nil
}

func continueDebugEvent(pid, tid, status uint32) error {
	r1, _, e1 := procContinueDebugEvent.Call(uintptr(pid), uintptr(tid), uintptr(status))
	if r1 == 0 {
		return e1
	}
	return nil
}

func getThreadContext(thread windows.Handle, ctx *amd64Context) error {
	r1, _, e1 := procGetThreadContext.Call(uintptr(thread), uintptr(unsafe.Pointer(ctx)))
	if r1 == 0 {
		return e1
	}
	return nil
}

func setThreadContext(thread windows.Handle, ctx *amd64Context) error {
	r1, _, e1 := procSetThreadContext.Call(uintptr(thread), uintptr(unsafe.Pointer(ctx)))
	if r1 == 0 {
		return e1
	}
	return nil
}

func suspendThread(thread windows.Handle) (uint32, error) {
	r1, _, e1 := procSuspendThread.Call(uintptr(thread))
	if uint32(r1) == ^uint32(0) {
		return ^uint32(0), e1
	}
	return uint32(r1), nil
}
