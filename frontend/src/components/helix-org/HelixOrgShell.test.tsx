import { act, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

import HelixOrgShell from './HelixOrgShell'

const mocks = vi.hoisted(() => {
  let resolveChatPanel: ((module: { default: () => ReactNode }) => void) | undefined
  const chatPanelModule = new Promise<{ default: () => ReactNode }>((resolve) => {
    resolveChatPanel = resolve
  })

  return {
    isBigScreen: true,
    chatPanelLoadStarted: vi.fn(),
    chatPanelModule,
    resolveChatPanel: () => resolveChatPanel?.({ default: () => <div>Organization chat</div> }),
  }
})

vi.mock('./HelixOrgChatPanel', async () => {
  mocks.chatPanelLoadStarted()
  return mocks.chatPanelModule
})
vi.mock('../system/Page', () => ({
  default: ({ children, topbarContent }: { children: ReactNode; topbarContent: ReactNode }) => (
    <div>{topbarContent}{children}</div>
  ),
}))
vi.mock('./HelixOrgTopNav', () => ({ default: () => <nav>Organization navigation</nav> }))
vi.mock('../../hooks/useAccount', () => ({
  default: () => ({ organizationTools: { organization: { id: 'org-one' } } }),
}))
vi.mock('../../hooks/useIsBigScreen', () => ({ default: () => mocks.isBigScreen }))
vi.mock('../../hooks/useLightTheme', () => ({ default: () => ({ isLight: true }) }))
vi.mock('../../hooks/useRouter', () => ({ default: () => ({ params: { org_id: 'org-one' } }) }))
vi.mock('../../lib/panelLayoutStorage', () => ({
  loadPanelLayout: () => null,
  savePanelLayout: vi.fn(),
}))
vi.mock('react-resizable-panels', () => ({
  Group: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  Panel: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  Separator: () => <div />,
}))

describe('HelixOrgShell chat loading', () => {
  it('loads chat only for a visible desktop rail without replacing page content', async () => {
    const view = render(
      <HelixOrgShell showChat={false}>
        <div>Page content</div>
      </HelixOrgShell>,
    )

    expect(screen.getByText('Page content')).toBeInTheDocument()
    expect(mocks.chatPanelLoadStarted).not.toHaveBeenCalled()

    mocks.isBigScreen = false
    view.rerender(
      <HelixOrgShell showChat>
        <div>Page content</div>
      </HelixOrgShell>,
    )

    expect(screen.getByText('Page content')).toBeInTheDocument()
    expect(mocks.chatPanelLoadStarted).not.toHaveBeenCalled()

    mocks.isBigScreen = true
    view.rerender(
      <HelixOrgShell showChat>
        <div>Page content</div>
      </HelixOrgShell>,
    )

    await waitFor(() => expect(mocks.chatPanelLoadStarted).toHaveBeenCalledOnce())
    expect(screen.getByRole('status', { name: 'Loading organization chat' })).toBeInTheDocument()
    expect(screen.getByText('Page content')).toBeInTheDocument()

    await act(async () => mocks.resolveChatPanel())

    expect(await screen.findByText('Organization chat')).toBeInTheDocument()
    expect(screen.getByText('Page content')).toBeInTheDocument()
  })
})
