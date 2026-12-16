import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import NewSpecTaskForm from "./NewSpecTaskForm";

vi.mock("@tanstack/react-query", () => ({
  useQuery: () => ({
    data: ["main", "feature/alpha", "feature/beta"],
  }),
  useMutation: () => ({ mutateAsync: vi.fn().mockResolvedValue({}) }),
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));
vi.mock("react-dropzone", () => ({
  useDropzone: () => ({ getRootProps: () => ({}), isDragActive: false }),
}));
vi.mock("../../hooks/useAccount", () => ({
  default: () => ({
    user: { id: "user-1", email: "user@example.com" },
    organizationTools: { organization: { memberships: [] } },
    setShowLoginWindow: vi.fn(),
  }),
}));
vi.mock("../../hooks/useApi", () => ({
  default: () => ({ getApiClient: () => ({}) }),
}));
const snackbarError = vi.hoisted(() => vi.fn());
vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ error: snackbarError, success: vi.fn() }),
}));
vi.mock("../../hooks/useApps", () => ({
  default: () => ({ apps: [{ id: "app-1", config: { helix: {} } }], loadApps: vi.fn() }),
}));
vi.mock("../../utils/apps", () => ({ isCodingAgent: () => true }));
vi.mock("../../services", () => ({
  useGetProject: () => ({
    data: { code_agent_config: undefined, default_repo_id: "repo-1" },
  }),
  useGetProjectRepositories: () => ({
    data: [{ id: "repo-1", default_branch: "main" }],
  }),
}));
vi.mock("../../services/specTaskService", () => ({
  useSpecTasks: () => ({ data: [] }),
  useProjectLabels: () => ({ data: [] }),
  useAddLabel: () => ({ mutateAsync: vi.fn() }),
}));
vi.mock("../../services/specTaskAttachmentsService", () => ({
  SPEC_TASK_ATTACHMENT_MAX_BYTES: 1_000_000,
  SPEC_TASK_ATTACHMENT_MAX_PER_TASK: 10,
  useUploadSpecTaskAttachments: () => ({ mutateAsync: vi.fn() }),
}));
vi.mock("./AssigneeSelector", () => ({ default: () => null }));
vi.mock("../widgets/OrganizationUserAvatar", () => ({
  default: () => null,
  resolveOrganizationUser: () => undefined,
}));
vi.mock("./GooseRecipeSelector", () => ({ default: () => null }));
vi.mock("../agent/CodingAgentForm", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../agent/CodingAgentForm")>()),
  default: () => null,
}));
vi.mock("./SpecTaskExecutionControls", () => ({ default: () => null }));

describe("NewSpecTaskForm", () => {
  beforeEach(() => {
    localStorage.clear();
    snackbarError.mockClear();
  });

  const renderForm = () =>
    render(
      <NewSpecTaskForm projectId="project-1" onTaskCreated={vi.fn()} onClose={vi.fn()} />,
    );
  const description = () =>
    screen.getByRole("textbox", { name: /Describe what you want to get done/i });
  const pngFile = (size = 100_000) =>
    new File([new Uint8Array(size)], "image.png", { type: "image/png" });
  const paste = (files: File[], text = "") =>
    fireEvent.paste(description(), {
      clipboardData: { files, items: [], getData: () => text },
    });

  it("attaches a pasted image without changing the description", () => {
    renderForm();
    fireEvent.change(description(), { target: { value: "Fix the button" } });
    paste([pngFile()]);
    expect(screen.getByText(/^pasted-image-.*\.png/)).toBeInTheDocument();
    expect(description()).toHaveValue("Fix the button");
  });

  it("does not attach anything for a text-only paste", () => {
    renderForm();
    paste([], "hello");
    expect(screen.queryByText(/pasted-image-/)).not.toBeInTheDocument();
  });

  const pastedNames = () =>
    screen.queryAllByText(/^pasted-image-/).map((el) => el.textContent);

  it("gives each pasted image a unique name, within and across pastes", () => {
    renderForm();
    paste([pngFile(), pngFile()]);
    paste([pngFile()]);
    const names = pastedNames();
    expect(names).toHaveLength(3);
    expect(new Set(names).size).toBe(3);
  });

  it("applies the attachment limit to pasted images", () => {
    renderForm();
    paste(Array.from({ length: 11 }, () => pngFile()));
    expect(snackbarError).toHaveBeenCalledWith(expect.stringMatching(/limit is 10/));
    expect(screen.queryByText(/pasted-image-/)).not.toBeInTheDocument();
  });

  it("keeps plain Enter available for new lines in the description", () => {
    const onClose = vi.fn();
    render(
      <NewSpecTaskForm
        projectId="project-1"
        onTaskCreated={vi.fn()}
        onClose={onClose}
      />,
    );

    const description = screen.getByRole("textbox", {
      name: /Describe what you want to get done/i,
    });
    expect(fireEvent.keyDown(description, { key: "Enter" })).toBe(true);
    expect(onClose).not.toHaveBeenCalled();

    fireEvent.change(description, { target: { value: "First line\nSecond line" } });
    expect(description).toHaveValue("First line\nSecond line");
  });

  it("renders a searchable existing-branch dropdown with a bounded list", () => {
    render(
      <NewSpecTaskForm
        projectId="project-1"
        onTaskCreated={vi.fn()}
        onClose={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByText("Continue existing"));
    const branchSearch = screen.getByPlaceholderText("Search branches");
    expect(branchSearch).toBeInTheDocument();
    fireEvent.mouseDown(branchSearch);

    expect(screen.getByText("feature/beta")).toBeInTheDocument();
    expect(screen.getByRole("listbox")).toHaveStyle({ maxHeight: "240px" });
  });
});
