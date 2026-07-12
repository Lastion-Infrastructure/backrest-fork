package mqttstatus

import (
	"fmt"
	"strconv"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/oplog"
)

const metricLookback = 30 * 24 * time.Hour

type backupMetrics struct {
	Latest          *v1.Operation
	Successes30Days int64
	Warnings30Days  int64
	Failures30Days  int64
	BytesScanned30  int64
	BytesAdded30    int64
}

func collectBackupMetrics(log *oplog.OpLog, instanceID, planID string, now time.Time) (backupMetrics, error) {
	metrics := backupMetrics{}
	cutoff := now.Add(-metricLookback)
	query := oplog.Query{}.
		SetInstanceID(instanceID).
		SetPlanID(planID).
		SetReversed(true).
		SetLimit(1000)

	err := log.Query(query, func(op *v1.Operation) error {
		backup := op.GetOperationBackup()
		if backup == nil || backup.GetDryRun() || !completedBackupStatus(op.GetStatus()) {
			return nil
		}
		if metrics.Latest == nil {
			metrics.Latest = op
		}
		if time.UnixMilli(op.GetUnixTimeStartMs()).Before(cutoff) {
			return oplog.ErrStopIteration
		}
		switch op.GetStatus() {
		case v1.OperationStatus_STATUS_SUCCESS:
			metrics.Successes30Days++
		case v1.OperationStatus_STATUS_WARNING:
			metrics.Warnings30Days++
		case v1.OperationStatus_STATUS_ERROR:
			metrics.Failures30Days++
		}
		if summary := backup.GetLastStatus().GetSummary(); summary != nil {
			metrics.BytesScanned30 += summary.GetTotalBytesProcessed()
			metrics.BytesAdded30 += summary.GetDataAdded()
		}
		return nil
	})
	return metrics, err
}

func completedBackupStatus(status v1.OperationStatus) bool {
	return status == v1.OperationStatus_STATUS_SUCCESS ||
		status == v1.OperationStatus_STATUS_WARNING ||
		status == v1.OperationStatus_STATUS_ERROR
}

func (m *backupMetrics) add(other backupMetrics) {
	m.Successes30Days += other.Successes30Days
	m.Warnings30Days += other.Warnings30Days
	m.Failures30Days += other.Failures30Days
	m.BytesScanned30 += other.BytesScanned30
	m.BytesAdded30 += other.BytesAdded30
}

func latestMetricValues(metrics backupMetrics) map[string]string {
	values := map[string]string{
		"last_backup_completed":        "unknown",
		"last_backup_duration_seconds": "unknown",
		"last_backup_bytes_scanned":    "unknown",
		"last_backup_bytes_added":      "unknown",
		"last_backup_file_warnings":    "unknown",
	}
	if metrics.Latest == nil {
		return values
	}
	completedAt := metrics.Latest.GetUnixTimeEndMs()
	if completedAt > 0 {
		values["last_backup_completed"] = time.UnixMilli(completedAt).UTC().Format(time.RFC3339)
	}
	if duration := completedAt - metrics.Latest.GetUnixTimeStartMs(); duration > 0 {
		values["last_backup_duration_seconds"] = strconv.FormatInt(duration/1000, 10)
	}
	backup := metrics.Latest.GetOperationBackup()
	values["last_backup_file_warnings"] = strconv.Itoa(len(backup.GetErrors()))
	if summary := backup.GetLastStatus().GetSummary(); summary != nil {
		values["last_backup_bytes_scanned"] = strconv.FormatInt(summary.GetTotalBytesProcessed(), 10)
		values["last_backup_bytes_added"] = strconv.FormatInt(summary.GetDataAdded(), 10)
	}
	return values
}

func rollingMetricValues(metrics backupMetrics) map[string]string {
	return map[string]string{
		"bytes_scanned_30d":   strconv.FormatInt(metrics.BytesScanned30, 10),
		"bytes_added_30d":     strconv.FormatInt(metrics.BytesAdded30, 10),
		"backups_success_30d": fmt.Sprint(metrics.Successes30Days),
		"backups_warning_30d": fmt.Sprint(metrics.Warnings30Days),
		"backups_failed_30d":  fmt.Sprint(metrics.Failures30Days),
	}
}
