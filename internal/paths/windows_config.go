package paths

import (
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"unicode/utf16"
)

const (
	myDocumentPrefix = "MyDocument:"
	appDataPrefix    = "Appdata:"
)

func windowsLastDirConfigName() string {
	sum := md5.Sum([]byte(windowsLastDirKey))
	return hex.EncodeToString(sum[:]) + ".ini"
}

func windowsAppDataRoots(home, roamingAppData string) []string {
	var roots []string
	if roamingAppData != "" {
		roots = append(roots, roamingAppData+`\`+windowsVendorDir+`\`+windowsConfigAppDir)
	}
	if home != "" {
		roots = append(roots, home+`\AppData\Roaming\`+windowsVendorDir+`\`+windowsConfigAppDir)
	}
	return uniqueWindowsPaths(roots...)
}

// parseWindowsLocationFile parses the client's storage-location pointer file
// (<md5>.ini under %APPDATA%), which stores a single raw path or a
// MyDocument:/Appdata: prefixed path, as well as SavePath= entries.
func parseWindowsLocationFile(data []byte, documentsDir, appDataDir string) []string {
	text := decodeWindowsConfig(data)
	var roots []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		line = strings.TrimPrefix(line, "\ufeff")
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			if strings.EqualFold(strings.TrimSpace(key), "savepath") {
				if expanded := expandWindowsLocationToken(value, documentsDir, appDataDir); expanded != "" {
					roots = append(roots, expanded)
				}
			}
			continue
		}
		if expanded := expandWindowsLocationToken(line, documentsDir, appDataDir); expanded != "" {
			roots = append(roots, expanded)
		}
	}
	return roots
}

func parseWindowsConfig(data []byte) []string {
	text := decodeWindowsConfig(data)
	var roots []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.ToLower(strings.TrimSpace(strings.TrimPrefix(key, "\ufeff"))) != "savepath" {
			continue
		}
		if value = strings.TrimSpace(value); value != "" {
			roots = append(roots, value)
		}
	}
	return roots
}

func expandWindowsLocationToken(raw, documentsDir, appDataDir string) string {
	val := strings.TrimSpace(strings.Trim(raw, `"'`))
	val = strings.TrimPrefix(val, `\\?\`)
	if val == "" {
		return ""
	}
	if len(val) >= len(myDocumentPrefix) && strings.EqualFold(val[:len(myDocumentPrefix)], myDocumentPrefix) {
		if documentsDir == "" {
			return ""
		}
		rest := strings.TrimLeft(strings.ReplaceAll(val[len(myDocumentPrefix):], "/", `\`), `\`)
		base := strings.TrimRight(strings.ReplaceAll(documentsDir, "/", `\`), `\`)
		if rest == "" {
			return base
		}
		return base + `\` + rest
	}
	if len(val) >= len(appDataPrefix) && strings.EqualFold(val[:len(appDataPrefix)], appDataPrefix) {
		if appDataDir == "" {
			return ""
		}
		rest := strings.TrimLeft(strings.ReplaceAll(val[len(appDataPrefix):], "/", `\`), `\`)
		base := strings.TrimRight(strings.ReplaceAll(appDataDir, "/", `\`), `\`)
		if rest == "" {
			return base
		}
		return base + `\` + rest
	}
	return val
}

func decodeWindowsConfig(data []byte) string {
	if len(data) >= 2 && data[0] == 0xff && data[1] == 0xfe {
		return decodeUTF16(data[2:], binary.LittleEndian)
	}
	if len(data) >= 2 && data[0] == 0xfe && data[1] == 0xff {
		return decodeUTF16(data[2:], binary.BigEndian)
	}
	if len(data) >= 4 {
		pairs, zeroOdd := len(data)/2, 0
		for i := 1; i < len(data); i += 2 {
			if data[i] == 0 {
				zeroOdd++
			}
		}
		if pairs > 0 && zeroOdd*4 >= pairs {
			return decodeUTF16(data, binary.LittleEndian)
		}
	}
	return strings.TrimPrefix(string(data), "\ufeff")
}

func decodeUTF16(data []byte, order binary.ByteOrder) string {
	if len(data)%2 != 0 {
		data = data[:len(data)-1]
	}
	words := make([]uint16, len(data)/2)
	for i := range words {
		words[i] = order.Uint16(data[i*2:])
	}
	return string(utf16.Decode(words))
}

func normalizeWindowsPathValue(value string, getenv func(string) string) string {
	value = strings.TrimSpace(strings.Trim(value, `"'`))
	value = strings.TrimPrefix(value, `\\?\`)
	if value == "" {
		return ""
	}
	var expanded strings.Builder
	for len(value) > 0 {
		start := strings.IndexByte(value, '%')
		if start < 0 {
			expanded.WriteString(value)
			break
		}
		expanded.WriteString(value[:start])
		rest := value[start+1:]
		end := strings.IndexByte(rest, '%')
		if end < 0 {
			expanded.WriteString(value[start:])
			break
		}
		name := rest[:end]
		if replacement := getenv(name); replacement != "" {
			expanded.WriteString(replacement)
		} else {
			expanded.WriteString(value[start : start+end+2])
		}
		value = rest[end+1:]
	}
	return strings.TrimSpace(expanded.String())
}

func appendWindowsDataRoot(roots []string, value string, getenv func(string) string) []string {
	path := strings.TrimRight(normalizeWindowsPathValue(value, getenv), `\/`)
	if path == "" {
		return roots
	}
	if strings.EqualFold(windowsPathBase(path), accountFilesDir) {
		return append(roots, path)
	}
	return append(roots, path+`\`+accountFilesDir, path)
}

func windowsPathBase(path string) string {
	path = strings.TrimRight(strings.ReplaceAll(path, "/", `\`), `\`)
	if index := strings.LastIndexByte(path, '\\'); index >= 0 {
		return path[index+1:]
	}
	return path
}

func windowsDataRootCandidates(value string, getenv func(string) string) []string {
	var roots []string
	return uniqueWindowsPaths(appendWindowsDataRoot(roots, value, getenv)...)
}

func windowsKVCommCandidates(home, roamingAppData, accountDir string, netSubdirs []string) []string {
	var out []string
	appRoots := windowsAppDataRoots(home, roamingAppData)
	for _, root := range appRoots {
		out = append(out, root+`\net\kvcomm`)
		for _, sub := range netSubdirs {
			if strings.HasPrefix(strings.ToLower(sub), "net_") {
				out = append(out, root+`\`+sub+`\kvcomm`)
			}
		}
	}
	accountDir = strings.TrimRight(strings.ReplaceAll(accountDir, "/", `\`), `\`)
	if accountDir != "" {
		out = append(out, accountDir+`\net\kvcomm`)
	}
	return uniqueWindowsPaths(out...)
}

func uniqueWindowsPaths(paths ...string) []string {
	seen := make(map[string]bool, len(paths))
	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		path = strings.TrimRight(strings.ReplaceAll(path, "/", `\`), `\`)
		if path == "" {
			continue
		}
		key := strings.ToLower(path)
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, path)
	}
	return unique
}
