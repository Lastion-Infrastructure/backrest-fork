package health

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
)

const testRepoGUID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestEvaluate(t *testing.T) {
	now := time.Date(2026, time.July, 12, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		disabled   bool
		operations []*v1.Operation
		wantStatus string
		wantCount  int
	}{
		{
			name:       "no prior runs is healthy",
			wantStatus: "ok",
			wantCount:  1,
		},
		{
			name:     "disabled plan is ignored",
			disabled: true,
			operations: []*v1.Operation{
				backupOperation(v1.OperationStatus_STATUS_ERROR, now.Add(-time.Hour), now.Add(-30*time.Minute)),
			},
			wantStatus: "ok",
			wantCount:  0,
		},
		{
			name: "latest completed error is unhealthy even with pending run",
			operations: []*v1.Operation{
				backupOperation(v1.OperationStatus_STATUS_ERROR, now.Add(-2*time.Hour), now.Add(-time.Hour)),
				backupOperation(v1.OperationStatus_STATUS_PENDING, now.Add(time.Hour), time.Time{}),
			},
			wantStatus: "unhealthy",
			wantCount:  1,
		},
		{
			name: "overdue pending run is unhealthy",
			operations: []*v1.Operation{
				backupOperation(v1.OperationStatus_STATUS_SUCCESS, now.Add(-3*time.Hour), now.Add(-2*time.Hour)),
				backupOperation(v1.OperationStatus_STATUS_PENDING, now.Add(-2*time.Hour), time.Time{}),
			},
			wantStatus: "unhealthy",
			wantCount:  1,
		},
		{
			name: "warning is reported but healthy",
			operations: []*v1.Operation{
				backupOperation(v1.OperationStatus_STATUS_WARNING, now.Add(-time.Hour), now.Add(-30*time.Minute)),
			},
			wantStatus: "ok",
			wantCount:  1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := memstore.NewMemStore()
			log, err := oplog.NewOpLog(store)
			if err != nil {
				t.Fatal(err)
			}
			for _, op := range tc.operations {
				if err := log.Add(op); err != nil {
					t.Fatal(err)
				}
			}

			cfg := testConfig(tc.disabled)
			report := Evaluate(cfg, log, now)
			if report.Status != tc.wantStatus {
				t.Fatalf("status = %q, want %q; report: %+v", report.Status, tc.wantStatus, report)
			}
			if len(report.Resources) != tc.wantCount {
				t.Fatalf("resource count = %d, want %d", len(report.Resources), tc.wantCount)
			}
		})
	}
}

func testConfig(disabled bool) *v1.Config {
	return &v1.Config{
		Instance: "test-instance",
		Repos: []*v1.Repo{{
			Id:   "repo",
			Guid: testRepoGUID,
		}},
		Plans: []*v1.Plan{{
			Id:       "plan",
			Repo:     "repo",
			Disabled: disabled,
			Schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
			},
		}},
		AdvancedHealth: &v1.AdvancedHealth{},
	}
}

func backupOperation(status v1.OperationStatus, start, end time.Time) *v1.Operation {
	op := &v1.Operation{
		InstanceId:      "test-instance",
		RepoId:          "repo",
		RepoGuid:        testRepoGUID,
		PlanId:          "plan",
		Status:          status,
		UnixTimeStartMs: start.UnixMilli(),
		Op: &v1.Operation_OperationBackup{
			OperationBackup: &v1.OperationBackup{},
		},
	}
	if !end.IsZero() {
		op.UnixTimeEndMs = end.UnixMilli()
	}
	return op
}
