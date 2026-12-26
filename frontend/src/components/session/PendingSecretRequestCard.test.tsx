import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";

import PendingSecretRequestCard from "./PendingSecretRequestCard";

const submitMutate = vi.fn();
const cancelMutate = vi.fn();

vi.mock("../../services/sessionSecretRequestService", () => ({
  useSubmitSessionSecretRequest: () => ({
    mutate: submitMutate,
    isPending: false,
  }),
  useCancelSessionSecretRequest: () => ({
    mutate: cancelMutate,
    isPending: false,
  }),
}));

vi.mock("../../hooks/useSnackbar", () => ({
  default: () => ({ error: vi.fn() }),
}));

describe("PendingSecretRequestCard", () => {
  beforeEach(() => {
    submitMutate.mockReset();
    cancelMutate.mockReset();
  });

  it("collects username and masked password, toggles reveal, submits securely, and clears inputs", () => {
    submitMutate.mockImplementation((_vars, opts) => {
      opts?.onSuccess?.();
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
    expect(submitBtn).toBeDisabled();
    expect(screen.getByRole("link", { name: /linkedin\.com\/login/i })).toHaveAttribute(
      "href",
      "https://www.linkedin.com/login",
    );

    fireEvent.click(screen.getByRole("button", { name: "Show Password" }));
    expect(passwordInput.type).toBe("text");
    fireEvent.click(screen.getByRole("button", { name: "Hide Password" }));
    expect(passwordInput.type).toBe("password");

    fireEvent.change(emailInput, { target: { value: "karolis@helix.ml" } });
    expect(submitBtn).toBeDisabled();

    fireEvent.change(passwordInput, { target: { value: "my-secret-pw-123" } });
    expect(submitBtn).toBeEnabled();

    fireEvent.click(submitBtn);

    expect(submitMutate).toHaveBeenCalledWith(
      {
        sessionId: "ses_1",
        requestId: "ssr_1",
        values: {
          email: "karolis@helix.ml",
          password: "my-secret-pw-123",
        },
      },
      expect.any(Object),
    );

    expect(
      screen.getByText(/Saved securely · Delivering to agent/i),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText(/^Password/i)).not.toBeInTheDocument();
  });

  it("ignores non-https URLs and supports optional fields", () => {
    render(
      <PendingSecretRequestCard
        sessionId="ses_1"
        request={{
          id: "ssr_2",
          session_id: "ses_1",
          title: "Service login",
          url: "javascript:alert(1)",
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
      target: { value: "tok_abc123" },
    });
    fireEvent.click(screen.getByRole("button", { name: /Save securely/i }));

    expect(submitMutate).toHaveBeenCalledWith(
      {
        sessionId: "ses_1",
        requestId: "ssr_2",
        values: { token: "tok_abc123" },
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

    expect(
      screen.getByText(/Saved securely · Delivering to agent/i),
    ).toBeInTheDocument();
    expect(screen.queryByLabelText(/Password/i)).not.toBeInTheDocument();
  });
});
