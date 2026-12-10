// Package tg holds files embedded from the repository root.
package tg

import "embed"

// SkillTemplate is the bundled single-file agent skill, written with the
// public cover name; `tg skills install` renders the real app name into it.
//
//go:embed SKILL.md
var SkillTemplate string

// BundledSkills holds the discovery stub (`skills/`) and version-matched
// runtime skills and references (`skill-data/`) served by `tg skills`.
//
//go:embed skills skill-data
var BundledSkills embed.FS
