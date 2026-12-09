import React, { useEffect, useRef, useState } from 'react'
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
  antigravitySubscriptionsQueryKey,
  useAntigravitySubscriptions,
  useCancelAntigravityLogin,
  useDeleteAntigravitySubscription,
  usePollAntigravityLogin,
  useStartAntigravityLogin,
  useSubmitAntigravityLoginCode,
} from '../../services/antigravitySubscriptionsService'
import { codeAgentHarnessesQueryKey } from '../../services/codeAgentHarnessesService'

interface Props {
  // Organization whose Antigravity runtime is switched on once sign-in completes.
  enableForOrgId?: string
}

const actionSx = { textTransform: 'none' } as const
type Step = 'signin' | 'success'

function errorMessage(err: unknown, fallback: string): string {
  const response = (err as { response?: { data?: unknown } })?.response?.data
  if (typeof response === 'string' && response.trim()) return response.trim()
  return err instanceof Error ? err.message : fallback
}

// Antigravity subscriptions are personal: the Google account that signs in
// here is only ever used for the signed-in Helix user's own desktops.
export default function AntigravitySubscriptionConnect({ enableForOrgId }: Props) {
  const queryClient = useQueryClient()
  const queryClientRef = useRef(queryClient)
  queryClientRef.current = queryClient
  const { data: subscriptions = [] } = useAntigravitySubscriptions()
  const deleteSubscription = useDeleteAntigravitySubscription()
  const startLogin = useStartAntigravityLogin()
  const cancelLogin = useCancelAntigravityLogin()
  const submitCode = useSubmitAntigravityLoginCode()
  const [open, setOpen] = useState(false)
  const [step, setStep] = useState<Step>('signin')
  const [disconnectOpen, setDisconnectOpen] = useState(false)
  const [code, setCode] = useState('')
  const [codeSubmitted, setCodeSubmitted] = useState(false)
  const [loginError, setLoginError] = useState('')
  const [loginSessionId, setLoginSessionId] = useState('')
  const loginSessionIdRef = useRef('')
  const dialogOpenRef = useRef(false)
  const { data: loginStatus } = usePollAntigravityLogin(loginSessionId)
  const subscription = subscriptions.find((candidate) => candidate.owner_type === 'user')
  const loginFound = loginStatus?.found ?? false
  const signInURL = loginStatus?.url
  const error = loginError || loginStatus?.error

  useEffect(() => {
    if (!loginFound) return
    queryClientRef.current.invalidateQueries({ queryKey: antigravitySubscriptionsQueryKey })
    if (enableForOrgId) {
      queryClientRef.current.invalidateQueries({ queryKey: codeAgentHarnessesQueryKey(enableForOrgId) })
    }
    loginSessionIdRef.current = ''
    setLoginSessionId('')
    setStep('success')
  }, [loginFound, enableForOrgId])

  const begin = () => {
    if (loginSessionIdRef.current) cancelLogin.mutate(loginSessionIdRef.current)
    loginSessionIdRef.current = ''
    setLoginSessionId('')
    setLoginError('')
    setCode('')
    setCodeSubmitted(false)
    setStep('signin')
    startLogin.mutate({ organization_id: enableForOrgId }, {
      onSuccess: (result) => {
        const sessionID = result.session_id || ''
        if (!sessionID) return
        if (!dialogOpenRef.current) {
          cancelLogin.mutate(sessionID)
          return
        }
        loginSessionIdRef.current = sessionID
        setLoginSessionId(sessionID)
      },
      onError: (err) => {
        if (!dialogOpenRef.current) return
        setLoginError(errorMessage(err, 'Failed to start Google sign-in'))
      },
    })
  }

  const openDialog = () => {
    dialogOpenRef.current = true
    setOpen(true)
    begin()
  }

  const closeDialog = () => {
    dialogOpenRef.current = false
    if (loginSessionIdRef.current) cancelLogin.mutate(loginSessionIdRef.current)
    loginSessionIdRef.current = ''
    setLoginSessionId('')
    setOpen(false)
  }

  const submit = () => {
    const trimmed = code.trim()
    if (!trimmed || !loginSessionId) return
    setLoginError('')
    submitCode.mutate({ sessionId: loginSessionId, code: trimmed }, {
      onSuccess: () => setCodeSubmitted(true),
      onError: (err) => setLoginError(errorMessage(err, 'Failed to submit the code')),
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
    return (
      <>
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
      </>
    )
  }

  const waiting = !error && (!signInURL || codeSubmitted)

  return (
    <>
      <Button size="small" variant="outlined" disabled={open} onClick={openDialog} sx={actionSx}>
        Connect
      </Button>
      <Dialog open={open} onClose={closeDialog} maxWidth="sm" fullWidth>
        <DialogTitle sx={{ pb: 0.5 }}>
          {step === 'success' ? 'Google Account Connected' : 'Connect Google Account'}
        </DialogTitle>
        <DialogContent sx={{ pt: 1, display: 'flex', flexDirection: 'column', gap: 2 }}>
          {step === 'signin' && (
            <>
              <Typography variant="body2" color="text.secondary">
                Antigravity signs in with your Google account. Google AI Pro, Ultra and free
                personal accounts all work.
              </Typography>
              {signInURL && !codeSubmitted && (
                <Stack spacing={2} alignItems="flex-start">
                  <Button
                    href={signInURL}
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
                    onChange={(event) => setCode(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.key === 'Enter') submit()
                    }}
                  />
                </Stack>
              )}
              {waiting && (
                <Stack direction="row" alignItems="center" spacing={1} sx={{ minHeight: 48 }}>
                  <CircularProgress size={16} />
                  <Typography variant="body2" color="text.secondary">
                    {codeSubmitted
                      ? 'Finishing sign-in…'
                      : 'Starting a temporary headless sandbox for Google sign-in…'}
                  </Typography>
                </Stack>
              )}
              {error && <Alert severity="error">{error}</Alert>}
            </>
          )}

          {step === 'success' && (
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
          {step === 'signin' && error && (
            <Button onClick={begin} disabled={startLogin.isPending} sx={{ ...actionSx, mr: 'auto' }}>
              Try again
            </Button>
          )}
          <Button onClick={closeDialog} sx={actionSx}>
            {step === 'success' ? 'Done' : 'Cancel'}
          </Button>
          {step === 'signin' && signInURL && !codeSubmitted && !error && (
            <Button
              variant="contained"
              color="secondary"
              disabled={!code.trim() || submitCode.isPending}
              onClick={submit}
              sx={actionSx}
            >
              {submitCode.isPending ? 'Submitting…' : 'Submit code'}
            </Button>
          )}
        </DialogActions>
      </Dialog>
    </>
  )
}
