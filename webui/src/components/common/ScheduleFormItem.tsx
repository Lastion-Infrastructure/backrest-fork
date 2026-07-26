import { Flex, Stack, Input, Text, Card, Button } from "@chakra-ui/react";
import { Checkbox } from "../ui/checkbox";
import { Radio, RadioGroup } from "../ui/radio";
import { NumberInputField } from "./NumberInput"; // Assuming I have this wrapper or standard NumberInput
import { Field } from "../ui/field";
import React, { useEffect } from "react";
import { Cron } from "react-js-cron";
import {
  Schedule_Clock,
  Schedule_ClockSchema,
} from "../../../gen/ts/v1/config_pb";
import cronstrue from "cronstrue";
import * as m from "../../paraglide/messages"

interface ScheduleDefaults {
  maxFrequencyDays: number;
  maxFrequencyHours: number;
  cron: string;
  clock: Schedule_Clock;
}

export const ScheduleDefaultsInfrequent: ScheduleDefaults = {
  maxFrequencyDays: 30,
  maxFrequencyHours: 30 * 24,
  // midnight on the first day of the month
  cron: "0 0 1 * *",
  clock: Schedule_Clock.LAST_RUN_TIME,
};

export const ScheduleDefaultsDaily: ScheduleDefaults = {
  maxFrequencyDays: 1,
  maxFrequencyHours: 24,
  // every 4 hours
  cron: "0 0/4 * * *",
  clock: Schedule_Clock.LOCAL,
};

type SchedulingMode =
  | ""
  | "disabled"
  | "maxFrequencyDays"
  | "maxFrequencyHours"
  | "cron";

export const ScheduleFormItem = ({
  value,
  onChange,
  defaults = ScheduleDefaultsDaily,
}: {
  value: any;
  onChange: (val: any) => void;
  defaults?: ScheduleDefaults;
}) => {
  // Ensure we have a valid object to work with
  const schedule = value || {};

  // Initialize clock if missing. Use the enum NAME (string) to match the
  // JSON form-data convention produced by protobuf-es toJson; mixing in a
  // number here causes fromJson to reject the field on submit.
  useEffect(() => {
    if (schedule && (schedule.clock === undefined || schedule.clock === null)) {
      const name = Schedule_ClockSchema.values.find(
        (v) => v.number === defaults.clock,
      )?.name;
      if (name) onChange({ ...schedule, clock: name });
    }
  }, [schedule.clock]);

  const determineMode = (): SchedulingMode => {
    if (!schedule) return "";
    if (schedule.disabled) return "disabled";
    if (schedule.maxFrequencyDays) return "maxFrequencyDays";
    if (schedule.maxFrequencyHours) return "maxFrequencyHours";
    if (schedule.cron) return "cron";
    return ""; // Default or nothing
  };

  const mode = determineMode();

  const handleModeChange = (newMode: string) => {
    const clock =
      schedule.clock ??
      Schedule_ClockSchema.values.find((v) => v.number === defaults.clock)
        ?.name;
    let newSchedule: any = { clock };

    if (newMode === "maxFrequencyDays") {
      newSchedule.maxFrequencyDays = defaults.maxFrequencyDays;
    } else if (newMode === "maxFrequencyHours") {
      newSchedule.maxFrequencyHours = defaults.maxFrequencyHours;
    } else if (newMode === "cron") {
      newSchedule.cron = defaults.cron;
    } else if (newMode === "disabled") {
      newSchedule.disabled = true;
    }
    onChange(newSchedule);
  };

  const handleClockChange = (newClockVals: string[]) => {
    // Assuming RadioGroup returns array or string, usually string if not multiple
    const valStr = newClockVals[0]; // if using standard CheckboxGroup generic logic or just val
    // Actually standard RadioGroup onValueChange gives string
    // But let's check basic RadioGroup usage
  };

  return (
    <Stack gap={4}>
      {/* Schedule Mode */}
      <Card.Root variant="subtle" width="fit-content">
        <Card.Header pb={0}>
          <Field label={m.add_plan_modal_schedule_type_label()}>
            <Flex gap={2} wrap="wrap">
              {[
                { value: "disabled", label: m.add_plan_modal_schedule_disabled_label() },
                { value: "maxFrequencyHours", label: m.add_plan_modal_schedule_interval_hours() },
                { value: "maxFrequencyDays", label: m.add_plan_modal_schedule_interval_days() },
                { value: "cron", label: m.add_plan_modal_schedule_cron() },
              ].map((option) => (
                <Button
                  key={option.value}
                  size="sm"
                  variant={mode === option.value ? "solid" : "outline"}
                  onClick={() => handleModeChange(option.value)}
                >
                  {option.label}
                </Button>
              ))}
            </Flex>
          </Field>
        </Card.Header>
        <Card.Body>
          {/* Mode Specific Input */}
          {mode === "cron" && (
            <Stack gap={3}>
              <Field label={m.add_plan_modal_schedule_visual_builder()}>
                <Cron
                  value={schedule.cron || defaults.cron}
                  setValue={(newCron: string) =>
                    onChange({ ...schedule, cron: newCron })
                  }
                  clearButton={false}
                />
              </Field>
              <Field
                label={m.add_plan_modal_schedule_cron_expression()}
                helperText={(() => {
                  try {
                    return schedule.cron
                      ? cronstrue.toString(schedule.cron)
                      : "Standard cron syntax (e.g. 0 0 * * *)";
                  } catch (e) {
                    return m.add_plan_modal_schedule_invalid_cron();
                  }
                })()}
              >
                <Input
                  value={schedule.cron || ""}
                  onChange={(e) =>
                    onChange({ ...schedule, cron: e.target.value })
                  }
                  fontFamily="mono"
                  width="sm"
                />
              </Field>
            </Stack>
          )}

          {mode === "maxFrequencyDays" && (
            <NumberInputField
              label={m.add_plan_modal_schedule_interval_in_days()}
              value={schedule.maxFrequencyDays || 0}
              onValueChange={(e: any) =>
                onChange({ ...schedule, maxFrequencyDays: e.valueAsNumber })
              }
              min={1}
              width="sm"
            />
          )}

          {mode === "maxFrequencyHours" && (
            <NumberInputField
              label={m.add_plan_modal_schedule_interval_in_hours()}
              value={schedule.maxFrequencyHours || 0}
              onValueChange={(e: any) =>
                onChange({ ...schedule, maxFrequencyHours: e.valueAsNumber })
              }
              min={1}
              width="sm"
            />
          )}

          {mode !== "disabled" && (
            <Stack gap={4}>
              {/* Clock Selection */}
              <Field
                label={m.add_plan_modal_schedule_reference_clock()}
                helperText={m.add_plan_modal_schedule_time_zone()}
              >
                <RadioGroup
                  value={clockEnumValueToString(schedule.clock)}
                  onValueChange={(e) => {
                    // Store the enum NAME (string) so the value round-trips
                    // through fromJson on submit.
                    const clk = Schedule_ClockSchema.values.find(
                      (v) => v.name === e.value,
                    );
                    if (clk) onChange({ ...schedule, clock: clk.name });
                  }}
                >
                  <Stack direction="row" gap={4}>
                    <Radio value="CLOCK_LOCAL">{m.add_plan_modal_schedule_time_local()}</Radio>
                    <Radio value="CLOCK_UTC">{m.add_plan_modal_schedule_time_utc()}</Radio>
                    <Radio value="CLOCK_LAST_RUN_TIME">{m.add_plan_modal_schedule_time_last()}</Radio>
                  </Stack>
                </RadioGroup>
              </Field>

              <RunWindowEditor schedule={schedule} onChange={onChange} />
            </Stack>
          )}
          {mode === "disabled" && (
            <Text color="fg.muted" fontSize="sm">
              {m.add_plan_modal_schedule_disabled_description()}
            </Text>
          )}
        </Card.Body>
      </Card.Root>
    </Stack>
  );
};

const weekdayLabels = [
  m.add_plan_modal_schedule_window_day_0,
  m.add_plan_modal_schedule_window_day_1,
  m.add_plan_modal_schedule_window_day_2,
  m.add_plan_modal_schedule_window_day_3,
  m.add_plan_modal_schedule_window_day_4,
  m.add_plan_modal_schedule_window_day_5,
  m.add_plan_modal_schedule_window_day_6,
];

const minutesToTimeString = (minutes: number) => {
  const hh = Math.floor(minutes / 60)
    .toString()
    .padStart(2, "0");
  const mm = (minutes % 60).toString().padStart(2, "0");
  return `${hh}:${mm}`;
};

const timeStringToMinutes = (value: string) => {
  const [hh, mm] = value.split(":").map((v) => parseInt(v, 10));
  if (isNaN(hh) || isNaN(mm)) return 0;
  return hh * 60 + mm;
};

const RunWindowEditor = ({
  schedule,
  onChange,
}: {
  schedule: any;
  onChange: (val: any) => void;
}) => {
  const window = schedule.window;
  const enabled = !!window;

  return (
    <Field label={m.add_plan_modal_schedule_window_label()}>
      <Stack gap={2}>
        <Checkbox
          checked={enabled}
          onCheckedChange={(e) => {
            if (e.checked) {
              onChange({
                ...schedule,
                window: { startMinute: 5 * 60, endMinute: 9 * 60, weekdays: [] },
              });
            } else {
              const { window: _drop, ...rest } = schedule;
              onChange(rest);
            }
          }}
        >
          {m.add_plan_modal_schedule_window_enable()}
        </Checkbox>
        {enabled && (
          <Stack gap={2} pl={6}>
            <Flex gap={3} align="center">
              <Input
                type="time"
                width="auto"
                value={minutesToTimeString(window.startMinute ?? 0)}
                onChange={(e) =>
                  onChange({
                    ...schedule,
                    window: {
                      ...window,
                      startMinute: timeStringToMinutes(e.target.value),
                    },
                  })
                }
              />
              <Text fontSize="sm">{m.add_plan_modal_schedule_window_to()}</Text>
              <Input
                type="time"
                width="auto"
                value={minutesToTimeString(window.endMinute ?? 0)}
                onChange={(e) =>
                  onChange({
                    ...schedule,
                    window: {
                      ...window,
                      endMinute: timeStringToMinutes(e.target.value),
                    },
                  })
                }
              />
            </Flex>
            <Flex gap={1} wrap="wrap">
              {weekdayLabels.map((label, day) => {
                const selected: number[] = window.weekdays ?? [];
                const isSelected = selected.includes(day);
                return (
                  <Button
                    key={day}
                    size="xs"
                    variant={isSelected ? "solid" : "outline"}
                    onClick={() => {
                      const next = isSelected
                        ? selected.filter((d) => d !== day)
                        : [...selected, day];
                      onChange({
                        ...schedule,
                        window: { ...window, weekdays: next },
                      });
                    }}
                  >
                    {label()}
                  </Button>
                );
              })}
            </Flex>
            <Text fontSize="xs" color="fg.muted">
              {m.add_plan_modal_schedule_window_help()}
            </Text>
          </Stack>
        )}
      </Stack>
    </Field>
  );
};

const clockEnumValueToString = (
  clock: Schedule_Clock | string | number | undefined,
) => {
  if (clock === undefined || clock === null) return undefined;
  if (typeof clock === "string") return clock;
  return Schedule_ClockSchema.values.find((v) => v.number === clock)?.name;
};
