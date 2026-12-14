import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import {
  useApproveImplementation,
  useSkipSpec,
} from "./specTaskWorkflowService";

const mocks = vi.hoisted(() => ({
  approve: vi.fn(),
  approveSpecs: vi.fn(),
  error: vi.fn(),
  info: vi.fn(),
  openDialog: vi.fn(),
  success: vi.fn(),
  update: vi.fn(),
}));

vi.mock("../hooks/useApi", () => ({
  default: () => ({
    getApiClient: () => ({
      v1SpecTasksApproveImplementationCreate: mocks.approve,
      v1SpecTasksApproveSpecsCreate: mocks.approveSpecs,
      v1SpecTasksUpdate: mocks.update,
    }),
  }),
}));

vi.mock("../hooks/useSnackbar", () => ({
  default: () => ({
    error: mocks.error,
    info: mocks.info,
    success: mocks.success,
  }),
}));

vi.mock("../contexts/settingsDialog", () => ({
  useSettingsDialog: () => ({ openDialog: mocks.openDialog }),
}));

describe("useApproveImplementation", () => {
  beforeEach(() => vi.clearAllMocks());

  it("reports a server-side merge of an internal repo", async () => {
    mocks.approve.mockResolvedValue({ status: 200, data: { status: "done" } });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    });
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useApproveImplementation("spt-1"), {
      wrapper,
    });

    await act(async () => result.current.mutateAsync());

    expect(mocks.success).toHaveBeenCalledWith("Implementation approved and merged!");
  });

  it("shows the server message when the request fails", async () => {
    mocks.approve.mockRejectedValue({
      response: {
        data: {
          error: "no_follow_up_changes",
          message: "no new changes are available to open a pull request",
        },
      },
    });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    });
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useApproveImplementation("spt-1"), {
      wrapper,
    });

    await expect(act(async () => result.current.mutateAsync())).rejects.toBeDefined();

    await waitFor(() =>
      expect(mocks.error).toHaveBeenCalledWith(
        "no new changes are available to open a pull request",
      ),
    );
  });
});

describe("useSkipSpec", () => {
  beforeEach(() => vi.clearAllMocks());

  it("starts the implementation handoff without writing implementation status directly", async () => {
    mocks.update.mockResolvedValue({ status: 200, data: {} });
    mocks.approveSpecs.mockResolvedValue({
      status: 200,
      data: {
        status: "implementation",
        branch_name: "004471-fix-orphan-container",
      },
    });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    });
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useSkipSpec("spt-1"), { wrapper });

    const task = await act(async () => result.current.mutateAsync());

    expect(mocks.update).toHaveBeenCalledWith("spt-1", {
      just_do_it_mode: true,
    });
    expect(mocks.approveSpecs).toHaveBeenCalledWith("spt-1", {
      approved: true,
      comments: "Planning skipped via UI",
    });
    expect(mocks.update.mock.invocationCallOrder[0]).toBeLessThan(
      mocks.approveSpecs.mock.invocationCallOrder[0],
    );
    expect(task).toEqual({
      status: "implementation",
      branch_name: "004471-fix-orphan-container",
    });
  });

  it("retries the approval handoff after a transient failure", async () => {
    mocks.update.mockResolvedValue({ status: 200, data: {} });
    mocks.approveSpecs
      .mockRejectedValueOnce(new Error("temporary handoff failure"))
      .mockResolvedValueOnce({
        status: 200,
        data: { status: "implementation_queued" },
      });
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    });
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useSkipSpec("spt-1"), { wrapper });

    let firstAttemptError: unknown;
    await act(async () => {
      try {
        await result.current.mutateAsync();
      } catch (error) {
        firstAttemptError = error;
      }
    });
    expect(firstAttemptError).toEqual(new Error("temporary handoff failure"));
    expect(mocks.success).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(mocks.error).toHaveBeenCalledWith("Failed to skip planning"),
    );

    await act(async () => result.current.mutateAsync());

    expect(mocks.update).toHaveBeenNthCalledWith(1, "spt-1", {
      just_do_it_mode: true,
    });
    expect(mocks.update).toHaveBeenNthCalledWith(2, "spt-1", {
      just_do_it_mode: true,
    });
    expect(mocks.approveSpecs).toHaveBeenCalledTimes(2);
    expect(mocks.success).toHaveBeenCalledWith("Planning skipped");
  });

  it("does not approve when enabling just-do-it mode fails", async () => {
    mocks.update.mockRejectedValue(new Error("update failed"));
    const queryClient = new QueryClient({
      defaultOptions: { mutations: { retry: false } },
    });
    const wrapper = ({ children }: { children: React.ReactNode }) => (
      <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
    );
    const { result } = renderHook(() => useSkipSpec("spt-1"), { wrapper });

    let updateError: unknown;
    await act(async () => {
      try {
        await result.current.mutateAsync();
      } catch (error) {
        updateError = error;
      }
    });

    expect(updateError).toEqual(new Error("update failed"));
    expect(mocks.approveSpecs).not.toHaveBeenCalled();
    expect(mocks.openDialog).not.toHaveBeenCalled();
    await waitFor(() =>
      expect(mocks.error).toHaveBeenCalledWith("Failed to skip planning"),
    );
  });

  it.each(["github", "gitlab"])(
    "opens Connected Services when %s authorization is required and retries",
    async (providerType) => {
      mocks.update.mockResolvedValue({ status: 200, data: {} });
      const oauthError = {
        response: {
          data: {
            error: "oauth_required",
            provider_type: providerType,
          },
        },
      };
      mocks.approveSpecs
        .mockRejectedValueOnce(oauthError)
        .mockResolvedValueOnce({
          status: 200,
          data: { status: "implementation" },
        });
      const queryClient = new QueryClient({
        defaultOptions: { mutations: { retry: false } },
      });
      const wrapper = ({ children }: { children: React.ReactNode }) => (
        <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
      );
      const { result } = renderHook(() => useSkipSpec("spt-1"), { wrapper });

      let firstAttemptError: unknown;
      await act(async () => {
        try {
          await result.current.mutateAsync();
        } catch (error) {
          firstAttemptError = error;
        }
      });

      expect(firstAttemptError).toBe(oauthError);
      expect(mocks.openDialog).toHaveBeenCalledWith("connected-services");
      expect(mocks.info).toHaveBeenCalledWith(
        "Connect your repository provider in Connected Services, then click Skip Planning again.",
      );
      expect(mocks.error).not.toHaveBeenCalled();
      expect(mocks.success).not.toHaveBeenCalled();

      await act(async () => result.current.mutateAsync());

      expect(mocks.approveSpecs).toHaveBeenCalledTimes(2);
      expect(mocks.success).toHaveBeenCalledWith("Planning skipped");
    },
  );
});
