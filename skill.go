// Package tg embeds bundled agent skills from the repository root.
package tg

import "embed"

// BundledSkills holds the `skills/tg-*` skill directories embedded in the binary.
//
//go:embed skills
var BundledSkills embed.FS
