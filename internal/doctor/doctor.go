// Package doctor builds the step-by-step setup diagnosis `tg doctor` prints:
// the desktop process, media decoders, the state database, the source
// directory, opening the key databases, and an optional chat probe.
package doctor

import (
	"fmt"
	"os"
	"strconv"

	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/history"
	"github.com/thezzisu/tg/v2/internal/keys"
	"github.com/thezzisu/tg/v2/internal/media"
	"github.com/thezzisu/tg/v2/internal/paths"
	"github.com/thezzisu/tg/v2/internal/render"
	"github.com/thezzisu/tg/v2/internal/resolve"
	"github.com/thezzisu/tg/v2/internal/store"
	"github.com/thezzisu/tg/v2/internal/voice"
)

// Options selects what to diagnose.
type Options struct {
	Session     string
	DBDir       string
	StateDBPath string
	Jobs        int
}

// Run diagnoses the setup. It never fails: each problem is a check line.
func Run(e env.Env, o Options) render.DoctorReport {
	var r report
	r.process()
	ffmpeg, err := media.FFmpegPath(e)
	r.tool("ffmpeg", ffmpeg, err)
	decoder, err := voice.ResolveDecoder(e)
	r.tool("voice decoder", decoder.Label(), err)
	state, stateErr := keys.LoadState(o.StateDBPath)
	if state != nil {
		defer state.Wipe()
	}
	root := selectSource(e, o.DBDir, state)
	var km keys.KeyMap
	if state != nil && root != "" {
		km, _ = state.Resolve(root)
	}
	r.keys(o.StateDBPath, state, stateErr)
	root = r.source(o.DBDir, root, km)

	var st *store.Store
	if root != "" {
		st = r.direct(root, o.StateDBPath)
	}
	if st != nil {
		defer st.Close()
	}
	if o.Session != "" {
		d := &render.SessionDiagnosis{Query: o.Session, Kind: render.SessionUnavailable}
		if st != nil {
			probe, err := history.ProbeSession(st, o.Session, resolve.Options{Activity: true, Jobs: o.Jobs, Loc: e.Loc})
			if err != nil {
				d.Kind, d.Error = render.SessionFailed, err.Error()
			} else {
				d.Kind, d.Probe = render.SessionResolved, probe
			}
		}
		r.out.Session = d
	}
	return r.out
}

type report struct{ out render.DoctorReport }

func (r *report) status(label string, s render.CheckStatus, detail string) {
	r.out.Checks = append(r.out.Checks, render.DoctorCheck{Label: label, Status: s, Detail: detail})
}

func (r *report) fact(label, detail string) { r.status(label, render.NoStatus, detail) }

func (r *report) process() {
	const label = "desktop client process"
	pid, err := findClientPID(paths.DesktopAppProcess())
	if err != nil {
		r.status(label, render.StatusMissing, err.Error())
		return
	}
	if pid == 0 {
		r.status(label, render.StatusMissing, "Desktop client is not running.")
		return
	}
	r.status(label, render.StatusOK, fmt.Sprintf("pid %d", pid))
}

func (r *report) tool(label, path string, err error) {
	if err != nil {
		r.status(label, render.StatusMissing, err.Error())
		return
	}
	r.status(label, render.StatusOK, path)
}

func (r *report) keys(path string, state *keys.State, loadErr error) {
	switch {
	case loadErr != nil:
		r.status("keys", render.StatusError, loadErr.Error())
		return
	case state == nil:
		r.status("keys", render.StatusMissing, path)
		return
	}
	usable := state.TotalKeys()
	if usable == 0 {
		r.status("keys", render.StatusError, fmt.Sprintf("0 usable keys in %s", path))
	} else {
		r.status("keys", render.StatusOK, fmt.Sprintf("%d keys in %s", usable, path))
	}
}

func selectSource(e env.Env, dbDir string, state *keys.State) string {
	if dbDir != "" {
		if st, err := os.Stat(dbDir); err == nil && st.IsDir() {
			return dbDir
		}
		return ""
	}
	if e.Home == "" {
		return ""
	}
	candidates := paths.FindDBStorageDirs(e.Home)
	if len(candidates) == 0 {
		return ""
	}
	if len(candidates) > 1 && state != nil {
		for _, cand := range candidates {
			if _, ok := state.Resolve(cand); ok {
				return cand
			}
		}
	}
	return candidates[0]
}

func (r *report) source(requested, root string, km keys.KeyMap) string {
	if root == "" {
		if requested != "" {
			r.status("source db dir", render.StatusMissing, requested)
		} else {
			r.status("source db dir", render.StatusMissing, "auto-detection failed")
		}
		return ""
	}
	haveKeys := km != nil
	r.status("source db dir", render.StatusOK, root)

	files, err := keys.CollectSourceDatabases(root)
	if err != nil {
		r.status("source catalog", render.StatusError, err.Error())
		return root
	}
	var shards []keys.SourceDatabase
	chat, official := 0, 0
	for _, f := range files {
		if _, ok := store.ChatShard.Number(f.RelPath); ok {
			shards = append(shards, f)
			chat++
		} else if _, ok := store.OfficialShard.Number(f.RelPath); ok {
			shards = append(shards, f)
			official++
		}
	}
	r.fact("source numbered message dbs", strconv.Itoa(chat))
	r.fact("source official-account dbs", strconv.Itoa(official))
	coverage := "unknown"
	if haveKeys {
		covered := 0
		for _, f := range shards {
			if _, ok := km[f.RelPath]; ok {
				covered++
			}
		}
		coverage = fmt.Sprintf("%d/%d message dbs", covered, len(shards))
	}
	r.fact("message key coverage", coverage)
	hot := 0
	for _, f := range shards {
		if st, err := os.Stat(f.FullPath + "-wal"); err == nil && st.Size() > 0 {
			hot++
		}
	}
	r.fact("live message WAL files", strconv.Itoa(hot))
	return root
}

func (r *report) direct(root, stateDBPath string) *store.Store {
	st, err := store.Discover(root, stateDBPath)
	if err != nil {
		r.status("direct source", render.StatusError, err.Error())
		return nil
	}
	r.status("direct source", render.StatusOK, "")
	r.database(st, resolve.SessionDB, "session db")
	r.database(st, history.FTSDB, "message FTS")
	return st
}

func (r *report) database(st *store.Store, rel, label string) {
	if !st.Has(rel) {
		r.status(label, render.StatusMissing, "")
		return
	}
	conn, err := st.Open(rel)
	if err != nil {
		r.status(label, render.StatusError, err.Error())
		return
	}
	conn.Close()
	r.status(label, render.StatusOK, "")
}
