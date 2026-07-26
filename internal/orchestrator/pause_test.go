package orchestrator

import (
	"context"
	"sync"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/sqlitestore"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
)

// newPausedTestOrchestrator builds an orchestrator whose config already carries the given
// PauseState at construction time. Setting the initial state this way (rather than via a
// Transform call right after starting Run) avoids racing the orchestrator's config-change
// subscription, which is only wired up once Run's goroutine actually starts executing.
func newPausedTestOrchestrator(t *testing.T, pauseState *v1.PauseState) (*Orchestrator, *config.ConfigManager) {
	t.Helper()
	cfg := config.NewDefaultConfig()
	cfg.PauseState = pauseState
	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{Config: cfg},
	}
	orch, err := NewOrchestrator("", cfgMgr, nil, nil)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}
	return orch, cfgMgr
}

// newTestOrchestratorWithOpLog is like newTestOrchestrator but wires up a real oplog and
// logstore, needed for tests where a task carries an Op (required for taskCancel registration
// and for reading back the final operation status).
func newTestOrchestratorWithOpLog(t *testing.T) (*Orchestrator, *config.ConfigManager) {
	t.Helper()
	opstore, err := sqlitestore.NewMemorySqliteStore(t)
	if err != nil {
		t.Fatalf("failed to create sqlite store: %v", err)
	}
	ol, err := oplog.NewOpLog(opstore)
	if err != nil {
		t.Fatalf("failed to create oplog: %v", err)
	}
	ls, err := logstore.NewLogStore(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create logstore: %v", err)
	}

	cfg := config.NewDefaultConfig()
	cfg.Instance = "test-instance"
	cfgMgr := &config.ConfigManager{
		Store: &config.MemoryStore{Config: cfg},
	}
	orch, err := NewOrchestrator("", cfgMgr, ol, ls)
	if err != nil {
		t.Fatalf("failed to create orchestrator: %v", err)
	}
	return orch, cfgMgr
}

func setPaused(t *testing.T, cfgMgr *config.ConfigManager, paused bool, untilUnixMs int64) {
	t.Helper()
	if err := cfgMgr.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		cfg.PauseState = &v1.PauseState{
			Paused:            paused,
			PausedUntilUnixMs: untilUnixMs,
		}
		cfg.Modno++
		return cfg, nil
	}); err != nil {
		t.Fatalf("failed to update pause state: %v", err)
	}
}

func TestPauseBlocksTaskExecution(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	orch, cfgMgr := newPausedTestOrchestrator(t, &v1.PauseState{Paused: true})

	go orch.Run(ctx)

	ran := make(chan struct{})
	if err := orch.ScheduleTask(newTestTask(
		func() error {
			close(ran)
			cancel() // stop the run loop so the (always-ready) task doesn't re-fire and re-close ran.
			return nil
		},
		func(curTime time.Time) *time.Time {
			return &curTime // ready immediately
		},
	), tasks.TaskPriorityDefault); err != nil {
		t.Fatalf("ScheduleTask: %v", err)
	}

	select {
	case <-ran:
		t.Fatalf("expected task not to run while paused")
	case <-time.After(50 * time.Millisecond):
	}

	// By now Run's config-watcher goroutine has been running for 50ms+, so this resume signal
	// is not subject to the startup subscription race.
	setPaused(t, cfgMgr, false, 0)

	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected task to run promptly after resume")
	}
}

func TestPauseWithExpiryAutoResumes(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	deadline := time.Now().Add(75 * time.Millisecond)
	orch, cfgMgr := newPausedTestOrchestrator(t, &v1.PauseState{
		Paused:            true,
		PausedUntilUnixMs: deadline.UnixMilli(),
	})

	go orch.Run(ctx)

	ran := make(chan struct{})
	if err := orch.ScheduleTask(newTestTask(
		func() error {
			close(ran)
			cancel() // stop the run loop so the (always-ready) task doesn't re-fire and re-close ran.
			return nil
		},
		func(curTime time.Time) *time.Time {
			return &curTime
		},
	), tasks.TaskPriorityDefault); err != nil {
		t.Fatalf("ScheduleTask: %v", err)
	}

	select {
	case <-ran:
		t.Fatalf("expected task not to run before the pause deadline")
	case <-time.After(20 * time.Millisecond):
	}

	select {
	case <-ran:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected task to run automatically once the pause expired")
	}

	// Expiry must be derived, not written back: the stored config still says paused.
	cfg, err := cfgMgr.Get()
	if err != nil {
		t.Fatalf("failed to get config: %v", err)
	}
	if !cfg.GetPauseState().GetPaused() {
		t.Errorf("expected stored PauseState.Paused to remain true after derived expiry")
	}
}

func TestCancelAllRunningMarksDesiredStatus(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	orch, _ := newTestOrchestratorWithOpLog(t)

	go orch.Run(ctx)

	started := make(chan struct{})
	var startOnce sync.Once

	task := &testTask{
		BaseTask: tasks.BaseTask{
			TaskName:   "hard-stop-task",
			TaskRepo:   &v1.Repo{Id: "repo", Guid: "test-guid"},
			TaskPlanID: "plan",
		},
		onNext: func(curTime time.Time) *time.Time {
			return &curTime
		},
		op: &v1.Operation{
			Status: v1.OperationStatus_STATUS_PENDING,
		},
	}
	task.onRunCtx = func(taskCtx context.Context) error {
		startOnce.Do(func() { close(started) })
		<-taskCtx.Done()
		return taskCtx.Err()
	}

	if err := orch.ScheduleTask(task, tasks.TaskPriorityDefault); err != nil {
		t.Fatalf("ScheduleTask: %v", err)
	}

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatalf("expected task to start running")
	}

	orch.CancelAllRunning(v1.OperationStatus_STATUS_USER_CANCELLED)

	deadline := time.Now().Add(2 * time.Second)
	var op *v1.Operation
	for time.Now().Before(deadline) {
		var err error
		op, err = orch.OpLog.Get(task.op.Id)
		if err != nil {
			t.Fatalf("failed to read back operation: %v", err)
		}
		if op.Status != v1.OperationStatus_STATUS_PENDING && op.Status != v1.OperationStatus_STATUS_INPROGRESS {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if op.Status != v1.OperationStatus_STATUS_USER_CANCELLED {
		t.Errorf("expected final status STATUS_USER_CANCELLED, got %v", op.Status)
	}
}
