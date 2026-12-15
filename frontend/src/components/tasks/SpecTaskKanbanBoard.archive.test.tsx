import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, describe, expect, it, vi } from "vitest";

import SpecTaskKanbanBoard from "./SpecTaskKanbanBoard";

const mocks = vi.hoisted(() => ({
  archive: vi.fn(),
  error: vi.fn(),
  info: vi.fn(),
  success: vi.fn(),
  tasks: [{ id: "task-one", name: "First task", status: "backlog", metadata: {} }],
}));

vi.mock("../../services/specTaskService", () => ({
  useArchiveSpecTask: () => ({ mutateAsync: mocks.archive }),
  useBatchTaskProgress: () => ({ data: {} }),
  useBatchTaskUsage: () => ({ data: {} }),
  useSpecTasks: () => ({ data: mocks.tasks, isLoading: false, error: null }),
}));
vi.mock("../../hooks/useApi", () => ({ default: () => ({ getApiClient: () => ({}) }) }));
vi.mock("../../hooks/useAccount", () => ({
  default: () => ({
    user: { id: "user-one" },
    organizationTools: { organization: { memberships: [] } },
  }),
}));
vi.mock("../../hooks/useRouter", () => ({
  default: () => ({ params: {}, mergeParams: vi.fn(), replaceParams: vi.fn() }),
}));
vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({
    error: mocks.error,
    info: mocks.info,
    success: mocks.success,
  }),
}));
vi.mock("../../hooks/useSampleTypes", () => ({ useSampleTypes: () => ({ data: [], loading: false }) }));
vi.mock("../../hooks/useAttentionEvents", () => ({ useAttentionEvents: () => ({ events: [] }) }));
vi.mock("../../services/projectService", () => ({
  useGetProject: () => ({ data: { id: "project-one", name: "Project" } }),
  useUpdateProject: () => ({ mutateAsync: vi.fn() }),
}));
vi.mock("../../services/oauthProvidersService", () => ({ useListOAuthProviders: () => ({ data: [] }) }));
vi.mock("../../services/gitRepositoryService", () => ({
  useCreateSampleRepository: () => ({ mutateAsync: vi.fn() }),
}));
vi.mock("../../hooks/useOAuthFlow", () => ({ useOAuthFlow: () => ({ startOAuthFlow: vi.fn() }) }));
vi.mock("./TaDaAnimation", () => ({ default: () => null }));
vi.mock("./TaskCard", () => ({
  default: ({ task, onArchiveTask }: {
    task: { id: string; name: string };
    onArchiveTask: (task: unknown, archived: boolean, shiftKey?: boolean) => void;
  }) => (
    <div>
      <span>{task.name}</span>
      <button onClick={() => onArchiveTask(task, true, true)}>Archive {task.name}</button>
    </div>
  ),
}));
vi.mock("./MobileColumnSidebar", () => ({ default: () => null }));
vi.mock("./BacklogTableView", () => ({ default: () => null }));
vi.mock("./VCSConnectionLozenges", () => ({ default: () => null }));

describe("SpecTaskKanbanBoard archive feedback", () => {
  const renderBoard = () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    return render(
      <QueryClientProvider client={queryClient}>
        <SpecTaskKanbanBoard projectId="project-one" />
      </QueryClientProvider>,
    );
  };

  beforeEach(() => {
    mocks.archive.mockReset();
    mocks.error.mockReset();
    mocks.info.mockReset();
    mocks.success.mockReset();
    mocks.tasks = [{ id: "task-one", name: "First task", status: "backlog", metadata: {} }];
  });

  it("removes the task while archive is pending and does not wait for a list request", async () => {
    let resolveArchive!: () => void;
    mocks.archive.mockReturnValue(new Promise<void>((resolve) => { resolveArchive = resolve; }));
    renderBoard();

    fireEvent.click(await screen.findByRole("button", { name: "Archive First task" }));

    await waitFor(() => expect(screen.queryByText("First task")).not.toBeInTheDocument());
    expect(mocks.info).toHaveBeenCalledWith("Archiving task...");
    expect(mocks.success).not.toHaveBeenCalled();
    expect(mocks.archive).toHaveBeenCalledWith({ taskId: "task-one", archived: true });

    resolveArchive();
    await waitFor(() => expect(mocks.success).toHaveBeenCalledWith("Archived task"));
  });

  it("restores the task when archiving fails", async () => {
    let rejectArchive!: (error: Error) => void;
    mocks.archive.mockReturnValue(new Promise<void>((_, reject) => { rejectArchive = reject; }));
    renderBoard();

    fireEvent.click(await screen.findByRole("button", { name: "Archive First task" }));
    await waitFor(() => expect(screen.queryByText("First task")).not.toBeInTheDocument());

    rejectArchive(new Error("archive failed"));

    expect(await screen.findByText("First task")).toBeInTheDocument();
    expect(mocks.error).toHaveBeenCalledWith("Failed to archive task");
    expect(mocks.success).not.toHaveBeenCalled();
  });
});
