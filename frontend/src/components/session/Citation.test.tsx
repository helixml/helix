import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import Citation from "./Citation";

vi.mock("./CitationComparisonModal", () => ({
  default: ({ citation }: { citation: { snippet: string } }) => (
    <div>Citation comparison: {citation.snippet}</div>
  ),
}));

describe("Citation", () => {
  it("loads citation comparison details on demand", async () => {
    render(
      <Citation
        excerpts={[
          {
            docId: "doc-1",
            snippet: "A verified excerpt",
            filename: "source.txt",
            fileUrl: "/source.txt",
            isPartial: false,
            validationStatus: "exact",
          },
        ]}
      />,
    );

    expect(screen.queryByText(/Citation comparison/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "View citation validation details" }));

    expect(
      await screen.findByText("Citation comparison: A verified excerpt"),
    ).toBeInTheDocument();
  });
});
