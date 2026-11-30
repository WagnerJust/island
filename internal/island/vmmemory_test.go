package island

import (
	"strconv"
	"strings"
	"testing"
)

func TestParseMemory(t *testing.T) {
	for spec, want := range map[string]int64{
		"1073741824": 1 << 30,
		"512b":       512,
		"8g":         8 << 30,
		"8G":         8 << 30,
		"8gb":        8 << 30,
		"8GiB":       8 << 30,
		"8gi":        8 << 30,
		"8 g":        8 << 30,
		"1536m":      1536 << 20,
		"1.5g":       1536 << 20,
		"0.5t":       512 << 30,
		"4096k":      4 << 20,
		"1p":         1 << 50,
	} {
		got, err := parseMemory(spec)
		if err != nil || got != want {
			t.Errorf("parseMemory(%q) = %d, %v; want %d", spec, got, err, want)
		}
	}
	for _, spec := range []string{"", "g", "8x", "8 gigs", "-1g", ".5g", "5.g", "1.2.3g", "8bi", "8  g", "8g ", "99999999p"} {
		if got, err := parseMemory(spec); err == nil {
			t.Errorf("parseMemory(%q) = %d, want an error", spec, got)
		}
	}
}

func TestKrunMemory(t *testing.T) {
	for _, c := range []struct {
		spec       string
		ram, limit int64
	}{
		{"8g", 8192, 8192 + 512},
		{"4g", 4096, 4096 + 512},
		{"256m", 256, 256 + 512},
		// Proportional above 8 GiB: 1/16 of the RAM.
		{"16g", 16384, 16384 + 1024},
		{"64g", 65536, 65536 + 4096},
		// Rounds down to whole MiB, as crun does.
		{"1000000k", 976, 976 + 512},
	} {
		ram, limit, err := krunMemory(c.spec)
		if err != nil || ram != c.ram || limit != c.limit {
			t.Errorf("krunMemory(%q) = %d, %d, %v; want %d, %d", c.spec, ram, limit, err, c.ram, c.limit)
		}
	}
	// crun ignores krun.ram_mib of 128 or less and sizes the guest to the
	// limit: the very thing the annotation is there to stop.
	for _, spec := range []string{"128m", "64m", "134217728"} {
		if _, _, err := krunMemory(spec); err == nil || !strings.Contains(err.Error(), "over 128 MiB") {
			t.Errorf("krunMemory(%q): %v", spec, err)
		}
	}
	if _, _, err := krunMemory("8 gigs"); err == nil || !strings.Contains(err.Error(), `island.json's "memory"`) {
		t.Errorf("an unparseable memory should name the key: %v", err)
	}
}

func TestMemoryArgs(t *testing.T) {
	args := func(iso, mem string) string {
		t.Helper()
		s := &Island{Config: Config{Isolation: iso, Memory: mem}}
		a, err := s.memoryArgs()
		if err != nil {
			t.Fatalf("%s %q: %v", iso, mem, err)
		}
		return strings.Join(a, " ")
	}
	if got := args("vm", "8g"); got != "--memory 8704m --annotation krun.ram_mib=8192" {
		t.Errorf("vm 8g: %s", got)
	}
	// Elsewhere memory is passed as written, for docker to read.
	if got := args("container", "8g"); got != "--memory 8g" {
		t.Errorf("container 8g: %s", got)
	}
	if got := args("container", "8 gigs"); got != "--memory 8 gigs" {
		t.Errorf("container passes even what it can't parse to docker: %s", got)
	}
	// No memory under vm: no limit and crun's default RAM, as before.
	if got := args("vm", ""); got != "" {
		t.Errorf("vm without memory: %q", got)
	}
	s := &Island{Config: Config{Isolation: "vm", Memory: "8 gigs"}}
	if _, err := s.memoryArgs(); err == nil {
		t.Error("vm with an unparseable memory should fail rather than leave crun to guess")
	}
}

func TestJudgeMemory(t *testing.T) {
	const ram, limit = 8192, 8704
	ok := func(memKiB int64) (bool, string) {
		return judgeMemory(ram, limit, limit*mib, "8192", memKiB)
	}
	// A real 8 GiB guest: MemTotal a little under its RAM.
	if good, why := ok(8148440); !good {
		t.Errorf("8 GiB guest: %s", why)
	}
	// Measured on a krun host: a 1 GiB and an 8 GiB guest.
	if good, why := judgeMemory(1024, 1536, 1536*mib, "1024", 1043264); !good {
		t.Errorf("measured 1 GiB guest: %s", why)
	}
	if good, why := ok(8154348); !good {
		t.Errorf("measured 8 GiB guest: %s", why)
	}
	for _, c := range []struct {
		memKiB int64
		want   string
	}{
		// crun before 1.27.1 ignored the annotation: the guest is the limit.
		{limit * 1024 * 63 / 64, "ignored krun.ram_mib"},
		// crun 1.27's default.
		{1004000, "1 GiB default"},
		{4 << 20, "well under"},
		{-1, "no MemTotal"},
	} {
		if good, why := ok(c.memKiB); good || !strings.Contains(why, c.want) {
			t.Errorf("MemTotal %d kB: %v %s", c.memKiB, good, why)
		}
	}
	if good, why := judgeMemory(ram, limit, ram*mib, "8192", 8148440); good || !strings.Contains(why, "container limit") {
		t.Errorf("a limit other than asked: %s", why)
	}
	if good, why := judgeMemory(ram, limit, limit*mib, "", 8148440); good || !strings.Contains(why, "API 1.43") {
		t.Errorf("an annotation docker didn't record: %s", why)
	}
	// The smallest memory allowed: a guest sized to its limit is still caught.
	if good, _ := judgeMemory(129, 641, 641*mib, "129", (641-641/32-16)*1024); good {
		t.Error("129m: a guest sized to the limit passed")
	}
	// The window separates a correct guest from one sized to the limit at
	// every size, the smallest allowed included.
	for _, spec := range []string{"256m", "1g", "2g", "8g", "16g", "64g"} {
		r, l, err := krunMemory(spec)
		if err != nil {
			t.Fatal(err)
		}
		// Boot losses above both measurements: RAM/32 + 16 MiB.
		lossy := func(ramMiB int64) int64 { return (ramMiB - ramMiB/32 - 16) * 1024 }
		if good, why := judgeMemory(r, l, l*mib, strconv.FormatInt(r, 10), lossy(r)); !good {
			t.Errorf("%s: a correct guest failed: %s", spec, why)
		}
		if good, _ := judgeMemory(r, l, l*mib, strconv.FormatInt(r, 10), lossy(l)); good {
			t.Errorf("%s: a guest sized to the limit passed", spec)
		}
	}
}

func TestMemTotalKiB(t *testing.T) {
	if got := memTotalKiB("MemTotal:        8148440 kB\nMemFree:         8000000 kB\n"); got != 8148440 {
		t.Error(got)
	}
	if got := memTotalKiB("MemFree: 1 kB\n"); got != -1 {
		t.Error(got)
	}
}
