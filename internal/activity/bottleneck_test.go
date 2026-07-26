package activity

import "testing"

func TestClassifyEmpty(t *testing.T) {
	if got := Classify(nil); got != BottleneckUnknown {
		t.Errorf("Classify(nil) = %v, want BottleneckUnknown", got)
	}
}

func TestClassifyIdle(t *testing.T) {
	window := []Sample{
		{NetTxBps: 10, SourceReadBps: 10, ResticCPUCores: 0.01},
		{NetTxBps: 5, SourceReadBps: 5, ResticCPUCores: 0.0},
	}
	if got := Classify(window); got != BottleneckUnknown {
		t.Errorf("Classify(idle) = %v, want BottleneckUnknown", got)
	}
}

func TestClassifyCPU(t *testing.T) {
	window := []Sample{
		{NetTxBps: 1_000_000, SourceReadBps: 1_000_000, ResticCPUCores: 0.95},
	}
	if got := Classify(window); got != BottleneckCPU {
		t.Errorf("Classify(cpu-bound) = %v, want BottleneckCPU", got)
	}
}

func TestClassifyNetwork(t *testing.T) {
	// Source reads have dropped off (backup mostly read already) while tx stays pinned near its
	// own trailing max -- classic "waiting on the WAN upload" shape.
	window := []Sample{
		{NetTxBps: 1_000_000, SourceReadBps: 5_000_000, ResticCPUCores: 0.2},
		{NetTxBps: 1_000_000, SourceReadBps: 100_000, ResticCPUCores: 0.2},
	}
	if got := Classify(window); got != BottleneckNetwork {
		t.Errorf("Classify(network-bound) = %v, want BottleneckNetwork", got)
	}
}

func TestClassifySourceIO(t *testing.T) {
	// Everything trails off together at a low level: waiting on the source, not saturating
	// either CPU or the network.
	window := []Sample{
		{NetTxBps: 2000, SourceReadBps: 2000, ResticCPUCores: 0.1},
		{NetTxBps: 500, SourceReadBps: 500, ResticCPUCores: 0.1},
	}
	if got := Classify(window); got != BottleneckSourceIO {
		t.Errorf("Classify(source-io-bound) = %v, want BottleneckSourceIO", got)
	}
}
