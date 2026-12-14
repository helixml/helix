// @vitest-environment jsdom
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useEffect } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import SpecTaskDetailContent from "./SpecTaskDetailContent";
import { specTaskContentPanelStorageKey } from "./specTaskPanelLayout";

const mocks = vi.hoisted(() => ({
  task: {
    id: "spt_panel",
    name: "Panel lifecycle",
    project_id: "prj_test",
    planning_session_id: "ses_test",
    sandbox_runtime: "ubuntu",
    status: "pull_request",
    keep_alive: false,
    repo_pull_requests: [],
  },
  setCurrentSessionId: vi.fn(),
  desktopSessionEffects: [] as string[],
}));

vi.mock("react-resizable-panels", () => ({
  Group: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  Separator: () => <div />,
  Panel: ({ children, panelRef, onResize, style }: any) => {
    useEffect(() => {
      if (!panelRef) return;
      const handle = {
        collapse: () => onResize?.({ asPercentage: 0 }),
        expand: () => onResize?.({ asPercentage: 50 }),
        resize: () => onResize?.({ asPercentage: 50 }),
        getSize: () => ({ asPercentage: 50 }),
      };
      panelRef.current = handle;
      return () => {
        panelRef.current = null;
      };
    }, [onResize, panelRef]);
    return <div style={style}>{children}</div>;
  },
}));

vi.mock("./SpecTaskViewToolbar", () => ({
  default: ({
    workspaceLayout,
    onWorkspaceLayoutChange,
  }: {
    workspaceLayout?: "chat" | "split" | "task";
    onWorkspaceLayoutChange?: (layout: "chat" | "split" | "task") => void;
  }) => (
    <>
      <button
        aria-pressed={workspaceLayout === "chat"}
        onClick={() => onWorkspaceLayoutChange?.("chat")}
      >
        Chat only
      </button>
      <button
        aria-pressed={workspaceLayout === "split"}
        onClick={() => onWorkspaceLayoutChange?.("split")}
      >
        Split view
      </button>
    </>
  ),
}));
vi.mock("../external-agent/ExternalAgentDesktopViewer", () => ({
  default: ({ sessionId }: { sessionId: string }) => {
    useEffect(() => {
      mocks.desktopSessionEffects.push(sessionId);
    }, [sessionId]);
    return <div data-testid="desktop-stream" />;
  },
}));
vi.mock("../external-agent/useSandboxState", () => ({
  useSandboxState: () => ({
    isRunning: true,
    isPaused: false,
    isStarting: false,
    hasDesktopLifecycleState: true,
  }),
}));
vi.mock("../session/AgentChat", () => ({ default: () => <div>Agent chat</div> }));
vi.mock("../agent/CodeAgentExecutionControls", () => ({ default: () => null }));
vi.mock("./SandboxStatusIndicator", () => ({ default: () => <div>Running</div> }));
vi.mock("./TaskChatMetadata", () => ({ default: () => null }));
vi.mock("./SpecTaskActionButtons", () => ({ default: () => null }));
vi.mock("./DiffViewer", () => ({ default: () => null }));
vi.mock("./SandboxBrowser", () => ({ default: () => null }));
vi.mock("../session/SubagentsPanel", () => ({ default: () => null }));
vi.mock("../usage/SessionUsagePanel", () => ({ default: () => null }));
vi.mock("../spec-tasks/DesignReviewContent", () => ({ default: () => null }));
vi.mock("../tools/AgentToolsPicker", () => ({ default: () => null }));
vi.mock("./TaskAttachmentsPanel", () => ({ default: () => null }));
vi.mock("./SharePreviewSection", () => ({ default: () => null }));
vi.mock("./PRProposalCard", () => ({ default: () => null }));
vi.mock("./CompletionRequestCard", () => ({ default: () => null }));
vi.mock("../specTask/CloneTaskDialog", () => ({ default: () => null }));
vi.mock("./SpecTaskShareDialog", () => ({ default: () => null }));
vi.mock("./MarkDoneDialog", () => ({ default: () => null }));
vi.mock("./ArchiveConfirmDialog", () => ({ default: () => null }));
vi.mock("../specTask/CloneGroupProgress", () => ({ default: () => null }));

vi.mock("../../hooks/useIsBigScreen", () => ({ default: () => true }));
vi.mock("../../hooks/useIsPhone", () => ({ default: () => false }));
vi.mock("../../hooks/useLightTheme", () => ({ default: () => ({ isLight: false }) }));
vi.mock("../../hooks/useNativeDisplay", () => ({ useNativeDisplay: () => null }));
vi.mock("../../hooks/useCodeAgentConfigChange", () => ({ default: () => vi.fn() }));
vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ success: vi.fn(), error: vi.fn() }),
}));
vi.mock("../../hooks/useApi", () => ({
  default: () => ({
    getApiClient: () => ({ v1SessionsForegroundThreadCreate: vi.fn() }),
  }),
}));
vi.mock("../../hooks/useRouter", () => ({
  default: () => ({ params: {}, mergeParams: vi.fn(), navigate: vi.fn() }),
}));
vi.mock("../../hooks/useOAuthFlow", () => ({ useOAuthFlow: () => ({ startOAuthFlow: vi.fn() }) }));
vi.mock("../../hooks/useAccount", () => ({
  default: () => ({
    user: { id: "usr_test" },
    organizationTools: { organization: { memberships: [] } },
    orgNavigate: vi.fn(),
  }),
}));
vi.mock("../../contexts/streaming", () => ({
  useStreaming: () => ({
    setCurrentSessionId: mocks.setCurrentSessionId,
    currentResponses: new Map(),
    NewInference: vi.fn(),
  }),
}));

vi.mock("../../services/specTaskService", () => ({
  useSpecTask: (taskId: string) => ({
    data: {
      ...mocks.task,
      id: taskId,
      planning_session_id: `ses_${taskId}`,
    },
  }),
  useUpdateSpecTask: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useForegroundSpecTaskPRRefresh: () => undefined,
  useCloneGroups: () => ({ data: [] }),
  useZedThreads: () => ({ data: { zed_threads: [] } }),
  useSpecTasks: () => ({ data: [] }),
  useProjectLabels: () => ({ data: [] }),
  useAddLabel: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useRemoveLabel: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useGetSpecTaskExecutionConfig: () => ({ data: undefined }),
  useUpdateSpecTaskExecutionConfig: () => ({ mutateAsync: vi.fn(), isPending: false }),
  invalidateSpecTaskStatusQueries: vi.fn(),
}));
vi.mock("../../services/projectService", () => ({
  useGetProject: () => ({ data: { id: "prj_test", name: "Test" } }),
  useGetProjectRepositories: () => ({ data: [] }),
}));
vi.mock("../../services/specTaskWorkflowService", () => ({
  useMoveToBacklog: () => ({ mutate: vi.fn(), isPending: false }),
}));
vi.mock("../../services/userService", () => ({ getUserById: () => ({ data: undefined }) }));
vi.mock("../../services/sessionService", () => ({
  GET_SESSION_QUERY_KEY: (id: string) => ["session", id],
  useGetSession: () => ({ data: { data: { interactions: [], config: {} } } }),
}));
vi.mock("../../services/designReviewService", () => ({ useDesignReviews: () => ({ data: { reviews: [] } }) }));
vi.mock("../../services/oauthProvidersService", () => ({ useListOAuthProviders: () => ({ data: [] }) }));
vi.mock("../../services/specTaskPRProposalService", () => ({
  ACTIONABLE_PR_PROPOSAL_STATUSES: new Set(),
  projectHasPullRequests: () => false,
  proposalsToReveal: () => [],
  useSpecTaskPRProposals: () => ({ data: [] }),
}));
vi.mock("../../services/restartCheckInService", () => ({ restartSessionWithCheckIn: vi.fn() }));
vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ invalidateQueries: vi.fn(), setQueryData: vi.fn() }),
  useMutation: () => ({ mutate: vi.fn(), mutateAsync: vi.fn(), isPending: false }),
}));

describe("SpecTaskDetailContent panel lifecycle", () => {
  beforeEach(() => {
    window.localStorage.clear();
    mocks.setCurrentSessionId.mockClear();
    mocks.desktopSessionEffects.length = 0;
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      value: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    });
  });

  it("unmounts the desktop stream when collapsed and remounts it when reopened", async () => {
    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);
    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Chat only" }));
    await waitFor(() => expect(screen.queryByTestId("desktop-stream")).not.toBeInTheDocument());
    expect(window.localStorage.getItem(specTaskContentPanelStorageKey(mocks.task.id)))
      .toBe("closed");

    fireEvent.click(screen.getByRole("button", { name: "Split view" }));
    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();
    expect(window.localStorage.getItem(specTaskContentPanelStorageKey(mocks.task.id)))
      .toBe("open");
  });

  it("keeps the stream unmounted when a saved collapsed task mounts", async () => {
    window.localStorage.setItem(specTaskContentPanelStorageKey(mocks.task.id), "closed");

    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);

    expect(await screen.findByRole("button", { name: "Chat only", pressed: true }))
      .toBeInTheDocument();
    expect(screen.queryByTestId("desktop-stream")).not.toBeInTheDocument();
  });

  it("does not expose a new task stream before applying its saved collapsed state", async () => {
    const firstTaskId = "spt_open";
    const closedTaskId = "spt_closed";
    window.localStorage.setItem(specTaskContentPanelStorageKey(closedTaskId), "closed");
    const view = render(
      <SpecTaskDetailContent taskId={firstTaskId} allowContentCollapse />,
    );
    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();
    await waitFor(() => {
      expect(mocks.desktopSessionEffects).toContain(`ses_${firstTaskId}`);
    });

    view.rerender(
      <SpecTaskDetailContent taskId={closedTaskId} allowContentCollapse />,
    );

    expect(await screen.findByRole("button", { name: "Chat only", pressed: true }))
      .toBeInTheDocument();
    expect(screen.queryByTestId("desktop-stream")).not.toBeInTheDocument();
    expect(mocks.desktopSessionEffects).not.toContain(`ses_${closedTaskId}`);
  });
});
