package sijill

import _ "embed" // the blank import enables //go:embed for a string variable

// Skill is SKILL.md: the views and read-only commands, written for shell-
// based agents (SPEC §8.3). `sijill skill` prints it, so it ships with the
// binary as well as in the release archives.
//
//go:embed SKILL.md
var Skill string
