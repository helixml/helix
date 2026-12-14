import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import SpecTaskActionButtons, {
  SANDBOX_STOPPED_TOOLTIP,
  type SpecTaskForActions,
} from "./SpecTaskActionButtons";

// The component's data hooks all resolve to "nothing pending, nothing to
// connect" so the tests exercise the button-gating logic rather than mutation
// or OAuth state.
const idleMutation = { mutate: vi.fn(), isPending: false };

vi.mock("../../services/specTaskWorkflowService", () => ({
  useApproveImplementation: () => idleMutation,
  useStopAgent: () => idleMutation,
  useSkipSpec: () => idleMutation,
  useReopenTask: () => idleMutation,
}));

vi.mock("../../services/specTaskService", () => ({
  useUpdateSpecTask: () => idleMutation,
}));

vi.mock("../../services/oauthProvidersService", () => ({
  useListOAuthProviders: () => ({ data: [] }),
  useListOAuthConnections: () => ({ data: [] }),
}));

const decideCompletion = { mutate: vi.fn(), isPending: false };
vi.mock("../../services/specTaskCompletionService", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../services/specTaskCompletionService")>()),
  useDecideCompletion: () => decideCompletion,
}));

vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}));

vi.mock("../../hooks/useOAuthFlow", () => ({
  useOAuthFlow: () => ({ startOAuthFlow: vi.fn(), isLoading: false }),
}));

const implementationTask = (
  overrides: Partial<SpecTaskForActions> = {},
): SpecTaskForActions => ({
  id: "spt_1",
  status: "implementation",
  branch_name: "feature/000345-can-we-look-into",
  base_branch: "master",
  last_push_at: "2026-08-15T07:30:00.000Z",
  sandbox_state: "running",
  ...overrides,
});

const acceptButton = () => screen.getByRole("button", { name: /Accept/i });

beforeEach(() => {
  vi.clearAllMocks();
});

describe.each(["inline", "stacked"] as const)(
  "SpecTaskActionButtons (%s) Accept gating",
  (variant) => {
    // Internal repos: Accept merges the task branch on the server.
    const renderButtons = (task: SpecTaskForActions) =>
      render(<SpecTaskActionButtons task={task} variant={variant} />);

    it("enables Accept while the sandbox is running", () => {
      renderButtons(implementationTask());

      expect(acceptButton()).toBeEnabled();
    });

    // The commits already reached the control plane's copy of the repo, so it
    // can push them to the remote and open the PR without the sandbox. This is
    // the common "agent finished, container was reaped" case.
    it("enables Accept once the sandbox has stopped, if the agent pushed", () => {
      renderButtons(implementationTask({ sandbox_state: "absent" }));

      expect(acceptButton()).toBeEnabled();
    });

    // Nothing has reached the server, but a live agent can still be told to
    // commit and push before the PR opens.
    it("enables Accept before the first push while the sandbox is live", () => {
      renderButtons(
        implementationTask({ last_push_at: undefined, sandbox_state: "running" }),
      );

      expect(acceptButton()).toBeEnabled();
    });

    // Neither source of commits exists: nothing pushed, and no agent to push.
    it("disables Accept when nothing was pushed and the sandbox is gone", () => {
      renderButtons(
        implementationTask({ last_push_at: undefined, sandbox_state: "absent" }),
      );

      expect(acceptButton()).toBeDisabled();
    });

    // "starting" means the container exists but the agent has not connected
    // yet, so it cannot receive the commit-and-push instruction.
    it("disables Accept before the first push while the sandbox is starting", () => {
      renderButtons(
        implementationTask({ last_push_at: undefined, sandbox_state: "starting" }),
      );

      expect(acceptButton()).toBeDisabled();
    });

    it("disables Accept when the task never had a sandbox or a push", () => {
      renderButtons(
        implementationTask({ last_push_at: undefined, sandbox_state: undefined }),
      );

      expect(acceptButton()).toBeDisabled();
    });

    it("explains why Accept is unavailable", async () => {
      renderButtons(
        implementationTask({ last_push_at: undefined, sandbox_state: "absent" }),
      );

      // MUI renders the tooltip text into the trigger's aria description via
      // the title attribute on the wrapping span until hover; assert on the
      // accessible description the user gets either way.
      expect(
        await screen.findByLabelText(SANDBOX_STOPPED_TOOLTIP, { exact: false }),
      ).toBeInTheDocument();
    });
  },
);

// PRs open only from the agent's proposals, so there is no button that asks
// the agent for one — the user can simply tell it.
describe.each(["inline", "stacked"] as const)(
  "SpecTaskActionButtons (%s) external repositories",
  (variant) => {
    it("offers no approve button: PRs come from the agent's proposals", () => {
      render(
        <SpecTaskActionButtons task={implementationTask()} variant={variant} hasExternalRepo />,
      );
      expect(screen.queryByRole("button", { name: /Accept|Request PR/i })).not.toBeInTheDocument();
    });

    it("lists every pull request of a task, merged or open", () => {
      const task = implementationTask({
        status: "pull_request",
        repo_pull_requests: [
          { repository_id: "repo-1", pr_id: "67", pr_number: 67, pr_url: "https://github.com/helixml/helix/pull/67", pr_state: "open" },
          { repository_id: "repo-1", pr_id: "66", pr_number: 66, pr_url: "https://github.com/helixml/helix/pull/66", pr_state: "merged" },
        ],
      });
      render(<SpecTaskActionButtons task={task} variant={variant} hasExternalRepo />);

      fireEvent.click(screen.getByRole("button", { name: /2 (PRs|Pull Requests)/i }));
      expect(screen.getAllByRole("menuitem").map((item) => item.getAttribute("href"))).toEqual([
        "https://github.com/helixml/helix/pull/67",
        "https://github.com/helixml/helix/pull/66",
      ]);
      expect(screen.queryByRole("button", { name: /Request PR/i })).not.toBeInTheDocument();
    });
  },
);

// sandbox_state is REQUIRED on SpecTaskForActions, and this is what keeps it
// that way. Every test above supplies it, which is precisely why the suite
// stayed green while both real call sites — SpecTaskDetailContent.renderTaskActions
// and TaskCard — rebuilt the task as a subset object and dropped it. An absent
// field reads as "sandbox stopped", which disabled Open PR while Reject (which
// does not consult it) stayed enabled: the button was permanently grey on
// desktop and mobile alike, with no way to merge from the UI.
//
// If someone makes the field optional again, the @ts-expect-error below becomes
// an unused suppression and the type-check fails. That is deliberate: this class
// of bug is invisible to a runtime test that constructs its own fixtures.
describe("SpecTaskForActions", () => {
  it("requires sandbox_state so a call site cannot silently omit it", () => {
    // @ts-expect-error - sandbox_state is required and deliberately missing here
    const missingSandboxState: SpecTaskForActions = {
      id: "spt_1",
      status: "implementation",
      branch_name: "feature/x",
      base_branch: "main",
      last_push_at: "2026-08-19T11:18:13.000Z",
    };
    expect(missingSandboxState.id).toBe("spt_1");
  });

  // The production case from 2026-08-19: the agent had pushed and the sandbox
  // was live, but the call site never forwarded sandbox_state.
  it("enables Accept when the sandbox is running and the agent has pushed", () => {
    render(
      <SpecTaskActionButtons task={implementationTask({ sandbox_state: "running" })} />,
    );
    expect(screen.getByRole("button", { name: /Accept/i })).toBeEnabled();
  });
});

describe("SpecTaskActionButtons skip planning", () => {
  it("starts the skip-planning mutation from spec generation", () => {
    render(
      <SpecTaskActionButtons
        task={{
          id: "spt_1",
          status: "spec_generation",
          sandbox_state: "running",
        }}
        variant="inline"
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: "Skip Planning" }));

    expect(idleMutation.mutate).toHaveBeenCalledOnce();
  });
});

describe("SpecTaskActionButtons pull request label", () => {
  it("shows the pull request number instead of the repository name", () => {
    render(
      <SpecTaskActionButtons
        task={implementationTask({
          status: "pull_request",
          repo_pull_requests: [{
            repository_name: "birding-3",
            pr_number: 19,
            pr_url: "https://github.com/ayghri/birding-3/pull/19",
          }],
        })}
        variant="inline"
      />,
    );

    expect(screen.getByRole("link", { name: "PR: #19" })).toHaveAttribute(
      "href",
      "https://github.com/ayghri/birding-3/pull/19",
    );
    expect(screen.queryByText("PR: birding-3")).not.toBeInTheDocument();
  });
});

// Merged pull requests never finish a task, so a task with PRs can always be
// marked done by hand — including to abandon it.
describe("SpecTaskActionButtons mark done", () => {
  beforeEach(() => decideCompletion.mutate.mockClear());

  it.each(["inline", "stacked"] as const)(
    "offers Mark done on a pull request task (%s) and confirms first",
    (variant) => {
      render(
        <SpecTaskActionButtons
          task={implementationTask({
            status: "pull_request",
            repo_pull_requests: [
              { pr_number: 1, pr_url: "https://github.com/a/b/pull/1", pr_state: "merged" },
              { pr_number: 2, pr_url: "https://github.com/a/b/pull/2", pr_state: "open" },
            ],
          })}
          variant={variant}
        />,
      );

      fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
      expect(decideCompletion.mutate).not.toHaveBeenCalled();
      expect(screen.getByText(/1 pull request is still open/)).toBeInTheDocument();

      fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
      expect(decideCompletion.mutate).toHaveBeenCalledWith(
        { decision: "approve" },
        expect.anything(),
      );
    },
  );

  it("is not offered before a pull request exists or once archived", () => {
    const { rerender } = render(
      <SpecTaskActionButtons task={implementationTask()} variant="inline" />,
    );
    expect(screen.queryByRole("button", { name: "Mark done" })).not.toBeInTheDocument();

    rerender(
      <SpecTaskActionButtons
        task={implementationTask({
          status: "pull_request",
          archived: true,
          repo_pull_requests: [{ pr_number: 1, pr_url: "https://github.com/a/b/pull/1", pr_state: "merged" }],
        })}
        variant="inline"
      />,
    );
    expect(screen.queryByRole("button", { name: "Mark done" })).not.toBeInTheDocument();
  });

  it("leaves Mark done to the pending completion card in pull-request status", () => {
    const prTask = implementationTask({
      status: "pull_request",
      repo_pull_requests: [{ pr_number: 7, pr_url: "https://github.com/a/b/pull/7", pr_state: "open" }],
    });
    const { rerender } = render(
      <SpecTaskActionButtons task={prTask} variant="inline" completionRequestPending />,
    );
    expect(screen.queryByRole("button", { name: "Mark done" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "PR: #7" })).toBeInTheDocument();

    // No pending request: the manual fallback is back.
    rerender(<SpecTaskActionButtons task={prTask} variant="inline" />);
    fireEvent.click(screen.getByRole("button", { name: "Mark done" }));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });
});

describe("SpecTaskActionButtons merged pull request", () => {
  it("is a quiet link until the task is done", () => {
    render(
      <SpecTaskActionButtons
        task={implementationTask({
          status: "pull_request",
          repo_pull_requests: [{ pr_number: 9, pr_url: "https://github.com/a/b/pull/9", pr_state: "merged" }],
        })}
        variant="inline"
      />,
    );

    const merged = screen.getByRole("link", { name: "Merged" });
    expect(merged).toHaveAttribute("href", "https://github.com/a/b/pull/9");
    expect(merged).toHaveClass("MuiButton-text");
    expect(merged).not.toHaveClass("MuiButton-contained");
  });

  it("stays a prominent button while the pull request is open", () => {
    render(
      <SpecTaskActionButtons
        task={implementationTask({
          status: "pull_request",
          repo_pull_requests: [{ pr_number: 9, pr_url: "https://github.com/a/b/pull/9", pr_state: "open" }],
        })}
        variant="inline"
      />,
    );

    expect(screen.getByRole("link", { name: "PR: #9" })).toHaveClass("MuiButton-contained");
  });
});
