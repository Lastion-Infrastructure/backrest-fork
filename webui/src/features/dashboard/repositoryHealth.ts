import { OperationStatus } from "../../../gen/ts/v1/operations_pb";

export type HealthStatus = "healthy" | "warning" | "failed" | "noData";

type BackupHistory = {
  flowId: readonly bigint[];
  timestampMs: readonly bigint[];
  durationMs: readonly bigint[];
  status: readonly OperationStatus[];
  bytesAdded: readonly bigint[];
};

export type HealthDay = {
  key: string;
  date: Date;
  backup?: {
    timestampMs: number;
    durationMs: number;
    bytesAdded: number;
    status: HealthStatus;
    operationStatus: OperationStatus;
    flowId: number;
  };
};

type TerminalBackup = NonNullable<HealthDay["backup"]>;

export const classifyHealthStatus = (
  status: OperationStatus,
): HealthStatus | undefined => {
  if (status === OperationStatus.STATUS_SUCCESS) return "healthy";
  if (
    status === OperationStatus.STATUS_WARNING ||
    status === OperationStatus.STATUS_USER_CANCELLED
  )
    return "warning";
  if (
    status === OperationStatus.STATUS_ERROR ||
    status === OperationStatus.STATUS_SYSTEM_CANCELLED
  )
    return "failed";
  return undefined;
};

const localDayKey = (date: Date) =>
  `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, "0")}-${String(date.getDate()).padStart(2, "0")}`;

export const buildRepositoryHealth = (
  repos: readonly {
    id: string;
    disabled?: boolean;
    originInstanceId?: string;
  }[],
  summaries: readonly { id: string; recentBackups?: BackupHistory }[],
  now = new Date(),
) => {
  const summaryById = new Map(
    summaries.map((summary) => [summary.id, summary]),
  );
  const today = new Date(now.getFullYear(), now.getMonth(), now.getDate());
  const dates = Array.from({ length: 30 }, (_, index) => {
    const date = new Date(today);
    date.setDate(today.getDate() - 29 + index);
    return date;
  });
  const visibleDays = new Set(dates.map(localDayKey));

  return repos
    .filter((repo) => !repo.disabled && !repo.originInstanceId)
    .map((repo) => {
      const latestByDay = new Map<string, TerminalBackup>();
      let latestTerminal: TerminalBackup | undefined;
      const history = summaryById.get(repo.id)?.recentBackups;
      if (history) {
        for (let index = 0; index < history.timestampMs.length; index++) {
          const status = classifyHealthStatus(history.status[index]);
          const timestampMs = Number(history.timestampMs[index]);
          if (!status || !timestampMs) continue;
          const key = localDayKey(new Date(timestampMs));
          const previous = latestByDay.get(key);
          const backup = {
            timestampMs,
            status,
            operationStatus: history.status[index],
            flowId: Number(history.flowId[index] ?? 0),
            durationMs: Number(history.durationMs[index] ?? 0),
            bytesAdded: Number(history.bytesAdded[index] ?? 0),
          };
          if (!latestTerminal || latestTerminal.timestampMs < timestampMs) {
            latestTerminal = backup;
          }
          if (
            visibleDays.has(key) &&
            (!previous || previous.timestampMs < timestampMs)
          ) {
            latestByDay.set(key, backup);
          }
        }
      }
      const days = dates.map((date) => {
        const key = localDayKey(date);
        return { key, date, backup: latestByDay.get(key) };
      });
      return {
        id: repo.id,
        status: latestTerminal?.status ?? ("noData" as HealthStatus),
        days,
      };
    });
};
