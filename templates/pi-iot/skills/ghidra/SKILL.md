---
name: ghidra
description: Reverse engineer a compiled binary (ELF, PE, Mach-O, or a raw firmware blob) with Ghidra through the `ghid` command — list functions, strings and imports, decompile one function to C, follow callers and cross-references. Use when a task needs to know what a binary does, find where a string or library call is used, check for dangerous calls (system, strcpy, sprintf), or explain a function, especially a program extracted from firmware.
---

# ghidra (`ghid`)

`ghid` runs Ghidra headless and answers one small question at a time. Ghidra
is at `/opt/ghidra`; `ghid -h` prints every command. Firmware tools sit
beside it: `moria` (identify and extract images), `mithril` (secrets, SBOM,
CVEs), `file` and `xxd`.

## The workflow

1. **Import once.** `ghid import FILE` analyzes the binary into a project in
   `scratch/ghidra/` under the working directory (`GHID_DIR` moves it). It
   is slow: seconds for a small program, minutes for a large one. Every later query reuses the analysis and takes
   about 10–20 seconds, so plan queries rather than probing blindly.
2. **Orient.** `ghid info FILE` (format, CPU, base, entry points, memory map),
   then `ghid imports FILE` and `ghid exports FILE`.
3. **Find the interesting code** by what it touches, not by reading
   everything:
   - `ghid strings FILE 'passw|admin|token|key|/bin/sh|http'` — then
     `ghid xrefs FILE 0xADDR` on a string's address to find the code using it.
   - `ghid imports FILE 'system|popen|exec|strcpy|sprintf|gets'` — then
     `ghid xrefs FILE system` to find every caller.
   - `ghid funcs FILE 'auth|login|cgi|handle'` when symbols survive.
4. **Read one function at a time.** `ghid decompile FILE FUNC` (a name like
   `main` or `FUN_00401a20`, or `0x401a20`). `ghid calls FILE FUNC` shows who
   calls it and what it calls; follow the chain one step at a time.
5. **Write down what you learn as you go**, in a notes file: address,
   function, what it does, and the evidence (the decompiled lines that show
   it). Decompiler output is Ghidra's reconstruction, not source: say
   "decompiles to", and check surprising claims against `ghid disasm`.

## Raw firmware blobs

A blob with no ELF/PE header needs its CPU and load address, and usually an
entry point to start analysis from:

```sh
ghid langs 'arm|mips|xtensa'                  # language IDs
ghid import fw.bin -l ARM:LE:32:v7 -b 0x8000000 -e 0x8000401
```

`-e ADDR[,ADDR]` marks where code starts (a reset vector, a bootloader's
jump target). Without it Ghidra may find no functions at all: `ghid funcs`
then says `(none)`. For x86 code that isn't Windows, add `-c gcc`.

Get the CPU from `moria` or `file`, from the vendor, or from strings; the
base address from a vector table, a bootloader header, or absolute pointers
in the data. If the decompiled code makes no sense, the language or base is
wrong: import again with different `-l`/`-b` (it overwrites).

For a firmware image, extract first (`moria`), then import the individual
programs that matter (`httpd`, CGI binaries, custom daemons), not the whole
image.

## Keep output small

- Every listing takes `-n N` (default 200 lines). Narrow with a regex before
  raising `-n`.
- Decompile single functions, never "all of them".
- Big results go to a file under `scratch/` (`ghid funcs FILE > scratch/funcs.txt`),
  then `grep` it.

## When it fails

- `import failed` on a blob: it needs `-l` and `-b`.
- `no function at or containing ...`: the address is data or unanalyzed
  code; try `ghid disasm FILE 0xADDR` or `ghid xrefs FILE 0xADDR`.
- `ambiguous name`: use the address it lists.
- Anything else: the last lines of `scratch/ghidra/query.out` or `import.out`.
