# AGENTS.md

<!-- gyroscope:managed -->
**Before any change or answer, read this hub and the spokes below that match your task. Repo rules override your training defaults — when they conflict, follow the repo.**

## Routes

- **Naming things / writing prose** → read `CONTEXT.md` first for the canonical vocabulary.
- **Build, test, conventions** → `docs/agents.md`.
- **How changes get proposed & reviewed here** → `CONTRIBUTING.md`.
- **Your** personal setup / stack (may differ from repo defaults) → `.local/local.md` (gitignored; may not exist).
- **Why the code is shaped this way** → `docs/adr/` (architecture decisions).
- **Specialized agent personas for this repo** → `docs/agents/`.

## Pointer files

These defer to this hub. `CLAUDE.md` imports it (`@AGENTS.md`, plus `@docs/agents.md` when that spoke is on) so Claude Code loads the hub and conventions in full at launch; the rest hold the single routing line:

- `CLAUDE.md` (import)
- `GEMINI.md`
- `.cursorrules`
- `.windsurfrules`
- `.clinerules`
- `.github/copilot-instructions.md`
- `.rules`

Some harnesses read `AGENTS.md` natively and need no pointer — e.g. OpenAI Codex CLI and OpenCode load this hub directly every session, so no pointer file or session hook is needed to inject it. Claude Code reads it natively too, but only when no `CLAUDE.md` exists in or above the repo — which is why `CLAUDE.md` imports the hub instead of describing it.

> **Not using gyroscope?** These docs are plain Markdown — you never need the tool installed to work in this repo or contribute. gyroscope only maintains their *structure*; hand-edits reconcile on the next `gyroscope check`. Details in `CONTRIBUTING.md`.

## Personas

If `gyroscope.json` `spokes.personas` is `unknown`, then before starting other work, ask the user whether to wire agent personas for this repo (run `/gyroscope`) or skip for now. When the state is `on`, `skipped`, or `off`, do nothing about this.
## AI attribution

Do NOT add AI-authorship credit to commits, pull requests, or merge requests — no `Co-Authored-By` agent trailer, no "Generated with …" footer, no agent sign-off line. This is a repo policy (`gyroscope.json` `enforce.aiAttribution: false`). It does not affect the developer's own DCO `Signed-off-by`.

## Architecture decisions

Record a significant architectural decision as an ADR in `docs/adr/` using `docs/adr/TEMPLATE.md`, and reference it from the code or docs it shapes. Write one only when the decision is hard to reverse, would surprise a future reader without context, and is the result of a real trade-off — skip it otherwise.
<!-- /gyroscope -->

## Work state

Not tracked in git: open work for outside contributors is GitHub issues.

- **Where work stands — in flight / next (resume here)** → `.local/todo.md` (gitignored, open work only; may not exist).
- **Completed work / history** → `.local/done.md` (gitignored archive; not injected — move a task's line here from `.local/todo.md` when it's done).
