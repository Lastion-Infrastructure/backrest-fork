# Observability roadmap: throughput panel & scheduling (phases 3–4)

**Status: not yet implemented.** Phases 0–2 (CLAUDE.md redirect, responsive repository health
timeline, global pause/stop) are implemented; see `docs/` history and `CLAUDE.md`. This file
captures the design for the remaining two phases so they can be picked up later without
re-deriving the investigation.

## Phase 3 — Throughput / bottleneck panel

**Motivation:** nothing in the codebase computes a byte rate — the only live signal is restic's
cumulative `bytes_done`/`total_bytes` snapshot in `OperationBackup.last_status`, and `data_added`
only lands in the final summary. When a backup is slow there is no way to tell whether the NAS read,
the WAN upload, or restic's CPU is the constraint. Current + next activity is also scattered:
`ActivityBar` shows in-progress ops as a plain sentence, and "next backup" exists only as
`Summary.next_backup_time_ms` per plan card.

**New package `internal/activity`:**
- `sampler.go` (untagged): ring buffer (600 samples ≈ 10 min at 1 Hz), oplog subscription,
  `New(opLog, configMgr, resticPath)`, `Run(ctx)`, `Snapshot()`.
- `collect_linux.go`: `/proc/net/dev`, `/proc/*/stat`, `/proc/<pid>/io`.
- `collect_other.go` with `//go:build !linux`: same signatures, zero values, `supported=false`.

Build tags rather than runtime detection — the repo already uses GOOS suffixes
(`cmd/backrest/main_linux.go`, `internal/platformutil/cmdopts_windows.go`) and goreleaser targets
darwin/freebsd/windows. `!linux` is the right constraint; FreeBSD's procfs format is incompatible.

**What gets sampled, and what each number actually means:**

| Metric | Source | Meaning |
|---|---|---|
| `backup_progress_bps` | oplog subscription, Δ`last_status.status.bytes_done` | Restic *progress* rate. **Includes files skipped as unchanged via the parent snapshot**, so on an incremental backup this races ahead with near-zero real I/O. Not a NAS read rate. |
| `source_read_bps` | Σ Δ`rchar` from `/proc/<pid>/io` for restic PIDs | True source read rate. `rchar` counts read *syscalls*, which is what NFS/SMB needs — `read_bytes` is block-device only and reads ~0 over NFS. |
| `net_tx_bps` / `net_rx_bps` | Δ `/proc/net/dev`, excluding `lo` | **Repo egress/ingress only.** See caveat below. |
| `restic_cpu_cores` | Σ Δ(`utime`+`stime`) / 100 / Δt | Fraction of one core; can exceed 1.0. |

> **Container netns caveat, to document in the UI and in `docs/`:** NFS/SMB mounts are established
> by the *host* kernel in the *host* netns. Bind-mounting the mountpoint into the container does not
> move that traffic. So the container's `/proc/net/dev` shows repo/WAN traffic essentially alone —
> which is exactly what makes tx/rx a clean WAN signal — but it is *not* a NAS measurement. That is
> what `source_read_bps` is for. Under `network_mode: host` all host traffic mixes in and rx becomes
> unreliable.

**oplog subscription details** (`internal/oplog/oplog.go`):
- `Subscription = func(ops []*v1.Operation, event OperationEvent)`, subscribe with a `*Subscription`.
- Callbacks run **synchronously on the writer's goroutine** with no queue — the callback must do
  only O(1) map arithmetic, or hand off non-blocking into a cap-1 channel like
  `internal/mqttstatus/mqttstatus.go:36–48`. Blocking here stalls the backup's progress writer.
- **Filter by `op.InstanceId == cfg.Instance`** — `syncapi` writes peers' operations into the same
  oplog, and an unfiltered query would report a remote peer's backup as local throughput.
- **Compute the rate at update arrival, not at the sampler tick.** The producer
  (`internal/orchestrator/tasks/taskbackup.go:197–206`) is itself debounced to ~1 Hz; differencing
  two independent ~1 Hz sources aliases into `0, 2×, 0, 2×`. Keep `prevBytes/prevAt` per op id,
  compute on arrival, decay to 0 after >5s of silence, and have the tick just read the last value.

**`/proc/*/stat` parsing:** comm can contain `)` and spaces — take `IndexByte('(')` /
`LastIndexByte(')')`, then `strings.Fields` the remainder where `utime = fields[11]`,
`stime = fields[12]`, `starttime = fields[19]`. Key the previous-sample map on `(pid, starttime)` to
survive PID reuse, and clamp negative deltas. Hardcode `USER_HZ = 100` (fixed for `/proc` output on
every arch targeted here; there is no cgo-free `_SC_CLK_TCK`). Match restic by
`filepath.Base(resticPath)` truncated to 15 chars, falling back to a `"restic"` prefix —
`BACKREST_RESTIC_COMMAND` can point anywhere. Sum across all matching PIDs; `RunCommand` can put a
second restic process in flight.

**Counter wrap:** guard `if cur < prev { skip }` on all `/proc/net/dev` deltas — goreleaser builds
`386` and `arm` where these can be 32-bit.

**Bottleneck classification:** a pure function over the trailing ~30s returning an enum
(`CPU` / `NETWORK` / `SOURCE_IO` / `UNCONSTRAINED` / `UNKNOWN`):
- `restic_cpu_cores >= 0.9` → CPU-bound (compression/encryption).
- `net_tx_bps` at/near its own trailing max while `source_read_bps` is well below its max → network.
- both rates low and CPU low → source I/O (waiting on the NAS).
- otherwise unconstrained/unknown.

Present the raw series alongside the label; do not over-claim.

**Proto + wiring** — one streaming RPC carrying pause, running tasks, upcoming tasks and throughput
so the whole panel has a single subscription:

```proto
rpc GetActivityStream(google.protobuf.Empty) returns (stream ActivityUpdate) {}

message ActivityUpdate {
  PauseState pause = 1;
  repeated ActiveTask running = 2;
  repeated UpcomingTask upcoming = 3;
  repeated ThroughputSample samples = 4; // full window on first message, incremental after
  bool metrics_supported = 5;
  Bottleneck bottleneck = 6;
}
```

`upcoming` needs a new exported accessor on the orchestrator over `o.taskQueue.GetAll()` (task name,
repo, plan, `RunAt`, op id) — the queue is inspectable today but nothing exposes it over RPC.

**Lifecycle** in `cmd/backrest/backrest.go`: construct next to `mqttService := mqttstatus.New(...)`;
add the `Run(ctx)` goroutine alongside the other service goroutines; thread the sampler through
`newServer` into `api.NewBackrestHandler`. The new stream handler should return on the client
request ctx, exactly like `GetOperationEvents`.

**UI:** new `webui/src/features/dashboard/ActivityPanel.tsx` near the top of `SummaryDashboard`:
big state line ("Backing up *plan* → *repo*, 3m12s elapsed" / "Idle — next: *plan* in 4h 20m"), a
bottleneck badge, and three recharts sparklines (recharts 2.15.4 is already a dep and already
chunked as `vendor-recharts` in `webui/vite.config.ts`) for source read, WAN up/down, and restic
CPU — using `ResponsiveContainer` per the existing `StatsPanel.tsx` pattern. Hide the CPU/network
cards when `metrics_supported` is false rather than charting flat zeros. Subscription lives in a new
`webui/src/state/activity.ts` following the module-level shared-stream pattern in
`webui/src/state/peerStates.ts`.

## Phase 4 — Scheduling

**Motivation:** `Schedule` supports cron / `maxFrequencyHours` / `maxFrequencyDays` only. Interval
schedules fire at arbitrary times of day, so backups land in the middle of contended network hours.
There is no cross-plan view of when things will collide, and the cron field is a bare text input.

**4a. Allowed run window.** `Schedule` next free field (verify against current source before use):

```proto
message Schedule {
  // ... existing oneof, clock
  RunWindow window = 6 [json_name="window"];

  message RunWindow {
    int32 start_minute = 1 [json_name="startMinute"]; // 0..1439, local time
    int32 end_minute = 2 [json_name="endMinute"];     // < start wraps past midnight
    repeated int32 weekdays = 3 [json_name="weekdays"]; // 0=Sun..6=Sat; empty = all days
  }
}
```

Applied in `protoutil.ResolveSchedule` (`internal/protoutil/schedule.go`) as a post-step: after
the existing switch produces `next`, advance it to the next window opening `>= next`. Handle
midnight wrap and the weekday mask. Add validation to `ValidateSchedule` (bounds, non-empty window,
weekday range). Extend `internal/protoutil/schedule_test.go` — table-driven cases for wrap, weekday
filtering, already-inside-window (no-op), and `CLOCK_LAST_RUN_TIME` interaction.

This makes `maxFrequencyHours` usable: "every 6h, but only between 05:00 and 09:00" now means the
morning window rather than an arbitrary drift.

**4b. Cross-plan forecast timeline.**

```proto
rpc GetScheduleForecast(ScheduleForecastRequest) returns (ScheduleForecastResponse) {}
```

Server-side: new `protoutil.ForecastSchedule(sched, lastRan, from, until, max) []time.Time`,
iterating `ResolveSchedule` (cron via repeated `cronexpr.Next`; interval schedules via
`lastRan + n*interval`). The handler walks every enabled plan and every enabled repo policy
(prune/check/forget), reusing the same `lastRan` oplog lookup the tasks already do
(`internal/orchestrator/tasks/taskbackup.go` and peers). UI: a read-only 7-day / 24-hour band per
plan+repo task on the dashboard, so collisions are visible and can be staggered deliberately.

**4c. Visual cron builder.** `webui/src/components/common/ScheduleFormItem.tsx` cron mode is a bare
`<Input fontFamily="mono">`. `react-js-cron` is already installed and its CSS is already imported in
`webui/src/app/main.tsx`; only `webui/src/lib/cronUtil.ts` uses the package today (for `converter`).
Render `<Cron>` above the raw expression field, two-way bound, keeping the raw input as the escape
hatch and keeping the existing `cronstrue` helper text. Add the run-window editor (start/end time
pickers + weekday toggles) below the mode buttons so it applies to all schedule modes.

## Prerequisite before starting either phase

Re-verify all file:line references above against current `main` — this document was written
against the state of the repo as of the pause/stop feature (phase 2), and line numbers will have
drifted.
