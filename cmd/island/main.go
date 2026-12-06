// Command island runs a coding agent, or anything else, in a container that
// can write only to the project it was started in and can reach only the hosts
// its definition names.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	root "github.com/WagnerJust/island"
	"github.com/WagnerJust/island/internal/buildinfo"
	"github.com/WagnerJust/island/internal/island"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		var st exitStatus
		if errors.As(err, &st) {
			os.Exit(int(st))
		}
		fmt.Fprintln(os.Stderr, "island: "+err.Error())
		os.Exit(1)
	}
}

// exitStatus is an error that is only an exit status: the command has said
// what it had to on stdout.
type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func usage(w io.Writer) {
	fmt.Fprint(w, `island — run a command where it can write only what you mount and reach only the hosts you name

Usage:
  island new <name> [--from <template|dir>] [--for FILE]
                                           scaffold an island (default template: base);
                                           a name is looked up in your templates, then the
                                           built-ins; a path (./x, /x) is the template itself;
                                           --for renders it for the machine FILE describes,
                                           to build and export here and run there
  island machine                           print this machine as JSON, for new --for
  island install <template|dir> [--as <name>] [-- build args]
                                           render or copy an island, then build and check it
  island export <name> [-o FILE]           write a built island, images included, to one file
  island import <file> [--images-only]     load an export on the machine it was made for:
                                           same architecture, uid, gid and home path
  island templates                         list your templates and the built-in ones; yours
                                           are in $ISLAND_TEMPLATES, else ~/.config/island-templates
  island list                              list islands under $ISLAND_HOME, and the
                                           image each one shares with another
  island build <name> [docker build args]  build the image; one with no Dockerfile runs
                                           another's image, and says which to build
  island add <name> <source> [--name N] [--bin B]... [--package]
                                           add a binary, package or skill; source is a
                                           GitHub release/repo/folder link, owner/repo[@tag],
                                           any download link, or a local file or directory
  island tools <name> [rm <tool>]          list what add added, or remove one
  island up <name>                         create the network and route forwarders
  island check <name>                      prove routes connect and nothing else does
  island run <name> [-- args...]           run the island's command, args appended, in the
                                           current directory
  island shell <name>                      run a shell instead
  island args <name> [-- args...]          print the docker run command without running it
  island down <name>                       remove the forwarders and the network
  island ps [--json]                       running sessions, every isolation
  island audit <name> [<cwd>|<id>] [--json]
                                           the last finished session's audit record for a
                                           directory (default: this one) or a session id;
                                           exit 0 no findings, 3 findings, 1 no record
  island logs <name> [30m]                 connection log: allowed and blocked
  island stop <name> all|<cwd>|<id>        end running sessions
  island resolve <name>                    print isolation=… engine=… and what chose it
  island doctor                            what this machine can run: docker, the vm runtime, each isolation;
                                           and forwarders left running with no session
  island install-skill [--apply]           install the agent skill
  island version [--short|--json]

Flags:
  --isolation <container|vm|seatbelt>      for commands that load an island
                                           ($ISLAND_ISOLATION wins over it)

<name> is a directory under $ISLAND_HOME (default ~/.config/island), or a path
if it contains a slash. island runs on the machine it is installed on.
`)
}

func run(args []string) error {
	if len(args) == 0 {
		usage(os.Stderr)
		return fmt.Errorf("missing command")
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "help", "-h", "--help":
		usage(os.Stdout)
		return nil
	case "version":
		info := buildinfo.Get()
		if len(rest) > 0 && (rest[0] == "--short" || rest[0] == "-s") {
			fmt.Println(info)
			return nil
		}
		if len(rest) > 0 && rest[0] == "--json" {
			return printJSON(info)
		}
		fmt.Print(info.Long())
		return nil
	case "install-skill":
		return runInstallSkill(rest)
	case "doctor":
		return runDoctor(os.Stdout, probeMachine())
	case "machine":
		if len(rest) > 0 {
			return fmt.Errorf("machine takes no arguments")
		}
		t, err := island.ThisMachine()
		if err != nil {
			return err
		}
		return printJSON(t)
	case "templates":
		if len(rest) > 0 {
			return fmt.Errorf("templates takes no arguments")
		}
		return runTemplates(os.Stdout)
	case island.RefreshCommand: // undocumented: a session's route refresher
		return island.RefreshMain(rest)
	case "new":
		return runNew(rest)
	}

	f, err := parseFlags(rest)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	// build passes docker build flags through as written. Anywhere else an
	// unknown --flag is a mistake: silently ignoring a mistyped --isolation
	// would run the command under the wrong isolation.
	// add reads its own flags (addArgs), and is just as strict about them.
	if cmd != "build" && cmd != "add" && cmd != "import" {
		for _, p := range f.pos {
			if p == "--json" && (cmd == "ps" || cmd == "audit") {
				continue
			}
			if strings.HasPrefix(p, "--") {
				return fmt.Errorf("%s: unknown flag %q (flags for the command itself go after --)", cmd, p)
			}
		}
	}
	if f.as != "" && cmd != "install" {
		return fmt.Errorf("%s doesn't take --as", cmd)
	}
	switch cmd {
	case "add":
		return runAdd(f)
	case "tools":
		return runTools(f)
	}

	switch cmd {
	case "list":
		names, err := island.List()
		if err != nil {
			return err
		}
		for _, n := range names {
			fmt.Println(listLine(n, island.ListNote(n)))
		}
		return nil
	case "install":
		return runInstall(f)
	case "export":
		return runExport(f)
	case "import":
		if f.isolation != "" {
			return fmt.Errorf("import doesn't take --isolation: the export says which it was made for")
		}
		return runImport(f.pos)
	case "ps":
		if asJSON, _ := takeJSON(f.pos); asJSON {
			return runPsJSON(os.Stdout, os.Stderr)
		}
		return runPs(os.Stdout)
	}

	auditJSON := false
	if cmd == "audit" {
		auditJSON, f.pos = takeJSON(f.pos)
	}
	if len(f.pos) == 0 {
		return fmt.Errorf("%s: missing island name", cmd)
	}
	s, err := island.LoadWith(f.pos[0], island.LoadOptions{Isolation: f.isolation})
	if err != nil {
		return err
	}
	if cmd == "audit" {
		// Before Backend: reading state needs no runtime on this machine.
		return runAudit(os.Stdout, s, f.pos[1:], f.extra, auditJSON)
	}
	extra := append(append([]string{}, f.pos[1:]...), f.extra...)

	b, err := s.Backend()
	if err != nil {
		return err
	}
	if err := foreignRefusal(cmd, b, s); err != nil {
		return err
	}
	switch cmd {
	case "resolve":
		fmt.Println(resolveLine(s))
		return nil
	case "stop":
		return runStop(b, s, extra)
	case "logs":
		since := time.Time{}
		if len(extra) > 0 {
			d, err := time.ParseDuration(extra[0])
			if err != nil {
				return fmt.Errorf("logs: %q isn't a duration like 30m or 2h", extra[0])
			}
			since = time.Now().Add(-d)
		}
		o, ok := b.(island.Observer)
		if !ok {
			return fmt.Errorf("isolation %q (engine %s) doesn't record connections", s.Isolation, s.Engine)
		}
		return o.Logs(s, since, os.Stdout)
	case "build":
		return b.Build(s, extra)
	case "up":
		return b.Up(s)
	case "down":
		if err := b.Down(s); err != nil {
			return err
		}
		if note := borrowersNote(s); note != "" {
			fmt.Fprintln(os.Stderr, note)
		}
		return nil
	case "check":
		return checkAndWarn(b, s)
	case "run":
		warnSession(s)
		return b.Run(s, append(append([]string{}, s.Command...), extra...))
	case "shell":
		warnSession(s)
		return b.Run(s, s.Shell)
	case "args":
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		a, err := b.Args(s, append(append([]string{}, s.Command...), extra...), cwd)
		if err != nil {
			return err
		}
		fmt.Println(strings.Join(a, " "))
		return nil
	}
	usage(os.Stderr)
	return fmt.Errorf("unknown command %q", cmd)
}

// listLine is one line of `island list`: the name first, alone when the
// island shares no image, so the first field is always the name.
func listLine(name, note string) string {
	if note == "" {
		return name
	}
	return name + "  (" + note + ")"
}

// borrowersNote is what down adds for an image's owner: the definitions
// that run its image, which removing the image next would break. "" when
// there are none.
func borrowersNote(s *island.Island) string {
	if !s.HasDockerfile() {
		return ""
	}
	bs, err := s.Borrowers()
	if err != nil || len(bs) == 0 {
		return ""
	}
	return fmt.Sprintf("note: image %s is also run by %s; removing it breaks them too (island list shows who runs what)", s.Image, strings.Join(bs, ", "))
}

// resolveLine is what resolve and install print about the loaded island.
func resolveLine(s *island.Island) string {
	l := fmt.Sprintf("isolation=%s engine=%s (from %s)", s.Isolation, s.Engine, s.IsolationFrom)
	if s.Foreign() {
		l += fmt.Sprintf("; for another machine: %s, directory %s (build and export only)", s.Target, s.Target.Dir(s.Name))
	}
	return l
}

// runsHere are the commands that need the island to run on this machine,
// which an island rendered for another can't (ADR 0011).
var runsHere = map[string]bool{"up": true, "check": true, "run": true, "shell": true, "args": true}

// foreignRefusal refuses cmd on an island rendered for another machine when
// cmd would run it here, or build what can't be carried there.
func foreignRefusal(cmd string, b island.Backend, s *island.Island) error {
	if !s.Foreign() {
		return nil
	}
	if runsHere[cmd] {
		return s.ForeignError(cmd)
	}
	if _, ok := b.(island.ImageMover); cmd == "build" && !ok {
		return fmt.Errorf("build: island %s is for another machine, and isolation %s runs from no image: there is nothing to build here for it", s.Name, s.Isolation)
	}
	return nil
}

func runNew(args []string) error {
	var name, forFile string
	tmpl := "base"
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--from":
			if i+1 >= len(args) {
				return fmt.Errorf("--from: missing template")
			}
			i++
			tmpl = args[i]
		case a == "--for":
			if i+1 >= len(args) {
				return fmt.Errorf("--for: missing file (made with: island machine > FILE, on that machine)")
			}
			i++
			forFile = args[i]
		case strings.HasPrefix(a, "-"):
			return fmt.Errorf("new: unknown flag %q", a)
		case name == "":
			name = a
		default:
			return fmt.Errorf("new: unexpected argument %q", a)
		}
	}
	if name == "" {
		return fmt.Errorf("new: missing island name")
	}
	var target *island.Target
	if forFile != "" {
		t, err := island.ReadTarget(forFile)
		if err != nil {
			return fmt.Errorf("--for: %w", err)
		}
		target = t
	}
	t, err := island.ResolveTemplate(root.TemplatesFS, tmpl)
	if err != nil {
		return err
	}
	dir, err := island.NewFrom(t, name, target)
	if err != nil {
		return err
	}
	fmt.Printf("created %s from template %s%s\n\n", dir, t.Label(), shadowNote(t))
	if setup := island.Setup(dir); setup != "" {
		fmt.Printf("%s\n\n", setup)
	}
	if s, err := island.Load(dir); err == nil && s.Foreign() {
		fmt.Printf("rendered for %s, directory %s there (%s).\nIt can be built and exported here, not run.\n\n",
			target, target.Dir(s.Name), island.TargetFile)
		fmt.Printf("next:\n  edit %s/island.json and Dockerfile\n  island build %s\n  island export %s\n"+
			"  copy the file there, then there: island import FILE; island check %s\n", dir, name, name, name)
		return nil
	}
	fmt.Printf("next:\n  edit %s/island.json and Dockerfile\n  island build %s\n  island check %s\n  island run %s\n", dir, name, name, name)
	return nil
}

// runPs lists running sessions for every backend in this binary. A backend
// that can't list its sessions says so instead of looking empty.
func runPs(w io.Writer) error {
	rows, notes := listSessions()
	if len(rows) == 0 {
		fmt.Fprintln(w, "no sessions")
	} else {
		fmt.Fprintf(w, "%-16s %-10s %-16s %-26s %-20s %s\n", "ISLAND", "ISOLATION", "ENGINE", "ID", "STARTED", "CWD")
		for _, r := range rows {
			fmt.Fprintf(w, "%-16s %-10s %-16s %-26s %-20s %s\n", r.Island, r.Isolation, r.Engine, r.ID, r.Started.Local().Format("2006-01-02 15:04"), r.Cwd)
		}
	}
	for _, n := range notes {
		fmt.Fprintln(w, "  note: "+n)
	}
	// "no sessions" must not read as "nothing is open": a forwarder left
	// behind is still a way out of its island's network.
	for _, n := range idleForwardersNotes() {
		fmt.Fprintln(w, "  note: "+n)
	}
	return nil
}

// listSessions is every backend's running sessions, oldest first, and a
// note for each backend that couldn't list them.
func listSessions() ([]island.Session, []string) {
	var rows []island.Session
	var notes []string
	for b, keys := range island.Backends() {
		o, ok := b.(island.Observer)
		if !ok {
			notes = append(notes, strings.Join(keys, ", ")+": can't list sessions")
			continue
		}
		ss, err := o.Sessions()
		if err != nil {
			notes = append(notes, strings.Join(keys, ", ")+": "+err.Error())
			continue
		}
		rows = append(rows, ss...)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Started.Before(rows[j].Started) })
	sort.Strings(notes)
	return rows, notes
}

// psRow is one session in `ps --json`. Its field names are an interface,
// like `version --json`'s.
type psRow struct {
	Island    string `json:"island"`
	Isolation string `json:"isolation"`
	Engine    string `json:"engine"`
	ID        string `json:"id"`
	Started   string `json:"started,omitempty"`
	Cwd       string `json:"cwd"`
}

// runPsJSON is runPs as one JSON array, [] when nothing runs. The notes
// (a backend that can't list its sessions) go to errw, so out stays JSON.
func runPsJSON(out, errw io.Writer) error {
	rows, notes := listSessions()
	b, err := psJSON(rows)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, string(b))
	for _, n := range notes {
		fmt.Fprintln(errw, "island: ps: note: "+n)
	}
	return nil
}

// psJSON is the sessions as `ps --json` prints them.
func psJSON(rows []island.Session) ([]byte, error) {
	js := []psRow{}
	for _, r := range rows {
		row := psRow{Island: r.Island, Isolation: r.Isolation, Engine: r.Engine, ID: r.ID, Cwd: r.Cwd}
		if !r.Started.IsZero() {
			row.Started = r.Started.UTC().Format(time.RFC3339)
		}
		js = append(js, row)
	}
	return json.Marshal(js)
}

// takeJSON removes --json from args and reports whether it was there.
func takeJSON(args []string) (bool, []string) {
	var rest []string
	found := false
	for _, a := range args {
		if a == "--json" {
			found = true
			continue
		}
		rest = append(rest, a)
	}
	return found, rest
}

// runAudit prints the session record sel names (ADR 0006): the latest for
// a directory, by default this one, or a session's by id. The exit status
// is the record's verdict: 0 without findings, 3 with, 1 when there is none.
func runAudit(w io.Writer, s *island.Island, rest, extra []string, asJSON bool) error {
	if len(rest) > 1 || len(extra) > 0 {
		return fmt.Errorf("audit: takes at most one working directory or session id, and --json")
	}
	sel := ""
	if len(rest) == 1 {
		sel = rest[0]
	}
	r, _, err := s.FindRecord(sel)
	if err != nil {
		return err
	}
	if asJSON {
		if err := printJSON(r); err != nil {
			return err
		}
	} else {
		r.WriteText(w)
	}
	if r.Audit.FindingCount > 0 {
		return exitStatus(island.AuditExitCode)
	}
	return nil
}

// runStop ends the island's sessions that match sel: "all", a working
// directory (an absolute path), or a session id. Matching nothing is an
// error, so a caller can't mistake a typo for a stopped session.
func runStop(b island.Backend, s *island.Island, sel []string) error {
	if len(sel) != 1 {
		return fmt.Errorf("stop: say which sessions: all, a working directory, or an id (island ps lists them)")
	}
	o, ok := b.(island.Observer)
	st, ok2 := b.(island.Stopper)
	if !ok || !ok2 {
		return fmt.Errorf("isolation %q (engine %s) can't stop sessions", s.Isolation, s.Engine)
	}
	all, err := o.Sessions()
	if err != nil {
		return err
	}
	// Working directories are compared as real paths on both sides: on macOS
	// /tmp is /private/tmp, and a label holds whichever spelling the session's
	// cwd had.
	real := func(p string) string {
		if filepath.IsAbs(p) {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				return r
			}
		}
		return p
	}
	want := real(sel[0])
	var hit int
	for _, sess := range all {
		if sess.Island != s.Name {
			continue
		}
		if want != "all" && sel[0] != sess.ID && want != real(sess.Cwd) {
			continue
		}
		hit++
		if err := st.Stop(sess); err != nil {
			return fmt.Errorf("stopping %s: %w", sess.ID, err)
		}
		fmt.Printf("stopped %s (%s, %s)\n", sess.ID, sess.Isolation, sess.Cwd)
	}
	if hit == 0 {
		return fmt.Errorf("no running %s session of %s matches %q", s.Isolation, s.Name, sel[0])
	}
	return nil
}
