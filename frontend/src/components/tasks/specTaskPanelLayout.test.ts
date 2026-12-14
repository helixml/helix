import { describe, expect, it } from "vitest";
import {
  loadSpecTaskContentPanelOpen,
  resolveSpecTaskChatDefaultLayout,
  saveSpecTaskContentPanelOpen,
  shouldStartSpecTaskContentPanelCollapsed,
  specTaskContentPanelStorageKey,
} from "./specTaskPanelLayout";

function memoryStorage() {
  const values = new Map<string, string>();
  return {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => values.set(key, value),
    values,
  };
}

describe("resolveSpecTaskChatDefaultLayout", () => {
  it("starts headless content collapsed without an imperative panel call", () => {
    expect(resolveSpecTaskChatDefaultLayout({
      "spec-task-chat": 40,
      "spec-task-content": 60,
    }, true)).toEqual({
      "spec-task-chat": 100,
      "spec-task-content": 0,
    });
  });

  it("restores the saved expanded split otherwise", () => {
    expect(resolveSpecTaskChatDefaultLayout({
      "spec-task-chat": 40,
      "spec-task-content": 60,
    }, false)).toEqual({
      "spec-task-chat": 40,
      "spec-task-content": 60,
    });
  });

  it("distinguishes an unseen task from a saved closed task", () => {
    const storage = memoryStorage();

    expect(loadSpecTaskContentPanelOpen("spt_one", storage)).toBeNull();

    saveSpecTaskContentPanelOpen("spt_one", true, storage);
    expect(loadSpecTaskContentPanelOpen("spt_one", storage)).toBe(true);
    expect(loadSpecTaskContentPanelOpen("spt_two", storage)).toBeNull();

    saveSpecTaskContentPanelOpen("spt_one", false, storage);
    expect(loadSpecTaskContentPanelOpen("spt_one", storage)).toBe(false);
    expect(storage.values.get(specTaskContentPanelStorageKey("spt_one")))
      .toBe("closed");
  });
});

describe("shouldStartSpecTaskContentPanelCollapsed", () => {
  it("keeps the plan visible for a headless planning task", () => {
    expect(shouldStartSpecTaskContentPanelCollapsed({
      allowContentCollapse: true,
      collapseAfterSplit: true,
      isHeadless: true,
      isPlanningWorkspace: true,
      preferenceOpen: null,
    })).toBe(false);
  });

  it("honors the saved collapsed preference during headless implementation", () => {
    expect(shouldStartSpecTaskContentPanelCollapsed({
      allowContentCollapse: true,
      collapseAfterSplit: false,
      isHeadless: true,
      isPlanningWorkspace: false,
      preferenceOpen: null,
    })).toBe(true);
  });

  it("opens an unseen desktop task", () => {
    expect(shouldStartSpecTaskContentPanelCollapsed({
      allowContentCollapse: true,
      collapseAfterSplit: false,
      isHeadless: false,
      isPlanningWorkspace: false,
      preferenceOpen: null,
    })).toBe(false);
  });

  it("honors an explicit closed preference for every task type", () => {
    for (const isHeadless of [false, true]) {
      for (const isPlanningWorkspace of [false, true]) {
        expect(shouldStartSpecTaskContentPanelCollapsed({
          allowContentCollapse: true,
          collapseAfterSplit: false,
          isHeadless,
          isPlanningWorkspace,
          preferenceOpen: false,
        })).toBe(true);
      }
    }
  });

  it("honors an explicit open preference for a headless implementation task", () => {
    expect(shouldStartSpecTaskContentPanelCollapsed({
      allowContentCollapse: true,
      collapseAfterSplit: false,
      isHeadless: true,
      isPlanningWorkspace: false,
      preferenceOpen: true,
    })).toBe(false);
  });

  it("does not collapse when the task view cannot be collapsed", () => {
    expect(shouldStartSpecTaskContentPanelCollapsed({
      allowContentCollapse: false,
      collapseAfterSplit: true,
      isHeadless: false,
      isPlanningWorkspace: false,
      preferenceOpen: false,
    })).toBe(false);
  });
});
