package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/garethgeorge/backrest/gen/go/types"
	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/gen/go/v1/v1connect"
	"github.com/garethgeorge/backrest/internal/activity"
	"github.com/garethgeorge/backrest/internal/api/sftputil"
	syncapi "github.com/garethgeorge/backrest/internal/api/syncapi"
	"github.com/garethgeorge/backrest/internal/config"
	"github.com/garethgeorge/backrest/internal/cryptoutil"
	"github.com/garethgeorge/backrest/internal/env"
	"github.com/garethgeorge/backrest/internal/logstore"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/orchestrator"
	"github.com/garethgeorge/backrest/internal/orchestrator/repo"
	"github.com/garethgeorge/backrest/internal/orchestrator/tasks"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/garethgeorge/backrest/internal/resticinstaller"
	"github.com/garethgeorge/backrest/pkg/restic"
	"go.uber.org/zap"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

type BackrestHandler struct {
	v1connect.UnimplementedBackrestHandler
	config           config.ConfigStore
	orchestrator     *orchestrator.Orchestrator
	oplog            *oplog.OpLog
	logStore         *logstore.LogStore
	peerStateManager syncapi.PeerStateManager
	activitySampler  *activity.Sampler
}

var _ v1connect.BackrestHandler = &BackrestHandler{}

func NewBackrestHandler(config config.ConfigStore, peerStateManager syncapi.PeerStateManager, orchestrator *orchestrator.Orchestrator, oplog *oplog.OpLog, logStore *logstore.LogStore, activitySampler *activity.Sampler) *BackrestHandler {
	s := &BackrestHandler{
		config:           config,
		orchestrator:     orchestrator,
		oplog:            oplog,
		logStore:         logStore,
		peerStateManager: peerStateManager,
		activitySampler:  activitySampler,
	}

	return s
}

func errRepoDisabled(repoID string) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("repo %q is disabled", repoID))
}

func errPlanDisabled(planID string) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("plan %q is disabled", planID))
}

func ensureRepoEnabled(repo *v1.Repo) error {
	if repo.GetDisabled() {
		return errRepoDisabled(repo.GetId())
	}
	return nil
}

func ensurePlanEnabled(plan *v1.Plan) error {
	if plan.GetDisabled() {
		return errPlanDisabled(plan.GetId())
	}
	return nil
}

// ensureNotPaused rejects interactive task-scheduling RPCs while the orchestrator is globally
// paused. This is required, not just a nicety: pausing gates the orchestrator's run loop before
// it dequeues tasks, and Backup/Forget/DoRepoTask block on a callback that only fires once the
// run loop actually executes the task. Without this guard those RPCs would hang until resume.
func (s *BackrestHandler) ensureNotPaused() error {
	cfg, err := s.config.Get()
	if err != nil {
		return fmt.Errorf("failed to get config: %w", err)
	}
	if config.IsPaused(cfg, time.Now()) {
		return connect.NewError(connect.CodeFailedPrecondition, errors.New("backrest is paused; resume to run tasks"))
	}
	return nil
}

// GetConfig implements GET /v1/config
func (s *BackrestHandler) GetConfig(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.Config], error) {
	c, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	return connect.NewResponse(config.SanitizeForNetwork(c)), nil
}

// SetConfig implements POST /v1/config
func (s *BackrestHandler) SetConfig(ctx context.Context, req *connect.Request[v1.Config]) (*connect.Response[v1.Config], error) {
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if cfg.Modno != req.Msg.Modno {
			return nil, errors.New("config modno mismatch, reload and try again")
		}
		rehydrated := config.RehydrateNetworkSanitizedConfig(req.Msg, cfg)
		if err := config.ValidateConfig(rehydrated); err != nil {
			return nil, fmt.Errorf("validation error: %w", err)
		}
		rehydrated.Modno++
		return rehydrated, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to update config: %w", err)
	}

	newConfig, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get newly set config: %w", err)
	}
	return connect.NewResponse(config.SanitizeForNetwork(newConfig)), nil
}

func (s *BackrestHandler) CheckRepoExists(ctx context.Context, req *connect.Request[v1.CheckRepoExistsRequest]) (*connect.Response[v1.CheckRepoExistsResponse], error) {
	c, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}

	sanitizeRepoFlags(req.Msg.Repo)

	c = proto.Clone(c).(*v1.Config)
	if idx := slices.IndexFunc(c.Repos, func(r *v1.Repo) bool { return r.Id == req.Msg.Repo.Id }); idx != -1 {
		c.Repos[idx] = req.Msg.Repo
	} else {
		c.Repos = append(c.Repos, req.Msg.Repo)
	}

	if req.Msg.Repo.Guid == "" {
		req.Msg.Repo.Guid = cryptoutil.MustRandomID(cryptoutil.DefaultIDBits)
	}

	if err := config.ValidateConfig(c); err != nil {
		return nil, fmt.Errorf("validation error: %w", err)
	}

	bin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		return nil, fmt.Errorf("failed to find or install restic binary: %w", err)
	}

	r, err := repo.NewRepoOrchestrator(c, req.Msg.Repo, bin)
	if err != nil {
		return nil, fmt.Errorf("failed to configure repo: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := r.Exists(ctx); err != nil {
		zap.S().Debugf("repo %q exists or not: %v", req.Msg.Repo.Id, err)
		if errors.Is(err, restic.ErrRepoNotFound) {
			zap.S().Debugf("repo %q does not exist", req.Msg.Repo.Id)
			return connect.NewResponse(&v1.CheckRepoExistsResponse{Exists: false}), nil
		}
		return nil, err
	}
	return connect.NewResponse(&v1.CheckRepoExistsResponse{Exists: true}), nil
}

// AddRepo implements POST /v1/config/repo, it includes validation that the repo can be initialized.
func (s *BackrestHandler) AddRepo(ctx context.Context, req *connect.Request[v1.AddRepoRequest]) (*connect.Response[v1.Config], error) {
	c, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}

	newRepo := req.Msg.Repo
	sanitizeRepoFlags(newRepo)

	// Deep copy the configuration
	c = proto.Clone(c).(*v1.Config)

	// Add or implicit update the repo
	var oldRepo *v1.Repo
	if idx := slices.IndexFunc(c.Repos, func(r *v1.Repo) bool { return r.Id == newRepo.Id }); idx != -1 {
		oldRepo = c.Repos[idx]
		c.Repos[idx] = newRepo
	} else {
		c.Repos = append(c.Repos, newRepo)
	}

	// Ensure the Repo GUID is set to the correct value.
	// This is derived from 'restic cat config' for local repos.
	// For remote repos, the GUID is derived from the remote config's value for the repo.
	bin, err := resticinstaller.FindOrInstallResticBinary()
	if err != nil {
		return nil, fmt.Errorf("failed to find or install restic binary: %w", err)
	}

	r, err := repo.NewRepoOrchestrator(c, newRepo, bin)
	if err != nil {
		return nil, fmt.Errorf("failed to configure repo: %w", err)
	}

	if err := r.Init(ctx); err != nil {
		return nil, fmt.Errorf("failed to init repo: %w", err)
	}

	guid, err := r.RepoGUID()
	zap.S().Debugf("GUID for repo %q is %q from restic", newRepo.Id, guid)
	if err != nil {
		return nil, fmt.Errorf("failed to get repo config: %w", err)
	}

	newRepo.Guid = guid

	if err := config.ValidateConfig(c); err != nil {
		return nil, fmt.Errorf("validation error: %w", err)
	}

	zap.L().Debug("updating config", zap.Int32("version", c.Version))
	if err := s.config.Update(c); err != nil {
		return nil, fmt.Errorf("failed to update config: %w", err)
	}

	// If the GUID has changed, and we just successfully updated the config in storage, then we need to migrate the oplog.
	if oldRepo != nil && newRepo.Guid != oldRepo.Guid {
		migratedCount := 0

		q := oplog.Query{}.
			SetInstanceID(c.Instance)
		// we use RepoID here to _ensure_ we consolidate all operations to the most recent GUID.
		// this provides some resiliancy in the case of a previous partial update.
		q.DeprecatedRepoID = &oldRepo.Id
		if err := s.oplog.Transform(q, func(op *v1.Operation) (*v1.Operation, error) {
			op.RepoGuid = newRepo.Guid
			migratedCount++
			return op, nil
		}); err != nil {
			return nil, fmt.Errorf("failed to get operations for repo: %w", err)
		}

		zap.S().Infof("updated GUID for repo %q from %q to %q, migrated %d operations to reference the new GUID", newRepo.Id, oldRepo.Guid, newRepo.Guid, migratedCount)
	}

	// index snapshots for the newly added repository.
	zap.L().Debug("scheduling index snapshots task")
	s.orchestrator.ScheduleTask(tasks.NewOneoffIndexSnapshotsTask(newRepo, time.Now()), tasks.TaskPriorityInteractive+tasks.TaskPriorityIndexSnapshots)

	zap.L().Debug("done add repo")
	return connect.NewResponse(config.SanitizeForNetwork(c)), nil
}

func (s *BackrestHandler) RemoveRepo(ctx context.Context, req *connect.Request[types.StringValue]) (*connect.Response[v1.Config], error) {
	var instanceID string
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		instanceID = cfg.Instance
		cfg.Repos = slices.DeleteFunc(cfg.Repos, func(r *v1.Repo) bool {
			return r.Id == req.Msg.Value
		})
		return cfg, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to update config: %w", err)
	}

	// Query for all operations for the repo
	q := oplog.Query{}.SetInstanceID(instanceID)
	q.DeprecatedRepoID = &req.Msg.Value
	var opIDs []int64
	if err := s.oplog.Query(q, func(op *v1.Operation) error {
		opIDs = append(opIDs, op.Id)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("failed to get operations for repo: %w", err)
	}

	// Delete operations referencing the repo from the oplog in batches
	for len(opIDs) > 0 {
		batchSize := min(256, len(opIDs))
		if err := s.oplog.Delete(opIDs[:batchSize]...); err != nil {
			return nil, fmt.Errorf("failed to delete operations: %w", err)
		}
		opIDs = opIDs[batchSize:]
	}

	newConfig, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	return connect.NewResponse(config.SanitizeForNetwork(newConfig)), nil
}

// SetupSftp implements SetupSftp RPC
func (s *BackrestHandler) SetupSftp(ctx context.Context, req *connect.Request[v1.SetupSftpRequest]) (*connect.Response[v1.SetupSftpResponse], error) {
	host := req.Msg.Host
	port := req.Msg.Port
	if port == "" {
		port = "22"
	}

	if runtime.GOOS == "windows" {
		return nil, connect.NewError(connect.CodeUnimplemented, errors.New("automated SFTP setup is not supported on Windows"))
	}

	// 1. Generate key pair (local, always succeeds)
	_, pubBytes, keyPath, err := sftputil.GenerateKey(host, env.SSHDir())
	if err != nil {
		return nil, fmt.Errorf("failed to generate key: %w", err)
	}

	// 2. Scan remote host key into known_hosts (network, non-fatal)
	var hostKeyWarning string
	if err := sftputil.AddHostKey(host, port, env.SSHDir()); err != nil {
		zap.S().Warnf("SFTP host key scan failed for %s: %v", host, err)
		hostKeyWarning = fmt.Sprintf("Could not scan host key (%v). Add the host key to known_hosts manually or ensure the host is reachable.", err)
	}

	return connect.NewResponse(&v1.SetupSftpResponse{
		PublicKey:      string(pubBytes),
		KeyPath:        keyPath,
		KnownHostsPath: filepath.Join(env.SSHDir(), "known_hosts"),
		Error:          hostKeyWarning,
	}), nil
}

// ListSnapshots implements POST /v1/snapshots
func (s *BackrestHandler) ListSnapshots(ctx context.Context, req *connect.Request[v1.ListSnapshotsRequest]) (*connect.Response[v1.ResticSnapshotList], error) {
	query := req.Msg
	repo, err := s.orchestrator.GetRepoOrchestrator(query.RepoId)
	if err != nil {
		return nil, fmt.Errorf("failed to get repo: %w", err)
	}

	var snapshots []*restic.Snapshot
	if query.PlanId != "" {
		var plan *v1.Plan
		plan, err = s.orchestrator.GetPlan(query.PlanId)
		if err != nil {
			return nil, fmt.Errorf("failed to get plan %q: %w", query.PlanId, err)
		}
		snapshots, err = repo.SnapshotsForPlan(ctx, plan)
	} else {
		snapshots, err = repo.Snapshots(ctx)
	}

	if err != nil {
		return nil, fmt.Errorf("failed to list snapshots: %w", err)
	}

	// Transform the snapshots and return them.
	var rs []*v1.ResticSnapshot
	for _, snapshot := range snapshots {
		rs = append(rs, protoutil.SnapshotToProto(snapshot))
	}

	return connect.NewResponse(&v1.ResticSnapshotList{
		Snapshots: rs,
	}), nil
}

func (s *BackrestHandler) ListSnapshotFiles(ctx context.Context, req *connect.Request[v1.ListSnapshotFilesRequest]) (*connect.Response[v1.ListSnapshotFilesResponse], error) {
	query := req.Msg

	// Lookup the repo by GUID to handle reimports correctly.
	cfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	repoCfg := config.FindRepoByGUID(cfg, query.RepoGuid)
	if repoCfg == nil {
		return nil, fmt.Errorf("repo not found: %q", query.RepoGuid)
	}

	// Get the orchestrator for the repo if its configuration is available.
	repo, err := s.orchestrator.GetRepoOrchestrator(repoCfg.Id)
	if err != nil {
		return nil, fmt.Errorf("failed to get repo: %w", err)
	}

	entries, err := repo.ListSnapshotFiles(ctx, query.SnapshotId, query.Path)
	if err != nil {
		return nil, fmt.Errorf("failed to list snapshot files: %w", err)
	}

	return connect.NewResponse(&v1.ListSnapshotFilesResponse{
		Path:    query.Path,
		Entries: entries,
	}), nil
}

// GetOperationEvents implements GET /v1/events/operations
func (s *BackrestHandler) GetOperationEvents(ctx context.Context, req *connect.Request[emptypb.Empty], resp *connect.ServerStream[v1.OperationEvent]) error {
	errChan := make(chan error, 1)
	events := make(chan *v1.OperationEvent, 100)

	timer := time.NewTicker(60 * time.Second)
	defer timer.Stop()

	callback := func(ops []*v1.Operation, eventType oplog.OperationEvent) {
		var event *v1.OperationEvent
		switch eventType {
		case oplog.OPERATION_ADDED:
			event = &v1.OperationEvent{
				Event: &v1.OperationEvent_CreatedOperations{
					CreatedOperations: &v1.OperationList{
						Operations: ops,
					},
				},
			}
		case oplog.OPERATION_UPDATED:
			event = &v1.OperationEvent{
				Event: &v1.OperationEvent_UpdatedOperations{
					UpdatedOperations: &v1.OperationList{
						Operations: ops,
					},
				},
			}
		case oplog.OPERATION_DELETED:
			ids := make([]int64, len(ops))
			for i, o := range ops {
				ids[i] = o.Id
			}

			event = &v1.OperationEvent{
				Event: &v1.OperationEvent_DeletedOperations{
					DeletedOperations: &types.Int64List{
						Values: ids,
					},
				},
			}
		default:
			zap.L().Error("Unknown event type")
		}

		select {
		case events <- event:
		default:
			select {
			case errChan <- errors.New("event buffer overflow, closing stream for client retry and catchup"):
			default:
			}
		}
	}

	s.oplog.Subscribe(oplog.SelectAll, &callback)
	defer func() {
		if err := s.oplog.Unsubscribe(&callback); err != nil {
			zap.L().Error("failed to unsubscribe from oplog", zap.Error(err))
		}
	}()

	for {
		select {
		case <-timer.C:
			if err := resp.Send(&v1.OperationEvent{
				Event: &v1.OperationEvent_KeepAlive{},
			}); err != nil {
				return err
			}
		case err := <-errChan:
			return err
		case <-ctx.Done():
			return nil
		case event := <-events:
			if err := resp.Send(event); err != nil {
				return err
			}
		}
	}
}

func (s *BackrestHandler) GetOperations(ctx context.Context, req *connect.Request[v1.GetOperationsRequest]) (*connect.Response[v1.OperationList], error) {
	q, err := protoutil.OpSelectorToQuery(req.Msg.Selector)
	if err != nil {
		return nil, err
	}
	if req.Msg.LastN != 0 {
		q.Reversed = true
		q.Limit = int(req.Msg.LastN)
	}

	var ops []*v1.Operation
	opCollector := func(op *v1.Operation) error {
		ops = append(ops, op)
		return nil
	}
	err = s.oplog.Query(q, opCollector)
	if err != nil {
		return nil, fmt.Errorf("failed to get operations: %w", err)
	}

	slices.SortFunc(ops, func(i, j *v1.Operation) int {
		if i.Id < j.Id {
			return -1
		}
		return 1
	})

	return connect.NewResponse(&v1.OperationList{
		Operations: ops,
	}), nil
}

func (s *BackrestHandler) IndexSnapshots(ctx context.Context, req *connect.Request[types.StringValue]) (*connect.Response[emptypb.Empty], error) {
	// Ensure the repo is valid before scheduling the task
	repo, err := s.orchestrator.GetRepo(req.Msg.Value)
	if err != nil {
		return nil, fmt.Errorf("failed to get repo %q: %w", req.Msg.Value, err)
	}
	if err := ensureRepoEnabled(repo); err != nil {
		return nil, err
	}

	// Schedule the indexing task
	if err := s.orchestrator.ScheduleTask(tasks.NewOneoffIndexSnapshotsTask(repo, time.Now()), tasks.TaskPriorityInteractive+tasks.TaskPriorityIndexSnapshots); err != nil {
		return nil, fmt.Errorf("failed to schedule indexing task: %w", err)
	}

	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *BackrestHandler) Backup(ctx context.Context, req *connect.Request[v1.BackupRequest]) (*connect.Response[emptypb.Empty], error) {
	plan, err := s.orchestrator.GetPlan(req.Msg.Value)
	if err != nil {
		return nil, err
	}
	if err := ensurePlanEnabled(plan); err != nil {
		return nil, err
	}
	repo, err := s.orchestrator.GetRepo(plan.Repo)
	if err != nil {
		return nil, err
	}
	if err := ensureRepoEnabled(repo); err != nil {
		return nil, err
	}
	if err := s.ensureNotPaused(); err != nil {
		return nil, err
	}
	wait := make(chan struct{})
	if err := s.orchestrator.ScheduleTask(tasks.NewOneoffBackupTask(repo, plan, time.Now(), req.Msg.DryRun), tasks.TaskPriorityInteractive, func(e error) {
		err = e
		close(wait)
	}); err != nil {
		return nil, err
	}
	<-wait
	return connect.NewResponse(&emptypb.Empty{}), err
}

func (s *BackrestHandler) Forget(ctx context.Context, req *connect.Request[v1.ForgetRequest]) (*connect.Response[emptypb.Empty], error) {
	at := time.Now()
	var err error

	repo, err := s.orchestrator.GetRepo(req.Msg.RepoId)
	if err != nil {
		return nil, err
	}
	if err := ensureRepoEnabled(repo); err != nil {
		return nil, err
	}
	if err := s.ensureNotPaused(); err != nil {
		return nil, err
	}

	if req.Msg.SnapshotId != "" && req.Msg.PlanId != "" && req.Msg.RepoId != "" {
		plan, err := s.orchestrator.GetPlan(req.Msg.PlanId)
		if err != nil {
			return nil, err
		}
		if err := ensurePlanEnabled(plan); err != nil {
			return nil, err
		}
		wait := make(chan struct{})
		if err := s.orchestrator.ScheduleTask(
			tasks.NewOneoffForgetSnapshotTask(repo, req.Msg.PlanId, 0, at, req.Msg.SnapshotId),
			tasks.TaskPriorityInteractive+tasks.TaskPriorityForget, func(e error) {
				err = e
				close(wait)
			}); err != nil {
			return nil, err
		}
		<-wait
	} else if req.Msg.RepoId != "" && req.Msg.PlanId != "" {
		plan, err := s.orchestrator.GetPlan(req.Msg.PlanId)
		if err != nil {
			return nil, err
		}
		if err := ensurePlanEnabled(plan); err != nil {
			return nil, err
		}
		wait := make(chan struct{})
		if err := s.orchestrator.ScheduleTask(
			tasks.NewOneoffForgetTask(repo, req.Msg.PlanId, 0, at),
			tasks.TaskPriorityInteractive+tasks.TaskPriorityForget, func(e error) {
				err = e
				close(wait)
			}); err != nil {
			return nil, err
		}
		<-wait
	} else {
		return nil, errors.New("must specify repoId and planId and (optionally) snapshotId")
	}
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s BackrestHandler) DoRepoTask(ctx context.Context, req *connect.Request[v1.DoRepoTaskRequest]) (*connect.Response[emptypb.Empty], error) {
	var task tasks.Task

	repo, err := s.orchestrator.GetRepo(req.Msg.RepoId)
	if err != nil {
		return nil, err
	}
	if err := ensureRepoEnabled(repo); err != nil {
		return nil, err
	}

	priority := tasks.TaskPriorityInteractive
	switch req.Msg.Task {
	case v1.DoRepoTaskRequest_TASK_CHECK:
		task = tasks.NewCheckTask(repo, tasks.PlanForSystemTasks, true)
	case v1.DoRepoTaskRequest_TASK_PRUNE:
		task = tasks.NewPruneTask(repo, tasks.PlanForSystemTasks, true)
		priority |= tasks.TaskPriorityPrune
	case v1.DoRepoTaskRequest_TASK_FORGET:
		if repo.GetForgetPolicy() == nil {
			return nil, fmt.Errorf("repo %q has no forget policy configured", req.Msg.RepoId)
		}
		task = tasks.NewScheduledForgetTask(repo, tasks.PlanForSystemTasks, true)
		priority |= tasks.TaskPriorityForget
	case v1.DoRepoTaskRequest_TASK_STATS:
		task = tasks.NewStatsTask(repo, tasks.PlanForSystemTasks, true)
		priority |= tasks.TaskPriorityStats
	case v1.DoRepoTaskRequest_TASK_INDEX_SNAPSHOTS:
		task = tasks.NewOneoffIndexSnapshotsTask(repo, time.Now())
		priority |= tasks.TaskPriorityIndexSnapshots
	case v1.DoRepoTaskRequest_TASK_UNLOCK:
		repo, err := s.orchestrator.GetRepoOrchestrator(req.Msg.RepoId)
		if err != nil {
			return nil, err
		}
		if err := repo.Unlock(ctx); err != nil {
			return nil, fmt.Errorf("failed to unlock repo %q: %w", req.Msg.RepoId, err)
		}
		return connect.NewResponse(&emptypb.Empty{}), nil
	default:
		return nil, fmt.Errorf("unknown task %v", req.Msg.Task.String())
	}

	if err := s.ensureNotPaused(); err != nil {
		return nil, err
	}

	wait := make(chan struct{})
	if err := s.orchestrator.ScheduleTask(task, priority, func(e error) {
		err = e
		close(wait)
	}); err != nil {
		return nil, err
	}
	<-wait
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *BackrestHandler) Restore(ctx context.Context, req *connect.Request[v1.RestoreSnapshotRequest]) (*connect.Response[emptypb.Empty], error) {
	req.Msg.Target = strings.TrimSpace(req.Msg.Target)
	req.Msg.Path = strings.TrimSpace(req.Msg.Path)

	if req.Msg.Target == "" {
		req.Msg.Target = path.Join(os.Getenv("HOME"), "Downloads", fmt.Sprintf("restic-restore-%v", time.Now().Format("2006-01-02T15-04-05")))
	}
	if req.Msg.Path == "" {
		req.Msg.Path = "/"
	}
	// prevent restoring to a directory that already exists
	if _, err := os.Stat(req.Msg.Target); err == nil {
		return nil, fmt.Errorf("target directory %q already exists", req.Msg.Target)
	}

	repo, err := s.orchestrator.GetRepo(req.Msg.RepoId)
	if err != nil {
		return nil, err
	}
	if err := ensureRepoEnabled(repo); err != nil {
		return nil, err
	}
	if req.Msg.PlanId != "" {
		plan, err := s.orchestrator.GetPlan(req.Msg.PlanId)
		if err != nil {
			return nil, err
		}
		if err := ensurePlanEnabled(plan); err != nil {
			return nil, err
		}
	}
	if err := s.ensureNotPaused(); err != nil {
		return nil, err
	}

	at := time.Now()
	if err := s.orchestrator.ScheduleTask(tasks.NewOneoffRestoreTask(repo, req.Msg.PlanId, 0 /* flowID */, at, req.Msg.SnapshotId, req.Msg.Path, req.Msg.Target), tasks.TaskPriorityInteractive+tasks.TaskPriorityDefault); err != nil {
		return nil, fmt.Errorf("failed to schedule restore task: %w", err)
	}

	return connect.NewResponse(&emptypb.Empty{}), nil
}

func (s *BackrestHandler) RunCommand(ctx context.Context, req *connect.Request[v1.RunCommandRequest]) (*connect.Response[types.Int64Value], error) {
	cfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	repo := config.FindRepo(cfg, req.Msg.RepoId)
	if repo == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("repo %q not found", req.Msg.RepoId))
	}
	if err := ensureRepoEnabled(repo); err != nil {
		return nil, err
	}
	if err := s.ensureNotPaused(); err != nil {
		return nil, err
	}

	// group commands within the last 24 hours (or 256 operations) into the same flow ID
	var flowID int64
	if s.oplog.Query(oplog.Query{}.
		SetInstanceID(cfg.Instance).
		SetRepoGUID(repo.GetGuid()).
		SetLimit(256).
		SetReversed(true), func(op *v1.Operation) error {
		if op.GetOperationRunCommand() != nil && time.Since(time.UnixMilli(op.UnixTimeStartMs)) < 30*time.Minute {
			flowID = op.FlowId
		}
		return nil
	}) != nil {
		return nil, fmt.Errorf("failed to query operations")
	}

	task := tasks.NewOneoffRunCommandTask(repo, tasks.PlanForSystemTasks, flowID, time.Now(), req.Msg.Command)
	st, err := s.orchestrator.CreateUnscheduledTask(task, tasks.TaskPriorityInteractive, time.Now())
	if err != nil {
		return nil, fmt.Errorf("failed to create task: %w", err)
	}
	if err := s.orchestrator.RunTask(context.Background(), st); err != nil {
		return nil, fmt.Errorf("failed to run command: %w", err)
	}

	return connect.NewResponse(&types.Int64Value{Value: st.Op.GetId()}), nil
}

func (s *BackrestHandler) Cancel(ctx context.Context, req *connect.Request[types.Int64Value]) (*connect.Response[emptypb.Empty], error) {
	if err := s.orchestrator.CancelOperation(req.Msg.Value, v1.OperationStatus_STATUS_USER_CANCELLED); err != nil {
		return nil, err
	}

	return connect.NewResponse(&emptypb.Empty{}), nil
}

// SetPaused globally pauses or resumes the orchestrator. Persisting the state in Config means it
// survives a restart. When pausing, tasks already queued are left in place (preserving their
// PENDING oplog entries) and simply won't be dequeued until resumed or the pause expires; the
// caller may additionally request that in-flight tasks be stopped immediately via StopRunning.
func (s *BackrestHandler) SetPaused(ctx context.Context, req *connect.Request[v1.SetPausedRequest]) (*connect.Response[v1.PauseState], error) {
	now := time.Now()

	var pauseState *v1.PauseState
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if req.Msg.Paused {
			var until int64
			if req.Msg.DurationSeconds > 0 {
				until = now.Add(time.Duration(req.Msg.DurationSeconds) * time.Second).UnixMilli()
			}
			cfg.PauseState = &v1.PauseState{
				Paused:            true,
				PausedAtUnixMs:    now.UnixMilli(),
				PausedUntilUnixMs: until,
				Reason:            req.Msg.Reason,
			}
		} else {
			cfg.PauseState = &v1.PauseState{Paused: false}
		}
		cfg.Modno++
		pauseState = cfg.PauseState
		return cfg, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to update pause state: %w", err)
	}

	if req.Msg.Paused && req.Msg.StopRunning {
		// Best-effort ordering: the orchestrator observes this config change asynchronously
		// (via its config-change subscription), so there's a narrow window where a task
		// cancelled here could be rescheduled and start running once more before the run
		// loop's pause gate takes effect. It will stop on the following cycle regardless.
		s.orchestrator.CancelAllRunning(v1.OperationStatus_STATUS_USER_CANCELLED)
	}

	return connect.NewResponse(pauseState), nil
}

// GetActivityStream streams the dashboard's activity panel data: pause state, running/upcoming
// tasks, and throughput samples. It ticks at the sampler's own 1Hz cadence, sending the full
// sample window on the first message and only new samples thereafter. It returns when the client
// disconnects, exactly like GetOperationEvents.
func (s *BackrestHandler) GetActivityStream(ctx context.Context, req *connect.Request[emptypb.Empty], resp *connect.ServerStream[v1.ActivityUpdate]) error {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	var lastSentUnixMs int64
	first := true

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			update, newLastSent, err := s.buildActivityUpdate(lastSentUnixMs, first)
			if err != nil {
				return err
			}
			if err := resp.Send(update); err != nil {
				return err
			}
			lastSentUnixMs = newLastSent
			first = false
		}
	}
}

func (s *BackrestHandler) buildActivityUpdate(sinceUnixMs int64, full bool) (*v1.ActivityUpdate, int64, error) {
	cfg, err := s.config.Get()
	if err != nil {
		return nil, sinceUnixMs, fmt.Errorf("failed to get config: %w", err)
	}

	samples, supported := s.activitySampler.Snapshot()

	newLastSent := sinceUnixMs
	if len(samples) > 0 {
		newLastSent = samples[len(samples)-1].UnixTimeMs
	}

	toSend := samples
	if !full {
		toSend = nil
		for _, sm := range samples {
			if sm.UnixTimeMs > sinceUnixMs {
				toSend = append(toSend, sm)
			}
		}
	}
	pbSamples := make([]*v1.ThroughputSample, 0, len(toSend))
	for _, sm := range toSend {
		pbSamples = append(pbSamples, &v1.ThroughputSample{
			UnixTimeMs:        sm.UnixTimeMs,
			SourceReadBps:     sm.SourceReadBps,
			NetTxBps:          sm.NetTxBps,
			NetRxBps:          sm.NetRxBps,
			ResticCpuCores:    sm.ResticCPUCores,
			BackupProgressBps: sm.BackupProgressBps,
		})
	}

	// Classify over the trailing ~30s of the full window, independent of what's actually being
	// sent to this particular client on this tick.
	classifyWindow := samples
	if len(classifyWindow) > 30 {
		classifyWindow = classifyWindow[len(classifyWindow)-30:]
	}

	running, err := s.getActiveTasks(cfg.Instance)
	if err != nil {
		return nil, sinceUnixMs, err
	}

	return &v1.ActivityUpdate{
		Pause:            cfg.GetPauseState(),
		Running:          running,
		Upcoming:         s.getUpcomingTasks(),
		Samples:          pbSamples,
		MetricsSupported: supported,
		Bottleneck:       bottleneckToProto(activity.Classify(classifyWindow)),
	}, newLastSent, nil
}

func (s *BackrestHandler) getActiveTasks(instance string) ([]*v1.ActiveTask, error) {
	var out []*v1.ActiveTask
	err := s.oplog.Query(oplog.Query{}.SetInstanceID(instance), func(op *v1.Operation) error {
		if op.GetStatus() != v1.OperationStatus_STATUS_INPROGRESS {
			return nil
		}
		out = append(out, &v1.ActiveTask{
			OperationId: op.Id,
			TaskName:    operationTaskName(op),
			PlanId:      op.PlanId,
			RepoId:      op.RepoId,
			StartUnixMs: op.UnixTimeStartMs,
		})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("query running tasks: %w", err)
	}
	return out, nil
}

func (s *BackrestHandler) getUpcomingTasks() []*v1.UpcomingTask {
	upcoming := s.orchestrator.GetUpcomingTasks()
	out := make([]*v1.UpcomingTask, 0, len(upcoming))
	for _, t := range upcoming {
		out = append(out, &v1.UpcomingTask{
			TaskName:    t.TaskName,
			PlanId:      t.PlanID,
			RepoId:      t.RepoID,
			RunAtUnixMs: t.RunAt.UnixMilli(),
			OperationId: t.OpID,
		})
	}
	return out
}

func operationTaskName(op *v1.Operation) string {
	switch op.GetOp().(type) {
	case *v1.Operation_OperationBackup:
		return "backup"
	case *v1.Operation_OperationPrune:
		return "prune"
	case *v1.Operation_OperationCheck:
		return "check"
	case *v1.Operation_OperationForget:
		return "forget"
	case *v1.Operation_OperationRestore:
		return "restore"
	case *v1.Operation_OperationRunCommand:
		return "run command"
	case *v1.Operation_OperationIndexSnapshot:
		return "index snapshots"
	case *v1.Operation_OperationStats:
		return "stats"
	default:
		return "task"
	}
}

func bottleneckToProto(k activity.BottleneckKind) v1.Bottleneck {
	switch k {
	case activity.BottleneckUnconstrained:
		return v1.Bottleneck_BOTTLENECK_UNCONSTRAINED
	case activity.BottleneckCPU:
		return v1.Bottleneck_BOTTLENECK_CPU
	case activity.BottleneckNetwork:
		return v1.Bottleneck_BOTTLENECK_NETWORK
	case activity.BottleneckSourceIO:
		return v1.Bottleneck_BOTTLENECK_SOURCE_IO
	default:
		return v1.Bottleneck_BOTTLENECK_UNKNOWN
	}
}

func (s *BackrestHandler) ClearHistory(ctx context.Context, req *connect.Request[v1.ClearHistoryRequest]) (*connect.Response[emptypb.Empty], error) {
	var err error
	var ids []int64

	opCollector := func(op *v1.Operation) error {
		if !req.Msg.OnlyFailed || op.Status == v1.OperationStatus_STATUS_ERROR {
			ids = append(ids, op.Id)
		}
		return nil
	}

	q, err := protoutil.OpSelectorToQuery(req.Msg.Selector)
	if err != nil {
		return nil, err
	}
	if err := s.oplog.Query(q, opCollector); err != nil {
		return nil, fmt.Errorf("failed to get operations to delete: %w", err)
	}

	if err := s.oplog.Delete(ids...); err != nil {
		return nil, fmt.Errorf("failed to delete operations: %w", err)
	}

	return connect.NewResponse(&emptypb.Empty{}), err
}

func (s *BackrestHandler) GetLogs(ctx context.Context, req *connect.Request[v1.LogDataRequest], resp *connect.ServerStream[types.BytesValue]) error {
	r, err := s.logStore.Open(req.Msg.Ref)
	if err != nil {
		if errors.Is(err, logstore.ErrLogNotFound) {
			resp.Send(&types.BytesValue{
				Value: []byte(fmt.Sprintf("file associated with log %v not found, it may have expired.", req.Msg.GetRef())),
			})
			return nil
		}
		return fmt.Errorf("get log data %v: %w", req.Msg.GetRef(), err)
	}
	go func() {
		<-ctx.Done()
		r.Close()
	}()

	var errChan = make(chan error, 1)
	var sendChan = make(chan []byte, 1)
	var buffer bytes.Buffer
	var bufferMu sync.Mutex

	go func() {
		data := make([]byte, 4*1024)
		for {
			n, err := r.Read(data)
			if n == 0 {
				break
			} else if err != nil && err != io.EOF {
				errChan <- fmt.Errorf("failed to read log data: %w", err)
				close(errChan)
				break
			}
			bufferMu.Lock()
			buffer.Write(data[:n])
			if buffer.Len() > 128*1024 {
				sendChan <- bytes.Clone(buffer.Bytes())
				buffer.Reset()
			}
			bufferMu.Unlock()
		}

		if buffer.Len() > 0 {
			bufferMu.Lock()
			sendChan <- bytes.Clone(buffer.Bytes())
			buffer.Reset()
			bufferMu.Unlock()
		}
		close(sendChan)
	}()

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case data, ok := <-sendChan:
			if !ok {
				return nil
			}
			if err := resp.Send(&types.BytesValue{Value: data}); err != nil {
				bufferMu.Lock()
				buffer.Write(data)
				bufferMu.Unlock()
				return err
			}
		case err := <-errChan:
			return err
		case <-ticker.C:
			bufferMu.Lock()
			if buffer.Len() > 0 {
				if err := resp.Send(&types.BytesValue{Value: bytes.Clone(buffer.Bytes())}); err != nil {
					bufferMu.Unlock()
					return err
				}
				buffer.Reset()
			}
			bufferMu.Unlock()
		}
	}

}

func (s *BackrestHandler) GetDownloadURL(ctx context.Context, req *connect.Request[v1.GetDownloadURLRequest]) (*connect.Response[types.StringValue], error) {
	op, err := s.oplog.Get(req.Msg.OpId)
	if err != nil {
		return nil, fmt.Errorf("failed to get operation %v: %w", req.Msg.OpId, err)
	}

	var opType string
	switch op.Op.(type) {
	case *v1.Operation_OperationIndexSnapshot:
		opType = "snapshot"
	case *v1.Operation_OperationRestore:
		opType = "restore"
	default:
		return nil, fmt.Errorf("operation %v is not a restore or snapshot operation", req.Msg.OpId)
	}

	token, err := signDownloadToken(DownloadTokenPayload{
		OpID:     op.Id,
		Type:     opType,
		FilePath: req.Msg.FilePath,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to generate token: %w", err)
	}
	return connect.NewResponse(&types.StringValue{
		Value: fmt.Sprintf("./download/%s/", token),
	}), nil
}

func (s *BackrestHandler) PathAutocomplete(ctx context.Context, path *connect.Request[types.StringValue]) (*connect.Response[types.StringList], error) {
	ents, err := os.ReadDir(path.Msg.Value)
	if errors.Is(err, os.ErrNotExist) {
		return connect.NewResponse(&types.StringList{}), nil
	} else if err != nil {
		return nil, err
	}

	var paths []string
	for _, ent := range ents {
		paths = append(paths, ent.Name())
	}

	return connect.NewResponse(&types.StringList{Values: paths}), nil
}

const defaultForecastMaxPerTask = 50

// GetScheduleForecast returns, for every enabled plan/repo task, the occurrences its schedule
// would produce within [from_unix_ms, until_unix_ms), so the UI can preview collisions across
// plans without waiting for them to actually happen.
func (s *BackrestHandler) GetScheduleForecast(ctx context.Context, req *connect.Request[v1.ScheduleForecastRequest]) (*connect.Response[v1.ScheduleForecastResponse], error) {
	cfg, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}
	if req.Msg.UntilUnixMs == 0 {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("until_unix_ms is required"))
	}

	from := time.Now()
	if req.Msg.FromUnixMs != 0 {
		from = time.UnixMilli(req.Msg.FromUnixMs)
	}
	until := time.UnixMilli(req.Msg.UntilUnixMs)

	maxPerTask := int(req.Msg.MaxPerTask)
	if maxPerTask <= 0 {
		maxPerTask = defaultForecastMaxPerTask
	}

	repoByID := map[string]*v1.Repo{}
	for _, r := range cfg.Repos {
		repoByID[r.Id] = r
	}

	var tasks []*v1.ForecastedTask
	addTask := func(taskName, taskType, planID, repoID string, sched *v1.Schedule, lastRan time.Time) {
		occ := protoutil.ForecastSchedule(sched, lastRan, from, until, maxPerTask)
		if len(occ) == 0 {
			return
		}
		occMs := make([]int64, len(occ))
		for i, t := range occ {
			occMs[i] = t.UnixMilli()
		}
		tasks = append(tasks, &v1.ForecastedTask{
			TaskName:          taskName,
			TaskType:          taskType,
			PlanId:            planID,
			RepoId:            repoID,
			OccurrencesUnixMs: occMs,
		})
	}

	isBackupOp := func(op *v1.Operation) bool {
		b, ok := op.Op.(*v1.Operation_OperationBackup)
		return ok && !b.OperationBackup.GetDryRun()
	}

	for _, plan := range cfg.Plans {
		if plan.GetDisabled() || plan.Schedule == nil {
			continue
		}
		repo := repoByID[plan.Repo]
		if repo == nil || repo.GetDisabled() {
			continue
		}
		lastRan := s.lastCompletedOpTime(cfg.Instance, repo.GetGuid(), plan.Id, isBackupOp, true)
		addTask(fmt.Sprintf("backup for plan %q", plan.Id), "backup", plan.Id, repo.Id, plan.Schedule, lastRan)
	}

	for _, repo := range cfg.Repos {
		if repo.GetDisabled() || repo.GetOriginInstanceId() != "" {
			continue
		}
		isPruneOp := func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationPrune); return ok }
		isCheckOp := func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationCheck); return ok }
		isForgetOp := func(op *v1.Operation) bool { _, ok := op.Op.(*v1.Operation_OperationForget); return ok }

		if sched := repo.GetPrunePolicy().GetSchedule(); sched != nil {
			lastRan := s.lastCompletedOpTime(cfg.Instance, repo.GetGuid(), "", isPruneOp, false)
			addTask(fmt.Sprintf("prune repo %q", repo.Id), "prune", "", repo.Id, sched, lastRan)
		}
		if sched := repo.GetCheckPolicy().GetSchedule(); sched != nil {
			lastRan := s.lastCompletedOpTime(cfg.Instance, repo.GetGuid(), "", isCheckOp, false)
			addTask(fmt.Sprintf("check for repo %q", repo.Id), "check", "", repo.Id, sched, lastRan)
		}
		if sched := repo.GetForgetPolicy().GetSchedule(); sched != nil {
			lastRan := s.lastCompletedOpTime(cfg.Instance, repo.GetGuid(), "", isForgetOp, false)
			addTask(fmt.Sprintf("scheduled forget for repo %q", repo.Id), "forget", "", repo.Id, sched, lastRan)
		}
	}

	return connect.NewResponse(&v1.ScheduleForecastResponse{Tasks: tasks}), nil
}

// lastCompletedOpTime mirrors the lastRan derivation each scheduled task's own Next() method
// uses (see BackupTask/PruneTask/CheckTask/ScheduledForgetTask), so forecasts start from the same
// baseline the real orchestrator would use. alwaysDefaultToNow matches BackupTask (defaults to
// "now" whenever no matching op is found); the repo-policy tasks instead only default to "now"
// when no backup has ever run either, otherwise they stay at the zero time (i.e. "overdue now").
func (s *BackrestHandler) lastCompletedOpTime(instance, repoGUID, planID string, matchOp func(*v1.Operation) bool, alwaysDefaultToNow bool) time.Time {
	var lastRan time.Time
	var foundBackup bool
	q := oplog.Query{}.SetInstanceID(instance).SetRepoGUID(repoGUID).SetReversed(true)
	if planID != "" {
		q = q.SetPlanID(planID)
	}
	s.oplog.Query(q, func(op *v1.Operation) error {
		if op.Status == v1.OperationStatus_STATUS_PENDING || op.Status == v1.OperationStatus_STATUS_SYSTEM_CANCELLED {
			return nil
		}
		if matchOp(op) && op.UnixTimeEndMs != 0 {
			lastRan = time.UnixMilli(op.UnixTimeEndMs)
			return oplog.ErrStopIteration
		}
		if _, ok := op.Op.(*v1.Operation_OperationBackup); ok {
			foundBackup = true
		}
		return nil
	})
	if lastRan.IsZero() && (alwaysDefaultToNow || !foundBackup) {
		lastRan = time.Now()
	}
	return lastRan
}

func (s *BackrestHandler) GetSummaryDashboard(ctx context.Context, req *connect.Request[emptypb.Empty]) (*connect.Response[v1.SummaryDashboardResponse], error) {
	config, err := s.config.Get()
	if err != nil {
		return nil, fmt.Errorf("failed to get config: %w", err)
	}

	generateSummaryHelper := func(id string, q oplog.Query) (*v1.SummaryDashboardResponse_Summary, error) {
		var backupsExamined int64
		var bytesScanned30 int64
		var bytesAdded30 int64
		var backupsFailed30 int64
		var backupsSuccess30 int64
		var backupsWarning30 int64
		var nextBackupTime int64
		backupChart := &v1.SummaryDashboardResponse_BackupChart{}

		s.oplog.Query(q, func(op *v1.Operation) error {
			t := time.UnixMilli(op.UnixTimeStartMs)

			if backupOp := op.GetOperationBackup(); backupOp != nil {
				if time.Since(t) > 30*24*time.Hour {
					return oplog.ErrStopIteration
				} else if op.GetStatus() == v1.OperationStatus_STATUS_PENDING {
					nextBackupTime = op.UnixTimeStartMs
					return nil
				}
				backupsExamined++

				if op.Status == v1.OperationStatus_STATUS_SUCCESS {
					backupsSuccess30++
				} else if op.Status == v1.OperationStatus_STATUS_ERROR {
					backupsFailed30++
				} else if op.Status == v1.OperationStatus_STATUS_WARNING {
					backupsWarning30++
				}

				if summary := backupOp.GetLastStatus().GetSummary(); summary != nil {
					bytesScanned30 += summary.TotalBytesProcessed
					bytesAdded30 += summary.DataAdded
				}

				// recent backups chart
				if len(backupChart.TimestampMs) < 60 { // only include the latest 90 backups in the chart
					duration := op.UnixTimeEndMs - op.UnixTimeStartMs
					if duration <= 1000 {
						duration = 1000
					}

					backupChart.FlowId = append(backupChart.FlowId, op.FlowId)
					backupChart.TimestampMs = append(backupChart.TimestampMs, op.UnixTimeStartMs)
					backupChart.DurationMs = append(backupChart.DurationMs, duration)
					backupChart.Status = append(backupChart.Status, op.Status)
					backupChart.BytesAdded = append(backupChart.BytesAdded, backupOp.GetLastStatus().GetSummary().GetDataAdded())
				}
			}

			return nil
		})

		if backupsExamined == 0 {
			backupsExamined = 1 // prevent division by zero for avg calculations
		}

		return &v1.SummaryDashboardResponse_Summary{
			Id:                        id,
			BytesScannedLast_30Days:   bytesScanned30,
			BytesAddedLast_30Days:     bytesAdded30,
			BackupsFailed_30Days:      backupsFailed30,
			BackupsWarningLast_30Days: backupsWarning30,
			BackupsSuccessLast_30Days: backupsSuccess30,
			BytesScannedAvg:           bytesScanned30 / backupsExamined,
			BytesAddedAvg:             bytesAdded30 / backupsExamined,
			NextBackupTimeMs:          nextBackupTime,
			RecentBackups:             backupChart,
		}, nil
	}

	response := &v1.SummaryDashboardResponse{
		ConfigPath: env.ConfigFilePath(),
		DataPath:   env.DataDir(),
	}

	for _, repo := range config.Repos {
		resp, err := generateSummaryHelper(repo.Id, oplog.Query{}.
			SetInstanceID(config.Instance).
			SetRepoGUID(repo.GetGuid()).
			SetReversed(true).
			SetLimit(1000))
		if err != nil {
			return nil, fmt.Errorf("summary for repo %q: %w", repo.Id, err)
		}

		response.RepoSummaries = append(response.RepoSummaries, resp)
	}

	for _, plan := range config.Plans {
		resp, err := generateSummaryHelper(plan.Id, oplog.Query{}.
			SetInstanceID(config.Instance).
			SetPlanID(plan.Id).
			SetReversed(true).
			SetLimit(1000))
		if err != nil {
			return nil, fmt.Errorf("summary for plan %q: %w", plan.Id, err)
		}

		response.PlanSummaries = append(response.PlanSummaries, resp)
	}

	return connect.NewResponse(response), nil
}

func (s *BackrestHandler) GeneratePairingToken(ctx context.Context, req *connect.Request[v1.GeneratePairingTokenRequest]) (*connect.Response[v1.GeneratePairingTokenResponse], error) {
	// Generate the one-time secret before taking the lock.
	secret, err := cryptoutil.GeneratePairingSecret()
	if err != nil {
		return nil, fmt.Errorf("failed to generate pairing secret: %w", err)
	}

	now := time.Now().Unix()
	var expiresAt int64
	if req.Msg.TtlSeconds > 0 {
		expiresAt = now + req.Msg.TtlSeconds
	}

	var tokenStr string
	if err := s.config.Transform(func(cfg *v1.Config) (*v1.Config, error) {
		if cfg.Instance == "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("instance name must be set before generating pairing tokens"))
		}

		identity := cfg.GetMultihost().GetIdentity()
		if identity == nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("multihost identity must be configured before generating pairing tokens"))
		}

		cfg.Multihost.PairingTokens = append(cfg.Multihost.PairingTokens, &v1.Multihost_PairingToken{
			Secret:        secret,
			Label:         req.Msg.Label,
			CreatedAtUnix: now,
			ExpiresAtUnix: expiresAt,
			MaxUses:       req.Msg.MaxUses,
			Uses:          0,
			Permissions:   req.Msg.Permissions,
		})
		cfg.Modno++

		tokenStr = cryptoutil.FormatPairingToken(identity.Keyid, secret, cfg.Instance)
		return cfg, nil
	}); err != nil {
		return nil, fmt.Errorf("failed to save pairing token: %w", err)
	}

	return connect.NewResponse(&v1.GeneratePairingTokenResponse{
		Token: tokenStr,
	}), nil
}

func sanitizeRepoFlags(repo *v1.Repo) {
	for i, flag := range repo.Flags {
		if strings.HasPrefix(flag, "--option=sftp.args=") {
			repo.Flags[i] = strings.ReplaceAll(flag, "-i @", "-i ")
		}
	}
}
