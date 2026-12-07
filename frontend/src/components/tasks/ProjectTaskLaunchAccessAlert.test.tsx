// @vitest-environment jsdom

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import ProjectTaskLaunchAccessAlert from "./ProjectTaskLaunchAccessAlert";

const mocks = vi.hoisted(() => ({
  accountUser: { id: "user-admin", admin: true },
  createGrant: vi.fn(),
}));

vi.mock("../../contexts/account", () => ({
  useAccount: () => ({ user: mocks.accountUser }),
}));

vi.mock("../../hooks/useApi", () => ({
  default: () => ({
    getApiClient: () => ({
      v1ProjectsAccessGrantsCreate: mocks.createGrant,
    }),
  }),
}));

const renderAlert = (canLaunchTasks = false) => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  const invalidateQueries = vi.spyOn(queryClient, "invalidateQueries");

  render(
    <QueryClientProvider client={queryClient}>
      <ProjectTaskLaunchAccessAlert
        projectId="project-1"
        canLaunchTasks={canLaunchTasks}
      />
    </QueryClientProvider>,
  );

  return { invalidateQueries };
};

describe("ProjectTaskLaunchAccessAlert", () => {
  beforeEach(() => {
    mocks.accountUser = { id: "user-admin", admin: true };
    mocks.createGrant.mockReset();
  });

  it("adds the global admin using an ordinary project Write grant", async () => {
    mocks.createGrant.mockResolvedValue({ data: { id: "grant-1" } });
    const { invalidateQueries } = renderAlert();

    expect(screen.getByText(
      "Add yourself to this project with Write access to launch this task.",
    )).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", {
      name: "Add myself with Write access",
    }));

    await waitFor(() => expect(mocks.createGrant).toHaveBeenCalledWith(
      "project-1",
      { user_reference: "user-admin", roles: ["write"] },
    ));
    await waitFor(() => expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: ["project", "project-1"],
    }));
  });

  it("keeps the prompt available and shows the grant failure", async () => {
    mocks.createGrant.mockRejectedValue(Object.assign(new Error("request failed"), {
      response: { data: { message: "permission denied" } },
    }));
    renderAlert();

    fireEvent.click(screen.getByRole("button", {
      name: "Add myself with Write access",
    }));

    expect(await screen.findByText(
      "Failed to add Write access: permission denied",
    )).toBeInTheDocument();
    expect(screen.getByRole("button", {
      name: "Add myself with Write access",
    })).toBeEnabled();
  });

  it("prevents duplicate grants while the request is pending", async () => {
    let finishGrant: ((value: unknown) => void) | undefined;
    mocks.createGrant.mockImplementation(() => new Promise((resolve) => {
      finishGrant = resolve;
    }));
    renderAlert();

    const button = screen.getByRole("button", {
      name: "Add myself with Write access",
    });
    fireEvent.click(button);

    expect(await screen.findByRole("button", { name: "Adding..." })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "Adding..." }));
    expect(mocks.createGrant).toHaveBeenCalledTimes(1);

    finishGrant?.({ data: { id: "grant-1" } });
    expect(await screen.findByRole("button", { name: "Access added" })).toBeDisabled();
  });

  it("resets grant state when navigating to another project", async () => {
    mocks.createGrant.mockResolvedValue({ data: { id: "grant-1" } });
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    const { rerender } = render(
      <QueryClientProvider client={queryClient}>
        <ProjectTaskLaunchAccessAlert
          projectId="project-1"
          canLaunchTasks={false}
        />
      </QueryClientProvider>,
    );

    fireEvent.click(screen.getByRole("button", {
      name: "Add myself with Write access",
    }));
    expect(await screen.findByRole("button", { name: "Access added" })).toBeDisabled();

    rerender(
      <QueryClientProvider client={queryClient}>
        <ProjectTaskLaunchAccessAlert
          projectId="project-2"
          canLaunchTasks={false}
        />
      </QueryClientProvider>,
    );

    expect(screen.getByRole("button", {
      name: "Add myself with Write access",
    })).toBeEnabled();
  });

  it("does not offer self-grant to a non-admin viewer", () => {
    mocks.accountUser = { id: "user-member", admin: false };
    renderAlert();

    expect(screen.queryByText(
      "Add yourself to this project with Write access to launch this task.",
    )).not.toBeInTheDocument();
    expect(mocks.createGrant).not.toHaveBeenCalled();
  });

  it("does not show the prompt when the user can already launch tasks", () => {
    renderAlert(true);

    expect(screen.queryByRole("button", {
      name: "Add myself with Write access",
    })).not.toBeInTheDocument();
  });
});
