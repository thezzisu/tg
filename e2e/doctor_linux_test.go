//go:build linux

package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorFlatpakWithoutState(t *testing.T) {
	t.Parallel()
	e := doctorEnv(t)
	root := filepath.Join(e.Home, ".var/app/com.tencent.WeChat/xwechat_files/account/db_storage")
	dir := filepath.Join(root, "message")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"message_0.db", "message_0.db-wal", "biz_message_1.db", "media_0.db"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := e.run(t, "doctor").mustSucceed(t)
	r.stdoutHas(t, "keys: MISSING", "source db dir: OK ("+root+")",
		"source numbered message dbs: 1", "source official-account dbs: 1",
		"message key coverage: unknown", "live message WAL files: 1", "direct source: ERROR")
	if strings.Contains(r.Stdout, "--db-dir") {
		t.Errorf("auto-discovered directory was pinned in recovery advice:\n%s", r.Stdout)
	}
	explicit := filepath.Join(e.Tmp, "missing")
	r = e.run(t, "doctor", "--db-dir", explicit).mustSucceed(t)
	r.stdoutHas(t, "source db dir: MISSING ("+explicit+")")
	if strings.Contains(r.Stdout, root) {
		t.Errorf("explicit directory fell back to Flatpak:\n%s", r.Stdout)
	}
}
