import { FC, MouseEvent } from 'react'
import Avatar from '@mui/material/Avatar'
import Box from '@mui/material/Box'
import CircularProgress from '@mui/material/CircularProgress'
import Typography from '@mui/material/Typography'
import { ChevronDown, ChevronRight } from 'lucide-react'

import type { TypesOrganizationMembership, TypesPinnedChat, TypesProject, TypesUser } from '../../api/api'
import useIsPhone from '../../hooks/useIsPhone'
import useLightTheme from '../../hooks/useLightTheme'
import { useListSessions } from '../../services/sessionService'
import { useSpecTasks } from '../../services/specTaskService'
import { getSidebarColors } from '../../styles/themeTokens'
import { TYPOGRAPHY } from '../../styles/typography'
import { getUserInitials } from '../../utils/user'
import PresenceDot from '../widgets/PresenceDot'
import ProjectChatItemRow from './ProjectChatItemRow'
import ProjectChatShowMore from './ProjectChatShowMore'
import { SidebarTreeChildren, SidebarTreeIconSlot, sidebarTreeChevronSize, sidebarTreeHeaderSx } from './SidebarTree'
import {
  buildPersonChatItems,
  filterProjectChatGroups,
  pinnedAtByItemKeyFrom,
  sidebarMemberMatchesQuery,
} from './ProjectChatSidebar.logic'
import type { SidebarItem, SidebarMember, SidebarThreadSortOrder } from './ProjectChatSidebar.logic'
import { useSidebarItemPagination, windowSidebarItems } from './useSidebarItemPagination'

export const sidebarMemberLabel = (member: SidebarMember): string => {
  const name = member.user.full_name || member.user.username || member.user.email || member.userId
  return member.isViewer ? `${name} (you)` : name
}

type ProjectChatPersonGroupProps = {
  orgId: string
  member: SidebarMember
  projects: TypesProject[]
  /** Set in focus mode: show only this person's work in that project. */
  projectId?: string
  expanded: boolean
  query: string
  activeItemId: string
  relativeTimeNow: number
  enabled: boolean
  threadSortOrder?: SidebarThreadSortOrder
  visibleThreadCount?: number
  archived?: boolean
  organizationMembers: TypesOrganizationMembership[]
  currentUser?: TypesUser
  pinnedChats?: TypesPinnedChat[]
  archivingItemId: string | null
  onToggle: () => void
  onOpenItem: (item: SidebarItem) => void
  onOpenItemContextMenu: (event: MouseEvent<HTMLElement>, item: SidebarItem) => void
  onArchiveItem: (item: SidebarItem) => void
}

// One org member in the People section: their presence, and when expanded,
// what they are working on across every project the viewer can see. A search
// opens every group so their work can match, and hides the group when neither
// the person nor any of their work does.
const ProjectChatPersonGroup: FC<ProjectChatPersonGroupProps> = ({
  orgId,
  member,
  projects,
  projectId,
  expanded,
  query,
  activeItemId,
  relativeTimeNow,
  enabled,
  threadSortOrder = 'updated_at',
  visibleThreadCount = 6,
  archived = false,
  organizationMembers,
  currentUser,
  pinnedChats = [],
  archivingItemId,
  onToggle,
  onOpenItem,
  onOpenItemContextMenu,
  onArchiveItem,
}) => {
  const lightTheme = useLightTheme()
  const sidebarColors = getSidebarColors(lightTheme.isLight)
  const isPhone = useIsPhone()
  const searching = !!query.trim()
  const open = expanded || searching
  const queriesEnabled = enabled && open && !!orgId
  const label = sidebarMemberLabel(member)
  const pagination = useSidebarItemPagination(visibleThreadCount)

  const sessionsQuery = useListSessions(
    orgId,
    undefined,
    projectId,
    0,
    pagination.requestCount,
    {
      enabled: queriesEnabled,
      includeExternalAgents: true,
      sort: threadSortOrder === 'created_at' ? 'created' : 'last_message',
      archived,
      ownerId: member.userId,
      keepPreviousData: true,
    },
  )
  const tasksQuery = useSpecTasks({
    // projectId and organizationId are mutually exclusive on the API: focus
    // mode lists one project, otherwise everything the viewer can read.
    ...(projectId ? { projectId } : { organizationId: orgId }),
    limit: pagination.requestCount,
    offset: 0,
    sort: threadSortOrder === 'created_at' ? 'created' : 'last_message',
    archivedOnly: archived,
    participantIds: [member.userId],
    enabled: queriesEnabled,
    refetchInterval: archived ? false : 10000,
    keepPreviousData: true,
  })

  const sessionsPage = sessionsQuery.data?.data
  const sessions = sessionsPage?.sessions || []
  const tasks = tasksQuery.data || []
  const builtItems = buildPersonChatItems(projects, tasks, sessions, threadSortOrder, pinnedAtByItemKeyFrom(pinnedChats))
  // Server queries already filter, but sessions without project metadata land
  // in the no-project bucket — keep the focused list strictly to its project.
  const items = projectId ? builtItems.filter((item) => item.projectId === projectId) : builtItems
  const filteredItems = filterProjectChatGroups([{ id: member.userId, name: label, items }], query)[0]?.items || []
  const renderedItems = windowSidebarItems(filteredItems, activeItemId, pagination.visibleCount)
  const hasMore = filteredItems.length > pagination.visibleCount
    || (sessionsPage?.totalCount || 0) > sessions.length
    || tasks.length >= pagination.requestCount
  const isLoading = queriesEnabled && (sessionsQuery.isLoading || tasksQuery.isLoading)
  const isFetchingMore = sessionsQuery.isPlaceholderData || tasksQuery.isPlaceholderData
  const hasError = sessionsQuery.isError || tasksQuery.isError

  if (searching && !isLoading && !hasError && filteredItems.length === 0 && !sidebarMemberMatchesQuery(member, query)) {
    return null
  }

  return (
    <Box sx={{ mb: 0.25 }}>
      <Box
        role="button"
        tabIndex={0}
        aria-label={`${open ? 'Hide' : 'Show'} ${label}'s work`}
        aria-expanded={open}
        data-member-id={member.userId}
        onClick={onToggle}
        onKeyDown={(event) => {
          if (event.target !== event.currentTarget) return
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault()
            onToggle()
          }
        }}
        sx={{
          ...sidebarTreeHeaderSx,
          width: '100%',
          color: sidebarColors.foreground,
          cursor: 'pointer',
          outline: 'none',
          '&:hover, &:focus-visible': {
            backgroundColor: sidebarColors.rowHover,
          },
        }}
      >
        <Box
          component="span"
          sx={{
            width: sidebarTreeChevronSize(isPhone),
            height: sidebarTreeChevronSize(isPhone),
            flexShrink: 0,
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            opacity: open ? 1 : 0.7,
          }}
        >
          {open ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
        </Box>
        <SidebarTreeIconSlot>
          <Box sx={{ position: 'relative', width: 18, height: 18, flexShrink: 0 }}>
            <Avatar sx={{ width: 18, height: 18, fontSize: '0.55rem' }}>
              {getUserInitials(member.user)}
            </Avatar>
            <Box sx={{ position: 'absolute', right: -2, bottom: -2, display: 'inline-flex' }}>
              <PresenceDot
                online={member.online}
                size={7}
                ringColor={lightTheme.isLight ? '#fafafa' : '#000000'}
              />
            </Box>
          </Box>
        </SidebarTreeIconSlot>
        <Typography
          component="span"
          sx={{
            minWidth: 0,
            flex: 1,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
            fontFamily: 'inherit',
            fontSize: TYPOGRAPHY.sidebar.primaryFontSize,
            lineHeight: TYPOGRAPHY.sidebar.primaryLineHeight,
            fontWeight: 500,
          }}
        >
          {label}
        </Typography>
        {isLoading && <CircularProgress size={11} color="inherit" />}
      </Box>

      {open && (
        <SidebarTreeChildren isPhone={isPhone}>
          {hasError && (
            <Typography color="error" sx={{ px: 1, py: 0.75, fontSize: TYPOGRAPHY.sidebar.statusFontSize }}>
              Failed to load their work
            </Typography>
          )}
          {!isLoading && !hasError && filteredItems.length === 0 && (
            <Typography
              sx={{
                px: 1,
                py: 0.75,
                fontSize: TYPOGRAPHY.sidebar.metadataFontSize,
                lineHeight: TYPOGRAPHY.sidebar.metadataLineHeight,
                color: sidebarColors.subtleForeground,
              }}
            >
              {searching ? 'No matching work' : 'Nothing you can see yet'}
            </Typography>
          )}
          {renderedItems.map((item) => (
            <ProjectChatItemRow
              key={`${item.kind}:${item.id}`}
              item={item}
              active={item.id === activeItemId}
              relativeTimeNow={relativeTimeNow}
              archived={archived}
              archivingItemId={archivingItemId}
              organizationMembers={organizationMembers}
              currentUser={currentUser}
              projectName={item.projectName}
              onOpenItem={onOpenItem}
              onOpenItemContextMenu={onOpenItemContextMenu}
              onArchiveItem={onArchiveItem}
            />
          ))}
          <ProjectChatShowMore pagination={pagination} hasMore={hasMore} fetching={isFetchingMore} />
        </SidebarTreeChildren>
      )}
    </Box>
  )
}

export default ProjectChatPersonGroup
