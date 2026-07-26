package activity

import (
	"bufio"
	"strconv"
	"strings"
)

// netDevCounters holds the raw receive/transmit byte counters for one interface, as read from
// /proc/net/dev.
type netDevCounters struct {
	RxBytes uint64
	TxBytes uint64
}

// parseNetDev parses the full contents of /proc/net/dev, returning per-interface counters keyed
// by interface name. The two header lines are skipped; "lo" is excluded.
func parseNetDev(data []byte) map[string]netDevCounters {
	out := map[string]netDevCounters{}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		if lineNo <= 2 {
			continue // header lines
		}
		line := scanner.Text()
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		iface := strings.TrimSpace(line[:idx])
		if iface == "" || iface == "lo" {
			continue
		}
		fields := strings.Fields(line[idx+1:])
		if len(fields) < 9 {
			continue
		}
		rx, err1 := strconv.ParseUint(fields[0], 10, 64)
		tx, err2 := strconv.ParseUint(fields[8], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[iface] = netDevCounters{RxBytes: rx, TxBytes: tx}
	}
	return out
}

// netDevRates computes aggregate tx/rx bytes-per-second across all interfaces present in both
// cur and prev, over dt seconds. An interface whose counters went backwards (32-bit wrap, or the
// interface was reset) is skipped for this tick rather than producing a negative rate.
func netDevRates(prev, cur map[string]netDevCounters, dt float64) (txBps, rxBps float64) {
	if dt <= 0 {
		return 0, 0
	}
	var txBytes, rxBytes uint64
	for iface, c := range cur {
		p, ok := prev[iface]
		if !ok {
			continue
		}
		if c.TxBytes >= p.TxBytes {
			txBytes += c.TxBytes - p.TxBytes
		}
		if c.RxBytes >= p.RxBytes {
			rxBytes += c.RxBytes - p.RxBytes
		}
	}
	return float64(txBytes) / dt, float64(rxBytes) / dt
}

// procStatCPU holds the fields of /proc/<pid>/stat needed for CPU accounting and comm matching.
type procStatCPU struct {
	Comm      string
	Utime     uint64
	Stime     uint64
	StartTime uint64
}

// parseProcStat parses one /proc/<pid>/stat line. comm can contain spaces and parentheses, so it
// is extracted by the outermost paren pair rather than by naive field-splitting.
func parseProcStat(line string) (procStatCPU, bool) {
	openIdx := strings.IndexByte(line, '(')
	closeIdx := strings.LastIndexByte(line, ')')
	if openIdx < 0 || closeIdx < 0 || closeIdx < openIdx {
		return procStatCPU{}, false
	}
	comm := line[openIdx+1 : closeIdx]
	if closeIdx+2 > len(line) {
		return procStatCPU{}, false
	}
	rest := strings.Fields(line[closeIdx+2:])
	// rest[0] is `state` (proc(5) field 3); utime/stime/starttime are proc(5) fields 14/15/22,
	// i.e. rest[11]/rest[12]/rest[19] once state is rest[0].
	if len(rest) < 20 {
		return procStatCPU{}, false
	}
	utime, err1 := strconv.ParseUint(rest[11], 10, 64)
	stime, err2 := strconv.ParseUint(rest[12], 10, 64)
	startTime, err3 := strconv.ParseUint(rest[19], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return procStatCPU{}, false
	}
	return procStatCPU{Comm: comm, Utime: utime, Stime: stime, StartTime: startTime}, true
}

// userHZ is the kernel's USER_HZ, fixed at 100 for /proc time accounting on every architecture
// this build targets (x86, x86_64, arm, arm64). There is no cgo-free way to read _SC_CLK_TCK.
const userHZ = 100

// procKey identifies a process across samples in a way that's robust to PID reuse: a recycled
// PID will have a different StartTime, so it simply won't match a stale prev entry.
type procKey struct {
	PID       int
	StartTime uint64
}

// cpuCoresRate computes the fraction of one CPU core consumed between two /proc/<pid>/stat
// samples of the same process.
func cpuCoresRate(prevUtime, prevStime, curUtime, curStime uint64, dt float64) float64 {
	if dt <= 0 || curUtime+curStime < prevUtime+prevStime {
		return 0
	}
	deltaTicks := (curUtime + curStime) - (prevUtime + prevStime)
	return float64(deltaTicks) / userHZ / dt
}

// parseProcIORchar extracts the "rchar" field from /proc/<pid>/io. rchar counts bytes read via
// any read syscall (including over NFS/SMB); unlike read_bytes, which only counts block-device
// I/O and reads ~0 for network filesystems.
func parseProcIORchar(data []byte) (uint64, bool) {
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "rchar:") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(line, "rchar:"))
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// rcharRate computes bytes/sec read between two rchar samples, guarding against counter
// wrap/reset by returning 0 rather than going negative.
func rcharRate(prev, cur uint64, dt float64) float64 {
	if dt <= 0 || cur < prev {
		return 0
	}
	return float64(cur-prev) / dt
}

// matchesResticComm reports whether a /proc/<pid>/stat comm field identifies a restic process.
// The kernel truncates comm to 15 characters, so an exact match against the truncated basename
// of resticPath is attempted first, falling back to a "restic" prefix match for unusual paths
// (e.g. BACKREST_RESTIC_COMMAND pointing somewhere else entirely).
func matchesResticComm(comm, resticPath string) bool {
	base := resticPath
	if idx := strings.LastIndexByte(resticPath, '/'); idx >= 0 {
		base = resticPath[idx+1:]
	}
	if base == "" {
		base = "restic"
	}
	truncated := base
	if len(truncated) > 15 {
		truncated = truncated[:15]
	}
	if comm == truncated {
		return true
	}
	return strings.HasPrefix(comm, "restic")
}
