import type { FC } from "react";
import Box from "@mui/material/Box";
import Stack from "@mui/material/Stack";
import Typography from "@mui/material/Typography";
import { alpha, useTheme } from "@mui/material/styles";
import { Lock, ShieldCheck, ShieldOff } from "lucide-react";

import { APP_MONO_FONT_FAMILY } from "../../styles/typography";
import { getChatColors } from "./chatStyles";

export type ParsedSecretSubmission =
  | {
      kind: "submitted";
      title: string;
      requestId: string;
      fields: string[];
    }
  | {
      kind: "cancelled";
      title: string;
      requestId: string;
      fields: string[];
    };

// Matches the internal wakeup messages emitted by
// api/pkg/server/session_secret_request_handlers.go on submit / cancel.
// Go formats the title with %q (double-quoted string with backslash escapes).
const SUBMITTED_PATTERN =
  /^\[helix secret\]\s+The user securely submitted "((?:[^"\\]|\\.)*)"\s+\(request_id:\s*([^,\s)]+),\s*fields:\s*([^)]*)\)\./;

const CANCELLED_PATTERN =
  /^\[helix secret\]\s+The user cancelled the secure credential request "((?:[^"\\]|\\.)*)"\s+\(request_id:\s*([^,\s)]+)\)\./;

function unescapeGoQuoted(raw: string): string {
  try {
    return JSON.parse(`"${raw}"`) as string;
  } catch {
    return raw.replace(/\\"/g, '"').replace(/\\\\/g, "\\");
  }
}

export function parseSecretSubmissionMessage(
  text?: string | null,
): ParsedSecretSubmission | null {
  if (!text) return null;
  const trimmed = text.trim();
  if (!trimmed.startsWith("[helix secret]")) return null;

  const submitted = trimmed.match(SUBMITTED_PATTERN);
  if (submitted) {
    const title = unescapeGoQuoted(submitted[1]).trim() || "Credentials";
    const requestId = submitted[2].trim();
    const fields = submitted[3]
      .split(",")
      .map((field) => field.trim())
      .filter(Boolean);
    return { kind: "submitted", title, requestId, fields };
  }

  const cancelled = trimmed.match(CANCELLED_PATTERN);
  if (cancelled) {
    const title = unescapeGoQuoted(cancelled[1]).trim() || "Credential request";
    const requestId = cancelled[2].trim();
    return { kind: "cancelled", title, requestId, fields: [] };
  }

  return null;
}

const SecretSubmissionMessage: FC<{
  submission: ParsedSecretSubmission;
}> = ({ submission }) => {
  const theme = useTheme();
  const colors = getChatColors(theme);
  const isSubmitted = submission.kind === "submitted";
  const accentColor = isSubmitted
    ? theme.palette.success.main
    : colors.subtle;

  return (
    <Box
      data-testid="secret-submission-message"
      sx={{
        maxWidth: { xs: "100%", sm: 380 },
        minWidth: { xs: "auto", sm: 240 },
        borderRadius: "10px",
        border: `1px solid ${
          isSubmitted
            ? alpha(theme.palette.success.main, theme.palette.mode === "dark" ? 0.28 : 0.35)
            : colors.border
        }`,
        bgcolor: colors.surface,
        px: 1.5,
        py: 1.125,
      }}
    >
      <Stack spacing={0.85}>
        <Stack
          direction="row"
          alignItems="center"
          justifyContent="space-between"
          spacing={1.25}
        >
          <Stack
            direction="row"
            alignItems="center"
            spacing={0.85}
            sx={{ minWidth: 0 }}
          >
            <Box
              component="span"
              sx={{
                display: "inline-flex",
                alignItems: "center",
                justifyContent: "center",
                width: 22,
                height: 22,
                borderRadius: "6px",
                flexShrink: 0,
                bgcolor: isSubmitted
                  ? alpha(theme.palette.success.main, 0.14)
                  : colors.surfaceRaised,
                color: accentColor,
              }}
            >
              {isSubmitted ? (
                <ShieldCheck size={14} strokeWidth={2} aria-hidden="true" />
              ) : (
                <ShieldOff size={14} strokeWidth={2} aria-hidden="true" />
              )}
            </Box>
            <Typography
              variant="body2"
              sx={{
                fontWeight: 600,
                fontSize: "0.82rem",
                lineHeight: 1.3,
                color: colors.foreground,
                overflow: "hidden",
                textOverflow: "ellipsis",
                whiteSpace: "nowrap",
              }}
            >
              {submission.title}
            </Typography>
          </Stack>

          <Box
            component="span"
            sx={{
              display: "inline-flex",
              alignItems: "center",
              px: 0.85,
              py: 0.2,
              borderRadius: "999px",
              flexShrink: 0,
              fontSize: "0.68rem",
              fontWeight: 600,
              letterSpacing: "0.01em",
              color: accentColor,
              bgcolor: isSubmitted
                ? alpha(theme.palette.success.main, 0.12)
                : colors.surfaceRaised,
            }}
          >
            {isSubmitted ? "Encrypted" : "Declined"}
          </Box>
        </Stack>

        {isSubmitted ? (
          <>
            {submission.fields.length > 0 && (
              <Stack
                direction="row"
                alignItems="center"
                spacing={0.6}
                useFlexGap
                flexWrap="wrap"
              >
                <Box
                  component="span"
                  sx={{
                    display: "inline-flex",
                    alignItems: "center",
                    color: colors.subtle,
                    mr: 0.15,
                  }}
                >
                  <Lock size={11} strokeWidth={2} aria-hidden="true" />
                </Box>
                {submission.fields.map((field) => (
                  <Box
                    key={field}
                    component="span"
                    sx={{
                      px: 0.75,
                      py: 0.15,
                      borderRadius: "5px",
                      border: `1px solid ${colors.inlineCodeBorder}`,
                      bgcolor: colors.inlineCodeSurface,
                      fontFamily: APP_MONO_FONT_FAMILY,
                      fontSize: "0.7rem",
                      lineHeight: 1.4,
                      color: colors.muted,
                    }}
                  >
                    {field}
                  </Box>
                ))}
              </Stack>
            )}
            <Typography
              variant="caption"
              sx={{
                fontSize: "0.71rem",
                lineHeight: 1.35,
                color: colors.subtle,
              }}
            >
              Submitted securely · one-time handoff, never stored in chat
            </Typography>
          </>
        ) : (
          <Typography
            variant="caption"
            sx={{
              fontSize: "0.72rem",
              lineHeight: 1.35,
              color: colors.subtle,
            }}
          >
            Credential request cancelled · nothing was shared
          </Typography>
        )}
      </Stack>
    </Box>
  );
};

export default SecretSubmissionMessage;
