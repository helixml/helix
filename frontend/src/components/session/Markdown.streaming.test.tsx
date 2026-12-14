import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import InteractionMarkdown, { MessageProcessor } from "./Markdown";
import type { TypesSession } from "../../api/api";

const session = {
  id: "session-1",
  config: { document_ids: {} },
} as TypesSession;

describe("InteractionMarkdown streaming throttle", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("processes a rapid stream once at the leading edge and once with the latest text", () => {
    const process = vi.spyOn(MessageProcessor.prototype, "process");
    const result = render(
      <InteractionMarkdown text="first" session={session} isStreaming />,
    );

    result.rerender(
      <InteractionMarkdown text="second" session={session} isStreaming />,
    );
    result.rerender(
      <InteractionMarkdown text="latest" session={session} isStreaming />,
    );

    expect(process).toHaveBeenCalledTimes(1);

    act(() => {
      vi.advanceTimersByTime(150);
    });

    expect(process).toHaveBeenCalledTimes(2);
    expect(screen.getByText("latest")).toBeInTheDocument();
  });

  it("flushes final non-streaming text and clears pending work on unmount", () => {
    const process = vi.spyOn(MessageProcessor.prototype, "process");
    const result = render(
      <InteractionMarkdown text="partial" session={session} isStreaming />,
    );

    result.rerender(
      <InteractionMarkdown text="complete" session={session} isStreaming={false} />,
    );

    expect(process).toHaveBeenCalledTimes(2);
    expect(screen.getByText("complete")).toBeInTheDocument();

    result.rerender(
      <InteractionMarkdown text="new stream" session={session} isStreaming />,
    );
    result.rerender(
      <InteractionMarkdown text="pending" session={session} isStreaming />,
    );
    const callsBeforeUnmount = process.mock.calls.length;
    result.unmount();

    act(() => {
      vi.advanceTimersByTime(150);
    });

    expect(process).toHaveBeenCalledTimes(callsBeforeUnmount);
  });

  it("reprocesses unchanged citation text when its document map arrives", () => {
    const text = `<excerpts><excerpt><document_id>doc-1</document_id><snippet>Verified text</snippet></excerpt></excerpts>`;
    const result = render(
      <InteractionMarkdown text={text} session={session} isStreaming={false} />,
    );

    expect(screen.queryByRole("link", { name: "report.pdf" })).toBeNull();

    result.rerender(
      <InteractionMarkdown
        text={text}
        session={{
          ...session,
          config: { document_ids: { "reports/report.pdf": "doc-1" } },
        } as TypesSession}
        getFileURL={(filename) => `/files/${filename}`}
        isStreaming={false}
      />,
    );

    expect(screen.getByRole("link", { name: "report.pdf" })).toHaveAttribute(
      "href",
      "/files/reports/report.pdf",
    );
  });
});
