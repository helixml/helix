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
    completion_requested_at: undefined as string | undefined,
  },
  setCurrentSessionId: vi.fn(),
  desktopSessionEffects: [] as string[],
  isBigScreen: true,
  routerParams: {} as Record<string, string>,
  mergeParams: vi.fn(),
  designReviews: [] as Array<{ id: string; status: string }>,
}));

// Org members are read through React Query; this test doesn't exercise them.
vi.mock("../../services/orgService", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../services/orgService")>()),
  useOrganizationMembers: () => ({ data: undefined, isLoading: false }),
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
vi.mock("../session/AgentChat", () => ({
  default: ({ actionCards }: { actionCards?: React.ReactNode }) => <div>Agent chat{actionCards}</div>,
}));
vi.mock("../agent/CodeAgentExecutionControls", () => ({ default: () => null }));
vi.mock("./SandboxStatusIndicator", () => ({ default: () => <div>Running</div> }));
vi.mock("./TaskChatMetadata", () => ({ default: () => null }));
vi.mock("./SpecTaskActionButtons", () => ({
  default: ({ completionRequestPending }: { completionRequestPending?: boolean }) => (
    <div data-testid="task-actions" data-completion-pending={String(!!completionRequestPending)} />
  ),
}));
vi.mock("./DiffViewer", () => ({ default: () => null }));
vi.mock("./SandboxBrowser", () => ({ default: () => null }));
vi.mock("../session/SubagentsPanel", () => ({ default: () => null }));
vi.mock("../usage/SessionUsagePanel", () => ({ default: () => null }));
vi.mock("../spec-tasks/DesignReviewContent", () => ({
  default: ({ onClose }: { onClose: () => void }) => (
    <button onClick={onClose}>
      Approve embedded design
    </button>
  ),
}));
vi.mock("../tools/AgentToolsPicker", () => ({ default: () => null }));
vi.mock("./TaskAttachmentsPanel", () => ({ default: () => null }));
vi.mock("./SharePreviewSection", () => ({ default: () => null }));
vi.mock("./PRProposalCard", () => ({ default: () => null }));
vi.mock("./CompletionRequestCard", () => ({
  default: () => <div data-testid="completion-card" />,
}));
vi.mock("../specTask/CloneTaskDialog", () => ({ default: () => null }));
vi.mock("./SpecTaskShareDialog", () => ({ default: () => null }));
vi.mock("./MarkDoneDialog", () => ({ default: () => null }));
vi.mock("./ArchiveConfirmDialog", () => ({ default: () => null }));
vi.mock("../specTask/CloneGroupProgress", () => ({ default: () => null }));

vi.mock("../../hooks/useIsBigScreen", () => ({ default: () => mocks.isBigScreen }));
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
  default: () => ({ params: mocks.routerParams, mergeParams: mocks.mergeParams, navigate: vi.fn() }),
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
vi.mock("../../services/designReviewService", () => ({
  useDesignReviews: () => ({ data: { reviews: mocks.designReviews } }),
}));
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

const chooseLayout = (label: string) => {
  fireEvent.click(screen.getByRole("button", { name: /^Layout: / }));
  fireEvent.click(screen.getByRole("menuitemradio", { name: label }));
};

describe("SpecTaskDetailContent panel lifecycle", () => {
  beforeEach(() => {
    window.localStorage.clear();
    mocks.setCurrentSessionId.mockClear();
    mocks.desktopSessionEffects.length = 0;
    mocks.task.completion_requested_at = undefined;
    mocks.task.status = "pull_request";
    mocks.task.sandbox_runtime = "ubuntu";
    mocks.isBigScreen = true;
    mocks.routerParams = {};
    mocks.mergeParams.mockClear();
    mocks.designReviews = [];
    Object.defineProperty(window, "matchMedia", {
      configurable: true,
      value: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    });
  });

  it("unmounts the desktop stream when collapsed and remounts it when reopened", async () => {
    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);
    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();

    chooseLayout("Chat only");
    await waitFor(() => expect(screen.queryByTestId("desktop-stream")).not.toBeInTheDocument());
    expect(window.localStorage.getItem(specTaskContentPanelStorageKey(mocks.task.id)))
      .toBe("closed");

    chooseLayout("Side-by-side");
    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();
    expect(window.localStorage.getItem(specTaskContentPanelStorageKey(mocks.task.id)))
      .toBe("open");
  });

  it("keeps the stream unmounted when a saved collapsed task mounts", async () => {
    window.localStorage.setItem(specTaskContentPanelStorageKey(mocks.task.id), "closed");

    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);

    expect(await screen.findByRole("button", { name: "Layout: Chat only" }))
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

    expect(await screen.findByRole("button", { name: "Layout: Chat only" }))
      .toBeInTheDocument();
    expect(screen.queryByTestId("desktop-stream")).not.toBeInTheDocument();
    expect(mocks.desktopSessionEffects).not.toContain(`ses_${closedTaskId}`);
  });

  it("leaves Mark done to the pending completion card in pull-request status", async () => {
    mocks.task.completion_requested_at = "2026-12-14T10:00:00Z";
    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);

    expect(await screen.findByTestId("completion-card")).toBeInTheDocument();
    for (const actions of screen.getAllByTestId("task-actions")) {
      expect(actions).toHaveAttribute("data-completion-pending", "true");
    }
    // Mark done was the only overflow item, so the overflow menu is gone too.
    expect(screen.queryByRole("button", { name: "More actions" })).not.toBeInTheDocument();
  });

  it("keeps the manual Mark done fallback without a pending request", async () => {
    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);

    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();
    expect(screen.queryByTestId("completion-card")).not.toBeInTheDocument();
    expect(screen.getByTestId("task-actions")).toHaveAttribute("data-completion-pending", "false");
    fireEvent.click(screen.getByRole("button", { name: "More actions" }));
    expect(screen.getByRole("menuitem", { name: "Mark done" })).toBeInTheDocument();
  });

  it("confines view tabs to the workspace pane and moves the header to chat when chat only", async () => {
    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);
    expect(await screen.findByTestId("desktop-stream")).toBeInTheDocument();
    expect(screen.getAllByRole("toolbar", { name: "Workspace" })).toHaveLength(1);
    expect(screen.getByRole("button", { name: "Layout: Side-by-side" })).toBeInTheDocument();

    chooseLayout("Chat only");
    await waitFor(() =>
      expect(screen.queryByRole("toolbar", { name: "Workspace" })).not.toBeInTheDocument(),
    );
    expect(screen.getByRole("button", { name: "Layout: Chat only" })).toBeInTheDocument();
    expect(screen.getByTestId("task-actions")).toBeInTheDocument();
    // Desktop controls and the overflow menu stay reachable without leaving Chat only.
    expect(screen.getByRole("toolbar", { name: "Task controls" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "More actions" }));
    expect(screen.getByRole("menuitem", { name: "Terminal" })).toBeInTheDocument();
    expect(screen.getByRole("menuitem", { name: "Mark done" })).toBeInTheDocument();
  });

  it.each([
    { layout: "desktop", isBigScreen: true, runtime: "ubuntu", expectedView: "desktop" },
    { layout: "headless", isBigScreen: true, runtime: "headless-ubuntu", expectedView: "changes" },
    { layout: "mobile", isBigScreen: false, runtime: "ubuntu", expectedView: "chat" },
  ])("changes the $layout review view once after approval", async ({
    isBigScreen,
    runtime,
    expectedView,
  }) => {
    mocks.task.status = "spec_review";
    mocks.task.sandbox_runtime = runtime;
    mocks.isBigScreen = isBigScreen;
    mocks.routerParams = { view: "plan" };
    mocks.designReviews = [{ id: "review-one", status: "pending" }];

    render(<SpecTaskDetailContent taskId={mocks.task.id} allowContentCollapse />);
    fireEvent.click(await screen.findByRole("button", { name: "Approve embedded design" }));

    expect(mocks.mergeParams).toHaveBeenCalledOnce();
    expect(mocks.mergeParams).toHaveBeenCalledWith({ view: expectedView });
  });
});
