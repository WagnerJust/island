package island

import (
	"fmt"
	"strings"
)

// Git config, parsed here rather than by running git, because running git in
// a directory a session could write is the attack the audit looks for: a
// planted core.fsmonitor runs on the first `git status`.
//
// The grammar follows git's own reader (config.c), including what it
// tolerates: a key on the same line as its section header, the deprecated
// [section.subsection] form, CRLF, a UTF-8 BOM, and continuation lines. A
// file this reader rejects, git rejects too, so a parse error is reported
// rather than guessed around.

// GitConfigEntry is one key = value.
type GitConfigEntry struct {
	Section    string // lowercased
	Subsection string // as written; "" with HasSub false means none
	HasSub     bool
	Key        string // lowercased
	Value      string
	Implicit   bool // `key` with no `=`: boolean true
	Line       int
}

// Name is git's canonical name: section.subsection.key, with the section and
// key lowercased and the subsection as written.
func (e GitConfigEntry) Name() string {
	if e.HasSub {
		return e.Section + "." + e.Subsection + "." + e.Key
	}
	return e.Section + "." + e.Key
}

// ParseGitConfig reads a git config file.
func ParseGitConfig(data []byte) ([]GitConfigEntry, error) {
	p := &gitParser{src: data, line: 1}
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		p.pos = 3
	}
	return p.parse()
}

type gitParser struct {
	src  []byte
	pos  int
	line int
	eof  bool
}

// next returns the next character, with CRLF folded to LF, and '\n' at the
// end of input, as git's get_next_char does.
func (p *gitParser) next() byte {
	if p.pos >= len(p.src) {
		p.eof = true
		return '\n'
	}
	c := p.src[p.pos]
	p.pos++
	if c == '\r' && p.pos < len(p.src) && p.src[p.pos] == '\n' {
		p.pos++
		c = '\n'
	}
	if c == '\n' {
		p.line++
	}
	return c
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\v' || c == '\f' || c == '\r'
}
func isAlpha(c byte) bool   { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
func isKeyChar(c byte) bool { return isAlpha(c) || c >= '0' && c <= '9' || c == '-' }
func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

func (p *gitParser) errorf(format string, a ...any) error {
	return fmt.Errorf("line %d: "+format, append([]any{p.line}, a...)...)
}

func (p *gitParser) parse() ([]GitConfigEntry, error) {
	var out []GitConfigEntry
	var sec, sub string
	var hasSec, hasSub bool
	comment := false
	for {
		c := p.next()
		if c == '\n' {
			if p.eof {
				return out, nil
			}
			comment = false
			continue
		}
		if comment || isSpace(c) {
			continue
		}
		if c == '#' || c == ';' {
			comment = true
			continue
		}
		if c == '[' {
			var err error
			sec, sub, hasSub, err = p.header()
			if err != nil {
				return nil, err
			}
			hasSec = true
			// No `continue` to a new line: git reads a key on the same line
			// as its header, and so must anything that audits what git reads.
			continue
		}
		if !isAlpha(c) {
			return nil, p.errorf("bad config line")
		}
		if !hasSec {
			return nil, p.errorf("key outside any section")
		}
		e, err := p.entry(c)
		if err != nil {
			return nil, err
		}
		e.Section, e.Subsection, e.HasSub = sec, sub, hasSub
		out = append(out, e)
	}
}

// header reads a section header after its '['.
func (p *gitParser) header() (sec, sub string, hasSub bool, err error) {
	var b strings.Builder
	for {
		c := p.next()
		if p.eof {
			return "", "", false, p.errorf("unterminated section header")
		}
		if c == ']' {
			break
		}
		if isSpace(c) {
			if b.Len() == 0 {
				return "", "", false, p.errorf("bad section header")
			}
			sub, err := p.extended()
			return b.String(), sub, true, err
		}
		if !isKeyChar(c) && c != '.' {
			return "", "", false, p.errorf("bad section header")
		}
		b.WriteByte(lower(c))
	}
	name := b.String()
	if name == "" {
		return "", "", false, p.errorf("empty section header")
	}
	// The deprecated [section.subsection] form: git lowercases all of it.
	if s, rest, ok := strings.Cut(name, "."); ok {
		if s == "" {
			return "", "", false, p.errorf("bad section header")
		}
		return s, rest, true, nil
	}
	return name, "", false, nil
}

// extended reads ` "subsection"]` after a section name and a space.
func (p *gitParser) extended() (string, error) {
	c := p.next()
	for isSpace(c) {
		if p.eof {
			return "", p.errorf("unterminated section header")
		}
		c = p.next()
	}
	if c != '"' {
		return "", p.errorf("bad section header")
	}
	var b strings.Builder
	for {
		c := p.next()
		if c == '\n' {
			return "", p.errorf("newline in subsection")
		}
		if c == '"' {
			break
		}
		if c == '\\' {
			if c = p.next(); c == '\n' {
				return "", p.errorf("newline in subsection")
			}
		}
		b.WriteByte(c)
	}
	if p.next() != ']' {
		return "", p.errorf("bad section header")
	}
	return b.String(), nil
}

// entry reads `key [= value]` starting at its first character.
func (p *gitParser) entry(first byte) (GitConfigEntry, error) {
	e := GitConfigEntry{Line: p.line}
	var b strings.Builder
	b.WriteByte(lower(first))
	c := p.next()
	for !p.eof && isKeyChar(c) {
		b.WriteByte(lower(c))
		c = p.next()
	}
	e.Key = b.String()
	for c == ' ' || c == '\t' {
		c = p.next()
	}
	if c == '\n' {
		e.Implicit = true
		return e, nil
	}
	if c != '=' {
		return e, p.errorf("bad config line")
	}
	v, err := p.value()
	if err != nil {
		return e, err
	}
	e.Value = v
	return e, nil
}

// value reads a value after '=', up to and including its newline, as git's
// parse_value does: quotes toggle, # and ; start a comment outside them,
// runs of unquoted whitespace inside the value become that many spaces and
// trailing whitespace is dropped, and backslash escapes \\ \" \n \t \b and a
// newline (a continuation line). Any other escape is an error.
func (p *gitParser) value() (string, error) {
	var b strings.Builder
	quote, comment := false, false
	space := 0
	for {
		c := p.next()
		if c == '\n' {
			if quote {
				return "", p.errorf("unterminated quote")
			}
			return b.String(), nil
		}
		if comment {
			continue
		}
		if isSpace(c) && !quote {
			if b.Len() > 0 {
				space++
			}
			continue
		}
		if !quote && (c == ';' || c == '#') {
			comment = true
			continue
		}
		for ; space > 0; space-- {
			b.WriteByte(' ')
		}
		if c == '\\' {
			c = p.next()
			switch c {
			case '\n':
				continue
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'n':
				c = '\n'
			case '\\', '"':
			default:
				return "", p.errorf("bad escape \\%c", c)
			}
			b.WriteByte(c)
			continue
		}
		if c == '"' {
			quote = !quote
			continue
		}
		b.WriteByte(c)
	}
}

// gitKeyPattern matches a config name. Section and key are lowercase; "*"
// matches any. sub is "" for a name with no subsection, "*" for any
// subsection.
type gitKeyPattern struct{ sec, sub, key string }

func (k gitKeyPattern) match(e GitConfigEntry) bool {
	if k.sec != e.Section || (k.key != "*" && k.key != e.Key) {
		return false
	}
	if k.sub == "" {
		return !e.HasSub
	}
	return e.HasSub
}

func keyPatterns(names ...string) []gitKeyPattern {
	var out []gitKeyPattern
	for _, n := range names {
		f := strings.Split(n, ".")
		switch len(f) {
		case 2:
			out = append(out, gitKeyPattern{f[0], "", f[1]})
		case 3:
			out = append(out, gitKeyPattern{f[0], f[1], f[2]})
		default:
			panic("bad key pattern " + n)
		}
	}
	return out
}

// gitCommandKeys are the keys git reads a command, a program or a place to
// find one from: what makes a planted config execute. It names the reason a
// finding matters; it is not what decides one. Anything not in
// gitSafeKeys is a finding, so a key a newer git adds is caught too.
var gitCommandKeys = keyPatterns(
	"core.hookspath", "core.fsmonitor", "core.sshcommand", "core.pager", "core.editor",
	"core.askpass", "core.gitproxy", "core.alternaterefscommand", "core.worktree",
	"sequence.editor", "pager.*", "alias.*",
	"diff.external", "diff.*.textconv", "diff.*.command", "merge.*.driver", "filter.*.*",
	"credential.helper", "credential.*.helper",
	"gpg.program", "gpg.*.program", "gpg.ssh.defaultkeycommand",
	"remote.*.uploadpack", "remote.*.receivepack", "remote.*.vcs",
	"protocol.allow", "protocol.*.allow",
	"include.path", "includeif.*.path",
	"hook.*.*", "submodule.*.update",
	"difftool.*.cmd", "difftool.*.path", "mergetool.*.cmd", "mergetool.*.path",
	"browser.*.cmd", "browser.*.path", "man.*.cmd", "man.*.path", "web.browser",
	"interactive.difffilter", "trailer.*.command", "trailer.*.cmd",
	"sendemail.smtpserver", "sendemail.tocmd", "sendemail.cccmd",
	"uploadpack.packobjectshook", "lfs.customtransfer.*",
)

// gitSafeKeys are the keys a session may add or change without a finding:
// ones agents set in the ordinary course of committing, branching and
// pushing, none of which names a command.
var gitSafeKeys = keyPatterns(
	"core.repositoryformatversion", "core.filemode", "core.bare", "core.logallrefupdates",
	"core.ignorecase", "core.precomposeunicode", "core.symlinks", "core.autocrlf", "core.eol",
	"core.safecrlf", "core.quotepath", "core.abbrev", "core.commentchar", "core.commentstring",
	"core.whitespace", "core.sparsecheckout", "core.sparsecheckoutcone", "core.checkstat",
	"core.trustctime", "core.untrackedcache",
	"user.name", "user.email", "user.signingkey", "author.name", "author.email",
	"committer.name", "committer.email",
	"branch.*.remote", "branch.*.merge", "branch.*.rebase", "branch.*.pushremote",
	"branch.*.description", "branch.*.vscode-merge-base",
	"remote.*.url", "remote.*.pushurl", "remote.*.fetch", "remote.*.push", "remote.*.tagopt",
	"remote.*.prune", "remote.*.mirror", "remote.*.promisor", "remote.*.partialclonefilter",
	"extensions.*", "init.defaultbranch", "pull.rebase", "pull.ff", "push.default",
	"push.autosetupremote", "push.followtags", "fetch.prune", "merge.ff", "merge.conflictstyle",
	"rebase.autosquash", "rebase.autostash", "rebase.updaterefs", "rerere.enabled",
	"commit.verbose", "commit.gpgsign", "tag.gpgsign", "gpg.format", "color.*", "color.*.*",
	"advice.*", "gc.auto", "status.*", "log.*", "diff.renames", "diff.algorithm",
	"diff.colormoved", "diff.noprefix", "diff.mnemonicprefix", "submodule.*.url",
	"submodule.*.active", "worktree.guessremote", "lfs.repositoryformatversion",
)

func matchAny(ps []gitKeyPattern, e GitConfigEntry) bool {
	for _, p := range ps {
		if p.match(e) {
			return true
		}
	}
	return false
}

// gitKeySafe reports whether a session setting e is not worth a finding.
func gitKeySafe(e GitConfigEntry) bool {
	return !matchAny(gitCommandKeys, e) && matchAny(gitSafeKeys, e)
}

// gitKeyWhy is the reason a finding on e matters.
func gitKeyWhy(e GitConfigEntry) string {
	if matchAny(gitCommandKeys, e) {
		return "git runs a command from it"
	}
	return "not a key the audit knows to be harmless"
}
