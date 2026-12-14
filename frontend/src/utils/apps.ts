import {
  IApp,
  IAssistantConfig,
  AGENT_KIND_CODING,
  AGENT_KIND_HELIX,
  AGENT_KIND_ORG,
} from '../types'

export const getAppImage = (app: IApp): string => {
  return app.config.helix?.image || ''
}

export const getAppAvatar = (app: IApp): string => {
  return app.config.helix?.avatar || ''
}

export const getAppAvatarUrl = (app: IApp): string => {
  const avatar = getAppAvatar(app)
  if (!avatar) return '/img/logo.png'
  
  // If it's already a full URL, use it directly
  if (avatar.startsWith('http://') || avatar.startsWith('https://')) {
    return avatar
  }
  
  // Otherwise, assume it's an uploaded avatar and use the API endpoint
  return `/api/v1/agents/${app.id}/avatar`
}

export const getAppName = (app: IApp): string => {
  return app.config.helix?.name || ''
}

export const getAppDescription = (app: IApp): string => {
  return app.config.helix?.description || ''
}

export const hasMultipleAssistants = (app: IApp): boolean => {
  const val = app.config.helix?.assistants && app.config.helix?.assistants.length > 1
  return val ? val : false
}

// if we have only 1 assistant and it has no metadata then we don't show the assistant picker
export const shouldShowAssistants = (app: IApp): boolean => {
  if(hasMultipleAssistants(app)) {
    return true
  }
  const assistant = getAssistant(app, '0')
  return assistant?.name || assistant?.description || assistant?.avatar || assistant?.image ? true : false
}

// if we have a single assistant but it has no avatar then we return the top level app avatar instead
export const getAssistantAvatar = (app: IApp, assistantID: string): string => {
  if(hasMultipleAssistants(app)) {
    const assistant = getAssistant(app, assistantID)
    return assistant?.avatar || ''
  }
  const assistant = getAssistant(app, '0')
  return assistant?.avatar || app.config.helix?.avatar || ''
}

// if we have a single assistant but it has no name then we return the top level app avatar instead
export const getAssistantName = (app: IApp, assistantID: string): string => {
  if(hasMultipleAssistants(app)) {
    const assistant = getAssistant(app, assistantID)
    return assistant?.name || ''
  }
  const assistant = getAssistant(app, '0')
  return assistant?.name || app.config.helix?.name || ''
}

// if we have a single assistant but it has no description then we return the top level app description instead
export const getAssistantDescription = (app: IApp, assistantID: string): string => {
  if(hasMultipleAssistants(app)) {
    const assistant = getAssistant(app, assistantID)
    return assistant?.description || ''
  }
  const assistant = getAssistant(app, '0')
  return assistant?.description || app.config.helix?.description || ''
}


type AgentKindSource = Partial<Pick<IApp, 'agent_kind'>>;

export const isHelixAgent = (app: AgentKindSource | null | undefined): boolean => {
  return app?.agent_kind === AGENT_KIND_HELIX
}

export const isCodingAgent = (app: AgentKindSource | null | undefined): boolean => {
  return app?.agent_kind === AGENT_KIND_CODING
}

export const isOrgAgent = (app: AgentKindSource | null | undefined): boolean => {
  return app?.agent_kind === AGENT_KIND_ORG
}

export const usesFocusedAgentDetails = (app: AgentKindSource | null | undefined): boolean => {
  return isCodingAgent(app) || isOrgAgent(app)
}

/**
 * The agents a project workflow can run on. Org-chart agents are excluded even
 * though their runtime is also zed_external — the server rejects them for
 * project/spec-task configuration, so offering them would only produce a 400.
 * Use this everywhere a coding agent is picked so the surfaces cannot drift.
 */
export const selectCodingAgents = (apps: IApp[] | null | undefined): IApp[] => {
  if (!apps) return []
  return apps.filter(isCodingAgent)
}

export const isChatSelectableAgent = (app: IApp): boolean => {
  return isHelixAgent(app)
}

export const getAssistant = (app: IApp, assistantID: string): IAssistantConfig | undefined => {
  if(!app || !app.config) return
  const byID = app.config.helix?.assistants?.find((assistant) => assistant.id === assistantID)
  if(byID) {
    return byID
  }
  const assistantIndex = parseInt(assistantID)
  if(!isNaN(assistantIndex) && app.config.helix?.assistants) {
    const byIndex = app.config.helix?.assistants?.[assistantIndex]
    if(byIndex) {
      return byIndex
    }
  }
}
