// @vitest-environment jsdom
import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import SpecTaskDetailPage from "./SpecTaskDetailPage";

const mocks = vi.hoisted(() => ({
  cacheTaskName: vi.fn(),
  detailContent: vi.fn(),
  routeName: "org_project-task-detail",
  task: { id: "task-1", name: "Test task", project_id: "project-1" },
}));

vi.mock("react-router5", () => ({
  useRoute: () => ({
    route: {
      name: mocks.routeName,
      params: { id: "project-1", taskId: "task-1" },
    },
  }),
}));
vi.mock("../services/specTaskService", () => ({
  useSpecTask: () => ({ data: mocks.task, isLoading: false }),
}));
vi.mock("../services", () => ({
  useGetProject: () => ({ data: { id: "project-1", name: "Test project" }, isLoading: false }),
}));
vi.mock("../hooks/useAccount", () => ({
  default: () => ({ orgNavigate: vi.fn() }),
}));
vi.mock("../lib/navHistory", () => ({ cacheTaskName: mocks.cacheTaskName }));
vi.mock("../components/system/Page", () => ({
  default: ({ children, topbarContent }: { children: React.ReactNode; topbarContent?: React.ReactNode }) => (
    <div>{topbarContent}{children}</div>
  ),
}));
vi.mock("../components/tasks/SpecTaskDetailContent", () => ({
  default: (props: Record<string, unknown>) => {
    mocks.detailContent(props);
    return <div data-testid="task-content" />;
  },
}));
vi.mock("../components/tasks/NewSpecTaskForm", () => ({
  default: () => <div data-testid="new-spec-task-form" />,
}));
vi.mock("./NotFound", () => ({
  default: () => <div>Page not found</div>,
}));

describe("SpecTaskDetailPage", () => {
  beforeEach(() => {
    mocks.cacheTaskName.mockClear();
    mocks.detailContent.mockClear();
    mocks.routeName = "org_project-task-detail";
    mocks.task.project_id = "project-1";
  });

  it.each(["org_project-task-detail", "org_chat-task"])(
    "gives the %s route the same workspace layout control",
    (routeName) => {
      mocks.routeName = routeName;

      render(<SpecTaskDetailPage />);

      expect(mocks.detailContent.mock.lastCall?.[0]).toMatchObject({
        allowContentCollapse: true,
      });
    },
  );

  it("keeps review auto-open enabled in the Chat task view", () => {
    mocks.routeName = "org_chat-task";

    render(<SpecTaskDetailPage />);

    expect(mocks.detailContent.mock.lastCall?.[0]).not.toHaveProperty(
      "autoOpenReview",
    );
  });

  it("does not open a new task when Enter comes from a shadow-DOM editor", () => {
    render(<SpecTaskDetailPage />);

    const editorHost = document.createElement("diffs-container");
    const shadowRoot = editorHost.attachShadow({ mode: "open" });
    const editor = document.createElement("div");
    editor.contentEditable = "true";
    shadowRoot.appendChild(editor);
    screen.getByTestId("task-content").appendChild(editorHost);
    let outerTarget: EventTarget | null = null;
    const observeTarget = (event: KeyboardEvent) => {
      outerTarget = event.target;
    };
    window.addEventListener("keydown", observeTarget);

    editor.dispatchEvent(new KeyboardEvent("keydown", {
      key: "Enter",
      bubbles: true,
      composed: true,
    }));
    window.removeEventListener("keydown", observeTarget);

    expect(outerTarget).toBe(editorHost);
    expect(screen.queryByTestId("new-spec-task-form")).not.toBeInTheDocument();
  });

  it("opens a new task from the explicit toolbar action", () => {
    render(<SpecTaskDetailPage />);

    fireEvent.click(screen.getByRole("button", { name: "Create New Task" }));

    expect(screen.getByTestId("new-spec-task-form")).toBeInTheDocument();
  });

  it("rejects a task URL for a different project", () => {
    mocks.task.project_id = "project-2";

    render(<SpecTaskDetailPage />);

    expect(screen.getByText("Page not found")).toBeInTheDocument();
    expect(screen.queryByTestId("task-content")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Create New Task" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Open in Split Screen" })).not.toBeInTheDocument();
    expect(mocks.cacheTaskName).not.toHaveBeenCalled();
  });
});
