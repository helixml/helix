import { FC } from 'react'
import Stack from '@mui/material/Stack'
import Typography from '@mui/material/Typography'

import CodeAgentHarnessRow, { HarnessHealth } from '../providers/CodeAgentHarnessRow'
import ClaudeSubscriptionConnect, { useClaudeSubscriptions } from './ClaudeSubscriptionConnect'
import AntigravitySubscriptionConnect from './AntigravitySubscriptionConnect'
import CodexSubscriptionConnect from './CodexSubscriptionConnect'
import { useAntigravitySubscriptions } from '../../services/antigravitySubscriptionsService'
import { useCodexSubscriptions } from '../../services/codexSubscriptionsService'
import { formatClaudeAccountDetail, formatClaudeOrganizationRef } from './claudeSubscriptionUtils'
import { formatCodexAccountDetail, formatCodexAccountRef } from './codexSubscriptionUtils'
import SettingsPanel from './SettingsPanel'
import SubscriptionIdentity from './SubscriptionIdentity'

// Account settings shows the same expandable harness rows as the org providers
// page, so a subscription looks and reads the same wherever you meet it. The
// difference is scope: enabling a harness is an org decision, so these rows
// carry no toggle — only the credential you personally hold.
const AccountSubscriptions: FC = () => {
  const { data: claudeSubscriptions, isLoading: claudeLoading } = useClaudeSubscriptions()
  const { data: codexSubscriptions, isLoading: codexLoading } = useCodexSubscriptions()
  const { data: antigravitySubscriptions, isLoading: antigravityLoading } = useAntigravitySubscriptions()

  const claudeSub = claudeSubscriptions?.find((sub) => sub.owner_type === 'user')
  const codexSub = codexSubscriptions?.find((sub) => sub.owner_type === 'user')
  const antigravitySub = antigravitySubscriptions?.find((sub) => sub.owner_type === 'user')

  // Helix refreshes OAuth tokens in the background, so a timestamp in the past
  // is normal and self-healing. The server's status is the only signal that
  // means the credential actually needs attention.
  const claudeIsBroken = !!claudeSub && claudeSub.status !== 'active'

  // The identity Anthropic reported for the token — account email when the
  // profile fetch succeeded, else the verified Claude org, else the plan alone.
  const claudeIdentity = claudeSub ? (
    <SubscriptionIdentity
      email={claudeSub.account_email}
      fallback={claudeSub.account_display_name || formatClaudeOrganizationRef(claudeSub.claude_organization_id)}
      detail={formatClaudeAccountDetail({
        plan: claudeSub.subscription_type,
        tier: claudeSub.rate_limit_tier,
      })}
      ariaLabel="Claude account email"
      showPrefix
    />
  ) : null

  const claudeStatus = claudeLoading
    ? 'Loading…'
    : !claudeSub
      ? 'Not connected'
      : claudeIsBroken
        ? 'Needs re-authentication'
        : claudeIdentity || 'Connected'

  const claudeHealth: HarnessHealth = !claudeSub ? 'unavailable' : claudeIsBroken ? 'attention' : 'ready'

  // The ChatGPT account OpenAI's signed id_token attests, same treatment as
  // the Claude row above.
  const codexIdentity = codexSub ? (
    <SubscriptionIdentity
      email={codexSub.account_email}
      fallback={codexSub.account_display_name || formatCodexAccountRef(codexSub.account_id)}
      detail={formatCodexAccountDetail(codexSub.plan_type)}
      ariaLabel="ChatGPT account email"
      showPrefix
    />
  ) : null

  const codexStatus = codexLoading
    ? 'Loading…'
    : !codexSub
      ? 'Not connected'
      : codexIdentity || 'Connected'
  const codexHealth: HarnessHealth = codexSub ? 'ready' : 'unavailable'

  // agy keeps no account identity Helix can read, so the row shows state only.
  const antigravityIsBroken = !!antigravitySub && antigravitySub.status !== 'active'
  const antigravityStatus = antigravityLoading
    ? 'Loading…'
    : !antigravitySub
      ? 'Not connected'
      : antigravityIsBroken
        ? 'Needs re-authentication'
        : 'Connected'
  const antigravityHealth: HarnessHealth = !antigravitySub ? 'unavailable' : antigravityIsBroken ? 'attention' : 'ready'

  return (
    <SettingsPanel>
      <Typography variant="h6">Coding agent subscriptions</Typography>
      <Typography variant="body2" color="text.secondary" sx={{ mb: 1 }}>
        Connect a Claude, ChatGPT or Google subscription to authenticate coding agents in your desktop
        sessions. These are subscriptions, not API keys — add API keys under AI Providers.
      </Typography>

      <CodeAgentHarnessRow
        runtime="claude_code"
        health={claudeHealth}
        status={claudeStatus}
        enabled={!!claudeSub}
      >
        <ClaudeSubscriptionConnect variant="account" embedded />
      </CodeAgentHarnessRow>

      <CodeAgentHarnessRow
        runtime="codex_cli"
        health={codexHealth}
        status={codexStatus}
        enabled={!!codexSub}
      >
        <Stack spacing={1.5} alignItems="flex-start">
          <Typography variant="body2" color="text.secondary">
            Use your ChatGPT account with Codex CLI inside desktop agents.
          </Typography>
          <CodexSubscriptionConnect />
        </Stack>
      </CodeAgentHarnessRow>

      <CodeAgentHarnessRow
        runtime="antigravity_cli"
        health={antigravityHealth}
        status={antigravityStatus}
        enabled={!!antigravitySub}
      >
        <Stack spacing={1.5} alignItems="flex-start">
          <Typography variant="body2" color="text.secondary">
            Use your Google account with Antigravity CLI inside desktop agents.
          </Typography>
          <AntigravitySubscriptionConnect />
        </Stack>
      </CodeAgentHarnessRow>
    </SettingsPanel>
  )
}

export default AccountSubscriptions
