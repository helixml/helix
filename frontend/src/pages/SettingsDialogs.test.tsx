import { Suspense } from "react";
import { act, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

import SettingsDialogs from "./SettingsDialogs";

const dialogState = vi.hoisted(() => ({
  activeDialog: null as "account" | "admin" | null,
  dialogOptions: {} as { tab?: string; providerId?: string },
}));

vi.mock("../contexts/settingsDialog", () => ({
  useSettingsDialog: () => ({
    activeDialog: dialogState.activeDialog,
    dialogOptions: dialogState.dialogOptions,
    closeDialog: vi.fn(),
  }),
}));

vi.mock("../components/account/AccountDialog", () => ({
  default: ({ initialTab }: { initialTab?: string }) => (
    <div>Account dialog: {initialTab}</div>
  ),
}));

vi.mock("../components/admin/AdminPanelLayout", () => ({
  default: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
}));

vi.mock("./Dashboard", () => ({
  default: ({ tab, providerId }: { tab: string; providerId?: string }) => (
    <div>Dashboard: {tab}, {providerId || "no provider"}</div>
  ),
}));

describe("SettingsDialogs", () => {
  it("loads the selected dialog when it opens", async () => {
    dialogState.activeDialog = null;
    dialogState.dialogOptions = {};
    const result = render(
      <Suspense fallback={<div>Loading dialog</div>}>
        <SettingsDialogs />
      </Suspense>,
    );

    expect(screen.queryByText(/Account dialog/)).toBeNull();

    dialogState.activeDialog = "account";
    dialogState.dialogOptions = { tab: "profile" };
    result.rerender(
      <Suspense fallback={<div>Loading dialog</div>}>
        <SettingsDialogs />
      </Suspense>,
    );

    expect(await screen.findByText("Account dialog: profile")).toBeInTheDocument();
  });

  it("resets admin filters after closing before a default reopen", async () => {
    dialogState.activeDialog = "admin";
    dialogState.dialogOptions = { tab: "providers", providerId: "provider-one" };
    const result = render(
      <Suspense fallback={<div>Loading dialog</div>}>
        <SettingsDialogs />
      </Suspense>,
    );

    expect(
      await screen.findByText("Dashboard: providers, provider-one"),
    ).toBeInTheDocument();

    dialogState.activeDialog = null;
    dialogState.dialogOptions = {};
    result.rerender(
      <Suspense fallback={<div>Loading dialog</div>}>
        <SettingsDialogs />
      </Suspense>,
    );
    await act(async () => {});

    dialogState.activeDialog = "admin";
    result.rerender(
      <Suspense fallback={<div>Loading dialog</div>}>
        <SettingsDialogs />
      </Suspense>,
    );

    expect(
      await screen.findByText("Dashboard: llm_calls, no provider"),
    ).toBeInTheDocument();
  });
});
