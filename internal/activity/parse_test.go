package activity

import "testing"

func TestParseNetDev(t *testing.T) {
	data := []byte(`Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:  123456     100    0    0    0     0          0         0   123456     100    0    0    0     0       0          0
  eth0: 7654321    5000    0    0    0     0          0         0  1234567     3000    0    0    0     0       0          0
`)
	got := parseNetDev(data)

	if _, ok := got["lo"]; ok {
		t.Errorf("expected lo to be excluded, got %+v", got)
	}
	eth0, ok := got["eth0"]
	if !ok {
		t.Fatalf("expected eth0 in result, got %+v", got)
	}
	if eth0.RxBytes != 7654321 || eth0.TxBytes != 1234567 {
		t.Errorf("eth0 = %+v, want RxBytes=7654321 TxBytes=1234567", eth0)
	}
}

func TestNetDevRates(t *testing.T) {
	prev := map[string]netDevCounters{
		"eth0": {RxBytes: 1000, TxBytes: 2000},
	}
	cur := map[string]netDevCounters{
		"eth0": {RxBytes: 3000, TxBytes: 2500},
	}

	tx, rx := netDevRates(prev, cur, 2.0)
	if tx != 250 { // (2500-2000)/2
		t.Errorf("tx = %v, want 250", tx)
	}
	if rx != 1000 { // (3000-1000)/2
		t.Errorf("rx = %v, want 1000", rx)
	}
}

func TestNetDevRatesCounterWrap(t *testing.T) {
	// Simulates a 32-bit counter wrap: cur < prev for one interface. That interface should
	// contribute 0 rather than a huge or negative delta.
	prev := map[string]netDevCounters{
		"eth0": {RxBytes: 4294967000, TxBytes: 1000},
	}
	cur := map[string]netDevCounters{
		"eth0": {RxBytes: 500, TxBytes: 2000}, // wrapped
	}

	tx, rx := netDevRates(prev, cur, 1.0)
	if rx != 0 {
		t.Errorf("rx = %v, want 0 (wrapped counter should be skipped)", rx)
	}
	if tx != 1000 {
		t.Errorf("tx = %v, want 1000", tx)
	}
}

func TestNetDevRatesMissingInterface(t *testing.T) {
	prev := map[string]netDevCounters{"eth0": {RxBytes: 100, TxBytes: 100}}
	cur := map[string]netDevCounters{"eth1": {RxBytes: 200, TxBytes: 200}} // different iface entirely

	tx, rx := netDevRates(prev, cur, 1.0)
	if tx != 0 || rx != 0 {
		t.Errorf("tx=%v rx=%v, want 0,0 when no interface is present in both samples", tx, rx)
	}
}

func TestParseProcStat(t *testing.T) {
	// comm contains spaces and a closing paren, exercising the outermost-paren extraction.
	line := "1234 (restic (worker)) S 1 1234 1234 0 -1 4194304 100 0 0 0 111 222 0 0 20 0 4 0 55555 0 0 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 3 0 0 0 0 0 0 0 0 0 0 0 0 0"
	got, ok := parseProcStat(line)
	if !ok {
		t.Fatalf("parseProcStat() failed to parse")
	}
	if got.Comm != "restic (worker)" {
		t.Errorf("Comm = %q, want %q", got.Comm, "restic (worker)")
	}
	if got.Utime != 111 || got.Stime != 222 {
		t.Errorf("Utime/Stime = %d/%d, want 111/222", got.Utime, got.Stime)
	}
	if got.StartTime != 55555 {
		t.Errorf("StartTime = %d, want 55555", got.StartTime)
	}
}

func TestParseProcStatMalformed(t *testing.T) {
	if _, ok := parseProcStat("garbage no parens here"); ok {
		t.Errorf("expected parseProcStat to fail on input with no parens")
	}
	if _, ok := parseProcStat("1234 (restic) S"); ok {
		t.Errorf("expected parseProcStat to fail when too few fields follow comm")
	}
}

func TestCPUCoresRate(t *testing.T) {
	// 150 ticks over 1.5s at USER_HZ=100 => 1.0 core.
	got := cpuCoresRate(1000, 1000, 1075, 1075, 1.5)
	if got != 1.0 {
		t.Errorf("cpuCoresRate() = %v, want 1.0", got)
	}
}

func TestCPUCoresRatePIDReuseGuard(t *testing.T) {
	// Simulates comparing against a stale/mismatched sample where cur < prev.
	got := cpuCoresRate(5000, 5000, 100, 100, 1.0)
	if got != 0 {
		t.Errorf("cpuCoresRate() = %v, want 0 when cur < prev", got)
	}
}

func TestParseProcIORchar(t *testing.T) {
	data := []byte(`rchar: 123456789
wchar: 1000
syscr: 200
syscw: 300
read_bytes: 0
write_bytes: 4096
cancelled_write_bytes: 0
`)
	got, ok := parseProcIORchar(data)
	if !ok {
		t.Fatalf("parseProcIORchar() failed to parse")
	}
	if got != 123456789 {
		t.Errorf("rchar = %d, want 123456789", got)
	}
}

func TestRcharRate(t *testing.T) {
	if got := rcharRate(1000, 3000, 2.0); got != 1000 {
		t.Errorf("rcharRate() = %v, want 1000", got)
	}
	if got := rcharRate(3000, 1000, 2.0); got != 0 {
		t.Errorf("rcharRate() = %v, want 0 on counter wrap/reset", got)
	}
}

func TestMatchesResticComm(t *testing.T) {
	longBase := "resticprofile-long-name" // longer than the kernel's 15-char comm limit
	truncatedComm := longBase[:15]

	tests := []struct {
		comm       string
		resticPath string
		want       bool
	}{
		{"restic", "/data/restic", true},
		{"restic", "/usr/bin/restic", true},
		{truncatedComm, "/opt/tools/" + longBase, true}, // truncated to 15 chars by the kernel
		{"restic", "restic", true},
		{"restic-custom", "/opt/BACKREST_RESTIC_COMMAND", true}, // falls back to "restic" prefix
		{"bash", "/data/restic", false},
		{"some-other-bin", "/data/restic", false},
	}
	for _, tc := range tests {
		if got := matchesResticComm(tc.comm, tc.resticPath); got != tc.want {
			t.Errorf("matchesResticComm(%q, %q) = %v, want %v", tc.comm, tc.resticPath, got, tc.want)
		}
	}
}
