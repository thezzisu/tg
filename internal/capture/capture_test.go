package capture

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseMethod(t *testing.T) {
	for _, s := range []string{"", "auto"} {
		if m, err := ParseMethod(s); err != nil || m != MethodAuto {
			t.Fatalf("ParseMethod(%q) = (%v, %v)", s, m, err)
		}
	}
	if m, err := ParseMethod("login"); err != nil || m != MethodLogin {
		t.Fatalf("ParseMethod(\"login\") = (%v, %v)", m, err)
	}
	if m, err := ParseMethod("lldb-login"); err != nil || m != MethodLoginLLDB {
		t.Fatalf("ParseMethod(\"lldb-login\") = (%v, %v)", m, err)
	}
	for _, bad := range []string{"nope", "lldb-cold", "gdb-login"} {
		if _, err := ParseMethod(bad); err == nil {
			t.Fatalf("ParseMethod(%q) must error", bad)
		}
	}
}

func TestDefaultTimeoutPerMethod(t *testing.T) {
	if DefaultTimeout(MethodAuto) != 30 {
		t.Fatalf("auto default = %d, want 30", DefaultTimeout(MethodAuto))
	}
	if DefaultTimeout(MethodLogin) != 180 {
		t.Fatalf("login default = %d, want 180", DefaultTimeout(MethodLogin))
	}
}

func TestLoadStateReportsMalformedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.db")
	if err := os.WriteFile(path, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(path); err == nil {
		t.Fatal("malformed existing state database must be reported")
	}
}

func TestLoadStateAbsentIsEmpty(t *testing.T) {
	st, err := loadState(filepath.Join(t.TempDir(), "missing.db"))
	if err != nil || st == nil {
		t.Fatalf("absent state = (%v, %v)", st, err)
	}
	if got := st.Accounts(); len(got) != 0 {
		t.Fatalf("absent state has accounts: %v", got)
	}
}
