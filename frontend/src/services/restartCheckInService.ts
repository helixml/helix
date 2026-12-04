import type { Api } from '../api/api'

type RestartClient = Pick<
  Api<unknown>['api'],
  'v1SessionsMessagesCreate' | 'v1SessionsRestartAgentCreate'
>

type MessageClient = Pick<Api<unknown>['api'], 'v1SessionsMessagesCreate'>

export const RESTART_CHECK_IN_PROMPT = `The desktop runtime was just restarted. Review the saved conversation and task context, then reply with a concise progress summary covering:
- the original goal
- confirmed completed work
- the current or last known position
- blockers or unknowns
- the single recommended next step

Do not invent results when context is missing; say what is unknown or unavailable. Do not continue the task, open or navigate websites, send messages, modify files or data, or repeat the original sourcing or outreach. After the summary, wait for the human user to reply "Continue" in chat before taking any further action; automated recovery messages or nudges do not count.`

export type RestartCheckInResult =
  | { status: 'queued' }
  | { status: 'failed' }

export async function queueRestartCheckIn(
  client: MessageClient,
  sessionID: string,
): Promise<RestartCheckInResult> {
  try {
    await client.v1SessionsMessagesCreate(sessionID, {
      content: RESTART_CHECK_IN_PROMPT,
    })
    return { status: 'queued' }
  } catch (error) {
    console.error('Runtime restarted, but the progress summary could not be queued:', error)
    return { status: 'failed' }
  }
}

export async function restartSessionWithCheckIn(
  client: RestartClient,
  sessionID: string,
) {
  await client.v1SessionsRestartAgentCreate(sessionID)
  return queueRestartCheckIn(client, sessionID)
}
