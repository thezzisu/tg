package paths

import (
	"encoding/binary"
	"slices"
	"testing"
	"unicode/utf16"
)

func TestParseWindowsConfig(t *testing.T) {
	text := "[General]\r\nD:\\Ignore\r\nSavePath = \"D:\\Archive\\资料 📂\"\r\nBackupPath=E:\\Backups\r\n"
	want := []string{`D:\Archive\资料 📂`}
	le, be := []byte{0xff, 0xfe}, []byte{0xfe, 0xff}
	for _, word := range utf16.Encode([]rune(text)) {
		le = binary.LittleEndian.AppendUint16(le, word)
		be = binary.BigEndian.AppendUint16(be, word)
	}
	for name, data := range map[string][]byte{"UTF-8": []byte(text), "UTF-16LE": le, "UTF-16BE": be, "no BOM": le[2:]} {
		if got := windowsPathValues(data, "", "", false); !slices.Equal(got, want) {
			t.Errorf("%s config = %q, want %q", name, got, want)
		}
	}
}

func TestParseWindowsLocationFile(t *testing.T) {
	docs := `C:\Users\alice\Documents`
	roaming := `C:\Users\alice\AppData\Roaming`

	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{
			name:  "MyDocument prefix",
			input: "MyDocument:",
			want:  []string{`C:\Users\alice\Documents`},
		},
		{
			name:  "MyDocument subpath",
			input: `MyDocument:\ChatStore`,
			want:  []string{`C:\Users\alice\Documents\ChatStore`},
		},
		{
			name:  "Appdata prefix",
			input: `Appdata:\Store`,
			want:  []string{`C:\Users\alice\AppData\Roaming\Store`},
		},
		{
			name:  "custom drive path with extended prefix",
			input: `\\?\D:\CustomChat`,
			want:  []string{`D:\CustomChat`},
		},
		{
			name:  "quoted UNC with extended prefix",
			input: `SavePath = "\\?\UNC\server\共享\Project A"`,
			want:  []string{`\\server\共享\Project A`},
		},
		{
			name:  "mixed location pointer and save path",
			input: "# comment\nmyDOCUMENT:/档案\nsavePATH=APPDATA:/Cache\n",
			want:  []string{docs + `\档案`, roaming + `\Cache`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := windowsPathValues([]byte(tc.input), docs, roaming, true); !slices.Equal(got, tc.want) {
				t.Fatalf("windowsPathValues(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
		})
	}
}

func TestWindowsLastDirConfigName(t *testing.T) {
	if got := windowsLastDirConfigName(); got != "51a1fffea11325a1e4104c6b3de47af7.ini" {
		t.Fatalf("windowsLastDirConfigName() = %q", got)
	}
}

func TestWindowsDataRootCandidates(t *testing.T) {
	getenv := func(string) string { return "" }
	tests := []struct {
		name string
		path string
		want []string
	}{
		{name: "save path", path: `D:\ChatStore`, want: []string{`D:\ChatStore\` + accountFilesDir, `D:\ChatStore`}},
		{name: "account files root", path: `D:\ChatStore\` + accountFilesDir, want: []string{`D:\ChatStore\` + accountFilesDir}},
		{name: "default directory", path: `C:\Users\alice\Documents\` + accountFilesDir, want: []string{`C:\Users\alice\Documents\` + accountFilesDir}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := appendWindowsDataRoot(nil, test.path, getenv); !slices.Equal(got, test.want) {
				t.Fatalf("appendWindowsDataRoot = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestWindowsKVCommCandidatesPrefersAppDataAndFallsBackToAccount(t *testing.T) {
	home := `C:\Users\alice`
	roaming := `C:\Users\alice\AppData\Roaming`
	acct := `D:/ChatStore/` + accountFilesDir + `/` + AccountIDPrefix + `alice`
	got := windowsKVCommCandidates(home, roaming, acct, []string{"net_1"})
	want := []string{
		roaming + `\` + windowsVendorDir + `\` + windowsConfigAppDir + `\net\kvcomm`,
		roaming + `\` + windowsVendorDir + `\` + windowsConfigAppDir + `\net_1\kvcomm`,
		`D:\ChatStore\` + accountFilesDir + `\` + AccountIDPrefix + `alice\net\kvcomm`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("windowsKVCommCandidates = %#v, want %#v", got, want)
	}
}

func TestUniqueWindowsPathsPreservesPriority(t *testing.T) {
	got := uniqueWindowsPaths(`\\Server\团队\One Two\`, `D:/资料/`, `//SERVER/团队/one two`, `d:\资料`)
	want := []string{`\\Server\团队\One Two`, `D:\资料`}
	if !slices.Equal(got, want) {
		t.Fatalf("windows roots = %q, want %q", got, want)
	}
}

func TestNormalizeWindowsPathValueExpandsEnvironmentVariables(t *testing.T) {
	getenv := func(name string) string {
		if name == "USERPROFILE" {
			return `C:\Users\alice`
		}
		return ""
	}
	if got := normalizeWindowsPathValue(`%USERPROFILE%\Documents\`+accountFilesDir, getenv); got != `C:\Users\alice\Documents\`+accountFilesDir {
		t.Fatalf("normalized path = %q", got)
	}
}
