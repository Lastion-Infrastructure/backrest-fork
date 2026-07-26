import React from "react";
import { Stack, Text, Input } from "@chakra-ui/react";
import { clone, create } from "@bufbuild/protobuf";
import { FormModal } from "../common/FormModal";
import { Button } from "../ui/button";
import { Checkbox } from "../ui/checkbox";
import { backrestService } from "../../api/client";
import { alerts } from "../common/Alerts";
import { useConfig } from "../../app/provider";
import { ConfigSchema } from "../../../gen/ts/v1/config_pb";
import { SetPausedRequestSchema } from "../../../gen/ts/v1/service_pb";
import * as m from "../../paraglide/messages";

export const PauseModal = ({
  durationSeconds,
  onClose,
}: {
  durationSeconds: number; // 0 = indefinite
  onClose: () => void;
}) => {
  const [config, setConfig] = useConfig();
  const [stopRunning, setStopRunning] = React.useState(false);
  const [reason, setReason] = React.useState("");
  const [submitting, setSubmitting] = React.useState(false);

  const handleConfirm = async () => {
    setSubmitting(true);
    try {
      const pauseState = await backrestService.setPaused(
        create(SetPausedRequestSchema, {
          paused: true,
          durationSeconds: BigInt(durationSeconds),
          reason,
          stopRunning,
        }),
      );
      if (config) {
        const configCopy = clone(ConfigSchema, config);
        configCopy.pauseState = pauseState;
        setConfig(configCopy);
      }
      alerts.success(m.pause_success_paused());
      onClose();
    } catch (e: any) {
      alerts.error(m.pause_error({ error: e.message }));
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <FormModal
      isOpen={true}
      onClose={onClose}
      title={m.pause_modal_title()}
      footer={
        <Stack direction="row" gap={2}>
          <Button variant="ghost" onClick={onClose}>
            {m.pause_modal_cancel()}
          </Button>
          <Button
            colorPalette="orange"
            loading={submitting}
            onClick={handleConfirm}
          >
            {m.pause_modal_confirm()}
          </Button>
        </Stack>
      }
    >
      <Stack gap={4}>
        <Checkbox
          checked={stopRunning}
          onCheckedChange={(e) => setStopRunning(!!e.checked)}
        >
          {m.pause_modal_stop_running_label()}
        </Checkbox>
        <Text fontSize="sm" color="fg.muted">
          {m.pause_modal_stop_running_help()}
        </Text>
        <Stack gap={1}>
          <Text fontSize="sm" fontWeight="medium">
            {m.pause_modal_reason_label()}
          </Text>
          <Input
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            placeholder={m.pause_modal_reason_placeholder()}
          />
        </Stack>
      </Stack>
    </FormModal>
  );
};
