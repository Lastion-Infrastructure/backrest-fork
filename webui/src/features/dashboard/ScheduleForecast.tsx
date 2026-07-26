import React, { useEffect, useMemo, useState } from "react";
import { Card, Stack, Heading, Flex, Text, Box } from "@chakra-ui/react";
import { create } from "@bufbuild/protobuf";
import { useNavigate } from "react-router";
import {
  ForecastedTask,
  ScheduleForecastRequestSchema,
} from "../../../gen/ts/v1/service_pb";
import { backrestService } from "../../api/client";
import { alerts, formatErrorAlert } from "../../components/common/Alerts";
import { EmptyState } from "../../components/ui/empty-state";
import { Tooltip as UiTooltip } from "../../components/ui/tooltip";
import { formatTime } from "../../lib/formatting";
import { FiCalendar } from "react-icons/fi";
import * as m from "../../paraglide/messages";

const FORECAST_WINDOW_MS = 7 * 24 * 60 * 60 * 1000;
const DAY_MS = 24 * 60 * 60 * 1000;

const taskColor: Record<string, string> = {
  backup: "green.500",
  prune: "purple.500",
  check: "blue.500",
  forget: "orange.500",
};

export const ScheduleForecast = () => {
  const navigate = useNavigate();
  const [tasks, setTasks] = useState<ForecastedTask[]>([]);
  const [from, setFrom] = useState<number>(() => Date.now());

  useEffect(() => {
    const now = Date.now();
    setFrom(now);
    backrestService
      .getScheduleForecast(
        create(ScheduleForecastRequestSchema, {
          fromUnixMs: BigInt(now),
          untilUnixMs: BigInt(now + FORECAST_WINDOW_MS),
        }),
      )
      .then((res) => setTasks(res.tasks))
      .catch((e) => {
        alerts.error(formatErrorAlert(e, "Failed to fetch schedule forecast: "));
      });
  }, []);

  const dayTicks = useMemo(
    () => Array.from({ length: 8 }, (_, i) => i),
    [],
  );

  return (
    <Stack gap={4}>
      <Heading size="md">{m.forecast_title()}</Heading>
      <Card.Root>
        <Card.Body>
          {tasks.length === 0 ? (
            <EmptyState title={m.forecast_empty()} icon={<FiCalendar />} />
          ) : (
            <Stack gap={2}>
              <Flex align="center" gap={3}>
                <Box width="220px" flexShrink={0} />
                <Box position="relative" flex="1" h="16px" mb={1}>
                  {dayTicks.map((day) => (
                    <Text
                      key={day}
                      position="absolute"
                      left={`${(day / 7) * 100}%`}
                      fontSize="10px"
                      color="fg.muted"
                      transform={day === 0 ? undefined : "translateX(-50%)"}
                    >
                      {day === 0 ? m.forecast_axis_now() : m.forecast_axis_days({ days: day })}
                    </Text>
                  ))}
                </Box>
              </Flex>
              {tasks.map((task, taskIdx) => (
                <Flex key={taskIdx} align="center" gap={3}>
                  <Box
                    width="220px"
                    flexShrink={0}
                    fontSize="xs"
                    overflow="hidden"
                    textOverflow="ellipsis"
                    whiteSpace="nowrap"
                    cursor={task.planId ? "pointer" : undefined}
                    onClick={() => {
                      if (task.planId) navigate(`/plan/${task.planId}`);
                      else if (task.repoId) navigate(`/repo/${task.repoId}`);
                    }}
                  >
                    {task.taskName}
                  </Box>
                  <Box position="relative" flex="1" h="10px" bg="bg.muted" borderRadius="sm">
                    {task.occurrencesUnixMs.map((occMs, i) => {
                      const pct = Math.min(
                        100,
                        Math.max(
                          0,
                          ((Number(occMs) - from) / FORECAST_WINDOW_MS) * 100,
                        ),
                      );
                      return (
                        <UiTooltip
                          key={i}
                          content={m.forecast_tooltip({
                            task: task.taskName,
                            time: formatTime(Number(occMs)),
                          })}
                          portalled
                        >
                          <Box
                            position="absolute"
                            left={`${pct}%`}
                            top="50%"
                            transform="translate(-50%, -50%)"
                            boxSize="8px"
                            borderRadius="full"
                            bg={taskColor[task.taskType] ?? "gray.500"}
                            cursor="pointer"
                          />
                        </UiTooltip>
                      );
                    })}
                  </Box>
                </Flex>
              ))}
            </Stack>
          )}
        </Card.Body>
      </Card.Root>
    </Stack>
  );
};
