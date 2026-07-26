import { useEffect, useState } from "react";
import {
  ActiveTask,
  Bottleneck,
  ThroughputSample,
  UpcomingTask,
} from "../../gen/ts/v1/service_pb";
import { PauseState } from "../../gen/ts/v1/config_pb";
import { backrestService } from "../api/client";

const MAX_SAMPLES = 600; // ~10 minutes at 1Hz, mirrors the server's ring buffer capacity.

export interface ActivityState {
  pause?: PauseState;
  running: ActiveTask[];
  upcoming: UpcomingTask[];
  samples: ThroughputSample[];
  metricsSupported: boolean;
  bottleneck: Bottleneck;
}

const initialState: ActivityState = {
  pause: undefined,
  running: [],
  upcoming: [],
  samples: [],
  metricsSupported: true,
  bottleneck: Bottleneck.UNKNOWN,
};

let state: ActivityState = initialState;
let samplesBuffer: ThroughputSample[] = [];
const subscribers: Set<(state: ActivityState) => void> = new Set();

const notify = () => {
  for (const subscriber of subscribers) {
    subscriber(state);
  }
};

// Start streaming activity updates. The server sends the full sample window as the first message
// of each connection and only new samples thereafter, so the client resets its buffer on the
// first message of every (re)connection rather than accumulating duplicates across reconnects.
(async () => {
  while (true) {
    let nextConnWaitUntil = new Date().getTime() + 5000;
    try {
      let first = true;
      for await (const update of backrestService.getActivityStream({})) {
        if (first) {
          samplesBuffer = [...update.samples];
          first = false;
        } else if (update.samples.length > 0) {
          samplesBuffer = [...samplesBuffer, ...update.samples].slice(
            -MAX_SAMPLES,
          );
        }
        state = {
          pause: update.pause,
          running: update.running,
          upcoming: update.upcoming,
          samples: samplesBuffer,
          metricsSupported: update.metricsSupported,
          bottleneck: update.bottleneck,
        };
        notify();
      }
    } catch (e: any) {
      console.warn("activity stream died with exception: ", e);
    }
    await new Promise((accept) =>
      setTimeout(accept, nextConnWaitUntil - new Date().getTime()),
    );
  }
})();

export const useActivity = (): ActivityState => {
  const [activityState, setActivityState] = useState<ActivityState>(state);

  useEffect(() => {
    const handler = (s: ActivityState) => setActivityState(s);
    subscribers.add(handler);
    return () => {
      subscribers.delete(handler);
    };
  }, []);

  return activityState;
};
