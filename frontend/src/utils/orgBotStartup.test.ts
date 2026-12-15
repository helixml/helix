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
  isOrgBotChatReady,
  markOrgBotChatReady,
  whenOrgBotChatReady,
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
    expect(startOrgBotChatStartupReads('/orgs/helix')).toBe(false)
    expect(mocks.user).not.toHaveBeenCalled()
    expect(mocks.bot).not.toHaveBeenCalled()
    expect(isOrgBotChatReady()).toBe(true)
  })

  it('starts identity and bot reads together, without waiting for either', async () => {
    mocks.user.mockReturnValue(new Promise(() => undefined))
    mocks.bot.mockResolvedValue({ data: { bot: { id: 'chief-of-staff', session_id: 'ses-1' } } })

    expect(startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff')).toBe(true)

    expect(mocks.user).toHaveBeenCalledOnce()
    expect(mocks.bot).toHaveBeenCalledWith('chief-of-staff', 'helix')
    await expect(takeStartupBotRead('helix', 'chief-of-staff')).resolves.toEqual({
      bot: { id: 'chief-of-staff', session_id: 'ses-1' },
    })
  })

  it('holds work back until the chat is ready', async () => {
    mocks.user.mockResolvedValue({ data: { id: 'user-1' } })
    mocks.bot.mockResolvedValue({ data: {} })
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff')
    expect(isOrgBotChatReady()).toBe(false)

    const released = vi.fn()
    void whenOrgBotChatReady().then(released)
    await Promise.resolve()
    expect(released).not.toHaveBeenCalled()

    markOrgBotChatReady()
    await vi.waitFor(() => expect(released).toHaveBeenCalledOnce())
    expect(isOrgBotChatReady()).toBe(true)
    await expect(whenOrgBotChatReady()).resolves.toBeUndefined()
  })

  it('hands each read out once and only for the requested bot', async () => {
    mocks.user.mockResolvedValue({ data: { id: 'user-1' } })
    mocks.bot.mockResolvedValue({ data: { bot: { id: 'chief-of-staff' } } })
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff')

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
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff')

    await expect(takeStartupIdentityRead()).rejects.toEqual({ response: { status: 503 } })
    await expect(takeStartupBotRead('helix', 'chief-of-staff')).rejects.toEqual({ response: { status: 503 } })
  })

  it('drops untaken reads and releases held work when discarded', () => {
    mocks.user.mockResolvedValue({ data: { id: 'user-1' } })
    mocks.bot.mockResolvedValue({ data: {} })
    startOrgBotChatStartupReads('/orgs/helix/chat/bots/chief-of-staff')

    discardStartupReads()

    expect(takeStartupIdentityRead()).toBeUndefined()
    expect(takeStartupBotRead('helix', 'chief-of-staff')).toBeUndefined()
    expect(isOrgBotChatReady()).toBe(true)
  })
})
