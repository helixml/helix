import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import PendingSecretRequestCard from "./PendingSecretRequestCard";

const submitMutate = vi.fn();
const submitReset = vi.fn();
const cancelMutate = vi.fn();
const invalidateQueries = vi.fn();
const snackbarError = vi.fn();

vi.mock("@tanstack/react-query", () => ({
  useQueryClient: () => ({ invalidateQueries }),
}));

vi.mock("../../services/sessionSecretRequestService", () => ({
  sessionSecretRequestsQueryKey: (sessionId: string) => [
    "sessionSecretRequests",
    sessionId,
  ],
  useSubmitSessionSecretRequest: () => ({
    mutate: submitMutate,
    reset: submitReset,
    isPending: false,
  }),
  useCancelSessionSecretRequest: () => ({
    mutate: cancelMutate,
    isPending: false,
  }),
}));

vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ error: snackbarError }),
}));

describe("PendingSecretRequestCard", () => {
  beforeEach(() => {
    submitMutate.mockReset();
    submitReset.mockReset();
    cancelMutate.mockReset();
    invalidateQueries.mockReset();
    snackbarError.mockReset();
  });

  it("collects username and masked password, toggles reveal, submits securely, resets mutation cache, and clears inputs", () => {
    submitMutate.mockImplementation((_vars, opts) => {
      opts?.onSuccess?.();
      opts?.onSettled?.();
    });

    render(
      <PendingSecretRequestCard
        sessionId="ses_1"
        request={{
          id: "ssr_1",
          session_id: "ses_1",
          title: "LinkedIn sign-in",
          reason: "Sign into LinkedIn in the sandbox browser.",
          url: "https://www.linkedin.com/login",
          status: "pending",
          fields: [
            {
              name: "email",
              label: "Email or username",
              placeholder: "you@company.com",
              secret: false,
              autocomplete: "username",
            },
            {
              name: "password",
              label: "Password",
              secret: true,
              autocomplete: "current-password",
            },
          ],
        }}
      />,
    );

    const emailInput = screen.getByLabelText(/Email or username/i) as HTMLInputElement;
    const passwordInput = screen.getByLabelText(/^Password/i) as HTMLInputElement;
    const submitBtn = screen.getByRole("button", { name: /Save securely/i });

    expect(emailInput.type).toBe("text");
    expect(passwordInput.type).toBe("password");
    // current-password must be downgraded to off so Helix login isn't autofilled
    expect(passwordInput.getAttribute("autocomplete")).toBe("off");
    expect(submitBtn).toBeDisabled();
    expect(screen.getByRole("link", { name: /www\.linkedin\.com/i })).toHaveAttribute(
      "href",
      "https://www.linkedin.com/login",
    );

    fireEvent.click(screen.getByRole("button", { name: "Show Password" }));
    expect(passwordInput.type).toBe("text");
    fireEvent.click(screen.getByRole("button", { name: "Hide Password" }));
    expect(passwordInput.type).toBe("password");

    fireEvent.change(emailInput, { target: { value: "karolis@helix.ml" } });
    expect(submitBtn).toBeDisabled();

    fireEvent.change(passwordInput, { target: { value: "test-pass-aaaa" } });
    expect(submitBtn).toBeEnabled();

    // Select 1h TTL pill
    fireEvent.click(screen.getByRole("button", { name: "1h" }));
    fireEvent.click(submitBtn);

    expect(submitMutate).toHaveBeenCalledWith(
      {
        sessionId: "ses_1",
        requestId: "ssr_1",
        values: {
          email: "karolis@helix.ml",
          password: "test-pass-aaaa",
        },
        ttlSeconds: 3600,
      },
      expect.any(Object),
    );
    expect(submitReset).toHaveBeenCalledTimes(1);

    const status = screen.getByRole("status");
    expect(status).toHaveTextContent(/Saved securely · Delivering to agent/i);
    expect(screen.queryByLabelText(/^Password/i)).not.toBeInTheDocument();
  });

  it("ignores non-https or userinfo-spoofed URLs and supports optional fields", () => {
    render(
      <PendingSecretRequestCard
        sessionId="ses_1"
        request={{
          id: "ssr_2",
          session_id: "ses_1",
          title: "Service login",
          url: "https://linkedin.com@evil.example/login",
          status: "pending",
          fields: [
            { name: "token", label: "API token", secret: true },
            { name: "otp", label: "2FA code", secret: true, optional: true },
          ],
        }}
      />,
    );

    expect(screen.queryByRole("link")).not.toBeInTheDocument();

    fireEvent.change(screen.getByLabelText(/^API token/i), {
      target: { value: "test-tok-aaaa" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Save securely/i }));

    expect(submitMutate).toHaveBeenCalledWith(
      {
        sessionId: "ses_1",
        requestId: "ssr_2",
        values: { token: "test-tok-aaaa" },
        ttlSeconds: 900,
      },
      expect.any(Object),
    );
  });

  it("cancels a pending request cleanly", () => {
    render(
      <PendingSecretRequestCard
        sessionId="ses_1"
        request={{
          id: "ssr_3",
          session_id: "ses_1",
          title: "GitHub token",
          status: "pending",
          fields: [{ name: "token", label: "Token", secret: true }],
        }}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: /^Cancel$/i }));
    expect(cancelMutate).toHaveBeenCalledWith(
      { sessionId: "ses_1", requestId: "ssr_3" },
      expect.any(Object),
    );
  });

  it("refetches and reports expiry clearly on 409 conflict", () => {
    submitMutate.mockImplementation((_vars, opts) => {
      opts?.onError?.({ status: 409 });
      opts?.onSettled?.();
    });

    render(
      <PendingSecretRequestCard
        sessionId="ses_1"
        request={{
          id: "ssr_5",
          session_id: "ses_1",
          title: "Expired login",
          status: "pending",
          fields: [{ name: "token", label: "Token", secret: true }],
        }}
      />,
    );

    fireEvent.change(screen.getByLabelText(/^Token/i), {
      target: { value: "tok_123" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Save securely/i }));

    expect(snackbarError).toHaveBeenCalledWith(
      "This credential request expired or was already handled",
    );
    expect(invalidateQueries).toHaveBeenCalledWith({
      queryKey: ["sessionSecretRequests", "ses_1"],
    });
    expect(submitReset).toHaveBeenCalledTimes(1);
  });

  it("renders confirmation state without inputs when already submitted", () => {
    render(
      <PendingSecretRequestCard
        sessionId="ses_1"
        request={{
          id: "ssr_4",
          session_id: "ses_1",
          title: "LinkedIn sign-in",
          status: "submitted",
          fields: [{ name: "password", label: "Password", secret: true }],
        }}
      />,
    );

    expect(screen.getByRole("status")).toHaveTextContent(
      /Saved securely · Delivering to agent/i,
    );
    expect(screen.queryByLabelText(/Password/i)).not.toBeInTheDocument();
  });
});
