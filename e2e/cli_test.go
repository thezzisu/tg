package e2e

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/thezzisu/tg/v2/internal/keys"
)

func TestArgv(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	r := e.run(t, "--version").mustSucceed(t)
	if !regexp.MustCompile(`^tg (dev|v?\d+\.\d+\.\d+(-[^\s]+)?)\n$`).MatchString(r.Stdout) {
		t.Errorf("--version prints %q, want \"tg <version>\"", r.Stdout)
	}
	for _, args := range [][]string{{"--help"}, {"help"}} {
		r := e.run(t, args...).mustSucceed(t)
		r.stdoutHas(t, "Usage: tg", "sessions", "unread", "members", "messages",
			"query", "media", "export", "doctor", "keys", "skills", "update", "completions")
		if strings.Contains(r.Stdout, "\n  search ") {
			t.Errorf("retired search subcommand still listed in --help:\n%s", r.Stdout)
		}
		lower := strings.ToLower(r.Stdout)
		if strings.Contains(lower, "green app") {
			t.Errorf("--help must not reveal any product name:\n%s", r.Stdout)
		}
	}
	r = e.run(t, "messages", "--help").mustSucceed(t)
	r.stdoutHas(t, "--limit", "--offset", "--since", "--until", "--all-time", "--head",
		"--sender", "--time-bucket", "--anonymous", "--db-dir", "--state-db")
	if strings.Contains(r.Stdout, "--search") {
		t.Errorf("retired --search flag still listed in messages --help:\n%s", r.Stdout)
	}

	r = e.run(t, "update", "--help").mustSucceed(t)
	r.stdoutHas(t, "--check", "--version", "--force")

	// No command or unknown command is a usage error (exit 2).
	e.run(t).mustFail(t, 2)
	for _, unknown := range []string{"wxid_bob", "skill", "mcp", "decrypt", "sql", "search"} {
		e.run(t, unknown).mustFail(t, 2, unknown)
	}
	e.run(t, "sessions", "--bogus").mustFail(t, 2, "--bogus")
	e.run(t, "messages", "wxid_bob", "--tail").mustFail(t, 2, "--tail")
	e.run(t, "messages", "wxid_bob", "--search", "lunch").mustFail(t, 2, "--search")
	e.run(t, "query", "--contains", "lunch", "--format", "json").mustFail(t, 2, "--format")
	e.run(t, "completions", "nushell").mustFail(t, 2)
}

func defaultStatePath(e *Env) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(e.Home, "AppData", "Local", "tg", "state.db")
	}
	return filepath.Join(e.Home, ".local", "share", "tg", "state.db")
}

func TestSourceErrors(t *testing.T) {
	t.Parallel()
	fx := fixture()
	e := newEnv(t)

	missingDir := filepath.Join(e.Tmp, "no-such-db_storage")
	r := e.run(t, "sessions", "--db-dir", missingDir, "--state-db", fx.StateDB)
	r.mustFail(t, 1, "Source database directory does not exist: "+missingDir)

	missingState := filepath.Join(e.Tmp, "state.db")
	for _, args := range [][]string{
		{"sessions"}, {"unread"}, {"messages", "wxid_bob"},
		{"query", "--contains", "x"}, {"members", "team@chatroom"},
	} {
		r := e.run(t, append(args, "--db-dir", fx.DBDir, "--state-db", missingState)...)
		r.mustFail(t, 1, "Database keys are missing at "+missingState, "tg keys --db-dir")
	}
	// Without --state-db the default follows XDG_DATA_HOME (~/.local/share/tg/state.db)
	// on Unix and %LOCALAPPDATA%\tg\state.db on Windows.
	r = e.run(t, "sessions", "--db-dir", fx.DBDir)
	r.mustFail(t, 1, "Database keys are missing at "+defaultStatePath(e))

	bad := filepath.Join(e.Tmp, "bad.db")
	if err := os.WriteFile(bad, []byte("not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.run(t, "sessions", "--db-dir", fx.DBDir, "--state-db", bad).mustFail(t, 1)
}

func wrongStateDB(t *testing.T, dir, rel string) string {
	t.Helper()
	fx := fixture()
	km := keys.KeyMap{}
	for k, v := range fx.Keys {
		km[k] = v
	}
	dk, ok := km[rel]
	if !ok {
		t.Fatalf("fixture has no key for %s", rel)
	}
	for i := range dk.Key {
		dk.Key[i] = 0xee
	}
	km[rel] = dk
	path := filepath.Join(dir, "wrong_state.db")
	if err := writeStateDB(path, fx.DBDir, km); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWrongKey(t *testing.T) {
	t.Parallel()
	fx := fixture()
	e := newEnv(t)

	stateDB := wrongStateDB(t, e.Tmp, "session/session.db")
	r := e.run(t, "sessions", "--db-dir", fx.DBDir, "--state-db", stateDB)
	r.mustFail(t, 1, "session.db", "tg keys")

	e2 := newEnv(t)
	stateDB = wrongStateDB(t, e2.Tmp, "message/message_1.db")
	r = e2.run(t, "messages", "wxid_bob", "--db-dir", fx.DBDir, "--state-db", stateDB)
	r.mustFail(t, 1, "message_1.db", "tg keys")
	// Session listing does not need the message shards.
	e2.run(t, "sessions", "--db-dir", fx.DBDir, "--state-db", stateDB).mustSucceed(t)
}

func doctorEnv(t *testing.T) *Env {
	e := newEnv(t)
	e.Extra = []string{"TG_FFMPEG=/opt/e2e/bin/ffmpeg", "TG_VOICE_DECODER=/opt/e2e/bin/voice-decoder"}
	return e
}

func doctorOutput(r Result) Result {
	var kept []string
	for _, line := range strings.SplitAfter(r.Stdout, "\n") {
		if strings.Contains(line, " process: ") {
			continue
		}
		kept = append(kept, line)
	}
	r.Stdout = strings.Join(kept, "")
	return r
}

func TestDoctor(t *testing.T) {
	t.Parallel()
	fx := fixture()
	cases := []struct {
		name string
		args []string
	}{
		{"doctor", fixtureArgs("doctor")},
		{"doctor_session", fixtureArgs("doctor", "Ally")},
		{"doctor_group", fixtureArgs("doctor", "team@chatroom")},
		{"doctor_unknown_session", fixtureArgs("doctor", "nobody-at-all")},
		{"doctor_missing_keys", []string{"doctor", "--db-dir", fx.DBDir, "--state-db", "/nonexistent/e2e/state.db"}},
		{"doctor_missing_db_dir", []string{"doctor", "--db-dir", "/nonexistent/e2e/db_storage", "--state-db", fx.StateDB}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			raw := doctorEnv(t).run(t, c.args...)
			if !strings.Contains(raw.Stdout, "desktop client process:") {
				t.Errorf("doctor must report neutral 'desktop client process:', got:\n%s", raw.Stdout)
			}
			r := doctorOutput(raw)
			goldenRun(t, c.name, r)
		})
	}
}

func TestDoctorWrongKey(t *testing.T) {
	t.Parallel()
	e := doctorEnv(t)
	stateDB := wrongStateDB(t, e.Tmp, "session/session.db")
	r := doctorOutput(e.run(t, "doctor", "--db-dir", fixture().DBDir, "--state-db", stateDB))
	goldenRun(t, "doctor_wrong_key", r, stateDB, "<WRONG_KEYS>")
}

func TestCompletions(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, shell := range []string{"bash", "zsh", "fish"} {
		r := e.run(t, "completions", shell).mustSucceed(t)
		r.stdoutHas(t, "__complete")
		if path, err := exec.LookPath(shell); err == nil {
			script := filepath.Join(e.Tmp, "tg."+shell)
			if err := os.WriteFile(script, []byte(r.Stdout), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := exec.Command(path, "-n", script).CombinedOutput(); err != nil {
				t.Errorf("%s completion does not parse: %v\n%s", shell, err, out)
			}
		}
	}
	e.run(t, "completions", "powershell").mustSucceed(t).stdoutHas(t, "Register-ArgumentCompleter")
	e.run(t, "__complete", "").mustSucceed(t).stdoutHas(t, "sessions", "messages", "export", "skills")
	e.run(t, "__complete", "messages", "--").mustSucceed(t).stdoutHas(t, "--time-bucket", "--json", "--state-db")
}

func TestSkillsCLIAndJSON(t *testing.T) {
	t.Parallel()
	e := newEnv(t)

	list := e.run(t, "skills").mustSucceed(t)
	list.stdoutHas(t, "core", "export", "group-audit")
	if strings.Contains(list.Stdout, "tg-core") {
		t.Errorf("skills list must strip tg- prefix:\n%s", list.Stdout)
	}
	if list.Stdout != e.run(t, "skills", "list").mustSucceed(t).Stdout {
		t.Error("`tg skills` differs from `tg skills list`")
	}

	core := e.run(t, "skills", "get", "core").mustSucceed(t)
	core.stdoutHas(t, "# tg core", "references/commands.md", "The Chinese Green App")
	if core.Stdout != e.run(t, "skills", "get", "tg-core").mustSucceed(t).Stdout {
		t.Error("`tg skills get tg-core` differs from `tg skills get core`")
	}

	ref := e.run(t, "skills", "get", "core", "--ref", "commands").mustSucceed(t)
	ref.stdoutHas(t, "# Command Reference", "--json", "--state-db")
	if strings.Contains(ref.Stdout, "# tg core") {
		t.Error("--ref commands must print only the reference, not core SKILL.md")
	}
	if ref.Stdout != e.run(t, "skills", "get", "core", "--ref=references/commands.md").mustSucceed(t).Stdout {
		t.Error("--ref stem differs from --ref=references/commands.md")
	}

	e.run(t, "skills", "path").mustSucceed(t).stdoutHas(t, "builtin:skills")
	e.run(t, "skills", "path", "core").mustSucceed(t).stdoutHas(t, "builtin:skills/tg-core")
	e.run(t, "skills", "get", "missing-skill").mustFail(t, 1, "Skill not found: missing-skill", "tg skills list")
	e.run(t, "skills", "get", "core", "--full", "--ref", "commands").mustFail(t, 1, "--ref")

	docJSON := e.run(t, fixtureArgs("doctor", "--json")...).mustSucceed(t)
	var doc map[string]any
	if err := json.Unmarshal([]byte(docJSON.Stdout), &doc); err != nil {
		t.Fatalf("doctor --json: %v\n%s", err, docJSON.Stdout)
	}
	docJSON.stdoutHas(t, `"built-in"`)

	msgJSON := e.run(t, fixtureArgs("--json", "messages", "wxid_bob", "--limit", "2")...).mustSucceed(t)
	msgJSON.stdoutHas(t, `"success":true`, `"username":"wxid_bob"`, `"count":2`)
}

func TestKeysErrors(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	missing := filepath.Join(e.Tmp, "no-such-db_storage")
	out := filepath.Join(e.Tmp, "state.db")
	r := e.run(t, "keys", "--db-dir", missing, "--state-db", out)
	r.mustFail(t, 1, "No usable cached account key material", "tg keys --db-dir", "login")
	if _, err := os.Stat(out); err == nil {
		t.Error("a failed keys run wrote the state database")
	}
	e.run(t, "keys", "bogus").mustFail(t, 2, "bogus")
	e.run(t, "keys", "gdb-login").mustFail(t, 2, "gdb-login")
	e.run(t, "keys", "auto", "login").mustFail(t, 2)
	e.run(t, "keys", "--method", "login").mustFail(t, 2, "--method")
}
