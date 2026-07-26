import React from "react";
import { Flex, Text } from "@chakra-ui/react";
import { FiPauseCircle } from "react-icons/fi";
import { useConfig } from "../../app/provider";
import { formatTime } from "../../lib/formatting";
import * as m from "../../paraglide/messages";

export const PauseBanner = () => {
  const [config] = useConfig();
  const pauseState = config?.pauseState;

  if (!pauseState?.paused) return null;

  return (
    <Flex
      align="center"
      gap={2}
      px={4}
      py={2}
      bg="orange.100"
      color="orange.900"
      _dark={{ bg: "orange.900", color: "orange.100" }}
      fontSize="sm"
      flexShrink={0}
      wrap="wrap"
    >
      <FiPauseCircle />
      <Text fontWeight="medium">
        {pauseState.pausedUntilUnixMs > 0
          ? m.pause_banner_until({
              time: formatTime(Number(pauseState.pausedUntilUnixMs)),
            })
          : m.pause_banner_indefinite()}
      </Text>
      {pauseState.reason && (
        <Text color="fg.muted">
          {m.pause_banner_reason({ reason: pauseState.reason })}
        </Text>
      )}
    </Flex>
  );
};
