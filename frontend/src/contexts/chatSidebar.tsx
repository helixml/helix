import React, { createContext, FC, ReactNode, useContext } from 'react'

type ChatSidebarContextValue = {
  collapsed: boolean
  collapse: () => void
  expand: () => void
  // An Org Bot chat link marks its bot key (`org:bot`) ready once the bot
  // read has settled. Until then the sidebar keeps its own reads off the
  // chat's critical path.
  readyOrgBotChat: string
  markOrgBotChatReady: (botKey: string) => void
}

const ChatSidebarContext = createContext<ChatSidebarContextValue>({
  collapsed: false,
  collapse: () => undefined,
  expand: () => undefined,
  readyOrgBotChat: '',
  markOrgBotChatReady: () => undefined,
})

export const ChatSidebarProvider: FC<ChatSidebarContextValue & { children: ReactNode }> = ({
  collapsed,
  collapse,
  expand,
  readyOrgBotChat,
  markOrgBotChatReady,
  children,
}) => (
  <ChatSidebarContext.Provider value={{ collapsed, collapse, expand, readyOrgBotChat, markOrgBotChatReady }}>
    {children}
  </ChatSidebarContext.Provider>
)

export const useChatSidebar = (): ChatSidebarContextValue => useContext(ChatSidebarContext)
