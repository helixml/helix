import { FormEvent, useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Collapse from "@mui/material/Collapse";
import IconButton from "@mui/material/IconButton";
import InputAdornment from "@mui/material/InputAdornment";
import Link from "@mui/material/Link";
import Stack from "@mui/material/Stack";
import TextField from "@mui/material/TextField";
import Tooltip from "@mui/material/Tooltip";
import Typography from "@mui/material/Typography";
import { alpha, useTheme } from "@mui/material/styles";
import {
  ChevronDown,
  ChevronRight,
  Clock,
  ExternalLink,
  Eye,
  EyeOff,
  Lock,
  ShieldCheck,
  X,
} from "lucide-react";

import type {
  ServerSessionSecretRequestView,
  TypesSessionSecretField,
} from "../../api/api";
import useSnackbar from "../../hooks/useSnackbar";
import {
  sessionSecretRequestsQueryKey,
  useCancelSessionSecretRequest,
  useSubmitSessionSecretRequest,
} from "../../services/sessionSecretRequestService";
import { getChatColors } from "./chatStyles";

const TTL_OPTIONS = [
  { label: "5m", seconds: 300 },
  { label: "15m", seconds: 900 },
  { label: "1h", seconds: 3600 },
  { label: "24h", seconds: 86400 },
] as const;

const DEFAULT_TTL_SECONDS = 900;

function safeExternalHttpsUrl(
  raw?: string,
): { href: string; host: string } | null {
  if (!raw) return null;
  try {
    const parsed = new URL(raw);
    if (parsed.protocol !== "https:" || parsed.username || parsed.password) {
      return null;
    }
    return { href: parsed.toString(), host: parsed.host };
  } catch {
    return null;
  }
}

function fieldAutocomplete(field: TypesSessionSecretField): string {
  // Never emit "current-password": password managers may fill the user's Helix
  // login password into a third-party credential card hosted on the Helix origin.
  const allowed = new Set([
    "off",
    "username",
    "new-password",
    "one-time-code",
  ]);
  if (field.autocomplete && allowed.has(field.autocomplete)) {
    return field.autocomplete;
  }
  return field.secret === false ? "username" : "off";
}

export default function PendingSecretRequestCard({
  sessionId,
  request,
}: {
  sessionId: string;
  request: ServerSessionSecretRequestView;
}) {
  const theme = useTheme();
  const colors = getChatColors(theme);
  const snackbar = useSnackbar();
  const queryClient = useQueryClient();
  const submit = useSubmitSessionSecretRequest();
  const cancel = useCancelSessionSecretRequest();

  const requestId = request.id ?? "";
  const status = request.status ?? "pending";
  const fields = request.fields ?? [];

  const [expanded, setExpanded] = useState(true);
  const [values, setValues] = useState<Record<string, string>>({});
  const [revealed, setRevealed] = useState<Record<string, boolean>>({});
  const [ttlSeconds, setTtlSeconds] = useState<number>(DEFAULT_TTL_SECONDS);
  const [submittedLocal, setSubmittedLocal] = useState(false);

  useEffect(() => {
    setExpanded(true);
    setValues({});
    setRevealed({});
    setTtlSeconds(DEFAULT_TTL_SECONDS);
    setSubmittedLocal(false);
  }, [requestId]);

  if (!sessionId || !requestId) return null;
  if (status !== "pending" && status !== "submitted") return null;

  const isSubmitted = status === "submitted" || submittedLocal;
  const isBusy = submit.isPending || cancel.isPending;
  const externalUrl = safeExternalHttpsUrl(request.url);

  const missingRequired = fields.some((field) => {
    const name = field.name ?? "";
    if (!name || field.optional) return false;
    return !(values[name] ?? "").trim();
  });

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault();
    if (isBusy || isSubmitted || missingRequired) return;

    const payload: Record<string, string> = {};
    for (const field of fields) {
      const name = field.name ?? "";
      if (!name) continue;
      const val = values[name] ?? "";
      if (val !== "" || !field.optional) {
        payload[name] = val;
      }
    }

    submit.mutate(
      { sessionId, requestId, values: payload, ttlSeconds },
      {
        onSuccess: () => {
          setValues({});
          setRevealed({});
          setSubmittedLocal(true);
        },
        onError: (err: unknown) => {
          const statusCode =
            (err as { status?: number; response?: { status?: number } })
              ?.status ??
            (err as { response?: { status?: number } })?.response?.status;
          if (statusCode === 409) {
            setValues({});
            setRevealed({});
            snackbar.error(
              "This credential request expired or was already handled",
            );
            void queryClient.invalidateQueries({
              queryKey: sessionSecretRequestsQueryKey(sessionId),
            });
            return;
          }
          snackbar.error("Failed to save credentials securely");
        },
        onSettled: () => {
          // Wipe mutation variables from React Query state immediately.
          submit.reset?.();
        },
      },
    );
  };

  const handleCancel = () => {
    if (isBusy || isSubmitted) return;
    cancel.mutate(
      { sessionId, requestId },
      {
        onSuccess: () => {
          setValues({});
          setRevealed({});
        },
        onError: () => snackbar.error("Failed to cancel credential request"),
      },
    );
  };

  if (isSubmitted) {
    return (
      <Box
        role="status"
        aria-live="polite"
        data-composer-pending-secret="submitted"
        sx={{
          position: "relative",
          zIndex: 0,
          flexShrink: 0,
          border: "1px solid",
          borderColor: colors.border,
          borderRadius: "16px",
          backgroundColor: colors.composerSurface,
          color: colors.foreground,
          px: 1.5,
          py: 1,
        }}
      >
        <Stack direction="row" alignItems="center" spacing={1}>
          <ShieldCheck
            aria-hidden
            size={15}
            color={theme.palette.success.main}
          />
          <Typography
            variant="caption"
            sx={{ color: colors.foreground, fontWeight: 500 }}
          >
            {request.title || "Credentials"}
          </Typography>
          <Typography variant="caption" sx={{ color: colors.subtle }}>
            Saved securely · Delivering to agent…
          </Typography>
        </Stack>
      </Box>
    );
  }

  return (
    <Box
      data-composer-pending-secret="pending"
      sx={{
        position: "relative",
        zIndex: 0,
        overflow: "hidden",
        flexShrink: 0,
        border: "1px solid",
        borderColor: colors.border,
        borderRadius: "16px",
        backgroundColor: colors.composerSurface,
        color: colors.foreground,
      }}
    >
      <Box
        sx={{
          display: "grid",
          gridTemplateColumns: "minmax(0, 1fr) auto",
          alignItems: "center",
          minHeight: 32,
          px: 0.5,
          py: 0.5,
        }}
      >
        <Box
          component="button"
          type="button"
          aria-expanded={expanded}
          title={
            expanded
              ? "Hide secure credential fields"
              : "Show secure credential fields"
          }
          onClick={() => setExpanded((prev) => !prev)}
          sx={{
            minWidth: 0,
            alignSelf: "stretch",
            display: "grid",
            gridTemplateColumns: "24px minmax(0, 1fr) auto",
            alignItems: "center",
            gap: 0.5,
            p: 0,
            border: 0,
            borderRadius: "8px",
            background: "transparent",
            color: "inherit",
            font: "inherit",
            textAlign: "left",
            cursor: "pointer",
            "&:hover": {
              backgroundColor: alpha(theme.palette.text.primary, 0.025),
            },
            "&:focus-visible": {
              outline: `2px solid ${theme.palette.primary.main}`,
              outlineOffset: -2,
            },
          }}
        >
          <Box
            component="span"
            aria-hidden
            sx={{
              width: 24,
              display: "flex",
              alignItems: "center",
              justifyContent: "center",
            }}
          >
            <Lock size={14} color={colors.subtle} />
          </Box>
          <Box
            component="span"
            sx={{
              minWidth: 0,
              display: "flex",
              alignItems: "center",
              gap: 0.75,
            }}
          >
            <Typography
              component="span"
              variant="caption"
              sx={{ flexShrink: 0, color: colors.subtle, fontWeight: 500 }}
            >
              {request.title || "Secure credentials needed"}
            </Typography>
            {!expanded && request.reason && (
              <Typography
                component="span"
                variant="caption"
                sx={{
                  minWidth: 0,
                  overflow: "hidden",
                  textOverflow: "ellipsis",
                  whiteSpace: "nowrap",
                  color: colors.subtle,
                  opacity: 0.72,
                }}
              >
                {request.reason}
              </Typography>
            )}
          </Box>
          <Box sx={{ pr: 0.25, display: "flex", alignItems: "center" }}>
            {expanded ? (
              <ChevronDown aria-hidden size={14} color={colors.subtle} />
            ) : (
              <ChevronRight aria-hidden size={14} color={colors.subtle} />
            )}
          </Box>
        </Box>
        <Tooltip title="Cancel credential request">
          <span>
            <IconButton
              aria-label="Cancel credential request"
              disabled={isBusy}
              onClick={handleCancel}
              sx={{ width: 30, height: 30, color: colors.subtle }}
            >
              <X size={18} />
            </IconButton>
          </span>
        </Tooltip>
      </Box>

      <Collapse in={expanded}>
        <Box
          component="form"
          onSubmit={handleSubmit}
          sx={{ pl: 4, pr: 1.5, pb: 1.25 }}
        >
          {request.reason && (
            <Typography
              variant="body2"
              sx={{ color: alpha(colors.foreground, 0.85) }}
            >
              {request.reason}
            </Typography>
          )}

          {externalUrl && (
            <Box sx={{ mt: 0.5 }}>
              <Link
                href={externalUrl.href}
                target="_blank"
                rel="noopener noreferrer"
                underline="hover"
                variant="caption"
                sx={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: 0.5,
                  color: colors.subtle,
                }}
              >
                <span>{externalUrl.host}</span>
                <ExternalLink aria-hidden size={12} />
              </Link>
            </Box>
          )}

          <Stack spacing={1} sx={{ mt: 1 }}>
            {fields.map((field) => {
              const name = field.name ?? "";
              if (!name) return null;
              const isSecret = field.secret !== false;
              const isRevealed = Boolean(revealed[name]);
              const inputId = `secret-field-${requestId}-${name}`;
              const label = field.optional
                ? `${field.label || name} (optional)`
                : field.label || name;

              return (
                <Box key={name}>
                  <Typography
                    component="label"
                    htmlFor={inputId}
                    variant="caption"
                    sx={{
                      display: "block",
                      mb: 0.375,
                      color: colors.subtle,
                      fontWeight: 500,
                    }}
                  >
                    {label}
                  </Typography>
                  <TextField
                    id={inputId}
                    fullWidth
                    size="small"
                    name={name}
                    type={isSecret && !isRevealed ? "password" : "text"}
                    placeholder={field.placeholder || undefined}
                    required={!field.optional}
                    disabled={isBusy}
                    value={values[name] ?? ""}
                    autoComplete={fieldAutocomplete(field)}
                    onChange={(event) =>
                      setValues((prev) => ({
                        ...prev,
                        [name]: event.target.value,
                      }))
                    }
                    InputProps={
                      isSecret
                        ? {
                            endAdornment: (
                              <InputAdornment position="end">
                                <IconButton
                                  aria-label={
                                    isRevealed
                                      ? `Hide ${field.label || name}`
                                      : `Show ${field.label || name}`
                                  }
                                  edge="end"
                                  size="small"
                                  disabled={isBusy}
                                  onClick={() =>
                                    setRevealed((prev) => ({
                                      ...prev,
                                      [name]: !prev[name],
                                    }))
                                  }
                                  sx={{ color: colors.subtle }}
                                >
                                  {isRevealed ? (
                                    <EyeOff size={15} />
                                  ) : (
                                    <Eye size={15} />
                                  )}
                                </IconButton>
                              </InputAdornment>
                            ),
                          }
                        : undefined
                    }
                    sx={{
                      "& .MuiOutlinedInput-root": {
                        borderRadius: "8px",
                        backgroundColor: alpha(
                          theme.palette.background.default,
                          0.45,
                        ),
                      },
                    }}
                  />
                </Box>
              );
            })}
          </Stack>

          <Stack
            direction={{ xs: "column", sm: "row" }}
            alignItems={{ xs: "stretch", sm: "center" }}
            justifyContent="space-between"
            spacing={1}
            sx={{ mt: 1.25 }}
          >
            <Stack
              direction="row"
              alignItems="center"
              spacing={0.5}
              role="group"
              aria-label="Secret expiration"
              sx={{ flexWrap: "wrap", rowGap: 0.5 }}
            >
              <Clock aria-hidden size={12} color={colors.subtle} />
              <Typography variant="caption" sx={{ color: colors.subtle, mr: 0.25 }}>
                TTL
              </Typography>
              {TTL_OPTIONS.map((opt) => {
                const active = ttlSeconds === opt.seconds;
                return (
                  <Box
                    key={opt.seconds}
                    component="button"
                    type="button"
                    aria-pressed={active}
                    disabled={isBusy}
                    onClick={() => setTtlSeconds(opt.seconds)}
                    sx={{
                      px: 0.875,
                      py: 0.25,
                      border: "1px solid",
                      borderColor: active
                        ? alpha(theme.palette.primary.main, 0.55)
                        : colors.border,
                      borderRadius: "999px",
                      backgroundColor: active
                        ? alpha(theme.palette.primary.main, 0.12)
                        : "transparent",
                      color: active ? colors.foreground : colors.subtle,
                      font: "inherit",
                      fontSize: "0.75rem",
                      fontWeight: active ? 600 : 500,
                      lineHeight: 1.3,
                      cursor: isBusy ? "not-allowed" : "pointer",
                      transition: "background-color 120ms ease, border-color 120ms ease",
                      "&:hover": {
                        backgroundColor: alpha(
                          theme.palette.text.primary,
                          active ? 0.1 : 0.04,
                        ),
                      },
                    }}
                  >
                    {opt.label}
                  </Box>
                );
              })}
            </Stack>

            <Stack direction="row" spacing={0.75} justifyContent="flex-end">
              <Button
                type="button"
                size="small"
                variant="text"
                disabled={isBusy}
                onClick={handleCancel}
                sx={{
                  minHeight: 30,
                  borderRadius: 999,
                  px: 1.25,
                  textTransform: "none",
                  color: colors.subtle,
                }}
              >
                Cancel
              </Button>
              <Button
                type="submit"
                size="small"
                variant="contained"
                disabled={isBusy || missingRequired}
                startIcon={<Lock size={13} />}
                sx={{
                  minHeight: 30,
                  borderRadius: 999,
                  px: 1.5,
                  textTransform: "none",
                }}
              >
                {submit.isPending ? "Saving…" : "Save securely"}
              </Button>
            </Stack>
          </Stack>

          <Typography
            variant="caption"
            sx={{
              display: "block",
              mt: 0.75,
              color: colors.subtle,
              opacity: 0.85,
            }}
          >
            Encrypted at rest · Burned after one-time agent delivery · Never saved to chat history
          </Typography>
        </Box>
      </Collapse>
    </Box>
  );
}
