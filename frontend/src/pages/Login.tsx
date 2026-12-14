import React, { useState, useRef, useCallback, useEffect } from 'react'
import Box from '@mui/material/Box'
import Typography from '@mui/material/Typography'
import TextField from '@mui/material/TextField'
import Button from '@mui/material/Button'
import Alert from '@mui/material/Alert'
import Fade from '@mui/material/Fade'
import CircularProgress from '@mui/material/CircularProgress'
import type { SxProps, Theme } from '@mui/material';

import { useTheme } from '@mui/material/styles'

import useAccount from '../hooks/useAccount'
import useApi from '../hooks/useApi'
import useSnackbar from '../hooks/useSnackbar'
import useRouter from '../hooks/useRouter'
import { useGetConfig } from '../services/userService'
import { TypesAuthProvider, TypesLoginRequest, TypesPublicInvitationInfo, TypesRegisterRequest } from '../api/api'

const LOGIN_REDIRECT_KEY = 'login_redirect_url'
const ACCENT = '#00E5FF'

const EMAIL_REGEX = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

function getTextFieldSx(isLight: boolean): SxProps<Theme> {
  return {
    '& .MuiOutlinedInput-root': {
      '& fieldset': { borderColor: isLight ? 'rgba(0,0,0,0.2)' : 'rgba(255,255,255,0.15)' },
      '&:hover fieldset': { borderColor: ACCENT },
      '&.Mui-focused fieldset': { borderColor: ACCENT },
      backgroundColor: isLight ? 'rgba(0,0,0,0.03)' : 'rgba(255,255,255,0.04)',
      borderRadius: '10px',
    },
    '& .MuiInputLabel-root': { color: isLight ? 'rgba(0,0,0,0.5)' : 'rgba(255,255,255,0.4)' },
    '& .MuiInputLabel-root.Mui-focused': { color: ACCENT },
    '& .MuiOutlinedInput-input': { color: isLight ? '#1A202C' : '#F1F1F1' },
  }
}

function extractErrorMessage(err: unknown, fallback: string): string {
  const e = err as { response?: { data?: unknown }; message?: string }
  if (e?.response?.data) {
    const data = e.response.data
    if (typeof data === 'string') return data
    if (typeof data === 'object' && data !== null) {
      const obj = data as Record<string, unknown>
      if (typeof obj.message === 'string') return obj.message
      if (typeof obj.error === 'string') return obj.error
      return JSON.stringify(data)
    }
  }
  if (e?.message) return e.message
  return fallback
}

// Resolve a post-login redirect to a same-origin path only. Values come
// from localStorage and must never drive navigation to an external URL.
function safePostLoginPath(raw: string | null): string {
  if (!raw) return '/'
  if (raw === '/notfound' || raw === '/login' || raw === '/') return '/'
  try {
    // Parse relative to current origin — absolute/foreign hosts fail the origin check.
    const url = new URL(raw, window.location.origin)
    if (url.origin !== window.location.origin) return '/'
    // Rebuild from pathname/search/hash only (drop any userinfo/host).
    const path = `${url.pathname}${url.search}${url.hash}`
    if (!path.startsWith('/') || path.startsWith('//')) return '/'
    // Reject javascript:/data: etc. that URL may still surface as path in edge cases.
    if (path.toLowerCase().includes('javascript:') || path.toLowerCase().includes('data:')) return '/'
    return path
  } catch {
    return '/'
  }
}

function performPostLoginRedirect() {
  const redirectUrl = localStorage.getItem(LOGIN_REDIRECT_KEY)
  localStorage.removeItem(LOGIN_REDIRECT_KEY)
  const path = safePostLoginPath(redirectUrl)
  // Do NOT pass a storage-derived string into location.assign/href — CodeQL
  // models that as js/xss-through-dom (DOM text reinterpreted as HTML).
  // Instead: update the history entry to the validated same-origin path,
  // then reload so the app boots on that URL without an HTML/location sink.
  if (path !== `${window.location.pathname}${window.location.search}${window.location.hash}`) {
    window.history.replaceState(null, '', path)
  }
  window.location.reload()
}

export default function Login() {
  const account = useAccount()
  const api = useApi()
  const snackbar = useSnackbar()
  const router = useRouter()
  const theme = useTheme()
  const isLight = theme.palette.mode === 'light'
  const BG = isLight ? '#f5f5f5' : '#0d0d1a'
  const subtleText = isLight ? 'rgba(0,0,0,0.5)' : 'rgba(255,255,255,0.45)'
  const mutedText = isLight ? 'rgba(0,0,0,0.4)' : 'rgba(255,255,255,0.35)'
  const cardBg = isLight ? 'rgba(255,255,255,0.85)' : 'rgba(255,255,255,0.03)'
  const cardBorder = isLight ? 'rgba(0,0,0,0.1)' : 'rgba(255,255,255,0.08)'
  const textFieldSx = getTextFieldSx(isLight)
  const { data: config, isLoading: isLoadingConfig } = useGetConfig()

  const [mode, setMode] = useState<'login' | 'register'>('login')
  const [email, setEmail] = useState('')
  const [fullName, setFullName] = useState('')
  const [password, setPassword] = useState('')
  const [passwordConfirm, setPasswordConfirm] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  // When the user arrives via an org invitation link the page switches to
  // register mode, pre-fills (and locks) the email so they register the
  // exact address the invitation was sent to, and shows "Join {orgName}"
  // framing. The invitation ID and its secret token are URL params — the
  // backend's public info endpoint resolves them to email + org name
  // without auth (the token is the secret, like a password-reset token).
  const [invitation, setInvitation] = useState<TypesPublicInvitationInfo | null>(null)
  const [invitationError, setInvitationError] = useState<string | null>(null)
  const [invitationLoading, setInvitationLoading] = useState(false)

  const formRef = useRef<HTMLFormElement>(null)
  const autoLoginStarted = useRef(false)
  const apiClient = api.getApiClient()

  const authProvider = config?.auth_provider
  const isRegular = authProvider === TypesAuthProvider.AuthProviderRegular
  const isLoggedIn = !!account.user
  const isRegistrationDisabled = mode === 'register' && config?.registration_enabled === false
  const isCloud = config?.edition === 'cloud'

  // If user is already logged in, redirect away — after accepting the
  // invitation when they followed an invite link while signed in (e.g. an
  // existing account, or one that registered without the link).
  const acceptStarted = useRef(false)
  useEffect(() => {
    if (!account.initialized) return
    if (!account.user) return
    const params = new URLSearchParams(window.location.search)
    const invitationId = params.get('invitation')
    const invitationToken = params.get('token')
    if (!invitationId || !invitationToken) {
      performPostLoginRedirect()
      return
    }
    if (acceptStarted.current) return
    acceptStarted.current = true
    apiClient.v1InvitationsAcceptCreate(invitationId, { token: invitationToken })
      .then(() => {
        snackbar.success('Invitation accepted')
        performPostLoginRedirect()
      })
      .catch((err: unknown) => {
        setInvitationError(extractErrorMessage(err, 'This invitation link is invalid, has been used, or was sent to a different email address.'))
      })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [account.initialized, account.user])

  useEffect(() => {
    const url = new URL(window.location.href)
    if (url.searchParams.get('auto') !== 'true') return
    if (!account.initialized || isLoadingConfig || isLoggedIn || !authProvider || isRegular) return
    if (autoLoginStarted.current) return
    autoLoginStarted.current = true
    url.searchParams.delete('auto')
    window.history.replaceState(window.history.state, '', `${url.pathname}${url.search}${url.hash}`)
    account.onLogin()
  }, [account.initialized, authProvider, isLoadingConfig, isLoggedIn, isRegular])

  // Pick up ?invitation=oin_… from the URL: switch to register mode,
  // prefill+lock email, and surface the org name. Soft-fails if the
  // invitation is missing/revoked — user can still register manually.
  useEffect(() => {
    const params = new URLSearchParams(window.location.search)
    const invitationId = params.get('invitation')
    const invitationToken = params.get('token')
    if (!invitationId || !invitationToken) return
    if (account.user) return // accepted by the signed-in effect above

    setMode('register')
    setInvitationLoading(true)
    apiClient.v1InvitationsInfoDetail(invitationId, { token: invitationToken })
      .then((resp) => {
        const info = resp.data
        if (info?.email) {
          setEmail(info.email)
        }
        setInvitation(info)
        setInvitationError(null)
      })
      .catch((err: unknown) => {
        console.error('Failed to load invitation info:', err)
        setInvitationError(extractErrorMessage(err, 'This invitation link is invalid or has expired.'))
      })
      .finally(() => setInvitationLoading(false))
    // We deliberately read the URL once on mount; intentionally omit
    // dependencies so we don't re-fetch on every render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  const handleLogin = useCallback(async () => {
    if (loading) return

    const form = formRef.current
    const emailValue = (form?.querySelector('input[name="username"]') as HTMLInputElement)?.value || email
    const passwordValue = (form?.querySelector('input[name="password"]') as HTMLInputElement)?.value || password

    if (!emailValue || !passwordValue) {
      setError('Please fill in all fields')
      return
    }
    if (!EMAIL_REGEX.test(emailValue)) {
      setError('Please enter a valid email address')
      return
    }

    setLoading(true)
    setError(null)

    try {
      const loginRequest: TypesLoginRequest = { email: emailValue, password: passwordValue }
      await apiClient.v1AuthLoginCreate(loginRequest)
      snackbar.success('Login successful')
      performPostLoginRedirect()
    } catch (err: unknown) {
      setError(extractErrorMessage(err, 'Login failed'))
    } finally {
      setLoading(false)
    }
  }, [loading, email, password])

  const handleRegister = useCallback(async () => {
    if (loading) return

    const form = formRef.current
    const emailValue = (form?.querySelector('input[name="username"]') as HTMLInputElement)?.value || email
    const fullNameValue = (form?.querySelector('input[name="name"]') as HTMLInputElement)?.value || fullName
    const passwordValue = (form?.querySelector('input[name="password"]') as HTMLInputElement)?.value || password
    const passwordConfirmValue = (form?.querySelector('input[name="password-confirm"]') as HTMLInputElement)?.value || passwordConfirm

    if (!emailValue || !fullNameValue || !passwordValue || !passwordConfirmValue) {
      setError('Please fill in all fields')
      return
    }
    if (!EMAIL_REGEX.test(emailValue)) {
      setError('Please enter a valid email address')
      return
    }
    if (passwordValue !== passwordConfirmValue) {
      setError('Passwords do not match')
      return
    }
    if (passwordValue.length < 8) {
      setError('Password must be at least 8 characters long')
      return
    }

    setLoading(true)
    setError(null)

    try {
      // The invitation ID and secret token from the invite link are what
      // let the backend add the new account to the inviting organization.
      const linkParams = new URLSearchParams(window.location.search)
      const registerRequest: TypesRegisterRequest = {
        email: emailValue,
        full_name: fullNameValue,
        password: passwordValue,
        password_confirm: passwordConfirmValue,
        invitation_id: linkParams.get('invitation') || undefined,
        invitation_token: linkParams.get('token') || undefined,
      }
      await apiClient.v1AuthRegisterCreate(registerRequest)
      snackbar.success('Registration successful')
      performPostLoginRedirect()
    } catch (err: unknown) {
      setError(extractErrorMessage(err, 'Registration failed'))
    } finally {
      setLoading(false)
    }
  }, [loading, email, fullName, password, passwordConfirm])

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault()
    if (mode === 'login') {
      handleLogin()
    } else {
      handleRegister()
    }
  }

  const handleOAuthLogin = useCallback(() => {
    account.onLogin()
  }, [])

  // Show loading while checking auth state
  if (!account.initialized || isLoadingConfig) {
    return (
      <Box sx={{ position: 'fixed', inset: 0, bgcolor: BG, display: 'flex', justifyContent: 'center', alignItems: 'center' }}>
        <CircularProgress sx={{ color: ACCENT }} />
      </Box>
    )
  }

  // User is logged in, redirect is happening
  if (account.user) {
    return (
      <Box sx={{ position: 'fixed', inset: 0, bgcolor: BG, display: 'flex', justifyContent: 'center', alignItems: 'center' }}>
        <CircularProgress sx={{ color: ACCENT }} />
      </Box>
    )
  }

  return (
    <Box
      sx={{
        position: 'fixed',
        inset: 0,
        bgcolor: BG,
        zIndex: 1300,
        display: 'flex',
        justifyContent: 'center',
        alignItems: 'center',
        overflowY: 'auto',
      }}
    >
      <Fade in timeout={600}>
        <Box
          sx={{
            width: '100%',
            maxWidth: 420,
            px: { xs: 3, md: 0 },
          }}
        >
          {/* Logo */}
          <Box sx={{ textAlign: 'center', mb: 4 }}>
            <Box
              component="img"
              src="/img/login-logo.png"
              alt="Helix"
              sx={{
                height: 48,
                mb: 2,
                filter: isLight ? 'none' : `drop-shadow(0 0 20px ${ACCENT}30)`,
              }}
            />
            <Typography
              sx={{
                color: subtleText,
                fontSize: '0.95rem',
                letterSpacing: '0.02em',
              }}
            >
              {invitation
                ? `Create your account to join ${invitation.organization_display_name || invitation.organization_name || 'the organization'}`
                : 'Sign in to continue'}
            </Typography>
          </Box>

          {/* Card */}
          <Box
            sx={{
              bgcolor: cardBg,
              border: `1px solid ${cardBorder}`,
              borderRadius: '16px',
              p: { xs: 3, md: 4 },
            }}
          >
            {isRegular ? (
              <form ref={formRef} onSubmit={handleSubmit} action="#" method="post">
                {isRegistrationDisabled && (
                  <Alert severity="info" sx={{ mb: 2 }}>
                    New account registrations are disabled. Please contact your server administrator.
                  </Alert>
                )}

                {invitationLoading && (
                  <Alert severity="info" sx={{ mb: 2 }} icon={<CircularProgress size={16} sx={{ color: ACCENT }} />}>
                    Loading invitation…
                  </Alert>
                )}
                {invitationError && (
                  <Alert severity="warning" sx={{ mb: 2 }}>
                    {invitationError}
                  </Alert>
                )}
                {invitation && !invitationError && (
                  <Alert severity="success" sx={{ mb: 2 }}>
                    You've been invited to join{' '}
                    <strong>{invitation.organization_display_name || invitation.organization_name}</strong>.
                    Finish creating your account to accept.
                  </Alert>
                )}

                <TextField
                  autoFocus={!invitation}
                  margin="dense"
                  label="Email"
                  type="text"
                  fullWidth
                  variant="outlined"
                  value={email}
                  onChange={(e) => setEmail(e.target.value)}
                  disabled={isRegistrationDisabled || !!invitation}
                  helperText={invitation ? 'Email is locked to the address the invitation was sent to.' : undefined}
                  inputProps={{
                    id: 'login-email',
                    name: 'username',
                    autoComplete: 'username',
                    inputMode: 'email',
                    'data-1p-ignore': 'false',
                  }}
                  sx={{ mb: 2, ...textFieldSx }}
                />

                {mode === 'register' && (
                  <TextField
                    autoFocus={!!invitation}
                    margin="dense"
                    name="name"
                    label="Full Name"
                    type="text"
                    autoComplete="name"
                    fullWidth
                    variant="outlined"
                    value={fullName}
                    onChange={(e) => setFullName(e.target.value)}
                    disabled={isRegistrationDisabled}
                    sx={{ mb: 2, ...textFieldSx }}
                  />
                )}

                <TextField
                  margin="dense"
                  label="Password"
                  type="password"
                  fullWidth
                  variant="outlined"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  disabled={isRegistrationDisabled}
                  inputProps={{
                    id: 'login-password',
                    name: 'password',
                    autoComplete: mode === 'login' ? 'current-password' : 'new-password',
                    'data-1p-ignore': 'false',
                  }}
                  sx={{ mb: mode === 'register' ? 2 : 0, ...textFieldSx }}
                />

                {mode === 'login' && (
                  <Box sx={{ width: '100%', textAlign: 'right', mt: 0.5, mb: 1 }}>
                    <Button
                      variant="text"
                      size="small"
                      onClick={() => router.navigate('password-reset')}
                      sx={{
                        color: mutedText,
                        textTransform: 'none',
                        fontSize: '0.82rem',
                        minWidth: 'auto',
                        p: 0,
                        '&:hover': {
                          backgroundColor: 'transparent',
                          color: ACCENT,
                        },
                      }}
                    >
                      Forgot password?
                    </Button>
                  </Box>
                )}

                {mode === 'register' && (
                  <TextField
                    margin="dense"
                    name="password-confirm"
                    label="Confirm Password"
                    type="password"
                    autoComplete="new-password"
                    fullWidth
                    variant="outlined"
                    value={passwordConfirm}
                    onChange={(e) => setPasswordConfirm(e.target.value)}
                    disabled={isRegistrationDisabled}
                    sx={{ mb: 1, ...textFieldSx }}
                  />
                )}

                {error && (
                  <Alert severity="error" sx={{ mt: 2, mb: 1, borderRadius: '10px' }}>
                    {error}
                  </Alert>
                )}

                <Button
                  type="submit"
                  variant="contained"
                  disabled={loading || isRegistrationDisabled}
                  fullWidth
                  sx={{
                    mt: 2,
                    py: 1.4,
                    bgcolor: ACCENT,
                    color: '#000',
                    fontWeight: 600,
                    fontSize: '0.95rem',
                    textTransform: 'none',
                    borderRadius: '10px',
                    '&:hover': { bgcolor: '#00B8CC' },
                    '&.Mui-disabled': {
                      bgcolor: 'rgba(0,229,255,0.3)',
                      color: 'rgba(0,0,0,0.5)',
                    },
                  }}
                >
                  {loading ? 'Please wait...' : mode === 'login' ? 'Sign in' : 'Create account'}
                </Button>

                <Box sx={{ textAlign: 'center', mt: 2.5 }}>
                  <Typography component="span" sx={{ color: mutedText, fontSize: '0.875rem' }}>
                    {mode === 'login' ? "Don't have an account? " : 'Already have an account? '}
                    <Button
                      variant="text"
                      size="small"
                      onClick={() => {
                        setMode(mode === 'login' ? 'register' : 'login')
                        setError(null)
                        setFullName('')
                        setPassword('')
                        setPasswordConfirm('')
                      }}
                      sx={{
                        color: ACCENT,
                        textTransform: 'none',
                        fontSize: '0.875rem',
                        minWidth: 'auto',
                        p: '0 4px',
                        mb: '2px',
                        '&:hover': {
                          backgroundColor: 'transparent',
                          textDecoration: 'underline',
                        },
                      }}
                    >
                      {mode === 'login' ? 'Register here' : 'Sign in here'}
                    </Button>
                  </Typography>
                </Box>
              </form>
            ) : (
              /* OAuth / Keycloak login */
              <Box sx={{ textAlign: 'center', py: 2 }}>
                <Typography
                  sx={{
                    color: subtleText,
                    fontSize: '0.95rem',
                    mb: 3,
                    lineHeight: 1.6,
                  }}
                >
                  {isCloud ? 'Sign in to your Helix account.' : "Use your organization's single sign-on to access Helix."}
                </Typography>

                <Button
                  variant="contained"
                  onClick={handleOAuthLogin}
                  fullWidth
                  sx={{
                    py: 1.4,
                    bgcolor: ACCENT,
                    color: '#000',
                    fontWeight: 600,
                    fontSize: '0.95rem',
                    textTransform: 'none',
                    borderRadius: '10px',
                    '&:hover': { bgcolor: '#00B8CC' },
                  }}
                >
                  {isCloud ? 'Sign in' : 'Sign in with SSO'}
                </Button>
              </Box>
            )}
          </Box>
        </Box>
      </Fade>
    </Box>
  )
}

export { LOGIN_REDIRECT_KEY }
