//go:build linux

package activity

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// linuxCollector reads /proc for network and restic process stats, computing rates against the
// previous call. FreeBSD is deliberately excluded (build tag is `linux`, not `!windows`): its
// procfs format is incompatible.
type linuxCollector struct {
	prevNet   map[string]netDevCounters
	prevNetAt time.Time

	prevProc   map[procKey]procStatCPU
	prevRchar  map[procKey]uint64
	prevProcAt time.Time
}

func newPlatformCollector() platformCollector {
	return &linuxCollector{
		prevNet:   map[string]netDevCounters{},
		prevProc:  map[procKey]procStatCPU{},
		prevRchar: map[procKey]uint64{},
	}
}

func (c *linuxCollector) collect(resticPath string, now time.Time) (netSample, procSample, bool) {
	return c.collectNet(now), c.collectProc(resticPath, now), true
}

func (c *linuxCollector) collectNet(now time.Time) netSample {
	data, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return netSample{}
	}
	cur := parseNetDev(data)

	var sample netSample
	if !c.prevNetAt.IsZero() {
		dt := now.Sub(c.prevNetAt).Seconds()
		sample.TxBps, sample.RxBps = netDevRates(c.prevNet, cur, dt)
	}
	c.prevNet = cur
	c.prevNetAt = now
	return sample
}

func (c *linuxCollector) collectProc(resticPath string, now time.Time) procSample {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return procSample{}
	}

	curProc := map[procKey]procStatCPU{}
	curRchar := map[procKey]uint64{}

	for _, ent := range entries {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil {
			continue // not a PID directory
		}

		statData, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "stat"))
		if err != nil {
			continue // process exited between readdir and read
		}
		stat, ok := parseProcStat(string(statData))
		if !ok || !matchesResticComm(stat.Comm, resticPath) {
			continue
		}

		key := procKey{PID: pid, StartTime: stat.StartTime}
		curProc[key] = stat

		if ioData, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "io")); err == nil {
			if rchar, ok := parseProcIORchar(ioData); ok {
				curRchar[key] = rchar
			}
		}
	}

	var sample procSample
	if !c.prevProcAt.IsZero() {
		dt := now.Sub(c.prevProcAt).Seconds()
		for key, cur := range curProc {
			if prev, ok := c.prevProc[key]; ok {
				sample.CPUCores += cpuCoresRate(prev.Utime, prev.Stime, cur.Utime, cur.Stime, dt)
			}
		}
		for key, cur := range curRchar {
			if prev, ok := c.prevRchar[key]; ok {
				sample.SourceReadBps += rcharRate(prev, cur, dt)
			}
		}
	}

	c.prevProc = curProc
	c.prevRchar = curRchar
	c.prevProcAt = now
	return sample
}
