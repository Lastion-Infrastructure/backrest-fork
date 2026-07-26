import React from "react";
import { Button } from "@chakra-ui/react";
import { clone, create } from "@bufbuild/protobuf";
import { FiChevronDown, FiPause, FiPlay } from "react-icons/fi";
import {
  MenuContent,
  MenuItem,
  MenuRoot,
  MenuTrigger,
} from "../ui/menu";
import { useConfig } from "../../app/provider";
import { useShowModal } from "../common/ModalManager";
import { backrestService } from "../../api/client";
import { alerts } from "../common/Alerts";
import { ConfigSchema } from "../../../gen/ts/v1/config_pb";
import { SetPausedRequestSchema } from "../../../gen/ts/v1/service_pb";
import { PauseModal } from "./PauseModal";
import * as m from "../../paraglide/messages";

const HOUR_SECONDS = 60 * 60;

export const PauseControl = () => {
  const [config, setConfig] = useConfig();
  const showModal = useShowModal();
  const [resuming, setResuming] = React.useState(false);

  if (!config) return null;

  const paused = config.pauseState?.paused ?? false;

  const handleResume = async () => {
    setResuming(true);
    try {
      const pauseState = await backrestService.setPaused(
        create(SetPausedRequestSchema, { paused: false }),
      );
      const configCopy = clone(ConfigSchema, config);
      configCopy.pauseState = pauseState;
      setConfig(configCopy);
      alerts.success(m.pause_success_resumed());
    } catch (e: any) {
      alerts.error(m.pause_error({ error: e.message }));
    } finally {
      setResuming(false);
    }
  };

  if (paused) {
    return (
      <Button
        size="sm"
        variant="solid"
        colorPalette="orange"
        loading={resuming}
        onClick={handleResume}
      >
        <FiPlay />
        {m.pause_button_resume()}
      </Button>
    );
  }

  return (
    <MenuRoot>
      <MenuTrigger asChild>
        <Button size="sm" variant="ghost" color="white" _hover={{ bg: "whiteAlpha.200" }}>
          <FiPause />
          {m.pause_button_pause()}
          <FiChevronDown />
        </Button>
      </MenuTrigger>
      <MenuContent>
        <MenuItem
          value="pause-2h"
          onClick={() =>
            showModal(
              <PauseModal
                durationSeconds={2 * HOUR_SECONDS}
                onClose={() => showModal(null)}
              />,
            )
          }
        >
          {m.pause_menu_2h()}
        </MenuItem>
        <MenuItem
          value="pause-8h"
          onClick={() =>
            showModal(
              <PauseModal
                durationSeconds={8 * HOUR_SECONDS}
                onClose={() => showModal(null)}
              />,
            )
          }
        >
          {m.pause_menu_8h()}
        </MenuItem>
        <MenuItem
          value="pause-indefinite"
          onClick={() =>
            showModal(
              <PauseModal durationSeconds={0} onClose={() => showModal(null)} />,
            )
          }
        >
          {m.pause_menu_indefinite()}
        </MenuItem>
      </MenuContent>
    </MenuRoot>
  );
};
