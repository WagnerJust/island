// tool-timer: log how long each tool call takes, without its content.
//
// Why: an unattended run's hour splits into model time and tool time, and the
// model's server shows only the first; a long gap there is a tool call. Under
// vm isolation the host can't see the session's processes either. This logs,
// per tool call, the end time, tool name and duration, and for bash three yes/no
// flags: did it start something in the background, did it sleep, did it involve
// Ghidra or Java. Nothing else from the command or its output.
//
// Only in a directory that has a PROGRESS.md, like progress-nudge: lines in
// .tool-timer.log there, "<time> <tool> start" when a call begins and
// "<time> <tool> <secs>s ..." when it ends, so a call cut off by the end of a
// run still shows.
import { appendFileSync, existsSync } from "node:fs";
import { join } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export default function (pi: ExtensionAPI) {
	const started = new Map<string, { at: number; flags: string }>();

	const log = (cwd: string, line: string) => {
		if (!existsSync(join(cwd, "PROGRESS.md"))) return;
		try {
			appendFileSync(join(cwd, ".tool-timer.log"), line);
		} catch {
			// logging is best effort
		}
	};

	pi.on("tool_execution_start", async (event, ctx) => {
		let flags = "";
		if (event.toolName === "bash" && typeof event.args?.command === "string") {
			const c: string = event.args.command;
			const bg = /(^|[^&>])&(?![&>\d])|\bnohup\b|\bsetsid\b|\bdisown\b/.test(c);
			const sleep = /\bsleep\s+\d/.test(c);
			const ghidra = /\bghid\b|ghidra|analyzeHeadless|\bjava\b/i.test(c);
			flags = ` bg=${bg ? 1 : 0} sleep=${sleep ? 1 : 0} ghidra=${ghidra ? 1 : 0}`;
		}
		started.set(event.toolCallId, { at: Date.now(), flags });
		log(ctx.cwd, `${new Date().toISOString()} ${event.toolName} start${flags}\n`);
	});

	pi.on("tool_execution_end", async (event, ctx) => {
		const s = started.get(event.toolCallId);
		started.delete(event.toolCallId);
		if (!s) return;
		const secs = ((Date.now() - s.at) / 1000).toFixed(1);
		log(ctx.cwd, `${new Date().toISOString()} ${event.toolName} ${secs}s err=${event.isError ? 1 : 0}${s.flags}\n`);
	});
}
