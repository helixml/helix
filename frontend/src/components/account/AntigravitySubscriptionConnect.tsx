import React, { useRef, useState } from 'react'
import Alert from '@mui/material/Alert'
import Box from '@mui/material/Box'
import Button from '@mui/material/Button'
import CircularProgress from '@mui/material/CircularProgress'
import Dialog from '@mui/material/Dialog'
import DialogActions from '@mui/material/DialogActions'
import DialogContent from '@mui/material/DialogContent'
import DialogContentText from '@mui/material/DialogContentText'
import DialogTitle from '@mui/material/DialogTitle'
import IconButton from '@mui/material/IconButton'
import Stack from '@mui/material/Stack'
import TextField from '@mui/material/TextField'
import Typography from '@mui/material/Typography'
import { CircleCheck, ExternalLink, X } from 'lucide-react'
import { useQueryClient } from '@tanstack/react-query'
import {
  useAntigravitySubscriptions,
  useCompleteAntigravityLogin,
  useDeleteAntigravitySubscription,
  useStartAntigravityLogin,
} from '../../services/antigravitySubscriptionsService'
import { codeAgentHarnessesQueryKey } from '../../services/codeAgentHarnessesService'
import { APP_MONO_FONT_FAMILY } from '../../styles/typography'

interface Props {
  // Organization whose Antigravity runtime is switched on once sign-in completes.
  enableForOrgId?: string
}

const actionSx = { textTransform: 'none' } as const
const primaryCtaSx = {
  textTransform: 'none',
  bgcolor: '#2563eb',
  color: '#ffffff',
  height: 36,
  minHeight: 36,
  px: 2,
  py: 0,
  boxShadow: 'none',
  '&:hover': { bgcolor: '#1d4ed8', boxShadow: 'none' },
  '&.Mui-disabled': {
    bgcolor: 'rgba(37, 99, 235, 0.24)',
    color: 'rgba(255, 255, 255, 0.48)',
  },
} as const
const quietDisconnectSx = {
  textTransform: 'none',
  color: 'text.secondary',
  borderColor: 'divider',
  '&:hover': {
    color: 'error.main',
    borderColor: 'error.main',
    bgcolor: 'rgba(239, 68, 68, 0.08)',
  },
} as const

interface SignIn {
  loginId: string
  url: string
}

function errorMessage(err: unknown, fallback: string): string {
  const response = (err as { response?: { data?: unknown } })?.response?.data
  if (typeof response === 'string' && response.trim()) return response.trim()
  return err instanceof Error ? err.message : fallback
}

// Antigravity subscriptions are personal: the Google account that signs in
// here is only ever used for the signed-in Helix user's own desktops.
export default function AntigravitySubscriptionConnect({ enableForOrgId }: Props) {
  const queryClient = useQueryClient()
  const { data: subscriptions = [] } = useAntigravitySubscriptions()
  const deleteSubscription = useDeleteAntigravitySubscription()
  const startLogin = useStartAntigravityLogin()
  const completeLogin = useCompleteAntigravityLogin()
  const [open, setOpen] = useState(false)
  const [done, setDone] = useState(false)
  const [disconnectOpen, setDisconnectOpen] = useState(false)
  const [signIn, setSignIn] = useState<SignIn | null>(null)
  const [openedGoogle, setOpenedGoogle] = useState(false)
  const [code, setCode] = useState('')
  const [error, setError] = useState('')
  const dialogOpenRef = useRef(false)
  const subscription = subscriptions.find((candidate) => candidate.owner_type === 'user')

  const begin = () => {
    setSignIn(null)
    setOpenedGoogle(false)
    setCode('')
    setError('')
    startLogin.mutate({ organization_id: enableForOrgId }, {
      onSuccess: (result) => {
        if (!dialogOpenRef.current || !result.login_id || !result.url) return
        setSignIn({ loginId: result.login_id, url: result.url })
      },
      onError: (err) => {
        if (dialogOpenRef.current) setError(errorMessage(err, 'Failed to start Google sign-in'))
      },
    })
  }

  const openDialog = () => {
    dialogOpenRef.current = true
    setDone(false)
    setOpen(true)
    begin()
  }

  const closeDialog = () => {
    dialogOpenRef.current = false
    setOpen(false)
    setSignIn(null)
  }

  const submit = () => {
    const trimmed = code.trim()
    if (!trimmed || !signIn || completeLogin.isPending) return
    setError('')
    completeLogin.mutate({ login_id: signIn.loginId, code: trimmed }, {
      onSuccess: () => {
        if (enableForOrgId) {
          queryClient.invalidateQueries({ queryKey: codeAgentHarnessesQueryKey(enableForOrgId) })
        }
        setDone(true)
      },
      onError: (err) => setError(errorMessage(err, 'Failed to connect your Google account')),
    })
  }

  const disconnectDialog = (
    <Dialog open={disconnectOpen} onClose={() => setDisconnectOpen(false)} maxWidth="xs" fullWidth>
      <DialogTitle>Disconnect Google Subscription</DialogTitle>
      <DialogContent>
        <DialogContentText>
          Are you sure you want to disconnect this Google account?
          Desktop sessions will stop using your Antigravity credentials.
        </DialogContentText>
      </DialogContent>
      <DialogActions sx={{ px: 3, py: 2 }}>
        <Button onClick={() => setDisconnectOpen(false)} sx={actionSx}>Cancel</Button>
        <Button
          color="error"
          variant="contained"
          disabled={deleteSubscription.isPending}
          onClick={() => {
            if (!subscription?.id) return
            deleteSubscription.mutate(subscription.id, {
              onSuccess: () => {
                if (enableForOrgId) {
                  queryClient.invalidateQueries({ queryKey: codeAgentHarnessesQueryKey(enableForOrgId) })
                }
                setDisconnectOpen(false)
              },
            })
          }}
          sx={actionSx}
        >
          {deleteSubscription.isPending ? 'Disconnecting…' : 'Disconnect'}
        </Button>
      </DialogActions>
    </Dialog>
  )

  if (subscription?.id && !open) {
    // Google revoked the sign-in: signing in again replaces it.
    const needsReconnect = subscription.status !== 'active'
    return (
      <Stack direction="row" spacing={1}>
        {needsReconnect && (
          <Button size="small" variant="outlined" onClick={openDialog} sx={actionSx}>
            Reconnect
          </Button>
        )}
        <Button
          size="small"
          variant="outlined"
          disabled={deleteSubscription.isPending}
          onClick={() => setDisconnectOpen(true)}
          sx={quietDisconnectSx}
        >
          Disconnect
        </Button>
        {disconnectDialog}
      </Stack>
    )
  }

  return (
    <>
      <Button
        size="small"
        variant="outlined"
        disabled={open}
        onClick={openDialog}
        sx={{
          ...actionSx,
          color: 'text.primary',
          bgcolor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.07)' : 'transparent',
          borderColor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.18)' : 'divider',
          '&:hover': {
            bgcolor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.12)' : 'action.hover',
            borderColor: 'text.secondary',
          },
        }}
      >
        Connect
      </Button>
      <Dialog
        open={open}
        onClose={closeDialog}
        maxWidth="sm"
        fullWidth
        PaperProps={{
          sx: {
            m: { xs: 1.5, sm: 4 },
            width: { xs: 'calc(100% - 24px)', sm: '100%' },
            maxWidth: { xs: '100%', sm: 480 },
            borderRadius: 2,
          },
        }}
      >
        <DialogTitle
          sx={{
            m: 0,
            px: { xs: 2, sm: 2.5 },
            py: 1.75,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 1,
          }}
        >
          <Typography variant="subtitle1" component="div" sx={{ fontWeight: 600 }}>
            {done ? 'Google account connected' : 'Connect Google account'}
          </Typography>
          <IconButton aria-label="close" size="small" onClick={closeDialog} sx={{ color: 'text.secondary', mr: -0.5 }}>
            <X size={18} />
          </IconButton>
        </DialogTitle>
        <DialogContent dividers sx={{ px: { xs: 2, sm: 2.5 }, py: 2.25, display: 'flex', flexDirection: 'column', gap: 2.5 }}>
          {!done && (
            <>
              <Typography variant="body2" color="text.secondary" sx={{ fontSize: '0.825rem', lineHeight: 1.5 }}>
                Antigravity signs in with your Google account. Google AI Pro, Ultra, and free
                personal accounts all work.
              </Typography>
              {signIn ? (
                <Stack spacing={2.75}>
                  <Stack spacing={1} alignItems="flex-start">
                    <Typography variant="body2" sx={{ fontWeight: 600, color: 'text.primary' }}>
                      1. Authorize your Google account
                    </Typography>
                    <Button
                      href={signIn.url}
                      target="_blank"
                      rel="noreferrer"
                      variant={openedGoogle ? 'outlined' : 'contained'}
                      startIcon={<ExternalLink size={15} />}
                      onClick={() => setOpenedGoogle(true)}
                      sx={{
                        ...(openedGoogle
                          ? { ...actionSx, height: 36, minHeight: 36, px: 2, py: 0, borderColor: 'divider', color: 'text.primary' }
                          : primaryCtaSx),
                        width: { xs: '100%', sm: 'auto' },
                      }}
                    >
                      Sign in with Google
                    </Button>
                  </Stack>

                  <Stack spacing={1.25}>
                    <Typography variant="body2" sx={{ fontWeight: 600, color: 'text.primary' }}>
                      2. Paste authorization code
                    </Typography>
                    <Typography variant="caption" color="text.secondary" sx={{ lineHeight: 1.45 }}>
                      After approving access, copy the authorization code Google shows you — or
                      paste the full callback page URL.
                    </Typography>
                    <TextField
                      fullWidth
                      size="small"
                      placeholder="Paste code or full callback URL"
                      InputProps={{
                        sx: {
                          bgcolor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.03)' : 'transparent',
                          '& .MuiOutlinedInput-notchedOutline': {
                            borderColor: (theme) => theme.palette.mode === 'dark' ? 'rgba(255,255,255,0.14)' : 'rgba(0,0,0,0.2)',
                          },
                          '&.Mui-focused .MuiOutlinedInput-notchedOutline': {
                            borderColor: '#3b82f6',
                            borderWidth: '1px',
                          },
                        },
                      }}
                      inputProps={{
                        'aria-label': 'Authorization code',
                        style: { fontFamily: APP_MONO_FONT_FAMILY, fontSize: '0.84rem' },
                      }}
                      value={code}
                      autoComplete="off"
                      disabled={completeLogin.isPending}
                      onChange={(event) => setCode(event.target.value)}
                      onKeyDown={(event) => {
                        if (event.key === 'Enter') submit()
                      }}
                    />
                  </Stack>
                </Stack>
              ) : !error && (
                <Stack direction="row" alignItems="center" spacing={1} sx={{ minHeight: 48 }}>
                  <CircularProgress size={16} />
                  <Typography variant="body2" color="text.secondary">Preparing Google sign-in…</Typography>
                </Stack>
              )}
              {error && <Alert severity="error">{error}</Alert>}
            </>
          )}

          {done && (
            <Stack spacing={1.5} alignItems="center" sx={{ py: 2, textAlign: 'center' }}>
              <Box sx={{ color: 'success.main', display: 'flex' }}>
                <CircleCheck size={40} />
              </Box>
              <Box>
                <Typography variant="h6">Antigravity connected</Typography>
                <Typography variant="body2" color="text.secondary" sx={{ mt: 0.5 }}>
                  Google sign-in completed and the Antigravity runtime is ready to use.
                </Typography>
              </Box>
            </Stack>
          )}
        </DialogContent>
        <DialogActions sx={{ px: { xs: 2, sm: 2.5 }, py: 1.75, gap: 1 }}>
          {!done && error && (
            <Button onClick={begin} disabled={startLogin.isPending} sx={{ ...actionSx, mr: 'auto' }}>
              Start over
            </Button>
          )}
          <Button
            variant="outlined"
            color="inherit"
            onClick={closeDialog}
            sx={{
              ...actionSx,
              height: 36,
              minHeight: 36,
              px: 2,
              py: 0,
              borderColor: 'divider',
              color: 'text.secondary',
            }}
          >
            {done ? 'Done' : 'Cancel'}
          </Button>
          {!done && signIn && (
            <Button
              variant="contained"
              disabled={!code.trim() || completeLogin.isPending}
              onClick={submit}
              sx={primaryCtaSx}
            >
              {completeLogin.isPending ? 'Connecting…' : 'Submit code'}
            </Button>
          )}
        </DialogActions>
      </Dialog>
    </>
  )
}
