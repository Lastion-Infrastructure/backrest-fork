import { Box, Button, Flex, Input, Stack, Text, Textarea } from "@chakra-ui/react";
import { Checkbox } from "../ui/checkbox";
import { EnumSelector } from "./EnumSelector";

type RequestConfig = {
  url?: string;
  method?: string;
  bodyTemplate?: string;
  headers?: Record<string, string>;
};

const methodOptions = ["METHOD_POST", "METHOD_GET", "METHOD_PUT", "METHOD_PATCH"].map((value) => ({
  label: value.replace("METHOD_", ""),
  value,
}));

const RequestFields = ({
  label,
  value = {},
  onChange,
  optional = false,
}: {
  label: string;
  value?: RequestConfig;
  onChange: (value: RequestConfig) => void;
  optional?: boolean;
}) => {
  const headers = Object.entries(value.headers || {});
  const setHeader = (index: number, key: string, headerValue: string) => {
    const next = [...headers];
    next[index] = [key, headerValue];
    onChange({ ...value, headers: Object.fromEntries(next.filter(([name]) => name)) });
  };

  return (
    <Box borderWidth="1px" borderRadius="md" p={3}>
      <Text fontWeight="medium" fontSize="sm" mb={2}>{label}{optional ? " (optional)" : ""}</Text>
      <Stack gap={2}>
        <Flex gap={2}>
          <Box width="9rem">
            <EnumSelector
              options={methodOptions}
              value={value.method || "METHOD_POST"}
              onChange={(method) => onChange({ ...value, method: method as string })}
              size="sm"
            />
          </Box>
          <Input
            value={value.url || ""}
            onChange={(event) => onChange({ ...value, url: event.target.value })}
            placeholder="https://target.example/backup/start"
            size="sm"
          />
        </Flex>
        <Textarea
          value={value.bodyTemplate || ""}
          onChange={(event) => onChange({ ...value, bodyTemplate: event.target.value })}
          placeholder={'Optional body template, e.g. {"plan":"{{ .Plan.Id }}"}'}
          fontFamily="monospace"
          size="sm"
        />
        {headers.map(([key, headerValue], index) => (
          <Flex gap={2} key={index}>
            <Input value={key} onChange={(event) => setHeader(index, event.target.value, headerValue)} placeholder="Header name" size="sm" />
            <Input value={headerValue} onChange={(event) => setHeader(index, key, event.target.value)} placeholder="Header value" size="sm" />
            <Button size="sm" variant="outline" onClick={() => onChange({ ...value, headers: Object.fromEntries(headers.filter((_, i) => i !== index)) })}>Remove</Button>
          </Flex>
        ))}
        <Button size="xs" variant="outline" alignSelf="start" onClick={() => onChange({ ...value, headers: { ...(value.headers || {}), "": "" } })}>Add header</Button>
      </Stack>
    </Box>
  );
};

export const BackupPreparationForm = ({ value, onChange }: { value?: any; onChange: (value: any) => void }) => {
  const enabled = value !== undefined && value !== null;
  const mode = value?.mode || "MODE_BLOCKING";
  return (
    <Stack gap={3}>
      <Checkbox
        checked={enabled}
        onCheckedChange={(event) => onChange(event.checked ? { mode: "MODE_BLOCKING", readinessTimeoutSeconds: 300, start: { method: "METHOD_POST" } } : undefined)}
      >
        Prepare target over HTTP before backup
      </Checkbox>
      {enabled && (
        <Stack gap={3} pl={6}>
          <Text fontSize="sm" color="fg.muted">Backrest waits for readiness before starting Restic and attempts the end request after every backup outcome.</Text>
          <EnumSelector
            options={[
              { label: "Blocking response", value: "MODE_BLOCKING", description: "The start request returns 2xx only when ready." },
              { label: "Trigger then poll", value: "MODE_POLL", description: "Poll until the status endpoint returns 200; 202 keeps waiting." },
            ]}
            value={mode}
            onChange={(nextMode) => onChange({ ...value, mode: nextMode })}
            size="sm"
          />
          <RequestFields label="Start request" value={value.start} onChange={(start) => onChange({ ...value, start })} />
          {mode === "MODE_POLL" && <RequestFields label="Readiness poll request" value={value.poll} onChange={(poll) => onChange({ ...value, poll })} />}
          <RequestFields label="End request" optional value={value.end} onChange={(end) => onChange({ ...value, end })} />
          <Box>
            <Text fontSize="sm" fontWeight="medium" mb={1}>Readiness timeout (seconds)</Text>
            <Input type="number" min={1} value={value.readinessTimeoutSeconds || 300} onChange={(event) => onChange({ ...value, readinessTimeoutSeconds: Number(event.target.value) })} width="10rem" size="sm" />
          </Box>
        </Stack>
      )}
    </Stack>
  );
};
