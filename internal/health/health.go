package health

import (
	"errors"
	"fmt"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/protoutil"
)

type Resource struct {
	Type              string `json:"type"`
	ID                string `json:"id"`
	RepoID            string `json:"repoId,omitempty"`
	PlanID            string `json:"planId,omitempty"`
	Status            string `json:"status"`
	Reason            string `json:"reason,omitempty"`
	LastStatus        string `json:"lastStatus,omitempty"`
	LastRunUnixMs     int64  `json:"lastRunUnixMs,omitempty"`
	NextRunUnixMs     int64  `json:"nextRunUnixMs,omitempty"`
	OverdueGraceSec   int64  `json:"overdueGraceSeconds,omitempty"`
	LatestOperationID int64  `json:"latestOperationId,omitempty"`
}

type Report struct {
	Status    string     `json:"status"`
	CheckedAt string     `json:"checkedAt"`
	Resources []Resource `json:"resources"`
}

func Evaluate(cfg *v1.Config, log *oplog.OpLog, now time.Time) Report {
	report := Report{
		Status:    "ok",
		CheckedAt: now.UTC().Format(time.RFC3339),
	}

	repoByID := make(map[string]*v1.Repo, len(cfg.GetRepos()))
	for _, repo := range cfg.GetRepos() {
		repoByID[repo.GetId()] = repo
	}

	for _, plan := range cfg.GetPlans() {
		repo := repoByID[plan.GetRepo()]
		if repo == nil || repo.GetDisabled() || plan.GetDisabled() || !scheduleEnabled(plan.GetSchedule()) {
			continue
		}
		res := evaluatePlan(cfg, log, now, repo, plan)
		report.Resources = append(report.Resources, res)
		if res.Status == "unhealthy" {
			report.Status = "unhealthy"
		}
	}

	for _, repo := range cfg.GetRepos() {
		if repo.GetDisabled() || repo.GetOriginInstanceId() != "" {
			continue
		}
		for _, res := range evaluateRepoSchedules(cfg, log, now, repo) {
			report.Resources = append(report.Resources, res)
			if res.Status == "unhealthy" {
				report.Status = "unhealthy"
			}
		}
	}

	return report
}

func evaluatePlan(cfg *v1.Config, log *oplog.OpLog, now time.Time, repo *v1.Repo, plan *v1.Plan) Resource {
	res := baseResource("plan", plan.GetId(), repo.GetId(), plan.GetId(), plan.GetSchedule(), cfg)
	state := latestOperations(log, oplog.Query{}.
		SetInstanceID(cfg.GetInstance()).
		SetRepoGUID(repo.GetGuid()).
		SetPlanID(plan.GetId()).
		SetReversed(true).
		SetLimit(1000), func(op *v1.Operation) bool {
		backup := op.GetOperationBackup()
		return backup != nil && !backup.GetDryRun()
	})
	return finishResource(res, state, plan.GetSchedule(), now)
}

func evaluateRepoSchedules(cfg *v1.Config, log *oplog.OpLog, now time.Time, repo *v1.Repo) []Resource {
	var out []Resource
	if scheduleEnabled(repo.GetPrunePolicy().GetSchedule()) {
		out = append(out, evaluateRepoTask(cfg, log, now, repo, "repo_prune", "prune", repo.GetPrunePolicy().GetSchedule(), func(op *v1.Operation) bool {
			return op.GetOperationPrune() != nil
		}))
	}
	if scheduleEnabled(repo.GetCheckPolicy().GetSchedule()) {
		out = append(out, evaluateRepoTask(cfg, log, now, repo, "repo_check", "check", repo.GetCheckPolicy().GetSchedule(), func(op *v1.Operation) bool {
			return op.GetOperationCheck() != nil
		}))
	}
	if scheduleEnabled(repo.GetForgetPolicy().GetSchedule()) {
		out = append(out, evaluateRepoTask(cfg, log, now, repo, "repo_forget", "forget", repo.GetForgetPolicy().GetSchedule(), func(op *v1.Operation) bool {
			return op.GetOperationForget() != nil
		}))
	}
	return out
}

func evaluateRepoTask(cfg *v1.Config, log *oplog.OpLog, now time.Time, repo *v1.Repo, typ, suffix string, sched *v1.Schedule, match func(*v1.Operation) bool) Resource {
	res := baseResource(typ, repo.GetId()+":"+suffix, repo.GetId(), "", sched, cfg)
	state := latestOperations(log, oplog.Query{}.
		SetInstanceID(cfg.GetInstance()).
		SetRepoGUID(repo.GetGuid()).
		SetReversed(true).
		SetLimit(1000), match)
	return finishResource(res, state, sched, now)
}

func baseResource(typ, id, repoID, planID string, sched *v1.Schedule, cfg *v1.Config) Resource {
	return Resource{
		Type:            typ,
		ID:              id,
		RepoID:          repoID,
		PlanID:          planID,
		Status:          "ok",
		OverdueGraceSec: int64(overdueGrace(sched, cfg).Seconds()),
	}
}

func finishResource(res Resource, state operationState, sched *v1.Schedule, now time.Time) Resource {
	lastRan := now
	if op := state.completed; op != nil {
		res.LatestOperationID = op.GetId()
		res.LastStatus = op.GetStatus().String()
		res.LastRunUnixMs = op.GetUnixTimeEndMs()
		if res.LastRunUnixMs == 0 {
			res.LastRunUnixMs = op.GetUnixTimeStartMs()
		}
		lastRan = time.UnixMilli(res.LastRunUnixMs)
		switch op.GetStatus() {
		case v1.OperationStatus_STATUS_ERROR:
			res.Status = "unhealthy"
			res.Reason = "latest completed operation failed"
		case v1.OperationStatus_STATUS_WARNING:
			res.Status = "warning"
			res.Reason = "latest completed operation has warnings"
		}
	}

	if op := state.active; op != nil {
		res.LatestOperationID = op.GetId()
		res.NextRunUnixMs = op.GetUnixTimeStartMs()
		switch op.GetStatus() {
		case v1.OperationStatus_STATUS_INPROGRESS:
			if res.Status == "ok" {
				res.Status = "running"
			}
		case v1.OperationStatus_STATUS_PENDING:
			if res.Status == "ok" {
				res.Status = "pending"
			}
			nextRun := time.UnixMilli(op.GetUnixTimeStartMs())
			if now.After(nextRun.Add(time.Duration(res.OverdueGraceSec) * time.Second)) {
				res.Status = "unhealthy"
				res.Reason = fmt.Sprintf("scheduled run is overdue since %s", nextRun.UTC().Format(time.RFC3339))
			}
		}
		return res
	}

	nextRun, err := protoutil.ResolveSchedule(sched, lastRan, now)
	if err == nil {
		res.NextRunUnixMs = nextRun.UnixMilli()
		if state.completed != nil && now.After(nextRun.Add(time.Duration(res.OverdueGraceSec)*time.Second)) {
			res.Status = "unhealthy"
			res.Reason = fmt.Sprintf("next run is overdue since %s", nextRun.UTC().Format(time.RFC3339))
		}
	} else if !errors.Is(err, protoutil.ErrScheduleDisabled) {
		res.Status = "unhealthy"
		res.Reason = fmt.Sprintf("schedule cannot be resolved: %v", err)
	}
	return res
}

type operationState struct {
	active    *v1.Operation
	completed *v1.Operation
}

func latestOperations(log *oplog.OpLog, q oplog.Query, match func(*v1.Operation) bool) operationState {
	var state operationState
	_ = log.Query(q, func(op *v1.Operation) error {
		if !match(op) {
			return nil
		}
		switch op.GetStatus() {
		case v1.OperationStatus_STATUS_PENDING, v1.OperationStatus_STATUS_INPROGRESS:
			if state.active == nil {
				state.active = op
			}
		default:
			if state.completed == nil {
				state.completed = op
			}
		}
		if state.active != nil && state.completed != nil {
			return oplog.ErrStopIteration
		}
		return nil
	})
	return state
}

func scheduleEnabled(sched *v1.Schedule) bool {
	if sched == nil {
		return false
	}
	_, disabled := sched.GetSchedule().(*v1.Schedule_Disabled)
	return !disabled
}

func overdueGrace(sched *v1.Schedule, cfg *v1.Config) time.Duration {
	if cfg.GetAdvancedHealth().GetOverdueGraceSeconds() > 0 {
		return time.Duration(cfg.GetAdvancedHealth().GetOverdueGraceSeconds()) * time.Second
	}

	var grace time.Duration
	switch s := sched.GetSchedule().(type) {
	case *v1.Schedule_MaxFrequencyHours:
		grace = time.Duration(s.MaxFrequencyHours) * time.Hour / 4
	case *v1.Schedule_MaxFrequencyDays:
		grace = time.Duration(s.MaxFrequencyDays) * 24 * time.Hour / 4
	default:
		grace = time.Hour
	}
	if grace < time.Hour {
		return time.Hour
	}
	if grace > 24*time.Hour {
		return 24 * time.Hour
	}
	return grace
}
