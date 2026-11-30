// GhidQuery: one read-only query against a program already analyzed into a
// ghid project. Run by `ghid` through analyzeHeadless -process -noanalysis
// -readOnly. Arguments come from GHID_ARGS (unit-separator joined), not the
// command line, because analyzeHeadless ends script arguments at the first
// token that starts with "-". Output goes to the file named by GHID_OUT, so
// analyzeHeadless's own log stays out of the agent's way.
//@category ghid

import ghidra.app.decompiler.DecompInterface;
import ghidra.app.decompiler.DecompileResults;
import ghidra.app.script.GhidraScript;
import ghidra.program.model.address.Address;
import ghidra.program.model.address.AddressIterator;
import ghidra.program.model.listing.Data;
import ghidra.program.model.listing.DataIterator;
import ghidra.program.model.listing.Function;
import ghidra.program.model.listing.FunctionIterator;
import ghidra.program.model.listing.Instruction;
import ghidra.program.model.listing.InstructionIterator;
import ghidra.program.model.mem.MemoryBlock;
import ghidra.program.model.symbol.Reference;
import ghidra.program.model.symbol.ReferenceIterator;
import ghidra.program.model.symbol.Symbol;
import ghidra.program.model.symbol.SymbolIterator;

import java.io.FileWriter;
import java.io.PrintWriter;
import java.util.ArrayList;
import java.util.List;
import java.util.Set;
import java.util.TreeSet;
import java.util.regex.Pattern;

public class GhidQuery extends GhidraScript {

    private PrintWriter out;
    private int limit = 200;
    private int printed = 0;
    private int matched = 0;

    @Override
    public void run() throws Exception {
        String raw = System.getenv("GHID_ARGS");
        String[] a = (raw == null || raw.isEmpty()) ? new String[0] : raw.split("\u001f", -1);
        String outPath = System.getenv("GHID_OUT");
        out = outPath == null ? new PrintWriter(System.out, true) : new PrintWriter(new FileWriter(outPath));
        String lim = System.getenv("GHID_LIMIT");
        if (lim != null && !lim.isEmpty()) {
            limit = Integer.parseInt(lim);
        }
        try {
            if (a.length == 0) {
                fail("no query");
            }
            String cmd = a[0];
            String arg = a.length > 1 ? a[1] : "";
            switch (cmd) {
                case "info": info(); break;
                case "funcs": funcs(arg); break;
                case "strings": strings(arg); break;
                case "decompile": decompile(arg); break;
                case "disasm": disasm(arg); break;
                case "xrefs": xrefs(arg); break;
                case "calls": calls(arg); break;
                case "imports": imports(arg); break;
                case "exports": exports(arg); break;
                default: fail("unknown query: " + cmd);
            }
            if (matched == 0 && (cmd.equals("funcs") || cmd.equals("strings")
                    || cmd.equals("imports") || cmd.equals("exports"))) {
                out.println("(none)" + (cmd.equals("funcs")
                    ? " — a raw blob may need entry points: ghid import FILE -l LANG -b BASE -e ADDR" : ""));
            }
            if (matched > printed) {
                out.println("... " + (matched - printed) + " more not shown (limit " + limit
                    + "; narrow the pattern or pass -n N)");
            }
        } finally {
            out.flush();
            out.close();
        }
    }

    private void fail(String msg) {
        out.println("ghid: " + msg);
        out.flush();
        throw new IllegalArgumentException(msg);
    }

    /** Print one result line, counting what the limit hides. */
    private void row(String s) {
        matched++;
        if (printed < limit) {
            out.println(s);
            printed++;
        }
    }

    private Pattern pattern(String p) {
        return p.isEmpty() ? null : Pattern.compile(p, Pattern.CASE_INSENSITIVE);
    }

    /**
     * A function by name, else by address: names are tried first because
     * "add" and "dead" are also hex. A leading 0x always means an address.
     */
    private Function function(String t) {
        if (t.isEmpty()) {
            fail("which function? (a name or an address)");
        }
        Function f = findFunction(t);
        if (f == null) {
            fail(lookupError);
        }
        return f;
    }

    private String lookupError = "";

    /** The function, or null with lookupError set; writes nothing. */
    private Function findFunction(String t) {
        if (!t.startsWith("0x")) {
            List<Function> fs = getGlobalFunctions(t);
            if (fs.size() == 1) {
                return fs.get(0);
            }
            if (fs.size() > 1) {
                StringBuilder sb = new StringBuilder("ambiguous name " + t + ":");
                for (Function f : fs) {
                    sb.append(" ").append(f.getEntryPoint());
                }
                lookupError = sb.toString();
                return null;
            }
            for (Symbol s : symbols(t)) {
                Function f = getFunctionAt(s.getAddress());
                if (f != null) {
                    return f;
                }
            }
        }
        Address addr = addrOf(t);
        if (addr == null) {
            lookupError = "no function, symbol or address " + t;
            return null;
        }
        Function f = getFunctionContaining(addr);
        if (f == null) {
            lookupError = "no function at or containing " + addr + " (try: ghid disasm, or ghid xrefs on the address)";
        }
        return f;
    }

    private List<Symbol> symbols(String name) {
        List<Symbol> l = new ArrayList<>();
        SymbolIterator it = currentProgram.getSymbolTable().getSymbols(name);
        while (it.hasNext()) {
            l.add(it.next());
        }
        return l;
    }

    /** An address: 0x-hex or bare hex, else the address of a unique symbol. */
    private Address address(String t) {
        Address a = addrOf(t);
        if (a == null) {
            fail(lookupError);
        }
        return a;
    }

    private Address addrOf(String t) {
        String h = t.startsWith("0x") ? t.substring(2) : t;
        if (h.matches("[0-9a-fA-F]{1,16}")) {
            Address addr = toAddr(Long.parseUnsignedLong(h, 16));
            if (addr != null) {
                return addr;
            }
        }
        List<Symbol> s = symbols(t);
        if (s.size() == 1) {
            return s.get(0).getAddress();
        }
        lookupError = s.isEmpty() ? "no symbol or address " + t : "ambiguous symbol " + t;
        return null;
    }

    /** In a block loaded into memory, not ELF bookkeeping like .strtab. */
    private boolean loaded(Address a) {
        MemoryBlock b = currentProgram.getMemory().getBlock(a);
        return b != null && b.isLoaded();
    }

    private String fname(Address a) {
        Function f = getFunctionContaining(a);
        return f == null ? "-" : f.getName();
    }

    private void info() {
        var p = currentProgram;
        out.println("name      " + p.getName());
        out.println("format    " + p.getExecutableFormat());
        out.println("language  " + p.getLanguageID() + " (" + p.getCompilerSpec().getCompilerSpecID() + ")");
        out.println("base      " + p.getImageBase());
        out.println("functions " + p.getFunctionManager().getFunctionCount()
            + " (" + countExternal() + " external)");
        AddressIterator ep = p.getSymbolTable().getExternalEntryPointIterator();
        List<String> eps = new ArrayList<>();
        while (ep.hasNext() && eps.size() < 10) {
            Address a = ep.next();
            eps.add(a + " " + fname(a));
        }
        out.println("entries   " + (eps.isEmpty() ? "-" : String.join(", ", eps)));
        out.println("memory blocks (start end perms init name):");
        for (MemoryBlock b : p.getMemory().getBlocks()) {
            if (!b.isLoaded()) {
                continue;
            }
            String perms = (b.isRead() ? "r" : "-") + (b.isWrite() ? "w" : "-") + (b.isExecute() ? "x" : "-");
            row("  " + b.getStart() + " " + b.getEnd() + " " + perms + " "
                + (b.isInitialized() ? "init" : "uninit") + " " + b.getName());
        }
    }

    private int countExternal() {
        int n = 0;
        FunctionIterator it = currentProgram.getFunctionManager().getExternalFunctions();
        while (it.hasNext()) {
            it.next();
            n++;
        }
        return n;
    }

    private void funcs(String p) {
        Pattern re = pattern(p);
        FunctionIterator it = currentProgram.getFunctionManager().getFunctions(true);
        while (it.hasNext() && !monitor.isCancelled()) {
            Function f = it.next();
            if (re != null && !re.matcher(f.getName()).find()) {
                continue;
            }
            row(f.getEntryPoint() + "  " + f.getBody().getNumAddresses() + "  " + f.getName()
                + (f.isThunk() ? "  (thunk)" : ""));
        }
    }

    private void strings(String p) {
        Pattern re = pattern(p);
        DataIterator it = currentProgram.getListing().getDefinedData(true);
        while (it.hasNext() && !monitor.isCancelled()) {
            Data d = it.next();
            Object v = d.getValue();
            if (!(v instanceof String)) {
                continue;
            }
            String s = (String) v;
            if (!loaded(d.getAddress())) {
                continue;
            }
            if (re != null && !re.matcher(s).find()) {
                continue;
            }
            String shown = s.length() > 160 ? s.substring(0, 160) + "…(" + s.length() + " chars)" : s;
            row(d.getAddress() + "  " + shown.replace("\n", "\\n").replace("\r", "\\r"));
        }
    }

    private void decompile(String t) {
        Function f = function(t);
        DecompInterface di = new DecompInterface();
        try {
            if (!di.openProgram(currentProgram)) {
                fail("decompiler did not start: " + di.getLastMessage());
            }
            DecompileResults r = di.decompileFunction(f, 120, monitor);
            if (!r.decompileCompleted()) {
                fail("decompile of " + f.getName() + " failed: " + r.getErrorMessage());
            }
            out.println("// " + f.getName() + " @ " + f.getEntryPoint());
            String[] lines = r.getDecompiledFunction().getC().split("\n");
            int max = Math.max(limit, 1) * 2;
            for (int i = 0; i < lines.length && i < max; i++) {
                out.println(lines[i]);
            }
            if (lines.length > max) {
                out.println("... " + (lines.length - max) + " more lines (pass -n " + (lines.length / 2 + 1) + ")");
            }
        } finally {
            di.dispose();
        }
    }

    private void disasm(String t) {
        if (t.isEmpty()) {
            fail("disassemble what? (a function or an address)");
        }
        Function f = findFunction(t);
        InstructionIterator it = f != null
            ? currentProgram.getListing().getInstructions(f.getBody(), true)
            : currentProgram.getListing().getInstructions(address(t), true);
        if (f != null) {
            out.println("; " + f.getName() + " @ " + f.getEntryPoint());
        }
        while (it.hasNext()) {
            Instruction ins = it.next();
            if (f == null && printed >= limit) {
                break;
            }
            row(ins.getAddress() + "  " + ins);
        }
    }

    /**
     * References to a function or an address. For a function, calls usually
     * land on a stub (a PLT thunk) rather than on the function itself, and an
     * imported function's own address is external, so the references to every
     * thunk of it are counted too: `xrefs FILE system` finds the callers.
     */
    private void xrefs(String t) {
        Set<Address> targets = new java.util.LinkedHashSet<>();
        String label;
        Function f = t.startsWith("0x") ? null : findFunction(t);
        if (f != null) {
            Function real = f.isThunk() ? f.getThunkedFunction(true) : f;
            label = real.getName();
            targets.add(f.getEntryPoint());
            targets.add(real.getEntryPoint());
            Address[] thunks = real.getFunctionThunkAddresses(true);
            if (thunks != null) {
                targets.addAll(java.util.Arrays.asList(thunks));
            }
        } else {
            Address a = address(t);
            targets.add(a);
            label = a.toString();
        }
        out.println("references to " + label + " (from  type  in-function):");
        Set<String> seen = new TreeSet<>();
        for (Address target : targets) {
            ReferenceIterator it = currentProgram.getReferenceManager().getReferencesTo(target);
            while (it.hasNext() && !monitor.isCancelled()) {
                Reference r = it.next();
                Function from = getFunctionContaining(r.getFromAddress());
                // A thunk's own jump to its target is plumbing, not a use.
                if (from != null && from.isThunk() && targets.contains(from.getEntryPoint())) {
                    continue;
                }
                seen.add("  " + r.getFromAddress() + "  " + r.getReferenceType() + "  "
                    + (from == null ? "-" : from.getName()));
            }
        }
        for (String s : seen) {
            row(s);
        }
        if (matched == 0) {
            out.println("  (none)");
        }
    }

    private void calls(String t) {
        Function f = function(t);
        out.println(f.getName() + " @ " + f.getEntryPoint() + "  " + f.getSignature().getPrototypeString());
        Set<String> callers = new TreeSet<>();
        for (Function c : f.getCallingFunctions(monitor)) {
            callers.add(c.getEntryPoint() + " " + c.getName());
        }
        Set<String> callees = new TreeSet<>();
        for (Function c : f.getCalledFunctions(monitor)) {
            callees.add(c.getEntryPoint() + " " + c.getName() + (c.isExternal() ? " (external)" : ""));
        }
        out.println("called by (" + callers.size() + "):");
        for (String s : callers) {
            row("  " + s);
        }
        out.println("calls (" + callees.size() + "):");
        for (String s : callees) {
            row("  " + s);
        }
    }

    private void imports(String p) {
        Pattern re = pattern(p);
        SymbolIterator it = currentProgram.getSymbolTable().getExternalSymbols();
        while (it.hasNext()) {
            Symbol s = it.next();
            if (re != null && !re.matcher(s.getName()).find()) {
                continue;
            }
            row(s.getParentNamespace().getName() + "::" + s.getName());
        }
    }

    private void exports(String p) {
        Pattern re = pattern(p);
        AddressIterator it = currentProgram.getSymbolTable().getExternalEntryPointIterator();
        while (it.hasNext()) {
            Address a = it.next();
            Symbol s = currentProgram.getSymbolTable().getPrimarySymbol(a);
            String name = s == null ? "-" : s.getName();
            if (re != null && !re.matcher(name).find()) {
                continue;
            }
            row(a + "  " + name);
        }
    }
}
