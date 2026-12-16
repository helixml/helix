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
import Stack from '@mui/material/Stack'
import TextField from '@mui/material/TextField'
import Typography from '@mui/material/Typography'
import { CircleCheck, ExternalLink } from 'lucide-react'
import { useQueryClient } from '@tanstack/react-query'
import {
  useAntigravitySubscriptions,
  useCompleteAntigravityLogin,
  useDeleteAntigravitySubscription,
  useStartAntigravityLogin,
} from '../../services/antigravitySubscriptionsService'
import { codeAgentHarnessesQueryKey } from '../../services/codeAgentHarnessesService'

interface Props {
  // Organization whose Antigravity runtime is switched on once sign-in completes.
  enableForOrgId?: string
}

const actionSx = { textTransform: 'none' } as const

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
  const [code, setCode] = useState('')
  const [error, setError] = useState('')
  const dialogOpenRef = useRef(false)
  const subscription = subscriptions.find((candidate) => candidate.owner_type === 'user')

  const begin = () => {
    setSignIn(null)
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
              onSuccess: () => setDisconnectOpen(false),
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
          color="error"
          variant="outlined"
          disabled={deleteSubscription.isPending}
          onClick={() => setDisconnectOpen(true)}
          sx={actionSx}
        >
          Disconnect
        </Button>
        {disconnectDialog}
      </Stack>
    )
  }

  return (
    <>
      <Button size="small" variant="outlined" disabled={open} onClick={openDialog} sx={actionSx}>
        Connect
      </Button>
      <Dialog open={open} onClose={closeDialog} maxWidth="sm" fullWidth>
        <DialogTitle sx={{ pb: 0.5 }}>
          {done ? 'Google Account Connected' : 'Connect Google Account'}
        </DialogTitle>
        <DialogContent sx={{ pt: 1, display: 'flex', flexDirection: 'column', gap: 2 }}>
          {!done && (
            <>
              <Typography variant="body2" color="text.secondary">
                Antigravity signs in with your Google account. Google AI Pro, Ultra and free
                personal accounts all work.
              </Typography>
              {signIn ? (
                <Stack spacing={2} alignItems="flex-start">
                  <Button
                    href={signIn.url}
                    target="_blank"
                    rel="noreferrer"
                    variant="contained"
                    color="secondary"
                    startIcon={<ExternalLink size={16} />}
                    sx={actionSx}
                  >
                    Sign in with Google
                  </Button>
                  <Typography variant="body2" color="text.secondary">
                    After you approve access, paste the authorization code Google shows you
                    (or the full address of the page you land on).
                  </Typography>
                  <TextField
                    fullWidth
                    size="small"
                    label="Authorization code"
                    value={code}
                    autoComplete="off"
                    disabled={completeLogin.isPending}
                    onChange={(event) => setCode(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.key === 'Enter') submit()
                    }}
                  />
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
        <DialogActions sx={{ px: 3, py: 2 }}>
          {!done && error && (
            <Button onClick={begin} disabled={startLogin.isPending} sx={{ ...actionSx, mr: 'auto' }}>
              Start over
            </Button>
          )}
          <Button onClick={closeDialog} sx={actionSx}>
            {done ? 'Done' : 'Cancel'}
          </Button>
          {!done && signIn && (
            <Button
              variant="contained"
              color="secondary"
              disabled={!code.trim() || completeLogin.isPending}
              onClick={submit}
              sx={actionSx}
            >
              {completeLogin.isPending ? 'Connecting…' : 'Submit code'}
            </Button>
          )}
        </DialogActions>
      </Dialog>
    </>
  )
}
