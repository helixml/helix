export type SpecTaskChatLayout = {
  "spec-task-chat": number;
  "spec-task-content": number;
};

interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

const DEFAULT_LAYOUT: SpecTaskChatLayout = {
  "spec-task-chat": 50,
  "spec-task-content": 50,
};

const COLLAPSED_CONTENT_LAYOUT: SpecTaskChatLayout = {
  "spec-task-chat": 100,
  "spec-task-content": 0,
};

export function resolveSpecTaskChatDefaultLayout(
  savedLayout: Record<string, number> | null,
  collapseContent: boolean,
): Record<string, number> {
  if (collapseContent) return COLLAPSED_CONTENT_LAYOUT;
  return savedLayout || DEFAULT_LAYOUT;
}

export function shouldStartSpecTaskContentPanelCollapsed(input: {
  allowContentCollapse: boolean;
  collapseAfterSplit: boolean;
  isHeadless: boolean;
  isPlanningWorkspace: boolean;
  preferenceOpen: boolean | null;
}): boolean {
  if (!input.allowContentCollapse) return false;
  if (input.preferenceOpen !== null) return !input.preferenceOpen;
  if (input.isHeadless && input.isPlanningWorkspace) return false;
  if (input.collapseAfterSplit) return true;
  return input.isHeadless && !input.isPlanningWorkspace;
}

export const specTaskContentPanelStorageKey = (taskId: string): string =>
  `helix.specTask.${taskId}.contentPanel`;

export function loadSpecTaskContentPanelOpen(
  taskId: string,
  storage: StorageLike = window.localStorage,
): boolean | null {
  try {
    const value = storage.getItem(specTaskContentPanelStorageKey(taskId));
    if (value === "open") return true;
    if (value === "closed") return false;
    return null;
  } catch {
    return null;
  }
}

export function saveSpecTaskContentPanelOpen(
  taskId: string,
  open: boolean,
  storage: StorageLike = window.localStorage,
): void {
  try {
    storage.setItem(
      specTaskContentPanelStorageKey(taskId),
      open ? "open" : "closed",
    );
  } catch {
    // Storage is optional; the panel remains usable for this page load.
  }
}
