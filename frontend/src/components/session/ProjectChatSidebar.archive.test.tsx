import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import ProjectChatSidebar from "./ProjectChatSidebar";

const mocks = vi.hoisted(() => ({
  archive: vi.fn(),
  error: vi.fn(),
  info: vi.fn(),
  success: vi.fn(),
}));

vi.mock("../../hooks/useAccount", () => ({
  default: () => ({
    user: { id: "user-one", email: "user@example.invalid" },
    organizationTools: { organization: { id: "org-one", memberships: [] } },
    orgNavigate: vi.fn(),
  }),
}));
vi.mock("../../hooks/useRouter", () => ({
  default: () => ({ params: { org_id: "org-one" } }),
}));
vi.mock("../../hooks/useIsPhone", () => ({ default: () => false }));
vi.mock("../../hooks/useLightTheme", () => ({ default: () => ({ isLight: false }) }));
vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ error: mocks.error, info: mocks.info, success: mocks.success }),
}));
vi.mock("../../contexts/settingsDialog", () => ({ useSettingsDialog: () => ({ openDialog: vi.fn() }) }));
vi.mock("../../services/specTaskService", () => ({
  useArchiveSpecTask: () => ({ mutateAsync: mocks.archive }),
}));
vi.mock("../../services/sessionService", () => ({
  useArchiveSession: () => ({ mutateAsync: vi.fn() }),
}));
vi.mock("../../services/projectService", () => ({
  useSidebarProjectSummaries: () => ({
    data: [{ id: "project-one", name: "Project one", has_matching_sidebar_work: true }],
    isLoading: false,
    isError: false,
    refetch: vi.fn(),
  }),
}));
vi.mock("../../services/helixOrgService", () => ({
  useDeleteBotInstance: () => ({ mutateAsync: vi.fn() }),
  useListHelixOrgBots: () => ({ data: [], isLoading: false }),
}));
vi.mock("../../services/orgService", () => ({
  useOrganizationMembers: () => ({ data: [], isLoading: false }),
}));
vi.mock("../../services/gitRepositoryService", () => ({
  useCreateGitRepository: () => ({ mutateAsync: vi.fn() }),
  useGitRepositories: () => ({ data: [], isLoading: false }),
}));
vi.mock("../../services/chatPinService", () => ({ usePinnedChats: () => ({ data: [] }) }));
vi.mock("./useProjectChatSidebarPreferences", () => ({
  default: (_key: string, projects: unknown[]) => ({
    preferences: {
      projectSortOrder: "updated_at",
      threadSortOrder: "updated_at",
      visibleThreadCount: 6,
      manualProjectOrder: [],
    },
    sortedProjects: projects,
    setProjectSortOrder: vi.fn(),
    setThreadSortOrder: vi.fn(),
    setVisibleThreadCount: vi.fn(),
    setManualProjectOrder: vi.fn(),
  }),
}));
vi.mock("./useProjectChatSidebarDrag", () => ({
  default: () => ({
    projectDragSensors: [],
    dragInProgressRef: { current: false },
    suppressClickAfterDragRef: { current: false },
    effectiveCollapsedGroups: new Set(),
    handleProjectDragStart: vi.fn(),
    handleProjectDragCancel: vi.fn(),
    handleProjectDragEnd: vi.fn(),
  }),
}));
vi.mock("./ProjectChatGroup", () => ({
  default: ({ archivingItemId, onArchiveItem }: {
    archivingItemId: string | null;
    onArchiveItem: (item: unknown) => void;
  }) => {
    const item = {
      id: "task-one",
      kind: "spec-task",
      title: "Sidebar task",
      projectId: "project-one",
      task: { id: "task-one", status: "implementation", sandbox_state: "running" },
    };
    return (
      <button disabled={!!archivingItemId} onClick={() => onArchiveItem(item)}>
        {archivingItemId === item.id ? "Archiving Sidebar task" : "Archive Sidebar task"}
      </button>
    );
  },
}));
vi.mock("../widgets/SimpleConfirmWindow", () => ({
  default: ({ onSubmit }: { onSubmit: () => void }) => (
    <div role="dialog" aria-label="Archive spec task">
      <button onClick={onSubmit}>Confirm archive</button>
    </div>
  ),
}));
vi.mock("./SortableProject", () => ({
  default: ({ render }: { render: (props: object) => React.ReactNode }) => render({}),
}));
vi.mock("./ProjectChatBotsGroup", () => ({ default: () => null, botGroupId: (id: string) => id }));
vi.mock("./ProjectChatPeopleSection", () => ({ default: () => null }));
vi.mock("./ProjectChatSectionHeader", () => ({ default: () => null }));
vi.mock("./ProjectChatItemContextMenu", () => ({ default: () => null }));
vi.mock("./ProjectChatProjectContextMenu", () => ({ default: () => null }));
vi.mock("./ProjectChatGroupByControl", () => ({ default: () => null }));
vi.mock("./ProjectChatSidebarOptions", () => ({ default: () => null }));
vi.mock("./ProjectChatSidebarProjectFilter", () => ({ default: () => null }));
vi.mock("./ChatSidebarBrandHeader", () => ({ default: () => null }));
vi.mock("./NewChatProjectDialog", () => ({ default: () => null }));
vi.mock("./ProjectChatSidebarMobileBar", () => ({ default: () => null, MOBILE_BAR_CLEARANCE: 0 }));
vi.mock("../helix-org/NewBotDialog", () => ({ default: () => null }));
vi.mock("../project/CreateProjectDialog", () => ({ default: () => null }));

describe("ProjectChatSidebar archive feedback", () => {
  beforeEach(() => {
    window.localStorage.clear();
    window.localStorage.setItem("helix:project-chat-sidebar:group-by:org-one", "project");
    mocks.archive.mockReset();
    mocks.error.mockReset();
    mocks.info.mockReset();
    mocks.success.mockReset();
  });

  it("closes confirmation and marks the row pending before the archive request finishes", async () => {
    let resolveArchive!: () => void;
    mocks.archive.mockReturnValue(new Promise<void>((resolve) => { resolveArchive = resolve; }));
    render(<ProjectChatSidebar onCollapse={vi.fn()} onOpenSession={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "Archive Sidebar task" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm archive" }));

    expect(screen.queryByRole("dialog", { name: "Archive spec task" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Archiving Sidebar task" })).toBeDisabled();
    expect(mocks.info).toHaveBeenCalledWith("Archiving task...");
    expect(mocks.success).not.toHaveBeenCalled();
    expect(mocks.archive).toHaveBeenCalledWith({
      taskId: "task-one",
      archived: true,
      stopAgent: true,
    });

    resolveArchive();
    await waitFor(() => expect(mocks.success).toHaveBeenCalledWith("Archived task"));
  });

  it("restores the archive action when the request fails", async () => {
    let rejectArchive!: (error: Error) => void;
    mocks.archive.mockReturnValue(new Promise<void>((_, reject) => { rejectArchive = reject; }));
    render(<ProjectChatSidebar onCollapse={vi.fn()} onOpenSession={vi.fn()} />);

    fireEvent.click(screen.getByRole("button", { name: "Archive Sidebar task" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm archive" }));
    rejectArchive(new Error("archive failed"));

    expect(await screen.findByRole("button", { name: "Archive Sidebar task" })).toBeEnabled();
    expect(mocks.error).toHaveBeenCalledWith("Failed to archive task");
    expect(mocks.success).not.toHaveBeenCalled();
  });
});
