package main

import (
	"os"

	"github.com/thezzisu/tg/v2/internal/doctor"
	"github.com/thezzisu/tg/v2/internal/env"
	"github.com/thezzisu/tg/v2/internal/render"
)

func runDoctor(e env.Env, src *sourceFlags, args []string, jsonMode bool) error {
	o := doctor.Options{DBDir: src.dbDir, StateDBPath: src.stateDB, Jobs: int(src.jobs)}
	if len(args) == 1 {
		o.Session = args[0]
	}
	rep := doctor.Run(e, o)
	if jsonMode {
		return render.DoctorJSON(os.Stdout, rep)
	}
	return render.Doctor(os.Stdout, rep)
}
