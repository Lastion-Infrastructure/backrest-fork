// Package activity samples system and backup throughput at 1Hz for the dashboard's activity
// panel. See docs/plans/observability-phase-3-4.md for the design rationale and the precise
// meaning (and limits) of each metric.
package activity

import (
	"context"
	"sync"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/oplog"
)

const (
	sampleInterval     = time.Second
	ringCapacity       = 600 // ~10 minutes at 1Hz
	progressStaleAfter = 5 * time.Second
)

// Sample is one point of the throughput time series.
type Sample struct {
	UnixTimeMs        int64
	SourceReadBps     float64
	NetTxBps          float64
	NetRxBps          float64
	ResticCPUCores    float64
	BackupProgressBps float64
}

type netSample struct {
	TxBps float64
	RxBps float64
}

type procSample struct {
	SourceReadBps float64
	CPUCores      float64
}

// platformCollector is implemented per-OS (collect_linux.go / collect_other.go). collect returns
// rates computed since the previous call; the first call always returns zero rates since there is
// no prior sample to diff against.
type platformCollector interface {
	collect(resticPath string, now time.Time) (net netSample, proc procSample, supported bool)
}

// backupProgress tracks Δbytes_done for one in-progress backup operation, so the rate can be
// computed at update arrival rather than aliased against the sampler's own 1Hz tick.
type backupProgress struct {
	prevBytes  int64
	prevAt     time.Time
	rate       float64
	lastUpdate time.Time
}

// Sampler collects a 1Hz throughput/activity time series.
type Sampler struct {
	oplog      *oplog.OpLog
	configMgr  *config.ConfigManager
	resticPath string
	collector  platformCollector

	mu        sync.Mutex
	ring      []Sample
	supported bool

	progressMu sync.Mutex
	progress   map[int64]*backupProgress // operation id -> progress tracking state
}

func New(opLog *oplog.OpLog, configMgr *config.ConfigManager, resticPath string) *Sampler {
	return &Sampler{
		oplog:      opLog,
		configMgr:  configMgr,
		resticPath: resticPath,
		collector:  newPlatformCollector(),
		progress:   map[int64]*backupProgress{},
	}
}

// Run collects samples at 1Hz until ctx is cancelled.
func (s *Sampler) Run(ctx context.Context) {
	if s.oplog != nil {
		sub := oplog.Subscription(s.onOpEvent)
		s.oplog.Subscribe(oplog.Query{}, &sub)
		defer s.oplog.Unsubscribe(&sub)
	}

	ticker := time.NewTicker(sampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tick()
		}
	}
}

// onOpEvent is the oplog subscription callback. It runs synchronously on the oplog writer's
// goroutine (the same goroutine driving a backup's progress updates), so it must stay O(1) per
// operation and never block.
func (s *Sampler) onOpEvent(ops []*v1.Operation, event oplog.OperationEvent) {
	if event == oplog.OPERATION_DELETED {
		return
	}

	var instance string
	if s.configMgr != nil {
		if cfg, err := s.configMgr.Get(); err == nil {
			instance = cfg.Instance
		}
	}

	now := time.Now()
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	for _, op := range ops {
		if op.InstanceId != instance {
			continue // peer-synced operation via syncapi, not local throughput.
		}
		backup := op.GetOperationBackup()
		if backup == nil {
			continue
		}
		if op.Status != v1.OperationStatus_STATUS_INPROGRESS {
			delete(s.progress, op.Id)
			continue
		}
		status := backup.GetLastStatus().GetStatus()
		if status == nil {
			continue // only the "status" progress case carries bytes_done.
		}

		cur := status.GetBytesDone()
		p, ok := s.progress[op.Id]
		if !ok {
			s.progress[op.Id] = &backupProgress{prevBytes: cur, prevAt: now, lastUpdate: now}
			continue
		}
		if dt := now.Sub(p.prevAt).Seconds(); dt > 0 {
			delta := cur - p.prevBytes
			if delta < 0 {
				delta = 0
			}
			p.rate = float64(delta) / dt
		}
		p.prevBytes = cur
		p.prevAt = now
		p.lastUpdate = now
	}
}

// currentBackupProgressBps sums the last computed rate across all backups updated within
// progressStaleAfter, garbage-collecting older entries (a backup that stalls or whose final
// update raced the INPROGRESS->terminal transition decays to 0 rather than reporting forever).
func (s *Sampler) currentBackupProgressBps(now time.Time) float64 {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	var total float64
	for id, p := range s.progress {
		if now.Sub(p.lastUpdate) > progressStaleAfter {
			delete(s.progress, id)
			continue
		}
		total += p.rate
	}
	return total
}

func (s *Sampler) tick() {
	now := time.Now()
	net, proc, supported := s.collector.collect(s.resticPath, now)

	sample := Sample{
		UnixTimeMs:        now.UnixMilli(),
		SourceReadBps:     proc.SourceReadBps,
		NetTxBps:          net.TxBps,
		NetRxBps:          net.RxBps,
		ResticCPUCores:    proc.CPUCores,
		BackupProgressBps: s.currentBackupProgressBps(now),
	}

	s.mu.Lock()
	s.supported = supported
	s.ring = append(s.ring, sample)
	if len(s.ring) > ringCapacity {
		s.ring = s.ring[len(s.ring)-ringCapacity:]
	}
	s.mu.Unlock()
}

// Snapshot returns a copy of the current sample window and whether platform metrics (CPU/network)
// are supported on this build/OS.
func (s *Sampler) Snapshot() ([]Sample, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Sample, len(s.ring))
	copy(out, s.ring)
	return out, s.supported
}
