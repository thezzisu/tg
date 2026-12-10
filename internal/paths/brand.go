package paths

import (
	"path/filepath"
	"runtime"
)

const mask = 0x5a

func unmask(encoded ...byte) string {
	out := make([]byte, len(encoded))
	for i, b := range encoded {
		out[i] = b ^ mask
	}
	return string(out)
}

// AccountIDPrefix starts every personal account username.
const AccountIDPrefix = "wxid_"

var (
	macDesktopProcess = unmask(13, 63, 25, 50, 59, 46)
	containerID       = unmask(57, 53, 55, 116, 46, 63, 52, 57, 63, 52, 46, 116, 34, 51, 52, 13, 63, 25, 50, 59, 46)
	accountFilesDir   = unmask(34, 45, 63, 57, 50, 59, 46, 5, 60, 51, 54, 63, 41)
	// CipherConfigAnchor locates the cipher configuration in the desktop binary.
	CipherConfigAnchor  = []byte(unmask(57, 53, 55, 116, 14, 63, 52, 57, 63, 52, 46, 116, 13, 25, 30, 24, 116, 25, 53, 52, 60, 51, 61, 116, 25, 51, 42, 50, 63, 40))
	linuxConfigDir      = unmask(116, 34, 45, 63, 57, 50, 59, 46)
	windowsDesktopStem  = unmask(13, 63, 51, 34, 51, 52)
	windowsVendorDir    = unmask(14, 63, 52, 57, 63, 52, 46)
	windowsConfigAppDir = unmask(34, 45, 63, 57, 50, 59, 46)
	windowsLastDirKey   = unmask(17, 31, 3, 5, 22, 27, 9, 14, 5, 2, 13, 31, 27, 25, 18, 27, 14, 5, 28, 19, 22, 31, 5, 30, 19, 8)
)

// BundleID is the client's macOS application bundle identifier.
func BundleID() string { return containerID }

// DesktopAppProcess is the client's process name on this platform.
func DesktopAppProcess() string {
	if runtime.GOOS == "windows" {
		return windowsDesktopStem + ".exe"
	}
	if runtime.GOOS == "linux" {
		return unmask(45, 63, 57, 50, 59, 46)
	}
	return macDesktopProcess
}

// DesktopEngineDLL is the Windows client DLL that houses the database engine.
func DesktopEngineDLL() string {
	return windowsDesktopStem + ".dll"
}

func containerDataDir(home string) string {
	return filepath.Join(home, "Library/Containers", containerID, "Data")
}

func documentsAccountFilesDir(home string) string {
	return filepath.Join(containerDataDir(home), "Documents", accountFilesDir)
}

func linuxAccountFilesDir(home string) string {
	return filepath.Join(home, "Documents", accountFilesDir)
}

// DocumentsAccountFilesDir returns `<home>/Documents/<account-files-dir>`.
func DocumentsAccountFilesDir(home string) string {
	return filepath.Join(home, "Documents", accountFilesDir)
}

// AppSupportDir is the older macOS location of versioned account directories.
func AppSupportDir(home string) string {
	return filepath.Join(containerDataDir(home), "Library/Application Support", containerID)
}
