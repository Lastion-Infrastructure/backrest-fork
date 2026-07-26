//go:build !linux

package activity

import "time"

// otherCollector is used on platforms without a compatible /proc (darwin, windows, freebsd).
// Metrics are reported as unsupported so the UI can hide the affected panels instead of charting
// flat zeros.
type otherCollector struct{}

func newPlatformCollector() platformCollector {
	return &otherCollector{}
}

func (c *otherCollector) collect(resticPath string, now time.Time) (netSample, procSample, bool) {
	return netSample{}, procSample{}, false
}
