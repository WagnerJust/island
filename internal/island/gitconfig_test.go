package island

import (
	"strings"
	"testing"
)

func TestParseGitConfig(t *testing.T) {
	type kv struct{ name, value string }
	cases := []struct {
		name, src string
		want      []kv
		err       bool
	}{
		{"subsection", "[remote \"origin\"]\n\turl = https://x/y.git\n", []kv{{"remote.origin.url", "https://x/y.git"}}, false},
		{"section and key case-insensitive", "[CORE]\n\tFSMonitor = evil\n", []kv{{"core.fsmonitor", "evil"}}, false},
		{"subsection case kept", "[Diff \"Foo\"]\n\tTextConv = cat\n", []kv{{"diff.Foo.textconv", "cat"}}, false},
		{"deprecated dotted subsection lowercased", "[diff.Foo]\n\ttextconv = cat\n", []kv{{"diff.foo.textconv", "cat"}}, false},
		{"subsection with dots", "[includeIf \"gitdir:~/a.b/\"]\n\tpath = x\n", []kv{{"includeif.gitdir:~/a.b/.path", "x"}}, false},
		{"continuation line", "[core]\n\teditor = vim \\\n  -u NONE\n", []kv{{"core.editor", "vim   -u NONE"}}, false},
		{"continuation inside quotes", "[core]\n\teditor = \"a\\\nb\"\n", []kv{{"core.editor", "ab"}}, false},
		{"quotes keep comment chars", "[a]\n\tb = \"x # y ; z\" ; comment\n", []kv{{"a.b", "x # y ; z"}}, false},
		{"escapes", "[a]\n\tb = x\\ty\\\"z\\\\w\\n\n", []kv{{"a.b", "x\ty\"z\\w\n"}}, false},
		{"inner whitespace kept, ends trimmed", "[a]\n\tb =   x \t y   \n", []kv{{"a.b", "x   y"}}, false},
		{"quoted whitespace kept", "[a]\n\tb = \"  x  \"\n", []kv{{"a.b", "  x  "}}, false},
		{"key on the header's line", "[core] fsmonitor = evil\n", []kv{{"core.fsmonitor", "evil"}}, false},
		{"no spaces at all", "[core]editor=vi", []kv{{"core.editor", "vi"}}, false},
		{"implicit true", "[core]\n\tbare\n", []kv{{"core.bare", "(true)"}}, false},
		{"comments", "# top\n; also\n[a] ; here\n\tb = c # trailing\n", []kv{{"a.b", "c"}}, false},
		{"crlf", "[a]\r\n\tb = c\r\n", []kv{{"a.b", "c"}}, false},
		{"bom", "\xEF\xBB\xBF[a]\n\tb = c\n", []kv{{"a.b", "c"}}, false},
		{"subsection escapes", "[a \"x\\\"y\\\\z\\q\"]\n\tb = c\n", []kv{{"a.x\"y\\zq.b", "c"}}, false},
		{"digits and dashes", "[a]\n\tb-1 = c\n", []kv{{"a.b-1", "c"}}, false},
		{"empty value", "[a]\n\tb =\n", []kv{{"a.b", ""}}, false},
		{"backslash at end of file", "[a]\n\tb = c\\", []kv{{"a.b", "c"}}, false},
		{"header across lines", "[a\n\"b\"]\n\tc = d\n", []kv{{"a.b.c", "d"}}, false},
		{"many entries", "[a]\nb=1\nb=2\n[c \"d\"]\ne=3\n", []kv{{"a.b", "1"}, {"a.b", "2"}, {"c.d.e", "3"}}, false},

		{"bad escape", "[a]\n\tb = \\q\n", nil, true},
		{"unterminated quote", "[a]\n\tb = \"x\n", nil, true},
		{"key before any section", "b = c\n", nil, true},
		{"comment after a bare key", "[a]\n\tb # c\n", nil, true},
		{"empty header", "[]\n", nil, true},
		{"unterminated header", "[core", nil, true},
		{"space before the section name", "[ core]\n", nil, true},
		{"newline in subsection", "[a \"b\nc\"]\n", nil, true},
		{"junk after subsection", "[a \"b\" ]\n", nil, true},
		{"key starting with a digit", "[a]\n\t1b = c\n", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			es, err := ParseGitConfig([]byte(c.src))
			if c.err {
				if err == nil {
					t.Fatalf("want an error, got %+v", es)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []kv
			for _, e := range es {
				v := e.Value
				if e.Implicit {
					v = "(true)"
				}
				got = append(got, kv{e.Name(), v})
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("entry %d: got %q, want %q", i, got[i], c.want[i])
				}
			}
		})
	}
}

func TestGitKeySafe(t *testing.T) {
	parse := func(src string) GitConfigEntry {
		es, err := ParseGitConfig([]byte(src))
		if err != nil || len(es) != 1 {
			t.Fatalf("%q: %v %v", src, es, err)
		}
		return es[0]
	}
	cases := []struct {
		src  string
		safe bool
	}{
		{"[user]\nname = x", true},
		{"[branch \"main\"]\nremote = origin", true},
		{"[remote \"origin\"]\nurl = x", true},
		{"[core]\nrepositoryformatversion = 0", true},
		{"[core]\nfsmonitor = x", false},
		{"[core]\nhooksPath = x", false},
		{"[core]\nsshCommand = x", false},
		{"[core]\npager = x", false},
		{"[core]\neditor = x", false},
		{"[filter \"lfs\"]\nclean = x", false},
		{"[diff]\nexternal = x", false},
		{"[diff \"x\"]\ntextconv = x", false},
		{"[alias]\nst = !sh", false},
		{"[include]\npath = x", false},
		{"[includeIf \"gitdir:x\"]\npath = x", false},
		{"[credential]\nhelper = x", false},
		{"[gpg]\nprogram = x", false},
		{"[remote \"origin\"]\nuploadpack = x", false},
		{"[protocol \"ext\"]\nallow = always", false},
		{"[hook \"x\"]\ncommand = x", false},
		{"[maintenance]\nauto = false", false}, // unknown: flagged, not trusted
		{"[branch \"x\"]\nmergeOptions = x", false},
	}
	for _, c := range cases {
		if got := gitKeySafe(parse(c.src)); got != c.safe {
			t.Errorf("%q: safe = %v, want %v", c.src, got, c.safe)
		}
	}
	if !strings.Contains(gitKeyWhy(parse("[core]\nfsmonitor = x")), "command") {
		t.Error("fsmonitor's reason should say it runs a command")
	}
}
