import { useSyncExternalStore } from 'react'
import { getApiClientSingleton } from '../hooks/useApi'
import type { BotDetailDTO } from '../services/helixOrgService'
import type { IKeycloakUser } from '../types'

// A cold load of an Org Bot chat link used to read the viewer in two serial
// requests and the bot only after the resolver chunk had loaded. These reads
// start from the main bundle instead, in one parallel wave: the viewer
// (/auth/user) and the requested bot with its session
// (/orgs/{org}/bots/{id}). Both are ordinary authorized API reads sent with
// the same credentials, so the bot response belongs to the viewer the
// identity read returns. Each promise is handed out once; later reads go
// through the normal code paths.
//
// Until the chat is ready, account status (with the org list and its
// rosters) and sidebar reads wait, so they do not compete with the chat's
// own requests for the browser's per-host connections.

const ORG_BOT_CHAT_PATH = /^\/orgs\/([^/]+)\/chat\/bots\/([^/]+)\/?$/

let identityRead: Promise<IKeycloakUser> | undefined
let botRead: { orgID: string, botID: string, promise: Promise<BotDetailDTO> } | undefined
let chatReady = true
const readyListeners = new Set<() => void>()

export function parseOrgBotChatPath(pathname: string): { orgID: string, botID: string } | undefined {
  const match = ORG_BOT_CHAT_PATH.exec(pathname)
  if (!match) return undefined
  try {
    return { orgID: decodeURIComponent(match[1]), botID: decodeURIComponent(match[2]) }
  } catch {
    return undefined
  }
}

const settled = <T,>(promise: Promise<T>): Promise<T> => {
  // The consumer sees the rejection when it takes the promise; until then it
  // must not surface as an unhandled rejection.
  promise.catch(() => undefined)
  return promise
}

export function startOrgBotChatStartupReads(pathname: string): boolean {
  const target = parseOrgBotChatPath(pathname)
  if (!target) return false
  const client = getApiClientSingleton()
  identityRead = settled(client.v1AuthUserList().then((res) => res.data as IKeycloakUser))
  botRead = {
    ...target,
    promise: settled(client.v1OrgsBotsDetail2(target.botID, target.orgID).then((res) => res.data as BotDetailDTO)),
  }
  chatReady = false
  return true
}

export function takeStartupIdentityRead(): Promise<IKeycloakUser> | undefined {
  const read = identityRead
  identityRead = undefined
  return read
}

export function takeStartupBotRead(orgID: string, botID: string): Promise<BotDetailDTO> | undefined {
  if (!botRead || botRead.orgID !== orgID || botRead.botID !== botID) return undefined
  const read = botRead.promise
  botRead = undefined
  return read
}

// Called once the chat has started its own reads (or has an error or intro
// state to show). Releases everything held back by the startup.
export function markOrgBotChatReady() {
  if (chatReady) return
  chatReady = true
  readyListeners.forEach((listener) => listener())
}

export function isOrgBotChatReady(): boolean {
  return chatReady
}

export function whenOrgBotChatReady(): Promise<void> {
  if (chatReady) return Promise.resolve()
  return new Promise((resolve) => {
    const listener = () => {
      readyListeners.delete(listener)
      resolve()
    }
    readyListeners.add(listener)
  })
}

const subscribe = (listener: () => void) => {
  readyListeners.add(listener)
  return () => { readyListeners.delete(listener) }
}

export function useOrgBotChatReady(): boolean {
  return useSyncExternalStore(subscribe, isOrgBotChatReady)
}

// Drops reads nobody took, e.g. after the viewer changed, and releases
// anything still waiting for the chat.
export function discardStartupReads() {
  identityRead = undefined
  botRead = undefined
  markOrgBotChatReady()
}
