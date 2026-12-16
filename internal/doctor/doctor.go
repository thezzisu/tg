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
	diag, st, err := store.Diagnose(e.ClientPaths(), o.DBDir, o.StateDBPath)
	r.keys(o.StateDBPath, diag)
	r.source(o.DBDir, diag, st)
	if st != nil {
		defer st.Close()
		r.status("direct source", render.StatusOK, "")
		r.database(st, resolve.SessionDB, "session db")
	} else if diag.Root != "" {
		r.status("direct source", render.StatusError, err.Error())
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

func (r *report) keys(path string, d store.Diagnostics) {
	switch {
	case d.StateErr != nil:
		r.status("keys", render.StatusError, d.StateErr.Error())
	case !d.HasState:
		r.status("keys", render.StatusMissing, path)
	case d.KeyCount == 0:
		r.status("keys", render.StatusError, fmt.Sprintf("0 usable keys in %s", path))
	default:
		r.status("keys", render.StatusOK, fmt.Sprintf("%d keys in %s", d.KeyCount, path))
	}
}

func (r *report) source(requested string, d store.Diagnostics, st *store.Store) {
	if d.Root == "" {
		if requested == "" {
			requested = "auto-detection failed"
		}
		r.status("source db dir", render.StatusMissing, requested)
		return
	}
	r.status("source db dir", render.StatusOK, d.Root)
	if d.CatalogErr != nil {
		r.status("source catalog", render.StatusError, d.CatalogErr.Error())
		return
	}
	var chat, official, covered, hot int
	for _, f := range d.Files {
		if _, ok := store.ChatShard.Number(f.RelPath); ok {
			chat++
		} else if _, ok := store.OfficialShard.Number(f.RelPath); ok {
			official++
		} else {
			continue
		}
		if st != nil && st.HasKey(f.RelPath) {
			covered++
		}
		if info, err := os.Stat(f.FullPath + "-wal"); err == nil && info.Size() > 0 {
			hot++
		}
	}
	r.fact("source numbered message dbs", strconv.Itoa(chat))
	r.fact("source official-account dbs", strconv.Itoa(official))
	coverage := "unknown"
	if st != nil {
		coverage = fmt.Sprintf("%d/%d message dbs", covered, chat+official)
	}
	r.fact("message key coverage", coverage)
	r.fact("live message WAL files", strconv.Itoa(hot))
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
