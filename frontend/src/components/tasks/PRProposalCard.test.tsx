import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ThemeProvider, createTheme } from "@mui/material/styles";

import PRProposalCard from "./PRProposalCard";
import { useNotifyUserMessage, ActionCardCollapseScope } from "../session/actionCardCollapse";
import { TypesSpecTaskPRProposalStatus } from "../../api/api";

const decideMutate = vi.fn();
vi.mock("../../services/specTaskPRProposalService", () => ({
  useDecidePRProposalFor: () => ({ mutate: decideMutate, isPending: false }),
}));
vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ success: vi.fn(), error: vi.fn(), info: vi.fn() }),
}));

const proposal = {
  id: "prp_1",
  status: TypesSpecTaskPRProposalStatus.PRProposalStatusPending,
  head_branch: "feature/x",
  base_branch: "main",
  title: "feat: x",
  body: "body",
  repository_name: "helix",
};

function SendButton() {
  const notify = useNotifyUserMessage();
  return <button onClick={notify}>send</button>;
}

const renderCard = (p: typeof proposal & Record<string, unknown> = proposal) =>
  render(
    <ThemeProvider theme={createTheme()}>
      <ActionCardCollapseScope>
        <PRProposalCard owner={{ kind: "task", specTaskId: "spt_1" }} proposal={p} />
        <SendButton />
      </ActionCardCollapseScope>
    </ThemeProvider>,
  );

const header = () =>
  screen.getByRole("button", { name: /Agent wants to open a pull request/ });
const send = () => fireEvent.click(screen.getByRole("button", { name: "send" }));

describe("PRProposalCard", () => {
  it("opens a pending proposal and collapses it when the user sends a message", () => {
    renderCard();
    expect(header()).toHaveAttribute("aria-expanded", "true");

    send();
    expect(header()).toHaveAttribute("aria-expanded", "false");
    expect(header()).toHaveTextContent("feature/x → main · feat: x");
  });

  it("can be reopened by hand after auto-collapsing", () => {
    renderCard();
    send();
    fireEvent.click(header());
    expect(header()).toHaveAttribute("aria-expanded", "true");
  });

  it("asks to update an open pull request without offering to change its branches", () => {
    decideMutate.mockReset();
    renderCard({
      ...proposal,
      id: "prp_2",
      title: "feat: new title",
      updates_proposal_id: "prp_1",
      pr_number: 7,
      pr_url: "https://github.com/acme/app/pull/7",
    });

    expect(screen.getByRole("button", { name: /Agent wants to update pull request #7/ })).toBeInTheDocument();
    expect(screen.queryByLabelText("Head branch")).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "pull request #7" })).toHaveAttribute("href", "https://github.com/acme/app/pull/7");

    fireEvent.click(screen.getByRole("button", { name: "Approve & update PR" }));
    expect(decideMutate).toHaveBeenCalledWith(
      expect.objectContaining({
        proposalId: "prp_2",
        request: expect.objectContaining({ decision: "approve", head_branch: undefined, base_branch: undefined }),
      }),
      expect.any(Object),
    );
  });
});
