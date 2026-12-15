import { useGetSession } from "../../services/sessionService";
import { deriveSandboxState } from "./sandboxState";

export const useSandboxState = (sessionId: string, enabled: boolean = true) => {
  const { data: sessionResponse } = useGetSession(sessionId, {
    enabled: enabled && !!sessionId,
    refetchInterval: 3000,
    skipInteractions: true,
  });

  const { sandboxState, statusMessage, hasDesktopLifecycleState } =
    deriveSandboxState(sessionResponse?.data?.config);

  return {
    sandboxState,
    isRunning: sandboxState === "running",
    isStarting: sandboxState === "starting" || sandboxState === "loading",
    isPaused: sandboxState === "absent",
    statusMessage,
    hasDesktopLifecycleState,
  };
};
