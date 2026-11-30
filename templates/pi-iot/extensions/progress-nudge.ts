// progress-nudge: when PROGRESS.md falls behind, end the request with a reminder.
//
// Why: in unattended hour-long runs a local model never updated PROGRESS.md on
// its own, with the rule in AGENTS.md (in the system prompt every turn) and in
// the kickoff message. It could write the file, and did when asked directly. So
// the trigger is the file's age, not the model's judgment, and the reminder
// goes at the end of the request rather than at the start of a long context.
// It is not saved to the session, so it never reaches a compaction summary.
// With it, every stale stretch ended in a write within half a minute.
//
// Only in a directory that has a PROGRESS.md: an interactive session elsewhere
// is left alone. Each firing appends a line to .progress-nudge.log there, so a
// run can be checked without reading its session.
import { appendFileSync, statSync } from "node:fs";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

const STALE_MINUTES = 10;

export default function (pi: ExtensionAPI) {
	const started = Date.now();
	pi.on("context", async (event, ctx) => {
		let mtime: number;
		try {
			mtime = statSync(join(ctx.cwd, "PROGRESS.md")).mtimeMs;
		} catch {
			return; // no PROGRESS.md: not a run
		}
		const minutes = Math.floor((Date.now() - Math.max(mtime, started)) / 60000);
		if (minutes < STALE_MINUTES) return;
		try {
			appendFileSync(join(ctx.cwd, ".progress-nudge.log"), `${new Date().toISOString()} stale=${minutes}m\n`);
		} catch {
			// logging is best effort
		}
		return {
			messages: [
				...event.messages,
				{
					role: "user",
					content: [
						{
							type: "text",
							text: `[reminder] PROGRESS.md was last updated ${minutes} minutes ago. Before your next step, append what you have run and what it showed since then.`,
						},
					],
					timestamp: Date.now(),
				},
			],
		};
	});
}
