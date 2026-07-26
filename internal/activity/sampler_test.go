package activity

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/config/migrations"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
)

func newTestSampler(t *testing.T, instance string) *Sampler {
	t.Helper()
	opstore, err := sqlitestore.NewMemorySqliteStore(t)
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	ol, err := oplog.NewOpLog(opstore)
	if err != nil {
		t.Fatalf("failed to create oplog: %v", err)
	}
	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{Config: &v1.Config{
			Version:  migrations.CurrentVersion,
			Instance: instance,
		}},
	}
	s := New(ol, cfgMgr, "/usr/bin/restic")

	// Normally wired up by Run(); subscribe directly here so tests can drive onOpEvent through
	// real oplog Add/Update calls without running the sampler's 1Hz loop.
	sub := oplog.Subscription(s.onOpEvent)
	ol.Subscribe(oplog.Query{}, &sub)
	t.Cleanup(func() { ol.Unsubscribe(&sub) })

	return s
}

func backupOpWithBytesDone(instance string, bytesDone int64) *v1.Operation {
	return &v1.Operation{
		InstanceId:      instance,
		RepoId:          "test-repo",
		RepoGuid:        "test-repo-guid",
		PlanId:          "test-plan",
		UnixTimeStartMs: time.Now().UnixMilli(),
		Status:          v1.OperationStatus_STATUS_INPROGRESS,
		Op: &v1.Operation_OperationBackup{
			OperationBackup: &v1.OperationBackup{
				LastStatus: &v1.BackupProgressEntry{
					Entry: &v1.BackupProgressEntry_Status{
						Status: &v1.BackupProgressStatusEntry{BytesDone: bytesDone},
					},
				},
			},
		},
	}
}

func TestBackupProgressRateOnArrival(t *testing.T) {
	s := newTestSampler(t, "local")

	op := backupOpWithBytesDone("local", 0)
	if err := s.oplog.Add(op); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// First update only establishes a baseline; no delta to compute a rate from yet.
	if got := s.currentBackupProgressBps(time.Now()); got != 0 {
		t.Errorf("expected 0 before a second update, got %v", got)
	}

	time.Sleep(100 * time.Millisecond)
	op.GetOperationBackup().LastStatus.GetEntry().(*v1.BackupProgressEntry_Status).Status.BytesDone = 1_000_000
	if err := s.oplog.Update(op); err != nil {
		t.Fatalf("Update: %v", err)
	}

	got := s.currentBackupProgressBps(time.Now())
	if got <= 0 {
		t.Errorf("expected a positive backup progress rate after a byte delta, got %v", got)
	}
}

func TestBackupProgressFiltersOtherInstances(t *testing.T) {
	s := newTestSampler(t, "local")

	op := backupOpWithBytesDone("some-peer-instance", 0)
	if err := s.oplog.Add(op); err != nil {
		t.Fatalf("Add: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	op.GetOperationBackup().LastStatus.GetEntry().(*v1.BackupProgressEntry_Status).Status.BytesDone = 5_000_000
	if err := s.oplog.Update(op); err != nil {
		t.Fatalf("Update: %v", err)
	}

	if got := s.currentBackupProgressBps(time.Now()); got != 0 {
		t.Errorf("expected a peer instance's backup to be filtered out, got rate %v", got)
	}
}

func TestBackupProgressStopsTrackingOnTerminalStatus(t *testing.T) {
	s := newTestSampler(t, "local")

	op := backupOpWithBytesDone("local", 0)
	if err := s.oplog.Add(op); err != nil {
		t.Fatalf("Add: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	op.GetOperationBackup().LastStatus.GetEntry().(*v1.BackupProgressEntry_Status).Status.BytesDone = 1_000_000
	if err := s.oplog.Update(op); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := s.currentBackupProgressBps(time.Now()); got <= 0 {
		t.Fatalf("expected a positive rate before completion, got %v", got)
	}

	op.Status = v1.OperationStatus_STATUS_SUCCESS
	if err := s.oplog.Update(op); err != nil {
		t.Fatalf("Update: %v", err)
	}

	s.progressMu.Lock()
	_, tracked := s.progress[op.Id]
	s.progressMu.Unlock()
	if tracked {
		t.Errorf("expected op to stop being tracked once it reached a terminal status")
	}
}

func TestBackupProgressDecaysAfterStaleness(t *testing.T) {
	s := newTestSampler(t, "local")

	op := backupOpWithBytesDone("local", 0)
	if err := s.oplog.Add(op); err != nil {
		t.Fatalf("Add: %v", err)
	}
	time.Sleep(20 * time.Millisecond)
	op.GetOperationBackup().LastStatus.GetEntry().(*v1.BackupProgressEntry_Status).Status.BytesDone = 1_000_000
	if err := s.oplog.Update(op); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got := s.currentBackupProgressBps(time.Now()); got <= 0 {
		t.Fatalf("expected a positive rate, got %v", got)
	}

	// Simulate staleness without a real 5s sleep.
	s.progressMu.Lock()
	s.progress[op.Id].lastUpdate = time.Now().Add(-2 * progressStaleAfter)
	s.progressMu.Unlock()

	if got := s.currentBackupProgressBps(time.Now()); got != 0 {
		t.Errorf("expected stale progress to decay to 0, got %v", got)
	}
	s.progressMu.Lock()
	_, tracked := s.progress[op.Id]
	s.progressMu.Unlock()
	if tracked {
		t.Errorf("expected stale entry to be garbage collected")
	}
}

type stubCollector struct {
	net       netSample
	proc      procSample
	supported bool
}

func (c *stubCollector) collect(resticPath string, now time.Time) (netSample, procSample, bool) {
	return c.net, c.proc, c.supported
}

func TestRingBufferCapacity(t *testing.T) {
	s := newTestSampler(t, "local")
	s.collector = &stubCollector{
		net:       netSample{TxBps: 100, RxBps: 200},
		proc:      procSample{SourceReadBps: 300, CPUCores: 0.5},
		supported: true,
	}

	for i := 0; i < ringCapacity+50; i++ {
		s.tick()
	}

	samples, supported := s.Snapshot()
	if !supported {
		t.Errorf("expected supported=true")
	}
	if len(samples) != ringCapacity {
		t.Errorf("len(samples) = %d, want %d", len(samples), ringCapacity)
	}
	last := samples[len(samples)-1]
	if last.NetTxBps != 100 || last.NetRxBps != 200 || last.SourceReadBps != 300 || last.ResticCPUCores != 0.5 {
		t.Errorf("unexpected last sample: %+v", last)
	}
}

func TestSnapshotUnsupported(t *testing.T) {
	s := newTestSampler(t, "local")
	s.collector = &stubCollector{supported: false}
	s.tick()

	_, supported := s.Snapshot()
	if supported {
		t.Errorf("expected supported=false from an unsupported-platform collector")
	}
}
