package island

import (
	"io/fs"
	"path"
	"strconv"
	"strings"
	"testing"
)

// A skill's front matter is read by strict YAML parsers (PI uses the JS
// `yaml` package), which reject a plain scalar holding ": " as a nested
// mapping. The module is stdlib-only, so this checks the shapes the front
// matter uses rather than parsing YAML: each top-level value is a block
// scalar with an indented body, a quoted scalar on one line, or a plain
// scalar with nothing in it a parser could take for syntax.
func TestSkillFrontMatterIsStrictYAML(t *testing.T) {
	files := map[string]string{"skill/SKILL.md": SkillMD}
	err := fs.WalkDir(TemplatesFS, "templates", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && path.Base(p) == "SKILL.md" {
			b, err := fs.ReadFile(TemplatesFS, p)
			if err != nil {
				return err
			}
			files[p] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		for _, problem := range frontMatterProblems(body) {
			t.Errorf("%s: %s", name, problem)
		}
	}
}

func frontMatterProblems(body string) []string {
	lines := strings.Split(body, "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return []string{"no front matter: first line is not ---"}
	}
	var problems []string
	end := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			end = i
			break
		}
	}
	if end < 0 {
		return []string{"front matter is not closed by ---"}
	}
	inBlock := false
	for i := 1; i < end; i++ {
		line := lines[i]
		if inBlock {
			if strings.HasPrefix(line, "  ") || line == "" {
				continue
			}
			inBlock = false
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			problems = append(problems, "line "+strconv.Itoa(i+1)+": not a top-level key: "+line)
			continue
		}
		value = strings.TrimPrefix(value, " ")
		switch {
		case value == ">" || value == ">-" || value == "|" || value == "|-":
			inBlock = true
			if i+1 >= end || !strings.HasPrefix(lines[i+1], "  ") {
				problems = append(problems, "line "+strconv.Itoa(i+1)+": block scalar "+key+" has no indented body")
			}
		case strings.HasPrefix(value, `"`) || strings.HasPrefix(value, "'"):
			q := value[:1]
			if len(value) < 2 || !strings.HasSuffix(value, q) {
				problems = append(problems, "line "+strconv.Itoa(i+1)+": "+key+" opens a quote it does not close on the line")
			}
		case value == "":
			problems = append(problems, "line "+strconv.Itoa(i+1)+": "+key+" has no value")
		default:
			if strings.ContainsAny(value[:1], "-?:,[]{}#&*!|>%@`") {
				problems = append(problems, "line "+strconv.Itoa(i+1)+": "+key+" starts with a YAML indicator; quote it or use >-")
			}
			if strings.Contains(value, ": ") || strings.HasSuffix(value, ":") {
				problems = append(problems, "line "+strconv.Itoa(i+1)+": "+key+` holds ": ", which a strict parser reads as a nested mapping; use >-`)
			}
			if strings.Contains(value, " #") {
				problems = append(problems, "line "+strconv.Itoa(i+1)+": "+key+` holds " #", which starts a comment; use >-`)
			}
		}
	}
	return problems
}
