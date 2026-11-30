// GhidEntry: mark entry points in a freshly imported raw blob, so the
// analysis that follows has code to start from. Run by `ghid import -e` as a
// preScript, before auto-analysis. Addresses come from GHID_ARGS
// (unit-separator joined, hex with or without 0x).
//@category ghid

import ghidra.app.script.GhidraScript;
import ghidra.program.model.address.Address;
import ghidra.program.model.symbol.SourceType;

public class GhidEntry extends GhidraScript {
    @Override
    public void run() throws Exception {
        String raw = System.getenv("GHID_ARGS");
        if (raw == null || raw.isEmpty()) {
            return;
        }
        for (String t : raw.split("\u001f")) {
            String h = t.startsWith("0x") ? t.substring(2) : t;
            Address a = toAddr(Long.parseUnsignedLong(h, 16));
            disassemble(a);
            if (getFunctionAt(a) == null) {
                createFunction(a, null);
            }
            currentProgram.getSymbolTable().addExternalEntryPoint(a);
            createLabel(a, "entry_" + h, true, SourceType.USER_DEFINED);
        }
    }
}
