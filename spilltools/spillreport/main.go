// Spillreport joins compiler-emitted spill maps (GOSPILLDIR; see
// $GOROOT/src/cmd/internal/obj/spillmap.go) with symbol addresses and
// dynamic execution counts, and reports static and dynamic spill
// statistics.
//
// Typical pipeline:
//
//	go tool nm compile > nm.txt
//	spillreport -map mapdir -nm nm.txt -emitpcs > pcs.txt   # feed to counter
//	... run workload under the spill counter, producing counts.* files ...
//	spillreport -map mapdir -nm nm.txt -counts 'countdir/counts.*'
//
// Count files contain "0x<pc> <count>" lines; counts for the same PC
// across files are summed.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type site struct {
	fn      string
	abi     string
	off     int64
	kind    string // "store" or "load"
	reason  string // "call", "pressure", "shuffle", "arg", "def", "unknown"
	width   int64
	op      string
	slotOff int64
	pos     string
	addr    uint64 // absolute PC; 0 if unresolved
	count   uint64
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("spillreport: ")
	mapDir := flag.String("map", "", "directory of .spill map files (required)")
	nmFile := flag.String("nm", "", "output of 'go tool nm' on the target binary")
	countsGlob := flag.String("counts", "", "glob of count files (\"0xPC count\" lines)")
	emitPCs := flag.Bool("emitpcs", false, "print absolute spill PCs, one per line, and exit")
	top := flag.Int("top", 40, "number of entries in top-N tables")
	flag.Parse()
	if *mapDir == "" {
		flag.Usage()
		os.Exit(2)
	}

	sites := readMaps(*mapDir)
	if *nmFile != "" {
		resolve(sites, *nmFile)
	}

	if *emitPCs {
		if *nmFile == "" {
			log.Fatal("-emitpcs requires -nm")
		}
		for _, s := range sites {
			if s.addr != 0 {
				fmt.Printf("0x%x\n", s.addr)
			}
		}
		return
	}

	staticReport(sites, *top)

	if *countsGlob != "" {
		if *nmFile == "" {
			log.Fatal("-counts requires -nm")
		}
		counts := readCounts(*countsGlob)
		dynamicReport(sites, counts, *top)
	}
}

// readMaps reads and dedups all .spill files in dir.
// Duplicates arise from DUPOK symbols (e.g. generic instantiations)
// compiled into multiple packages.
func readMaps(dir string) []*site {
	files, err := filepath.Glob(filepath.Join(dir, "*.spill"))
	if err != nil || len(files) == 0 {
		log.Fatalf("no .spill files in %s (%v)", dir, err)
	}
	seen := make(map[string]bool)
	var sites []*site
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Split(line, "\t")
			if len(fields) != 9 {
				log.Fatalf("%s: malformed line %q", f, line)
			}
			s := &site{fn: fields[0], abi: fields[1], kind: fields[3], reason: fields[4], op: fields[6], pos: fields[8]}
			s.off = atoi(fields[2])
			s.width = atoi(fields[5])
			s.slotOff = atoi(fields[7])
			key := s.fn + "\x00" + fields[1] + "\x00" + fields[2]
			if seen[key] {
				continue
			}
			seen[key] = true
			sites = append(sites, s)
		}
	}
	sort.Slice(sites, func(i, j int) bool {
		if sites[i].fn != sites[j].fn {
			return sites[i].fn < sites[j].fn
		}
		return sites[i].off < sites[j].off
	})
	fmt.Printf("%d spill sites in %d map files\n", len(sites), len(files))
	return sites
}

func atoi(s string) int64 {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		log.Fatalf("bad integer %q", s)
	}
	return v
}

// resolve fills in absolute addresses from go tool nm output.
func resolve(sites []*site, nmFile string) {
	f, err := os.Open(nmFile)
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	addrs := make(map[string]uint64)
	dups := make(map[string]bool)
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 1<<20), 1<<20)
	for scan.Scan() {
		// addr type name; name may contain spaces (generic shapes).
		fields := strings.SplitN(strings.TrimSpace(scan.Text()), " ", 3)
		if len(fields) != 3 {
			continue
		}
		typ := fields[1]
		if typ != "T" && typ != "t" {
			continue
		}
		addr, err := strconv.ParseUint(fields[0], 16, 64)
		if err != nil {
			continue
		}
		name := fields[2]
		if _, ok := addrs[name]; ok {
			dups[name] = true
		}
		addrs[name] = addr
	}
	if err := scan.Err(); err != nil {
		log.Fatal(err)
	}
	resolved, dupSkipped := 0, 0
	for _, s := range sites {
		// The linker mangles non-default-ABI symbols with an .abi0
		// suffix; a map entry's plain name may denote a different
		// (e.g. assembly) function than the wrapper the entry
		// describes, so abi=0 entries must only match .abi0 symbols.
		name := s.fn
		if s.abi == "0" {
			name += ".abi0"
		}
		if dups[name] {
			dupSkipped++
			continue
		}
		if a, ok := addrs[name]; ok {
			s.addr = a + uint64(s.off)
			resolved++
		}
	}
	fmt.Printf("resolved %d/%d sites (%d skipped: duplicate symbol names)\n",
		resolved, len(sites), dupSkipped)
}

func readCounts(glob string) map[uint64]uint64 {
	files, err := filepath.Glob(glob)
	if err != nil || len(files) == 0 {
		log.Fatalf("no count files match %s (%v)", glob, err)
	}
	counts := make(map[uint64]uint64)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			log.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if line == "" {
				continue
			}
			var pc, n uint64
			if _, err := fmt.Sscanf(line, "0x%x %d", &pc, &n); err != nil {
				log.Fatalf("%s: malformed line %q", f, line)
			}
			counts[pc] += n
		}
	}
	fmt.Printf("counts from %d files, %d distinct PCs\n", len(files), len(counts))
	return counts
}

type fnAgg struct {
	fn     string
	sites  int
	stores int
	loads  int
	count  uint64
}

func aggregate(sites []*site) map[string]*fnAgg {
	m := make(map[string]*fnAgg)
	for _, s := range sites {
		a := m[s.fn]
		if a == nil {
			a = &fnAgg{fn: s.fn}
			m[s.fn] = a
		}
		a.sites++
		if s.kind == "store" {
			a.stores++
		} else {
			a.loads++
		}
		a.count += s.count
	}
	return m
}

func staticReport(sites []*site, top int) {
	m := aggregate(sites)
	fns := make([]*fnAgg, 0, len(m))
	for _, a := range m {
		fns = append(fns, a)
	}
	sort.Slice(fns, func(i, j int) bool { return fns[i].sites > fns[j].sites })
	fmt.Printf("\n=== static: top %d functions by spill-site count ===\n", top)
	fmt.Printf("%8s %8s %8s  %s\n", "sites", "stores", "loads", "function")
	for i, a := range fns {
		if i >= top {
			break
		}
		fmt.Printf("%8d %8d %8d  %s\n", a.sites, a.stores, a.loads, a.fn)
	}
}

func dynamicReport(sites []*site, counts map[uint64]uint64, top int) {
	matchedPCs := make(map[uint64]bool)
	var totStore, totLoad uint64
	for _, s := range sites {
		if s.addr == 0 {
			continue
		}
		s.count = counts[s.addr]
		matchedPCs[s.addr] = true
		if s.kind == "store" {
			totStore += s.count
		} else {
			totLoad += s.count
		}
	}
	var unmatched, unmatchedTotal uint64
	for pc, n := range counts {
		if !matchedPCs[pc] {
			unmatched++
			unmatchedTotal += n
		}
	}
	fmt.Printf("\n=== dynamic totals ===\n")
	fmt.Printf("spill stores executed: %d\n", totStore)
	fmt.Printf("spill loads executed:  %d\n", totLoad)
	if unmatched > 0 {
		fmt.Printf("WARNING: %d counted PCs (total %d) not in spill map\n", unmatched, unmatchedTotal)
	}

	byReason := make(map[string]uint64)
	reasonSites := make(map[string]int)
	for _, s := range sites {
		key := s.kind + "/" + s.reason
		byReason[key] += s.count
		reasonSites[key]++
	}
	keys := make([]string, 0, len(byReason))
	for k := range byReason {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return byReason[keys[i]] > byReason[keys[j]] })
	fmt.Printf("\n=== dynamic: executed spills by kind/reason ===\n")
	fmt.Printf("%14s %8s  %s\n", "execs", "sites", "kind/reason")
	for _, k := range keys {
		fmt.Printf("%14d %8d  %s\n", byReason[k], reasonSites[k], k)
	}

	byCount := make([]*site, len(sites))
	copy(byCount, sites)
	sort.Slice(byCount, func(i, j int) bool { return byCount[i].count > byCount[j].count })
	fmt.Printf("\n=== dynamic: top %d spill sites by execution count ===\n", top)
	fmt.Printf("%14s %6s %9s %6s %6s  %s\n", "execs", "kind", "reason", "width", "off", "function  pos")
	for i, s := range byCount {
		if i >= top || s.count == 0 {
			break
		}
		fmt.Printf("%14d %6s %9s %6d %6d  %s  %s\n", s.count, s.kind, s.reason, s.width, s.off, s.fn, s.pos)
	}

	m := aggregate(sites)
	fns := make([]*fnAgg, 0, len(m))
	for _, a := range m {
		fns = append(fns, a)
	}
	sort.Slice(fns, func(i, j int) bool { return fns[i].count > fns[j].count })
	fmt.Printf("\n=== dynamic: top %d functions by executed spills ===\n", top)
	fmt.Printf("%14s %8s  %s\n", "execs", "sites", "function")
	for i, a := range fns {
		if i >= top || a.count == 0 {
			break
		}
		fmt.Printf("%14d %8d  %s\n", a.count, a.sites, a.fn)
	}

	slotImbalance(sites, top)
}

// slotImbalance reports spill slots whose stores execute far more often
// than their loads: stores of values that are rarely reloaded, i.e.
// candidates for better spill placement.
func slotImbalance(sites []*site, top int) {
	type slotAgg struct {
		fn      string
		slotOff int64
		stores  uint64
		loads   uint64
	}
	m := make(map[string]*slotAgg)
	for _, s := range sites {
		key := s.fn + "\x00" + strconv.FormatInt(s.slotOff, 10)
		a := m[key]
		if a == nil {
			a = &slotAgg{fn: s.fn, slotOff: s.slotOff}
			m[key] = a
		}
		if s.kind == "store" {
			a.stores += s.count
		} else {
			a.loads += s.count
		}
	}
	slots := make([]*slotAgg, 0, len(m))
	for _, a := range m {
		if a.stores > 2*a.loads {
			slots = append(slots, a)
		}
	}
	sort.Slice(slots, func(i, j int) bool {
		return slots[i].stores-2*slots[i].loads > slots[j].stores-2*slots[j].loads
	})
	fmt.Printf("\n=== dynamic: top %d slots with stores >> loads (wasted spill stores) ===\n", top)
	fmt.Printf("%14s %14s %8s  %s\n", "stores", "loads", "slotoff", "function")
	for i, a := range slots {
		if i >= top {
			break
		}
		fmt.Printf("%14d %14d %8d  %s\n", a.stores, a.loads, a.slotOff, a.fn)
	}
}
