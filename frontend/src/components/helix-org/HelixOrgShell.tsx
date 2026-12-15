// Shared chrome for every helix-org page: top-bar nav (Chart/Org Bots/Triggers/Assets/
// Settings) + optional left chat rail + right content.
//
// Breadcrumbs sit on the left of the AppBar (same pattern as SpecTasks /
// Sandbox detail): org → section → leaf. Build them with
// useHelixOrgBreadcrumbs and pass via breadcrumbs + breadcrumbTitle.

import { FC, lazy, ReactNode, Suspense } from 'react'
import Box from '@mui/material/Box'
import {
  Panel,
  Group as PanelGroup,
  Separator as PanelResizeHandle,
} from 'react-resizable-panels'

import Page from '../system/Page'
import LoadingSpinner from '../widgets/LoadingSpinner'
import HelixOrgTopNav from './HelixOrgTopNav'
import useAccount from '../../hooks/useAccount'
import useIsBigScreen from '../../hooks/useIsBigScreen'
import useLightTheme from '../../hooks/useLightTheme'
import useRouter from '../../hooks/useRouter'
import { loadPanelLayout, savePanelLayout } from '../../lib/panelLayoutStorage'
import { IPageBreadcrumb } from '../../types'

const HelixOrgChatPanel = lazy(() => import('./HelixOrgChatPanel'))

export type HelixOrgShellProps = {
  /** Leading crumbs (org + optional section). Leaf goes in breadcrumbTitle. */
  breadcrumbs?: IPageBreadcrumb[]
  /** Current page leaf (e.g. "Bots", "Settings", or a bot/topic name). */
  breadcrumbTitle?: string
  /** Optional action buttons next to the top nav (before theme toggle). */
  topbarActions?: ReactNode
  /**
   * Show the left chat rail. Only the Chart page sets this true —
   * Org Bots / Triggers / Assets / Settings / detail pages use the full width.
   */
  showChat?: boolean
  children: ReactNode
}

const HelixOrgShell: FC<HelixOrgShellProps> = ({
  breadcrumbs,
  breadcrumbTitle,
  topbarActions,
  showChat = false,
  children,
}) => {
  const account = useAccount()
  const router = useRouter()
  const isBigScreen = useIsBigScreen()
  const lightTheme = useLightTheme()
  const isLight = lightTheme.isLight
  // The route org identifier is available on the first render. Using the
  // asynchronously resolved account org id here would briefly render the
  // default layout before the saved layout could be loaded.
  const orgId = (router.params.org_id as string | undefined)
    || account.organizationTools.organization?.id
    || ''
  const orgChatPanelIds = ['helix-org-chat', 'helix-org-content'] as const
  const orgChatLayoutKey = orgId ? `helix.orgChat.layout.${orgId}` : ''
  const savedOrgChatLayout = loadPanelLayout(orgChatLayoutKey, orgChatPanelIds)

  const content = (
    <Box
      sx={{
        height: '100%',
        width: '100%',
        minHeight: 0,
        minWidth: 0,
        display: 'flex',
        flexDirection: 'column',
        overflow: 'hidden',
      }}
    >
      {children}
    </Box>
  )

  // react-resizable-panels v4: numbers = pixels, strings = percentages.
  // Use "32%" not 32, or the chat rail collapses to ~32px.
  return (
    <Page
      breadcrumbs={breadcrumbs}
      breadcrumbTitle={breadcrumbTitle}
      breadcrumbShowHome={false}
      organizationId={account.organizationTools.organization?.id}
      disableContentScroll
      // AppBar horizontal padding only (content is full-bleed). Default Page
      // px=3; without it breadcrumbs sit flush against the left sidebar.
      px={3}
      sx={{
        height: '100%',
        minHeight: 0,
        flex: 1,
        display: 'flex',
        flexDirection: 'column',
      }}
      topbarContent={(
        <Box sx={{ display: 'inline-flex', alignItems: 'center', gap: 1 }}>
          <HelixOrgTopNav />
          {topbarActions}
        </Box>
      )}
    >
      {isBigScreen && showChat ? (
        <Box
          sx={{
            flex: 1,
            minHeight: 0,
            width: '100%',
            height: '100%',
            display: 'flex',
            overflow: 'hidden',
          }}
        >
          <PanelGroup
            key={orgId || 'helix-org'}
            id="helix-org-shell"
            orientation="horizontal"
            defaultLayout={savedOrgChatLayout ?? { 'helix-org-chat': 32, 'helix-org-content': 68 }}
            onLayoutChange={(layout) => savePanelLayout(orgChatLayoutKey, layout, orgChatPanelIds)}
            style={{ height: '100%', width: '100%' }}
          >
            <Panel
              id="helix-org-chat"
              defaultSize="32%"
              minSize="20%"
              maxSize="75%"
              style={{ overflow: 'hidden', minWidth: 0, minHeight: 0 }}
            >
              <Box sx={{ height: '100%', width: '100%', minHeight: 0, minWidth: 0, overflow: 'hidden' }}>
                <Suspense
                  fallback={(
                    <Box
                      role="status"
                      aria-label="Loading organization chat"
                      sx={{ height: '100%', display: 'grid', placeItems: 'center' }}
                    >
                      <LoadingSpinner />
                    </Box>
                  )}
                >
                  <HelixOrgChatPanel />
                </Suspense>
              </Box>
            </Panel>

            <PanelResizeHandle
              id="helix-org-resize"
              style={{
                width: 6,
                flex: '0 0 6px',
                background: isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.04)',
                cursor: 'col-resize',
                outline: 'none',
              }}
            />

            <Panel
              id="helix-org-content"
              defaultSize="68%"
              minSize="25%"
              style={{ overflow: 'hidden', minWidth: 0, minHeight: 0 }}
            >
              {content}
            </Panel>
          </PanelGroup>
        </Box>
      ) : (
        <Box sx={{ flex: 1, minHeight: 0, overflow: showChat ? 'auto' : 'hidden', height: '100%' }}>
          {content}
        </Box>
      )}
    </Page>
  )
}

export default HelixOrgShell
