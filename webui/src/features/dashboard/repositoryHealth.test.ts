import assert from "node:assert/strict";
import test from "node:test";
import { OperationStatus as S } from "../../../gen/ts/v1/operations_pb";
import {
  buildRepositoryHealth,
  classifyHealthStatus,
} from "./repositoryHealth";

const history = (entries: { time: Date; status: S; duration?: number }[]) => ({
  flowId: entries.map((_, index) => BigInt(index + 1)),
  timestampMs: entries.map((entry) => BigInt(entry.time.getTime())),
  status: entries.map((entry) => entry.status),
  durationMs: entries.map((entry) => BigInt(entry.duration ?? 0)),
  bytesAdded: entries.map(() => 0n),
});

test("classifies terminal statuses and ignores active statuses", () => {
  assert.equal(classifyHealthStatus(S.STATUS_SUCCESS), "healthy");
  assert.equal(classifyHealthStatus(S.STATUS_WARNING), "warning");
  assert.equal(classifyHealthStatus(S.STATUS_USER_CANCELLED), "warning");
  assert.equal(classifyHealthStatus(S.STATUS_ERROR), "failed");
  assert.equal(classifyHealthStatus(S.STATUS_SYSTEM_CANCELLED), "failed");
  assert.equal(classifyHealthStatus(S.STATUS_PENDING), undefined);
  assert.equal(classifyHealthStatus(S.STATUS_INPROGRESS), undefined);
});

test("excludes disabled and remote repositories and retains no-data repos", () => {
  const result = buildRepositoryHealth(
    [
      { id: "active" },
      { id: "disabled", disabled: true },
      { id: "remote", originInstanceId: "peer" },
    ],
    [],
    new Date(2026, 6, 13),
  );
  assert.deepEqual(
    result.map((repo) => repo.id),
    ["active"],
  );
  assert.equal(result[0].status, "noData");
  assert.equal(result[0].days.length, 30);
});

test("uses local calendar days and the latest terminal result", () => {
  const result = buildRepositoryHealth(
    [{ id: "repo" }],
    [
      {
        id: "repo",
        recentBackups: history([
          { time: new Date(2026, 5, 30, 23), status: S.STATUS_ERROR },
          { time: new Date(2026, 6, 1, 1), status: S.STATUS_WARNING },
          { time: new Date(2026, 6, 1, 2), status: S.STATUS_INPROGRESS },
          {
            time: new Date(2026, 6, 1, 3),
            status: S.STATUS_SUCCESS,
            duration: 42,
          },
        ]),
      },
    ],
    new Date(2026, 6, 2),
  )[0];
  assert.equal(
    result.days.find((day) => day.key === "2026-06-30")?.backup?.status,
    "failed",
  );
  assert.equal(
    result.days.find((day) => day.key === "2026-07-01")?.backup?.durationMs,
    42,
  );
  assert.equal(result.status, "healthy");
});

test("uses an older terminal backup for headline health but not the grid", () => {
  const result = buildRepositoryHealth(
    [{ id: "repo" }],
    [
      {
        id: "repo",
        recentBackups: history([
          { time: new Date(2026, 4, 1), status: S.STATUS_WARNING },
        ]),
      },
    ],
    new Date(2026, 6, 13),
  )[0];
  assert.equal(result.status, "warning");
  assert.equal(
    result.days.every((day) => !day.backup),
    true,
  );
});
