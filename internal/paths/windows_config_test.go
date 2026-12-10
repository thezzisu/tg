package paths

import (
	"encoding/binary"
	"reflect"
	"testing"
)

func TestParseWindowsConfig(t *testing.T) {
	input := []byte("[General]\r\nSavePath=D:\\Archive\\ClientData\r\nBackupPath=E:\\Backups\r\n")
	want := []string{"D:\\Archive\\ClientData"}
	if got := parseWindowsConfig(input); !reflect.DeepEqual(got, want) {
		t.Fatalf("parseWindowsConfig = %#v, want %#v", got, want)
	}

	text := "[General]\r\nSavePath=D:\\Archive\\ClientData\r\n"
	words := make([]uint16, len(text))
	for i, r := range text {
		words[i] = uint16(r)
	}
	utf16 := []byte{0xff, 0xfe}
	for _, word := range words {
		utf16 = binary.LittleEndian.AppendUint16(utf16, word)
	}
	if got := parseWindowsConfig(utf16); !reflect.DeepEqual(got, want) {
		t.Fatalf("UTF-16 parseWindowsConfig = %#v, want %#v", got, want)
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
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseWindowsLocationFile([]byte(tc.input), docs, roaming); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseWindowsLocationFile(%q) = %#v, want %#v", tc.input, got, tc.want)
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
			if got := windowsDataRootCandidates(test.path, getenv); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("windowsDataRootCandidates = %#v, want %#v", got, test.want)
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
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("windowsKVCommCandidates = %#v, want %#v", got, want)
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
