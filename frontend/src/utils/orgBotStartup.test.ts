import { beforeEach, describe, expect, it, vi } from 'vitest'

const mocks = vi.hoisted(() => ({
  user: vi.fn(),
  bot: vi.fn(),
}))

vi.mock('../hooks/useApi', () => ({
  getApiClientSingleton: () => ({
    v1AuthUserList: mocks.user,
    v1OrgsBotsDetail2: mocks.bot,
  }),
}))

import {
  discardStartupReads,
  parseOrgBotChatPath,
  startOrgBotChatStartupReads,
  takeStartupBotRead,
  takeStartupIdentityRead,
} from './orgBotStartup'

describe('org bot chat startup reads', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    discardStartupReads()
  })

  it('matches only the org bot chat route', () => {
    expect(parseOrgBotChatPath('/orgs/helix/chat/bots/chief-of-staff')).toEqual({ orgID: 'helix', botID: 'chief-of-staff' })
    expect(parseOrgBotChatPath('/orgs/helix/chat/bots/chief-of-staff/')).toEqual({ orgID: 'helix', botID: 'chief-of-staff' })
    expect(parseOrgBotChatPath('/orgs/helix/bots/chief-of-staff')).toBeUndefined()
    expect(parseOrgBotChatPath('/orgs/helix')).toBeUndefined()
    expect(parseOrgBotChatPath('/embed/orgs/helix/chat/bots/x')).toBeUndefined()
  })

  it('does nothing on other routes', () => {
    const preload = vi.fn()
    expect(startOrgBotChatStartupReads('/orgs/helix', preload)).toBe(false)
    expect(mocks.user).not.toHaveBeenCalled()
    expect(mocks.bot).not.toHaveBeenCalled()
    expect(preload).not.toHaveBeenCalled()
  })

  it('starts identity and bot reads together, without waiting for either', async () => {
    mocks.user.mockReturnValue(new Promise(() => undefined))
    mocks.bot.mockResolvedValue({ data: { bot: { id: 'chief-of-staff', session_id: 'ses-1' } } })
    const preload = vi.fn()

    expect(startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff', preload)).toBe(true)

    expect(mocks.user).toHaveBeenCalledOnce()
    expect(mocks.bot).toHaveBeenCalledWith('chief-of-staff', 'helix')
    expect(preload).toHaveBeenCalledOnce()
    await expect(takeStartupBotRead('helix', 'chief-of-staff')).resolves.toEqual({
      bot: { id: 'chief-of-staff', session_id: 'ses-1' },
    })
  })

  it('hands each read out once and only for the requested bot', async () => {
    mocks.user.mockResolvedValue({ data: { id: 'user-1' } })
    mocks.bot.mockResolvedValue({ data: { bot: { id: 'chief-of-staff' } } })
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff', () => undefined)

    expect(takeStartupBotRead('other-org', 'chief-of-staff')).toBeUndefined()
    expect(takeStartupBotRead('helix', 'other-bot')).toBeUndefined()
    expect(takeStartupBotRead('helix', 'chief-of-staff')).toBeDefined()
    expect(takeStartupBotRead('helix', 'chief-of-staff')).toBeUndefined()

    await expect(takeStartupIdentityRead()).resolves.toEqual({ id: 'user-1' })
    expect(takeStartupIdentityRead()).toBeUndefined()
  })

  it('surfaces a failed read to the consumer so it can offer a retry', async () => {
    mocks.user.mockRejectedValue({ response: { status: 503 } })
    mocks.bot.mockRejectedValue({ response: { status: 503 } })
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff', () => undefined)

    await expect(takeStartupIdentityRead()).rejects.toEqual({ response: { status: 503 } })
    await expect(takeStartupBotRead('helix', 'chief-of-staff')).rejects.toEqual({ response: { status: 503 } })
  })

  it('drops untaken reads when discarded', () => {
    mocks.user.mockResolvedValue({ data: { id: 'user-1' } })
    mocks.bot.mockResolvedValue({ data: {} })
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff', () => undefined)

    discardStartupReads()

    expect(takeStartupIdentityRead()).toBeUndefined()
    expect(takeStartupBotRead('helix', 'chief-of-staff')).toBeUndefined()
  })
})
