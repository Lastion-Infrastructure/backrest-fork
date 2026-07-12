package mqttstatus

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
	"github.com/garethgeorge/backrest/internal/oplog/memstore"
)

func TestCollectBackupMetrics(t *testing.T) {
	now := time.Date(2026, 7, 12, 12, 0, 0, 0, time.UTC)
	log, err := oplog.NewOpLog(memstore.NewMemStore())
	if err != nil {
		t.Fatal(err)
	}
	operations := []*v1.Operation{
		backupOperation("plan-a", "instance-a", now.Add(-31*24*time.Hour), v1.OperationStatus_STATUS_SUCCESS, 10, 1, false),
		backupOperation("plan-a", "instance-a", now.Add(-3*time.Hour), v1.OperationStatus_STATUS_SUCCESS, 100, 10, false),
		backupOperation("plan-a", "instance-a", now.Add(-2*time.Hour), v1.OperationStatus_STATUS_WARNING, 200, 20, false),
		backupOperation("plan-a", "instance-a", now.Add(-time.Hour), v1.OperationStatus_STATUS_ERROR, 0, 0, false),
		backupOperation("plan-a", "instance-a", now.Add(-30*time.Minute), v1.OperationStatus_STATUS_SUCCESS, 500, 50, true),
		backupOperation("plan-a", "other-instance", now.Add(-20*time.Minute), v1.OperationStatus_STATUS_SUCCESS, 900, 90, false),
	}
	if err := log.Add(operations...); err != nil {
		t.Fatal(err)
	}

	metrics, err := collectBackupMetrics(log, "instance-a", "plan-a", now)
	if err != nil {
		t.Fatal(err)
	}
	if metrics.Successes30Days != 1 || metrics.Warnings30Days != 1 || metrics.Failures30Days != 1 {
		t.Fatalf("unexpected outcome counts: %+v", metrics)
	}
	if metrics.BytesScanned30 != 300 || metrics.BytesAdded30 != 30 {
		t.Fatalf("unexpected byte totals: %+v", metrics)
	}
	if metrics.Latest == nil || metrics.Latest.GetStatus() != v1.OperationStatus_STATUS_ERROR {
		t.Fatalf("latest backup = %+v", metrics.Latest)
	}
	values := latestMetricValues(metrics)
	if values["last_backup_bytes_scanned"] != "unknown" || values["last_backup_file_warnings"] != "0" {
		t.Fatalf("unexpected latest values: %#v", values)
	}
}

func TestLatestMetricValuesWithoutBackups(t *testing.T) {
	values := latestMetricValues(backupMetrics{})
	for metric, value := range values {
		if value != "unknown" {
			t.Errorf("%s = %q, want unknown", metric, value)
		}
	}
}

func TestMetricDiscovery(t *testing.T) {
	discovery := metricDiscovery(
		"backrest", "Plan photos Last backup bytes added", "backrest/plan/photos/metrics/last_backup_bytes_added/state", "backrest", "plan_photos_last_backup_bytes_added", metricMetadata("last_backup_bytes_added"),
	)
	if discovery["unit_of_measurement"] != "B" || discovery["device_class"] != "data_size" || discovery["state_class"] != "measurement" {
		t.Fatalf("unexpected discovery metadata: %#v", discovery)
	}
	if discovery["unique_id"] != "backrest_plan_photos_last_backup_bytes_added" {
		t.Fatalf("unexpected unique id: %v", discovery["unique_id"])
	}
	if metricMetadata("backups_success_30d").StateClass != "measurement" {
		t.Fatal("rolling backup counts must be Home Assistant measurements")
	}
}

func backupOperation(planID, instanceID string, start time.Time, status v1.OperationStatus, scanned, added int64, dryRun bool) *v1.Operation {
	backup := &v1.OperationBackup{DryRun: dryRun}
	if status != v1.OperationStatus_STATUS_ERROR {
		backup.LastStatus = &v1.BackupProgressEntry{Entry: &v1.BackupProgressEntry_Summary{Summary: &v1.BackupProgressSummary{
			TotalBytesProcessed: scanned,
			DataAdded:           added,
		}}}
	}
	return &v1.Operation{
		PlanId:          planID,
		InstanceId:      instanceID,
		RepoId:          "repo-a",
		RepoGuid:        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Status:          status,
		UnixTimeStartMs: start.UnixMilli(),
		UnixTimeEndMs:   start.Add(2 * time.Minute).UnixMilli(),
		Op:              &v1.Operation_OperationBackup{OperationBackup: backup},
	}
}
