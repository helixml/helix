import React from "react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import { TypesInteractionState, type TypesInteraction } from "../../api/api";
import AgentChat from "./AgentChat";
import { ActionCardCollapseScope, useCollapseOnUserMessage } from "./actionCardCollapse";

const pendingQuestion = {
  request_id: "request-1",
  questions: [
    {
      id: "framework",
      header: "Framework",
      question: "Which framework?",
      options: [{ label: "React" }],
    },
  ],
};
const { latestInteractions, newInference, pendingQuestionInteractions, sessionQueueEntries, promptHistory, secretRequests } = vi.hoisted(() => ({
  promptHistory: { current: { hasHistory: false, historySettled: true } },
  latestInteractions: {
    current: {
      totalCount: 12,
      interactions: [{ id: "interaction-new", state: "complete" }],
    },
  },
  newInference: vi.fn(),
  pendingQuestionInteractions: { current: [] as TypesInteraction[] },
  sessionQueueEntries: { current: [] as Array<{ id: string }> },
  secretRequests: { current: [] as Array<{ id: string; title: string; status: string; fields: Array<{ name: string; label: string; secret?: boolean }> }> },
}));

vi.mock("../../contexts/streaming", () => ({
  useStreaming: () => ({ NewInference: newInference }),
}));

vi.mock("../../hooks/useApi", () => ({
  default: () => ({ getApiClient: () => ({}) }),
}));

vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ error: vi.fn(), info: vi.fn() }),
}));

vi.mock("../../services/sessionService", () => ({
  // AgentChat reads the session for the agent's steering capability.
  useGetSession: () => ({ data: undefined }),
  useListInteractions: (
    _sessionId: string,
    _page: number,
    _perPage: number,
    _order: string,
    options?: { pendingQuestionOnly?: boolean },
  ) => ({
    data: {
      data: options?.pendingQuestionOnly
        ? {
            totalCount: pendingQuestionInteractions.current.length,
            interactions: pendingQuestionInteractions.current,
          }
        : {
            ...latestInteractions.current,
          },
    },
    refetch: vi.fn(),
  }),
}));

vi.mock("../../services/specTaskService", () => ({
  useRefreshSpecTaskStatus: () => vi.fn(),
}));

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ invalidateQueries: vi.fn() }),
}));

vi.mock("../../services/sessionSecretRequestService", () => ({
  sessionSecretRequestsQueryKey: (sessionId: string) => ["sessionSecretRequests", sessionId],
  useSessionSecretRequests: () => ({ data: { data: { requests: secretRequests.current } } }),
  useSubmitSessionSecretRequest: () => ({ mutate: vi.fn(), reset: vi.fn(), isPending: false }),
  useCancelSessionSecretRequest: () => ({ mutate: vi.fn(), isPending: false }),
}));

vi.mock("../common/RobustPromptInput", () => ({
  default: ({ hasAttachedHeader, onSend, onWillSend, sendMode }: {
    hasAttachedHeader?: boolean;
    onSend: (message: string) => Promise<void>;
    onWillSend?: () => void;
    sendMode: "queued" | "direct";
  }) => (
    <button
      data-testid="composer"
      data-has-attached-header={String(hasAttachedHeader)}
      onClick={() => {
        onWillSend?.();
        if (sendMode === "direct") void onSend("hello");
      }}
    >
      Send
    </button>
  ),
}));

vi.mock("./EmbeddedSessionView", () => ({
  default: React.forwardRef(function EmbeddedSessionView(
    { assistantPortraitIndex, trailingContent }: { assistantPortraitIndex?: number; trailingContent?: React.ReactNode },
    _ref,
  ) {
    return <div data-testid="session-view" data-portrait-index={assistantPortraitIndex}>{trailingContent}</div>;
  }),
}));

vi.mock("./PendingQuestionCard", () => ({
  default: ({ interactionId }: { interactionId: string }) => (
    <div data-testid="pending-question" data-interaction-id={interactionId} />
  ),
}));

vi.mock("./useSessionPromptQueue", () => ({
  useSessionPromptQueue: () => ({
    entries: sessionQueueEntries.current,
    remove: vi.fn(),
    restartAgent: vi.fn(),
    hasHistory: promptHistory.current.hasHistory || sessionQueueEntries.current.length > 0,
    historySettled: promptHistory.current.historySettled,
  }),
}));

vi.mock("./SessionPromptQueue", () => ({
  default: () => <div data-testid="session-prompt-queue" />,
}));

describe("AgentChat pending question placement", () => {
  beforeEach(() => {
    latestInteractions.current = {
      totalCount: 12,
      interactions: [{ id: "interaction-new", state: "complete" }],
    };
    newInference.mockReset();
    newInference.mockResolvedValue(undefined);
    sessionQueueEntries.current = [];
    promptHistory.current = { hasHistory: false, historySettled: true };
    secretRequests.current = [];
    pendingQuestionInteractions.current = [{
      id: "interaction-old",
      state: TypesInteractionState.InteractionStateWaiting,
      pending_question: pendingQuestion,
    }];
  });

  it("keeps the welcome composer mounted until the first send succeeds", async () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    pendingQuestionInteractions.current = [];
    let finishSend: () => void = () => {};
    newInference.mockReturnValueOnce(new Promise<void>((resolve) => {
      finishSend = resolve;
    }));
    render(<AgentChat sessionId="session-1" minimal />);

    fireEvent.click(screen.getByTestId("composer"));

    expect(screen.getByText("What would you like to know?")).toBeInTheDocument();
    await act(async () => finishSend());
    await waitFor(() => {
      expect(screen.queryByText("What would you like to know?")).not.toBeInTheDocument();
    });
  });

  it("fills the composer from a starter prompt in a full empty bot chat", () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    pendingQuestionInteractions.current = [];
    const onSelectStarter = vi.fn();

    render(
      <AgentChat
        sessionId="session-1"
        orgBot={{ id: "chief-of-staff", name: "Chief of Staff" } as any}
        welcomeWhenEmpty
        welcomeHeading="Start a conversation"
        starterPrompts={[
          "Help me set up my team of bots",
          "Help me prioritize",
          "What can you help with?",
        ]}
        onSelectStarter={onSelectStarter}
      />,
    );

    expect(screen.getByText("Start a conversation")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /help me prioritize/i })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /what can you help with/i })).toBeInTheDocument();
    expect(screen.getByTestId("composer")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /help me set up my team of bots/i }));
    expect(onSelectStarter).toHaveBeenCalledWith("Help me set up my team of bots");
    expect(newInference).not.toHaveBeenCalled();
  });

  it("shows starters after the Chief's org hire briefing", () => {
    latestInteractions.current = {
      totalCount: 1,
      interactions: [{ id: "interaction-new", state: "complete", trigger: "org_hire" }],
    } as any;
    pendingQuestionInteractions.current = [];

    render(
      <AgentChat
        sessionId="session-1"
        welcomeWhenEmpty
        welcomeHeading="How can I help?"
        starterPrompts={["Help me set up my team of bots"]}
        onSelectStarter={vi.fn()}
      />,
    );

    expect(screen.getByText("How can I help?")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /help me set up my team of bots/i })).toBeInTheDocument();
  });

  it.each([
    [TypesInteractionState.InteractionStateError, "setup failed"],
    [TypesInteractionState.InteractionStateWaiting, undefined],
  ])("keeps a %s org hire interaction visible", (state, error) => {
    latestInteractions.current = {
      totalCount: 1,
      interactions: [{ id: "interaction-new", state, trigger: "org_hire", error }],
    } as any;
    pendingQuestionInteractions.current = [];

    render(
      <AgentChat
        sessionId="session-1"
        welcomeWhenEmpty
        welcomeHeading="How can I help?"
        starterPrompts={["Help me set up my team of bots"]}
        onSelectStarter={vi.fn()}
      />,
    );

    expect(screen.queryByText("How can I help?")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("does not replace a single ordinary bot interaction with starters", () => {
    latestInteractions.current = {
      totalCount: 1,
      interactions: [{ id: "interaction-new", state: "complete" }],
    };
    pendingQuestionInteractions.current = [];

    render(
      <AgentChat
        sessionId="session-1"
        welcomeWhenEmpty
        welcomeHeading="How can I help?"
        starterPrompts={["Help me set up my team of bots"]}
      />,
    );

    expect(screen.queryByText("How can I help?")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("does not replace multiple bot interactions with starters", () => {
    latestInteractions.current = {
      totalCount: 2,
      interactions: [{ id: "interaction-new", state: "complete", trigger: "org_hire" }],
    } as any;
    pendingQuestionInteractions.current = [];

    render(
      <AgentChat
        sessionId="session-1"
        welcomeWhenEmpty
        welcomeHeading="How can I help?"
        starterPrompts={["Help me set up my team of bots"]}
        onSelectStarter={vi.fn()}
      />,
    );

    expect(screen.queryByText("How can I help?")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("does not show the welcome while a cleared bot session waits for its next turn", () => {
    latestInteractions.current = {
      totalCount: 1,
      interactions: [{ id: "interaction-new", state: "complete" }],
    };
    pendingQuestionInteractions.current = [];
    const props = {
      sessionId: "session-1",
      welcomeWhenEmpty: true,
      welcomeHeading: "Start a conversation",
      starterPrompts: ["What can you help with?"],
    };
    const view = render(<AgentChat {...props} />);
    expect(screen.getByTestId("session-view")).toBeInTheDocument();

    // The next activation clears the session before its prompt becomes a turn.
    latestInteractions.current = { totalCount: 0, interactions: [] };
    view.rerender(<AgentChat {...props} />);

    expect(screen.queryByText("Start a conversation")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("does not show the welcome on a cleared bot session that has had prompts", () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    pendingQuestionInteractions.current = [];
    promptHistory.current = { hasHistory: true, historySettled: true };

    render(
      <AgentChat
        sessionId="session-1"
        welcomeWhenEmpty
        welcomeHeading="Start a conversation"
        starterPrompts={["What can you help with?"]}
      />,
    );

    expect(screen.queryByText("Start a conversation")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("waits for the prompt history before showing a bot the welcome", () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    pendingQuestionInteractions.current = [];
    promptHistory.current = { hasHistory: false, historySettled: false };
    const props = {
      sessionId: "session-1",
      welcomeWhenEmpty: true,
      welcomeHeading: "Start a conversation",
      starterPrompts: ["What can you help with?"],
    };
    const view = render(<AgentChat {...props} />);
    expect(screen.queryByText("Start a conversation")).not.toBeInTheDocument();

    promptHistory.current = { hasHistory: false, historySettled: true };
    view.rerender(<AgentChat {...props} />);
    expect(screen.getByText("Start a conversation")).toBeInTheDocument();
  });

  it("shows a queued prompt instead of empty-chat starters", () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    pendingQuestionInteractions.current = [];
    sessionQueueEntries.current = [{ id: "queued-prompt" }];

    render(
      <AgentChat
        sessionId="session-1"
        showSessionPromptQueue
        welcomeWhenEmpty
        welcomeHeading="How can I help?"
        starterPrompts={["Help me set up my team of bots"]}
        onSelectStarter={vi.fn()}
      />,
    );

    expect(screen.queryByText("How can I help?")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
    expect(screen.getByTestId("session-prompt-queue")).toBeInTheDocument();
  });

  it("does not restore the welcome after a queued prompt leaves the queue", () => {
    latestInteractions.current = {
      totalCount: 1,
      interactions: [{ id: "interaction-new", state: "complete", trigger: "org_hire" }],
    } as any;
    pendingQuestionInteractions.current = [];
    const onWillSend = vi.fn();
    const onWelcomeChange = vi.fn();
    const props = {
      sessionId: "session-1",
      showSessionPromptQueue: true,
      welcomeWhenEmpty: true,
      welcomeHeading: "How can I help?",
      starterPrompts: ["Help me set up my team of bots"],
      onSelectStarter: vi.fn(),
      onWillSend,
      onWelcomeChange,
    };
    const view = render(<AgentChat {...props} />);

    expect(screen.getByText("How can I help?")).toBeInTheDocument();
    expect(onWelcomeChange).toHaveBeenLastCalledWith(true);
    fireEvent.click(screen.getByTestId("composer"));
    expect(onWillSend).toHaveBeenCalledTimes(1);
    expect(newInference).not.toHaveBeenCalled();

    sessionQueueEntries.current = [{ id: "queued-prompt" }];
    view.rerender(<AgentChat {...props} />);
    expect(screen.queryByText("How can I help?")).not.toBeInTheDocument();
    expect(onWelcomeChange).toHaveBeenLastCalledWith(false);
    expect(screen.getByTestId("session-prompt-queue")).toBeInTheDocument();

    sessionQueueEntries.current = [];
    view.rerender(<AgentChat {...props} />);
    expect(screen.queryByText("How can I help?")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("leaves an empty standard task chat on the existing thread surface", () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    pendingQuestionInteractions.current = [];

    render(<AgentChat sessionId="session-1" />);

    expect(screen.queryByText("What would you like to know?")).not.toBeInTheDocument();
    expect(screen.getByTestId("session-view")).toBeInTheDocument();
  });

  it("passes the persisted portrait into an active bot conversation", () => {
    pendingQuestionInteractions.current = [];
    render(
      <AgentChat
        sessionId="session-1"
        orgBot={{ id: "b-joke-writer", name: "Joke Writer", portrait_index: 0 } as any}
        welcomeWhenEmpty
      />,
    );

    expect(screen.getByTestId("session-view")).toHaveAttribute("data-portrait-index", "0");
  });

  it("puts a question older than the loaded transcript after newer replies and action cards", () => {
    render(
      <AgentChat
        sessionId="session-1"
        actionCards={<div data-testid="pr-proposal" />}
      />,
    );

    const card = screen.getByTestId("pr-proposal");
    expect(screen.getByTestId("session-view")).toContainElement(card);
    const question = screen.getByTestId("pending-question");
    expect(question).toHaveAttribute("data-interaction-id", "interaction-old");
    expect(card.compareDocumentPosition(question)).toBe(
      Node.DOCUMENT_POSITION_FOLLOWING,
    );
    expect(screen.getByTestId("composer")).toHaveAttribute(
      "data-has-attached-header",
      "false",
    );
  });

  it("removes a question when the pending-question query refreshes", () => {
    const view = render(<AgentChat sessionId="session-1" />);
    expect(screen.getByTestId("pending-question")).toBeInTheDocument();

    pendingQuestionInteractions.current = [];
    view.rerender(<AgentChat sessionId="session-1" />);

    expect(screen.queryByTestId("pending-question")).not.toBeInTheDocument();
  });
});

function CollapsibleCard({ id }: { id: string }) {
  const [expanded, setExpanded] = React.useState(true);
  useCollapseOnUserMessage(() => setExpanded(false));
  return <div data-testid={id} data-expanded={String(expanded)} />;
}

describe("AgentChat action card collapse", () => {
  beforeEach(() => {
    latestInteractions.current = {
      totalCount: 12,
      interactions: [{ id: "interaction-new", state: "complete" }],
    };
    newInference.mockReset();
    newInference.mockResolvedValue(undefined);
    sessionQueueEntries.current = [];
    promptHistory.current = { hasHistory: false, historySettled: true };
    pendingQuestionInteractions.current = [];
  });

  it("collapses its action cards when the user sends from the composer", () => {
    render(<AgentChat sessionId="session-1" actionCards={<CollapsibleCard id="card-a" />} />);
    expect(screen.getByTestId("card-a")).toHaveAttribute("data-expanded", "true");

    fireEvent.click(screen.getByTestId("composer"));

    expect(screen.getByTestId("card-a")).toHaveAttribute("data-expanded", "false");
  });

  it("leaves a card that arrives after the message expanded", () => {
    // Keyed like the real proposal list, so card-a stays mounted.
    const cardA = <CollapsibleCard key="a" id="card-a" />;
    const view = render(<AgentChat sessionId="session-1" actionCards={[cardA]} />);
    fireEvent.click(screen.getByTestId("composer"));

    view.rerender(
      <AgentChat
        sessionId="session-1"
        actionCards={[cardA, <CollapsibleCard key="b" id="card-b" />]}
      />,
    );

    expect(screen.getByTestId("card-a")).toHaveAttribute("data-expanded", "false");
    expect(screen.getByTestId("card-b")).toHaveAttribute("data-expanded", "true");
  });

  it("collapses cards rendered beside the chat in an enclosing scope", () => {
    render(
      <ActionCardCollapseScope>
        <CollapsibleCard id="beside-chat" />
        <AgentChat sessionId="session-1" />
      </ActionCardCollapseScope>,
    );

    fireEvent.click(screen.getByTestId("composer"));

    expect(screen.getByTestId("beside-chat")).toHaveAttribute("data-expanded", "false");
  });

  it("renders active pending secret request cards and hides consumed ones", () => {
    secretRequests.current = [
      {
        id: "ssr_active",
        title: "LinkedIn sign-in",
        status: "pending",
        fields: [
          { name: "email", label: "Email", secret: false },
          { name: "password", label: "Password", secret: true },
        ],
      },
      {
        id: "ssr_done",
        title: "Old token",
        status: "consumed",
        fields: [{ name: "token", label: "Token", secret: true }],
      },
    ];
    render(<AgentChat sessionId="session-1" />);

    expect(screen.getByText("LinkedIn sign-in")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Save securely/i })).toBeInTheDocument();
    expect(screen.queryByText("Old token")).not.toBeInTheDocument();
  });

  it("suppresses the welcome screen when an active secret request arrives on an empty minimal chat", () => {
    latestInteractions.current = { totalCount: 0, interactions: [] };
    secretRequests.current = [
      {
        id: "ssr_welcome",
        title: "LinkedIn sign-in",
        status: "pending",
        fields: [{ name: "password", label: "Password", secret: true }],
      },
    ];

    render(<AgentChat sessionId="session-1" minimal />);

    expect(screen.queryByText("What would you like to know?")).not.toBeInTheDocument();
    expect(screen.getByText("LinkedIn sign-in")).toBeInTheDocument();
  });
});
