package activity

// BottleneckKind is a best-effort classification of what's limiting backup throughput, derived
// from the trailing sample window. It mirrors v1.Bottleneck without importing the proto package,
// so this file (and its tests) have no proto dependency; callers map to the proto enum.
type BottleneckKind int

const (
	BottleneckUnknown BottleneckKind = iota
	BottleneckUnconstrained
	BottleneckCPU
	BottleneckNetwork
	BottleneckSourceIO
)

// activityFloorBps is the threshold below which tx/read rates are treated as "nothing happening"
// rather than a genuine bottleneck.
const activityFloorBps = 1024

// Classify inspects a trailing window (the caller should pass roughly the last 30s of samples)
// and returns a best-effort verdict. It intentionally stays conservative: with no signal, or with
// everything idle, it returns Unknown/Unconstrained rather than guessing.
func Classify(window []Sample) BottleneckKind {
	if len(window) == 0 {
		return BottleneckUnknown
	}

	var maxCPU, maxTx, maxRead float64
	for _, s := range window {
		if s.ResticCPUCores > maxCPU {
			maxCPU = s.ResticCPUCores
		}
		if s.NetTxBps > maxTx {
			maxTx = s.NetTxBps
		}
		if s.SourceReadBps > maxRead {
			maxRead = s.SourceReadBps
		}
	}
	last := window[len(window)-1]

	if last.ResticCPUCores >= 0.9 {
		return BottleneckCPU
	}

	if maxTx < activityFloorBps && maxRead < activityFloorBps && maxCPU < 0.1 {
		return BottleneckUnknown // nothing running; no basis for a verdict.
	}

	if maxTx > 0 && last.NetTxBps >= 0.9*maxTx && last.SourceReadBps < 0.5*maxRead {
		return BottleneckNetwork
	}
	if maxRead > 0 && last.SourceReadBps < 0.5*maxRead && last.NetTxBps < 0.5*maxTx && last.ResticCPUCores < 0.5 {
		return BottleneckSourceIO
	}
	return BottleneckUnconstrained
}
