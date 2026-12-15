import { lazy, Suspense, useEffect, useRef, useState } from 'react'
import Box from '@mui/material/Box'
import Button from '@mui/material/Button'
import CircularProgress from '@mui/material/CircularProgress'
import Typography from '@mui/material/Typography'
import CheckRoundedIcon from '@mui/icons-material/CheckRounded'

import useRouter from '../hooks/useRouter'
import { appendPromptDraft } from '../hooks/usePromptHistory'
import { useActivateBot, useHelixOrgBot } from '../services/helixOrgService'
import { consumeOrgBotChatDraft } from '../components/helix-org/orgBotChatDraft'
import { CHIEF_OF_STAFF_BOT_ID } from '../utils/organizations'
import { useAccount } from '../contexts/account'
import { useChatSidebar } from '../contexts/chatSidebar'

// Lazy so this route's chunk stays small: the bot read must not wait for the
// whole chat page to download. App.tsx prefetches it on a cold deep link.
const Session = lazy(() => import('./Session'))

export default function OrgBotSessionResolver() {
  const router = useRouter()
  const account = useAccount()
  const orgID = router.params.org_id || ''
  const botID = router.params.bot_id || ''
  const botKey = `${orgID}:${botID}`
  const attemptedBot = useRef('')
  const [activationError, setActivationError] = useState<{ botKey: string; message: string } | null>(null)
  const [readySession, setReadySession] = useState<{ botKey: string; sessionID: string } | null>(null)
  const [introConfirmedBotKey, setIntroConfirmedBotKey] = useState('')
  const {
    data: botDetail,
    isLoading: botLoading,
    isFetching: botFetching,
    isError: botError,
    error: botQueryError,
    refetch,
  } = useHelixOrgBot(botID || undefined, {
    enabled: !!orgID && !!botID,
    refetchInterval: readySession?.botKey === botKey ? 10000 : 2000,
  })
  const bot = botDetail?.bot
  const agentName = bot?.name || botID
  const sessionID = bot?.session_id || ''
  const botNotFound = (botQueryError as { response?: { status?: number } } | null)?.response?.status === 404
  const activateBot = useActivateBot(orgID)
  const { markOrgBotChatReady } = useChatSidebar()
  const botReadSettled = !botLoading

  useEffect(() => {
    if (botReadSettled) markOrgBotChatReady(botKey)
  }, [botReadSettled, botKey]) // eslint-disable-line react-hooks/exhaustive-deps
  const currentStage = sessionID ? 2 : bot ? 1 : 0
  const stages = [
    ['Finding your agent', 'Checking your organization'],
    ['Starting a secure workspace', `Preparing ${agentName}`],
    ['Opening your conversation', 'Taking you to the chat'],
  ]

  useEffect(() => {
    if (!orgID || !sessionID) return
    const queuedDraft = consumeOrgBotChatDraft(orgID, botID)
    if (queuedDraft) appendPromptDraft(sessionID, queuedDraft)
    attemptedBot.current = botKey
    setReadySession({ botKey, sessionID })
  }, [botID, orgID, sessionID])

  useEffect(() => {
    if (botFetching || botError || !bot?.id || bot.activation_error || sessionID || attemptedBot.current === botKey
      || bot.status === 'running' || bot.status === 'starting') return
    attemptedBot.current = botKey
    setActivationError(null)
    activateBot.mutateAsync(botID).catch((error: any) => setActivationError({
      botKey,
      message: error?.response?.data?.error ?? error?.message ?? `Could not start ${agentName}.`,
    }))
  }, [bot?.id, bot?.status, bot?.activation_error, botFetching, botError, botID, orgID, sessionID]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!botNotFound || botID !== CHIEF_OF_STAFF_BOT_ID || !orgID) return
    router.navigateReplace('org_projects', { org_id: orgID })
  }, [botNotFound, botID, orgID]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (router.params.intro !== '1' || botFetching || botError || !bot?.id || sessionID
      || bot.status === 'running' || bot.status === 'starting') return
    setIntroConfirmedBotKey(botKey)
  }, [router.params.intro, botFetching, botError, bot?.id, bot?.status, botID, orgID, sessionID])

  const retryActivation = () => {
    setActivationError(null)
    activateBot.mutateAsync(botID).catch((error: any) => setActivationError({
      botKey,
      message: error?.response?.data?.error ?? error?.message ?? `Could not start ${agentName}.`,
    }))
  }

  const activationErrorMessage = activationError?.botKey === botKey
    ? activationError.message
    : bot?.activation_error

  // Chat renders only for a resolved, admitted viewer. Account startup sends
  // everyone else to sign-in or the waitlist.
  const viewerReady = !!account.user && !account.user.waitlisted
  if (viewerReady && readySession?.botKey === botKey && readySession.sessionID === sessionID) {
    return (
      <Suspense fallback={<OpeningChat fullHeight />}>
        <Session key={sessionID} orgChatView sessionId={sessionID} />
      </Suspense>
    )
  }

  const showIntroduction = router.params.intro === '1' && introConfirmedBotKey === botKey && !sessionID
    && bot?.status !== 'running' && bot?.status !== 'starting'

  return (
    <Box
      sx={{
        minHeight: '100vh',
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        justifyContent: 'center',
        gap: 2,
      }}
    >
      {botError || (!botLoading && !botFetching && !bot) ? (
        <>
          <Typography color="error" role="alert">
            {botError && !botNotFound ? 'Could not load this agent.' : 'Could not find this agent.'}
          </Typography>
          <Button
            variant="contained"
            onClick={() => void refetch()}
            aria-label="Retry finding agent"
          >
            Retry
          </Button>
        </>
      ) : activationErrorMessage && !activateBot.isPending ? (
        <>
          <Typography color="error" role="alert">
            {activationErrorMessage}
          </Typography>
          <Button
            variant="contained"
            onClick={retryActivation}
            aria-label={`Retry starting ${agentName}`}
            disabled={activateBot.isPending}
          >
            Retry
          </Button>
        </>
      ) : !showIntroduction ? (
        <OpeningChat />
      ) : (
        <Box
          sx={{
            width: 'calc(100% - 32px)',
            maxWidth: 440,
            p: { xs: 3, sm: 4 },
            border: '1px solid',
            borderColor: 'divider',
            borderRadius: 3,
            bgcolor: 'background.paper',
          }}
        >
          <Typography variant="h5" sx={{ fontWeight: 650, letterSpacing: '-0.02em' }}>
            Meet your {agentName}
          </Typography>
          <Typography color="text.secondary" sx={{ mt: 1, lineHeight: 1.6 }}>
            Your new agent is getting ready to work with your organization.
          </Typography>

          <Box component="ol" sx={{ listStyle: 'none', p: 0, m: 0, mt: 3 }}>
            {stages.map(([label, detail], index) => {
              const complete = index < currentStage
              const active = index === currentStage
              return (
                <Box
                  component="li"
                  key={label}
                  aria-current={active ? 'step' : undefined}
                  sx={{ display: 'flex', gap: 1.5, minHeight: 58 }}
                >
                  <Box sx={{ display: 'flex', flexDirection: 'column', alignItems: 'center' }}>
                    <Box
                      sx={{
                        width: 26,
                        height: 26,
                        borderRadius: '50%',
                        display: 'grid',
                        placeItems: 'center',
                        border: '1px solid',
                        borderColor: complete || active ? 'secondary.main' : 'divider',
                        bgcolor: complete ? 'secondary.main' : 'transparent',
                        color: complete ? 'secondary.contrastText' : 'text.secondary',
                      }}
                    >
                      {complete ? (
                        <CheckRoundedIcon sx={{ fontSize: 17 }} />
                      ) : active ? (
                        <CircularProgress size={16} color="secondary" />
                      ) : (
                        <Typography variant="caption">{index + 1}</Typography>
                      )}
                    </Box>
                    {index < stages.length - 1 && (
                      <Box sx={{ width: '1px', flex: 1, bgcolor: 'divider' }} />
                    )}
                  </Box>
                  <Box sx={{ pt: 0.25 }}>
                    <Typography sx={{ fontWeight: active ? 600 : 500, color: active ? 'text.primary' : 'text.secondary' }}>
                      {label}
                    </Typography>
                    <Typography variant="caption" color="text.secondary">
                      {detail}
                    </Typography>
                  </Box>
                </Box>
              )
            })}
          </Box>
        </Box>
      )}
    </Box>
  )
}

function OpeningChat({ fullHeight = false }: { fullHeight?: boolean }) {
  return (
    <Box
      role="status"
      sx={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
        gap: 1.5,
        ...(fullHeight && { minHeight: '100vh' }),
      }}
    >
      <CircularProgress size={20} color="secondary" />
      <Typography color="text.secondary">Opening chat…</Typography>
    </Box>
  )
}
