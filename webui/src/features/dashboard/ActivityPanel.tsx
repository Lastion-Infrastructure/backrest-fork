import React, { useMemo } from "react";
import { Card, Stack, Heading, Flex, Text, Box, Badge } from "@chakra-ui/react";
import { LineChart, Line, ResponsiveContainer, YAxis } from "recharts";
import { useActivity } from "../../state/activity";
import { Bottleneck } from "../../../gen/ts/v1/service_pb";
import { formatBytes, formatDuration } from "../../lib/formatting";
import * as m from "../../paraglide/messages";

const bottleneckLabel = (b: Bottleneck): string => {
  switch (b) {
    case Bottleneck.CPU:
      return m.activity_bottleneck_cpu();
    case Bottleneck.NETWORK:
      return m.activity_bottleneck_network();
    case Bottleneck.SOURCE_IO:
      return m.activity_bottleneck_source_io();
    case Bottleneck.UNCONSTRAINED:
      return m.activity_bottleneck_unconstrained();
    default:
      return m.activity_bottleneck_unknown();
  }
};

const bottleneckColor: Record<number, string> = {
  [Bottleneck.UNKNOWN]: "gray",
  [Bottleneck.UNCONSTRAINED]: "green",
  [Bottleneck.CPU]: "purple",
  [Bottleneck.NETWORK]: "blue",
  [Bottleneck.SOURCE_IO]: "orange",
};

const bpsLabel = (bps: number) => `${formatBytes(bps)}/s`;

type ChartPoint = {
  idx: number;
  sourceRead: number;
  netTx: number;
  netRx: number;
  cpu: number;
};

const Sparkline = ({
  title,
  data,
  series,
  currentValueLabel,
}: {
  title: string;
  data: ChartPoint[];
  series: { dataKey: keyof ChartPoint; color: string }[];
  currentValueLabel: string;
}) => (
  <Box>
    <Flex justify="space-between" align="baseline" mb={1}>
      <Text fontSize="xs" color="fg.muted">
        {title}
      </Text>
      <Text fontSize="xs" fontWeight="medium">
        {m.activity_current_value({ value: currentValueLabel })}
      </Text>
    </Flex>
    <ResponsiveContainer width="100%" height={60}>
      <LineChart data={data}>
        <YAxis hide domain={[0, "dataMax"]} />
        {series.map((s) => (
          <Line
            key={s.dataKey}
            type="monotone"
            dataKey={s.dataKey}
            stroke={s.color}
            strokeWidth={2}
            dot={false}
            isAnimationActive={false}
          />
        ))}
      </LineChart>
    </ResponsiveContainer>
  </Box>
);

export const ActivityPanel = () => {
  const activity = useActivity();

  const chartData: ChartPoint[] = useMemo(
    () =>
      activity.samples.map((s, idx) => ({
        idx,
        sourceRead: s.sourceReadBps,
        netTx: s.netTxBps,
        netRx: s.netRxBps,
        cpu: s.resticCpuCores,
      })),
    [activity.samples],
  );

  const last = chartData.length > 0 ? chartData[chartData.length - 1] : null;

  const running = activity.running;
  const upcoming = useMemo(
    () =>
      [...activity.upcoming].sort(
        (a, b) => Number(a.runAtUnixMs) - Number(b.runAtUnixMs),
      ),
    [activity.upcoming],
  );

  let stateLine: string;
  if (running.length > 0) {
    const r = running[0];
    stateLine = m.activity_running({
      task: r.taskName,
      duration: formatDuration(Date.now() - Number(r.startUnixMs)),
    });
  } else if (upcoming.length > 0) {
    const next = upcoming[0];
    const wait = Number(next.runAtUnixMs) - Date.now();
    stateLine = m.activity_idle_next({
      task: next.taskName,
      duration: formatDuration(Math.max(wait, 0)),
    });
  } else {
    stateLine = m.activity_idle_none_scheduled();
  }

  return (
    <Stack gap={4}>
      <Heading size="md">{m.activity_title()}</Heading>
      <Card.Root>
        <Card.Body>
          <Stack gap={4}>
            <Flex justify="space-between" align="center" wrap="wrap" gap={2}>
              <Text fontWeight="medium">{stateLine}</Text>
              {running.length > 1 && (
                <Text fontSize="sm" color="fg.muted">
                  {m.activity_running_multiple({ count: running.length - 1 })}
                </Text>
              )}
              {activity.bottleneck !== Bottleneck.UNKNOWN && (
                <Badge colorPalette={bottleneckColor[activity.bottleneck]}>
                  {bottleneckLabel(activity.bottleneck)}
                </Badge>
              )}
            </Flex>

            {activity.metricsSupported ? (
              <Flex gap={6} wrap="wrap">
                <Box flex="1" minW="200px">
                  <Sparkline
                    title={m.activity_chart_source_read()}
                    data={chartData}
                    series={[{ dataKey: "sourceRead", color: "#8884d8" }]}
                    currentValueLabel={bpsLabel(last?.sourceRead ?? 0)}
                  />
                </Box>
                <Box flex="1" minW="200px">
                  <Sparkline
                    title={m.activity_chart_network()}
                    data={chartData}
                    series={[
                      { dataKey: "netTx", color: "#82ca9d" },
                      { dataKey: "netRx", color: "#ff7300" },
                    ]}
                    currentValueLabel={`${bpsLabel(last?.netTx ?? 0)} / ${bpsLabel(last?.netRx ?? 0)}`}
                  />
                </Box>
                <Box flex="1" minW="200px">
                  <Sparkline
                    title={m.activity_chart_cpu()}
                    data={chartData}
                    series={[{ dataKey: "cpu", color: "#00BBBB" }]}
                    currentValueLabel={`${((last?.cpu ?? 0) * 100).toFixed(0)}%`}
                  />
                </Box>
              </Flex>
            ) : (
              <Text fontSize="sm" color="fg.muted">
                {m.activity_metrics_unsupported()}
              </Text>
            )}
          </Stack>
        </Card.Body>
      </Card.Root>
    </Stack>
  );
};
