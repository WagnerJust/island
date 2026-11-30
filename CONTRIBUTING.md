# Contributing

How changes get proposed and reviewed here, for people and agents alike. This
guide covers the process; the build and test commands, conventions and
do-nots live in `docs/agents.md`, and this guide points there rather than
repeating them.

## Issues

- Bugs and feature requests go in GitHub issues. Open work is tracked there.
- For a bug, give the command, the isolation it ran under, what you saw, and
  the output of `island doctor` on that machine.
- Security problems go privately, as `SECURITY.md` describes. Never in a
  public issue.

## Workflow

1. Fork the repo and branch from `main`: `git checkout -b <type>/<short-name>`.
2. Make focused commits: one logical change per commit, one concern per PR.
3. Run `just check` (gofmt, `go vet`, `go test ./...`) before opening the PR.
   `docs/agents.md` says what else gates "done", such as `island check`
   against a real island for anything that touches the network boundary.
4. Open a PR against `main` and fill in the checklist from the pull-request
   template.

## What makes a change mergeable

- It does one thing; unrelated cleanups go in their own PR.
- Tests cover the new behavior and `just check` passes.
- It follows the conventions and avoids the do-nots in `docs/agents.md`.
- It respects the design decisions recorded in `docs/adr/`, or says which one
  it changes and why.
- The diff has no stray formatting churn in untouched lines.

## Adding a built-in template

Most templates belong in a user's own templates directory, not in this repo:
`~/.config/island-templates/<name>/` works exactly like a built-in (README,
*Writing your own template*). A built-in is for a starting point most users
of island want.

- It lives in `templates/<name>/` and is embedded in the binary, so rebuild
  (`just build` or `just install`) to see a change. `island.json`'s
  `"description"` is the line `island templates` prints.
- Dockerfiles share blocks between `# [shared:NAME]` and `# [/shared:NAME]`
  (packages, user, session, the PI install). Copy the blocks yours needs
  verbatim, and list the template under each in `sharedBlocks` in
  `internal/island/templates_test.go`. `TestTemplateSharedBlocks` fails when
  a block differs between templates, and `TestTemplateNames` when a template
  isn't listed.
- `pi-iot` is the union of `pi` and `iot`: a change to `pi`'s agent dir or
  `SETUP.md` goes into `pi-iot` too (`TestPiFilesShared`).
- Nothing personal: no machine, network, path or tool of one person.
  `TestTemplatesArePersonalFree` checks `templates/` against the
  maintainer's gitignored list.
- Add its row to the templates tables in `README.md` and `skill/SKILL.md`.

## Review

- Reviewers read for correctness, scope, and fit with the conventions above.
- Respond to review on the branch; don't force-push over discussion history
  unless asked.
- Raise a stuck branch early: open a draft PR or an issue rather than sitting
  on it.

## Commit messages

Follow the repo's commit convention (see `.gitmessage`): a concise
`<type>: <imperative summary>` subject, with a body explaining *why* when the
diff isn't self-explanatory.

## License

Contributions are accepted under the repo's MIT license (`LICENSE`). By
opening a PR you agree your change is licensed under it.

<!-- gyroscope:managed -->
## Working with the gyroscope-maintained docs

This repo's agent-facing docs — the `AGENTS.md` hub, the spokes it routes to, the
pointer files (`CLAUDE.md`, `.cursorrules`, …), and any `.claude/agents/` personas
— are scaffolded and kept in sync by [gyroscope](https://github.com/WagnerJust/gyroscope).
**You do not need gyroscope installed to read these docs or to contribute.** They
are plain Markdown; read and edit them like any other file, and open PRs the normal
way described above.

A few gyroscope-specific things you may notice, and what they mean:

- Paired `gyroscope:managed` / `/gyroscope` HTML-comment markers fence the regions
  gyroscope owns (including this section). You *may* edit inside a fenced region and
  nothing breaks — but the next `gyroscope check --fix` a maintainer or CI runs
  reconciles that region back to the standard, so it may overwrite your change. Put
  durable prose **outside** the fences, where it is yours to keep.
- The root pointer files are redirects, not config to edit — the real content lives
  in the hub and its spokes. `CLAUDE.md` holds `@AGENTS.md` (and `@docs/agents.md`)
  import lines, which make Claude Code load those files in full at launch;
  `GEMINI.md`, `.cursorrules`, `.windsurfrules`, `.clinerules`, `.rules` and
  `.github/copilot-instructions.md` each hold a single line pointing their tool at
  `AGENTS.md`.
- `docs/agents.md` (a file) is the build/test/conventions spoke; `docs/agents/` (a
  directory) holds agent personas. Similar names, different things.
- `gyroscope.json` records which doc spokes are enabled. Harmless to ignore.
- `.gitmessage` is a commit-message template; it only takes effect once you run
  `git config commit.template .gitmessage` (nothing wires it automatically).
- `.local/` is gitignored personal scratch — never committed, never shared.

You never have to run gyroscope — these docs are plain Markdown and hand-edits are
safe. If a maintainer or CI happens to run `gyroscope check` it reconciles any
drift; if no one does, nothing breaks. If you *want* to check or converge them
yourself without installing anything, it is a single dependency-light Go binary,
runnable straight from source:

    go run github.com/WagnerJust/gyroscope/cmd/gyroscope@latest check .

Add `--fix` to converge the safe drift. That is entirely optional.
<!-- /gyroscope -->

