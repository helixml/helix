import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import SecretSubmissionMessage, {
  parseSecretSubmissionMessage,
} from "./SecretSubmissionMessage";

describe("parseSecretSubmissionMessage", () => {
  it("parses a submitted secret wakeup message", () => {
    const raw =
      '[helix secret] The user securely submitted "LinkedIn sign-in" (request_id: ssr_06968253-1bd0-42d5-bc1f-0f83f0cb6424, fields: email, password). Call consume_secret(request_id="ssr_06968253-1bd0-42d5-bc1f-0f83f0cb6424") once to retrieve the values and continue. Never print or echo secret values in chat.';

    expect(parseSecretSubmissionMessage(raw)).toEqual({
      kind: "submitted",
      title: "LinkedIn sign-in",
      requestId: "ssr_06968253-1bd0-42d5-bc1f-0f83f0cb6424",
      fields: ["email", "password"],
    });
  });

  it("parses a cancelled secret wakeup message", () => {
    const raw =
      '[helix secret] The user cancelled the secure credential request "LinkedIn sign-in" (request_id: ssr_123). Do not re-prompt unless asked.';

    expect(parseSecretSubmissionMessage(raw)).toEqual({
      kind: "cancelled",
      title: "LinkedIn sign-in",
      requestId: "ssr_123",
      fields: [],
    });
  });

  it("unescapes Go-quoted titles with embedded quotes", () => {
    const raw =
      '[helix secret] The user securely submitted "Sign in to \\"Acme\\"" (request_id: ssr_456, fields: api_key). Call consume_secret(request_id="ssr_456") once.';

    expect(parseSecretSubmissionMessage(raw)?.title).toBe('Sign in to "Acme"');
  });

  it("returns null for ordinary user messages", () => {
    expect(parseSecretSubmissionMessage("Hello, please log in")).toBeNull();
    expect(parseSecretSubmissionMessage("")).toBeNull();
  });
});

describe("SecretSubmissionMessage", () => {
  it("renders submitted credentials cleanly without internal request_id or tool instructions", () => {
    const parsed = parseSecretSubmissionMessage(
      '[helix secret] The user securely submitted "LinkedIn sign-in" (request_id: ssr_secret_id, fields: email, password). Call consume_secret(request_id="ssr_secret_id") once to retrieve the values and continue. Never print or echo secret values in chat.',
    );
    expect(parsed).not.toBeNull();

    render(<SecretSubmissionMessage submission={parsed!} />);

    expect(screen.getByText("LinkedIn sign-in")).toBeTruthy();
    expect(screen.getByText("Encrypted")).toBeTruthy();
    expect(screen.getByText("email")).toBeTruthy();
    expect(screen.getByText("password")).toBeTruthy();
    expect(screen.queryByText(/consume_secret/i)).toBeNull();
    expect(screen.queryByText(/ssr_secret_id/i)).toBeNull();
  });

  it("renders cancelled requests cleanly", () => {
    const parsed = parseSecretSubmissionMessage(
      '[helix secret] The user cancelled the secure credential request "LinkedIn sign-in" (request_id: ssr_999). Do not re-prompt unless asked.',
    );
    render(<SecretSubmissionMessage submission={parsed!} />);

    expect(screen.getByText("LinkedIn sign-in")).toBeTruthy();
    expect(screen.getByText("Declined")).toBeTruthy();
    expect(screen.getByText(/nothing was shared/i)).toBeTruthy();
    expect(screen.queryByText(/ssr_999/i)).toBeNull();
  });
});
