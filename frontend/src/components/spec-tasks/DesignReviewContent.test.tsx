import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import DesignReviewContent from "./DesignReviewContent";

const updateDocument = vi.fn();
const snackbarSuccess = vi.fn();
const snackbarError = vi.fn();
const useGetSessionMock = vi.hoisted(() => vi.fn());
const reviewMocks = vi.hoisted(() => ({
  reviewStatus: "in_review" as "in_review" | "approved",
  taskStatus: "spec_review",
  submitReview: vi.fn(),
  startImplementation: vi.fn(),
}));

vi.mock("../../services/designReviewService", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../services/designReviewService")>()),
  getUnresolvedCount: () => 0,
  useDesignReview: () => ({
    data: {
      review: {
        id: "review-1",
        spec_task_id: "task-1",
        status: reviewMocks.reviewStatus,
        git_commit_hash: "abcdef123456",
        git_branch: "helix-specs",
        git_pushed_at: "2026-09-14T10:00:00Z",
        requirements_spec: "# Requirements\n\nOriginal text",
        technical_design: "# Technical design",
        implementation_plan: "# Implementation plan",
      },
    },
    isLoading: false,
  }),
  useDesignReviewComments: () => ({ data: { comments: [] }, isLoading: false }),
  useCommentQueueStatus: () => ({ data: undefined }),
  useUpdateDesignReviewDocument: () => ({ mutateAsync: updateDocument, isPending: false }),
  useCreateComment: () => ({ mutateAsync: vi.fn(), isPending: false }),
  useResolveComment: () => ({ mutateAsync: vi.fn(), isPending: false }),
}));

vi.mock("../../services/specTaskService", () => ({
  useSpecTask: () => ({ data: { id: "task-1", status: reviewMocks.taskStatus } }),
}));
vi.mock("../../services/sessionService", () => ({
  useGetSession: (...args: unknown[]) => useGetSessionMock(...args),
}));
vi.mock("../session/Markdown", () => ({
  default: ({ text }: { text: string }) => <p data-testid="agent-chat-markdown">{text}</p>,
}));
vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({
    success: snackbarSuccess,
    error: snackbarError,
    warning: vi.fn(),
    info: vi.fn(),
  }),
}));
vi.mock("../../hooks/useApi", () => {
  const useApi = () => ({
    getApiClient: () => ({
      v1SpecTasksDesignReviewsSubmitCreate: reviewMocks.submitReview,
      v1SpecTasksApproveImplementationCreate: reviewMocks.startImplementation,
    }),
  });
  return { default: useApi, useApi };
});
vi.mock("../../hooks/useAccount", () => ({ default: () => ({ user: null }) }));
vi.mock("../../hooks/useOAuthFlow", () => ({ useOAuthFlow: () => ({ startOAuthFlow: vi.fn() }) }));
vi.mock("../../services/oauthProvidersService", () => ({ useListOAuthProviders: () => ({ data: [] }) }));
vi.mock("../../utils/oauthProviders", () => ({
  findOAuthProviderForType: () => undefined,
  vcsScopesForProvider: () => [],
}));
vi.mock("./InlineCommentBubble", () => ({ default: () => null }));
vi.mock("./InlineCommentForm", () => ({
  default: (props: {
    show: boolean;
    commentText: string;
    onCommentChange: (text: string) => void;
    onCreate: () => void;
    onSend?: () => void;
    submitLabel?: string;
  }) => props.show ? (
    <div>
      <textarea
        aria-label="Plan comment"
        value={props.commentText}
        onChange={(event) => props.onCommentChange(event.target.value)}
      />
      <button onClick={props.onCreate}>{props.submitLabel}</button>
      {props.onSend && <button onClick={props.onSend}>Send</button>}
    </div>
  ) : null,
}));
vi.mock("./CommentLogSidebar", () => ({ default: () => null }));
vi.mock("./ReviewActionFooter", () => ({
  default: ({
    reviewStatus,
    onApprove,
    onStartImplementation,
  }: {
    reviewStatus: string;
    onApprove: () => void;
    onStartImplementation: () => void;
  }) => (
    <div data-testid="review-actions">
      {reviewStatus === "approved" ? (
        <button onClick={onStartImplementation}>Start implementation</button>
      ) : (
        <button onClick={onApprove}>Approve review</button>
      )}
    </div>
  ),
}));
vi.mock("./ReviewSubmitDialog", () => ({
  default: ({
    open,
    onClose,
    onSubmit,
  }: {
    open: boolean;
    onClose: () => void;
    onSubmit: () => void;
  }) => open ? (
    <div role="dialog" aria-label="Approve design">
      <button onClick={onClose}>Cancel approval</button>
      <button onClick={onSubmit}>Confirm approval</button>
    </div>
  ) : null,
}));

class ResizeObserverStub {
  observe() {}
  disconnect() {}
}

describe("DesignReviewContent document editing", () => {
  beforeEach(() => {
    updateDocument.mockReset();
    updateDocument.mockResolvedValue({});
    snackbarSuccess.mockReset();
    snackbarError.mockReset();
    reviewMocks.reviewStatus = "in_review";
    reviewMocks.taskStatus = "spec_review";
    reviewMocks.submitReview.mockReset();
    reviewMocks.submitReview.mockResolvedValue({ data: {} });
    reviewMocks.startImplementation.mockReset();
    reviewMocks.startImplementation.mockResolvedValue({
      data: { branch_name: "implementation/task-1" },
    });
    useGetSessionMock.mockReset();
    useGetSessionMock.mockReturnValue({ data: undefined, isError: false });
    vi.stubGlobal("ResizeObserver", ResizeObserverStub);
  });

  it("uses AgentChat markdown and previews a source edit before saving it", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    for (const label of ["Requirements", "Design", "Plan"]) {
      expect(screen.getByRole("tab", { name: label })).toBeInTheDocument();
    }
    expect(screen.queryByRole("tab", { name: "Requirements Specification" }))
      .not.toBeInTheDocument();
    expect(screen.getByTestId("agent-chat-markdown")).toHaveTextContent("Original text");
    expect(screen.getByRole("button", { name: "Preview" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );

    fireEvent.click(screen.getByRole("button", { name: "Markdown" }));
    const editor = screen.getByRole("textbox", { name: "Requirements Specification markdown source" });
    fireEvent.change(editor, { target: { value: "# Requirements\n\nReviewer edit" } });

    expect(screen.getByText("Unsaved")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Preview" }));
    expect(screen.getByTestId("agent-chat-markdown")).toHaveTextContent("Reviewer edit");

    fireEvent.click(screen.getByRole("button", { name: "Save document" }));
    await waitFor(() => expect(updateDocument).toHaveBeenCalledWith({
      document_type: "requirements",
      content: "# Requirements\n\nReviewer edit",
      original_content: "# Requirements\n\nOriginal text",
    }));
    expect(snackbarSuccess).toHaveBeenCalledWith("Requirements Specification saved");
  });

  // An embed whose host owns the task's controls (?controls=0) cannot approve:
  // embed keys are read-only, so the host shows its own Approve instead.
  it("shows Approve / Start implementation only when the host does not own them", () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { rerender } = render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={vi.fn()} />
      </QueryClientProvider>,
    );
    expect(screen.getByTestId("review-actions")).toBeInTheDocument();

    rerender(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={vi.fn()} hideReviewActions />
      </QueryClientProvider>,
    );
    expect(screen.queryByTestId("review-actions")).not.toBeInTheDocument();
  });

  it("does not intercept typing keys as global review shortcuts", () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={vi.fn()} />
      </QueryClientProvider>,
    );

    for (const key of ["c", "2"]) {
      const event = new KeyboardEvent("keydown", { key, cancelable: true });
      window.dispatchEvent(event);
      expect(event.defaultPrevented).toBe(false);
    }
    expect(screen.getByRole("tab", { name: "Requirements" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
  });

  it("offers add-to-chat and immediate send from a narrow plan pane", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onQueueComment = vi.fn();
    const onSendComment = vi.fn().mockResolvedValue(undefined);
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent
          specTaskId="task-1"
          reviewId="review-1"
          onClose={vi.fn()}
          onQueueComment={onQueueComment}
          onSendComment={onSendComment}
        />
      </QueryClientProvider>,
    );

    fireEvent.mouseMove(screen.getByTestId("agent-chat-markdown"));
    fireEvent.click(screen.getByRole("button", { name: "Add comment" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Plan comment" }), {
      target: { value: "Address this now" },
    });

    expect(screen.getByRole("button", { name: "Add to chat" })).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(onSendComment).toHaveBeenCalledWith(expect.objectContaining({
      sectionTitle: "Plan comment",
      text: "Address this now",
      contents: expect.stringContaining("Original text"),
    })));
    expect(onQueueComment).not.toHaveBeenCalled();
  });

  it("prevents duplicate immediate sends while the first request is pending", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    let resolveSend: (value: { sessionId: string; startedAt: number }) => void = () => {};
    const pendingSend = new Promise<{ sessionId: string; startedAt: number }>((resolve) => {
      resolveSend = resolve;
    });
    const onSendComment = vi.fn(() => pendingSend);
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent
          specTaskId="task-1"
          reviewId="review-1"
          onClose={vi.fn()}
          onSendComment={onSendComment}
        />
      </QueryClientProvider>,
    );

    fireEvent.mouseMove(screen.getByTestId("agent-chat-markdown"));
    fireEvent.click(screen.getByRole("button", { name: "Add comment" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Plan comment" }), {
      target: { value: "Send only once" },
    });
    const sendButton = screen.getByRole("button", { name: "Send" });
    fireEvent.click(sendButton);
    fireEvent.click(sendButton);

    expect(onSendComment).toHaveBeenCalledOnce();
    await act(async () => resolveSend({ sessionId: "selected-session", startedAt: Date.now() }));
  });

  it("refreshes the document when the targeted session turn is interrupted", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const refetchQueries = vi.spyOn(queryClient, "refetchQueries");
    let sessionResult: { data?: { data: { interactions: Array<Record<string, string>> } }; isError: boolean } = {
      data: undefined,
      isError: false,
    };
    useGetSessionMock.mockImplementation(() => sessionResult);
    const onSendComment = vi.fn().mockResolvedValue({
      sessionId: "selected-session",
      interactionId: "sent-interaction",
      promptMessage: "sent prompt",
      startedAt: Date.now(),
    });
    const view = (
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent
          specTaskId="task-1"
          reviewId="review-1"
          onClose={vi.fn()}
          onSendComment={onSendComment}
        />
      </QueryClientProvider>
    );
    const { rerender } = render(view);

    fireEvent.mouseMove(screen.getByTestId("agent-chat-markdown"));
    fireEvent.click(screen.getByRole("button", { name: "Add comment" }));
    fireEvent.change(screen.getByRole("textbox", { name: "Plan comment" }), {
      target: { value: "Handle interruption" },
    });
    fireEvent.click(screen.getByRole("button", { name: "Send" }));

    await waitFor(() => expect(useGetSessionMock).toHaveBeenCalledWith(
      "selected-session",
      expect.objectContaining({ enabled: true }),
    ));

    sessionResult = {
      data: {
        data: {
          interactions: [{ id: "sent-interaction", state: "interrupted" }],
        },
      },
      isError: false,
    };
    rerender(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent
          specTaskId="task-1"
          reviewId="review-1"
          onClose={vi.fn()}
          onSendComment={onSendComment}
        />
      </QueryClientProvider>,
    );

    await waitFor(() => expect(refetchQueries).toHaveBeenCalledWith({
      queryKey: ["design-reviews", "detail", "task-1", "review-1"],
    }));
  });

  it("submits approval once and refreshes active review and task queries once", async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const detailQuery = vi.fn().mockResolvedValue({ version: 1 });
    const taskQuery = vi.fn().mockResolvedValue({ version: 1 });
    const observers = [
      new QueryObserver(queryClient, {
        queryKey: ["design-reviews", "detail", "task-1", "review-1"],
        queryFn: detailQuery,
        initialData: { version: 0 },
        staleTime: Infinity,
      }),
      new QueryObserver(queryClient, {
        queryKey: ["spec-tasks", "task-1"],
        queryFn: taskQuery,
        initialData: { version: 0 },
        staleTime: Infinity,
      }),
    ];
    const unsubscribes = observers.map((observer) => observer.subscribe(() => {}));
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={onClose} />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Approve review" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm approval" }));

    await waitFor(() => expect(reviewMocks.submitReview).toHaveBeenCalledOnce());
    expect(reviewMocks.submitReview).toHaveBeenCalledWith(
      "task-1",
      "review-1",
      { decision: "approve", overall_comment: undefined, review_id: "review-1" },
    );
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    expect(snackbarSuccess).toHaveBeenCalledWith("Plan approved. Implementation queued.");
    await waitFor(() => {
      expect(detailQuery).toHaveBeenCalledOnce();
      expect(taskQuery).toHaveBeenCalledOnce();
      expect(queryClient.getQueryData(["design-reviews", "detail", "task-1", "review-1"]))
        .toEqual({ version: 1 });
      expect(queryClient.getQueryData(["spec-tasks", "task-1"]))
        .toEqual({ version: 1 });
    });
    unsubscribes.forEach((unsubscribe) => unsubscribe());
  });

  it("refreshes the task once after starting an approved implementation", async () => {
    reviewMocks.reviewStatus = "approved";
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const taskQuery = vi.fn().mockResolvedValue({ version: 1 });
    const taskObserver = new QueryObserver(queryClient, {
      queryKey: ["spec-tasks", "task-1"],
      queryFn: taskQuery,
      initialData: { version: 0 },
      staleTime: Infinity,
    });
    const unsubscribe = taskObserver.subscribe(() => {});
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={onClose} />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Start implementation" }));

    await waitFor(() => expect(reviewMocks.startImplementation).toHaveBeenCalledOnce());
    expect(reviewMocks.startImplementation).toHaveBeenCalledWith("task-1");
    await waitFor(() => expect(onClose).toHaveBeenCalledOnce());
    await waitFor(() => {
      expect(taskQuery).toHaveBeenCalledOnce();
      expect(queryClient.getQueryData(["spec-tasks", "task-1"]))
        .toEqual({ version: 1 });
    });
    unsubscribe();
  });

  it("does not leave the review when approval fails", async () => {
    reviewMocks.submitReview.mockRejectedValue(new Error("approval failed"));
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={onClose} />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Approve review" }));
    fireEvent.click(screen.getByRole("button", { name: "Confirm approval" }));

    await waitFor(() => expect(snackbarError).toHaveBeenCalledWith(
      "Failed to submit review: approval failed",
    ));
    expect(onClose).not.toHaveBeenCalled();
  });

  it("does not submit or leave when approval is cancelled", () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const onClose = vi.fn();
    render(
      <QueryClientProvider client={queryClient}>
        <DesignReviewContent specTaskId="task-1" reviewId="review-1" onClose={onClose} />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", { name: "Approve review" }));
    fireEvent.click(screen.getByRole("button", { name: "Cancel approval" }));

    expect(reviewMocks.submitReview).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });
});
