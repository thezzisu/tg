package paths

import (
	"crypto/md5"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"unicode/utf16"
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

// Both formats accept SavePath. Only the location pointer accepts bare paths.
func windowsPathValues(data []byte, documentsDir, appDataDir string, allowBare bool) []string {
	var roots []string
	for line := range strings.SplitSeq(decodeWindowsConfig(data), "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "\ufeff")
		if line == "" || line[0] == ';' || line[0] == '#' || line[0] == '[' {
			continue
		}
		if key, value, ok := strings.Cut(line, "="); ok {
			if !strings.EqualFold(strings.TrimSpace(key), "savepath") {
				continue
			}
			line = strings.TrimSpace(value)
		} else if !allowBare {
			continue
		}
		if path := expandWindowsLocationToken(line, documentsDir, appDataDir); path != "" {
			roots = append(roots, path)
		}
	}
	return roots
}

func expandWindowsLocationToken(raw, documentsDir, appDataDir string) string {
	val := windowsPathValue(raw)
	name, rest, ok := strings.Cut(val, ":")
	if !ok {
		return val
	}
	var base string
	switch {
	case strings.EqualFold(name, "MyDocument"):
		base = documentsDir
	case strings.EqualFold(name, "Appdata"):
		base = appDataDir
	default:
		return val
	}
	base = strings.TrimRight(strings.ReplaceAll(base, "/", `\`), `\`)
	rest = strings.TrimLeft(strings.ReplaceAll(rest, "/", `\`), `\`)
	if base == "" || rest == "" {
		return base
	}
	return base + `\` + rest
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
		if zeroOdd*4 >= pairs {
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

func windowsPathValue(raw string) string {
	value := strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), `"'`))
	if rest, ok := strings.CutPrefix(value, `\\?\`); ok {
		if len(rest) >= 4 && strings.EqualFold(rest[:4], `UNC\`) {
			return `\\` + rest[4:]
		}
		return rest
	}
	return value
}

func normalizeWindowsPathValue(value string, getenv func(string) string) string {
	value = windowsPathValue(value)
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
