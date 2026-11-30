// Package island exposes the files embedded in the binary: the agent skill,
// and the templates `island new` copies from.
//
// Embedding both means the installed skill and the scaffolded templates always
// describe the binary doing the installing.
package island

import (
	"embed"
	_ "embed"
)

//go:embed skill/SKILL.md
var SkillMD string

// TemplatesFS holds templates/<name>/. The all: prefix keeps dotfiles such as
// a .dockerignore.
//
//go:embed all:templates
var TemplatesFS embed.FS
