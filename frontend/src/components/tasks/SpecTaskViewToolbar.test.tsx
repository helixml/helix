import { fireEvent, render, screen, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import SpecTaskViewToolbar, { fitPrimaryTabs, TaskView } from "./SpecTaskViewToolbar";

// [toolbar width, trailing cluster width]. 0 = not measured: everything inline.
let widths = [0, 0];
let widthCall = 0;
vi.mock("../../hooks/useElementWidth", () => ({
  useElementWidth: () => [() => undefined, widths[widthCall++ % 2]],
}));

let isPhone = false;
vi.mock("../../hooks/useIsPhone", () => ({ default: () => isPhone }));

const inlineViews = () =>
  within(screen.getByRole("group", { name: "Workspace views" }))
    .getAllByRole("button")
    .map((button) => button.getAttribute("aria-label"));

const openMore = () => fireEvent.click(screen.getByRole("button", { name: /^More views/ }));

describe("SpecTaskViewToolbar", () => {
  beforeEach(() => {
    isPhone = false;
    widths = [0, 0];
    widthCall = 0;
  });

  it("shows Plan, Desktop, Browser and Changes inline and the rest under More", () => {
    const onViewChange = vi.fn();
    render(
      <SpecTaskViewToolbar
        currentView="desktop"
        onViewChange={onViewChange}
        hasSession
        showPlan
        showUsage
      />,
    );

    expect(inlineViews()).toEqual([
      "Plan view",
      "Desktop view",
      "Browser view",
      "Changes view",
    ]);
    expect(screen.getByRole("button", { name: "Desktop view" })).toHaveAttribute("aria-pressed", "true");

    openMore();
    const menu = screen.getByRole("menu", { name: "More views" });
    expect(within(menu).getAllByRole("menuitem").map((item) => item.textContent)).toEqual([
      "Files",
      "Agents",
      "Usage",
      "Details",
    ]);
    fireEvent.click(within(menu).getByRole("menuitem", { name: "Agents" }));
    expect(onViewChange).toHaveBeenCalledWith("agents");
  });

  it("names the active secondary view on the More button", () => {
    render(<SpecTaskViewToolbar currentView="files" onViewChange={vi.fn()} hasSession />);

    const more = screen.getByRole("button", { name: "More views, Files selected" });
    expect(more).toHaveAttribute("aria-pressed", "true");
    expect(more).toHaveTextContent("Files");
  });

  it("hides the desktop view for a headless task and keeps panel collapse available", () => {
    const collapse = vi.fn();
    render(
      <SpecTaskViewToolbar
        currentView="changes"
        onViewChange={vi.fn()}
        hasSession
        showDesktop={false}
        onCollapsePanel={collapse}
      />,
    );

    expect(screen.queryByRole("button", { name: "Desktop view" })).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Collapse workspace" }));
    expect(collapse).toHaveBeenCalledOnce();
  });

  it("offers the usage view only when the page asks for it", () => {
    const { rerender } = render(
      <SpecTaskViewToolbar currentView="desktop" onViewChange={vi.fn()} hasSession />,
    );
    openMore();
    expect(screen.queryByRole("menuitem", { name: "Usage" })).not.toBeInTheDocument();

    rerender(<SpecTaskViewToolbar currentView="desktop" onViewChange={vi.fn()} hasSession showUsage />);
    expect(screen.getByRole("menuitem", { name: "Usage" })).toBeInTheDocument();
  });

  it("switches chat only, side-by-side and workspace only from one layout menu", () => {
    const onWorkspaceLayoutChange = vi.fn();
    render(
      <SpecTaskViewToolbar
        currentView="desktop"
        onViewChange={vi.fn()}
        hasSession
        workspaceLayout="split"
        onWorkspaceLayoutChange={onWorkspaceLayoutChange}
      />,
    );

    const layoutButton = screen.getByRole("button", { name: "Layout: Side-by-side" });
    fireEvent.click(layoutButton);
    const menu = screen.getByRole("menu", { name: "Workspace layout" });
    expect(within(menu).getAllByRole("menuitemradio").map((item) => item.textContent)).toEqual([
      "Chat only",
      "Side-by-side",
      "Workspace only",
    ]);
    expect(within(menu).getByRole("menuitemradio", { name: "Side-by-side" }))
      .toHaveAttribute("aria-checked", "true");

    fireEvent.click(within(menu).getByRole("menuitemradio", { name: "Workspace only" }));
    expect(onWorkspaceLayoutChange).toHaveBeenCalledWith("task");
  });

  it("shows planning workspace views without an implementation browser", () => {
    render(
      <SpecTaskViewToolbar
        currentView="plan"
        onViewChange={vi.fn()}
        hasSession
        showPlan
        showBrowser={false}
      />,
    );

    expect(inlineViews()).toEqual(["Plan view", "Desktop view", "Changes view"]);
  });

  it("puts Chat first when chat has no panel of its own", () => {
    render(
      <SpecTaskViewToolbar currentView="chat" onViewChange={vi.fn()} hasSession showChatTab />,
    );

    expect(inlineViews()[0]).toBe("Chat view");
  });

  it("folds primary views into More when narrow instead of shrinking them", () => {
    // 330px toolbar, 120px of status and actions: room for two 60px tabs.
    widths = [330, 120];
    const onViewChange = vi.fn();
    render(
      <SpecTaskViewToolbar
        currentView="changes"
        onViewChange={onViewChange}
        hasSession
        showPlan
      />,
    );

    // The active view always stays inline.
    expect(inlineViews()).toEqual(["Plan view", "Changes view"]);

    openMore();
    const items = within(screen.getByRole("menu", { name: "More views" }))
      .getAllByRole("menuitem")
      .map((item) => item.textContent);
    expect(items).toEqual(["Desktop", "Browser", "Files", "Agents", "Details"]);
  });

  it("drops the close button on a phone, where the panel is the whole screen", () => {
    isPhone = true;
    render(
      <SpecTaskViewToolbar
        currentView="chat"
        onViewChange={vi.fn()}
        hasSession
        onClosePanel={vi.fn()}
      />,
    );

    expect(screen.queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
  });
});

describe("fitPrimaryTabs", () => {
  const tabs = (["chat", "plan", "desktop", "browser", "changes"] as TaskView[]).map((value) => ({ value }));

  it("keeps everything inline before the first measurement", () => {
    expect(fitPrimaryTabs(tabs, "browser", 0).folded).toEqual([]);
  });

  it("keeps chat and the active view, then fills in order", () => {
    const { inline, folded } = fitPrimaryTabs(tabs, "changes", 190);
    expect(inline.map((t) => t.value)).toEqual(["chat", "plan", "changes"]);
    expect(folded.map((t) => t.value)).toEqual(["desktop", "browser"]);
  });
});
