import { FC, MouseEvent, useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  closestCenter,
  DndContext,
} from '@dnd-kit/core'
import {
  SortableContext,
  verticalListSortingStrategy,
} from '@dnd-kit/sortable'
import Box from '@mui/material/Box'
import Button from '@mui/material/Button'
import CircularProgress from '@mui/material/CircularProgress'
import IconButton from '@mui/material/IconButton'
import InputBase from '@mui/material/InputBase'
import Checkbox from '@mui/material/Checkbox'
import FormControlLabel from '@mui/material/FormControlLabel'
import Tooltip from '@mui/material/Tooltip'
import Typography from '@mui/material/Typography'
import { Archive, FolderPlus, Plus, Search, SquarePen } from 'lucide-react'

import {
  TypesExternalRepositoryType,
  TypesGitRepositoryType,
} from '../../api/api'
import type { TypesAzureDevOps, TypesGitRepository, TypesProject } from '../../api/api'
import useAccount from '../../hooks/useAccount'
import useIsPhone from '../../hooks/useIsPhone'
import useLightTheme from '../../hooks/useLightTheme'
import useRouter from '../../hooks/useRouter'
import useSnackbar from '../../hooks/useSnackbar'
import { useSettingsDialog } from '../../contexts/settingsDialog'
import { useCreateGitRepository, useGitRepositories } from '../../services/gitRepositoryService'
import { useDeleteBotInstance, useListHelixOrgBots } from '../../services/helixOrgService'
import { useOrganizationMembers } from '../../services/orgService'
import { useSidebarProjectSummaries } from '../../services/projectService'
import { useArchiveSession } from '../../services/sessionService'
import { useArchiveSpecTask } from '../../services/specTaskService'
import { usePinnedChats } from '../../services/chatPinService'
import { getSidebarColors } from '../../styles/themeTokens'
import { APP_FONT_FAMILY, TYPOGRAPHY } from '../../styles/typography'
import NewBotDialog from '../helix-org/NewBotDialog'
import CreateProjectDialog from '../project/CreateProjectDialog'
import SimpleConfirmWindow from '../widgets/SimpleConfirmWindow'
import {
  ALL_PROJECTS_FILTER,
  ALL_USERS_FILTER,
  chatRouteAfterLeavingItem,
  collapsedGroupsStorageKey,
  getChatShortcutNumber,
  isChatShortcutModifier,
  isNewThreadShortcut,
  parseSidebarParticipantIds,
  parseSidebarProjectFilter,
  parseSidebarUserFilter,
  resolveSidebarProjectFilter,
  resolveSidebarUserFilter,
  shouldConfirmArchive,
  parseCollapsedGroupIds,
  serializeSidebarParticipantIds,
  sidebarPreferencesStorageKey,
  sidebarExpandedPeopleStorageKey,
  sidebarProjectFilterStorageKey,
  sidebarUserFilterStorageKey,
  serializeCollapsedGroupIds,
  parseSidebarGroupBy,
  sidebarGroupByStorageKey,
  toSidebarBots,
  toSidebarMembers,
  withoutBotProjects,
} from './ProjectChatSidebar.logic'
import type { SidebarGroupBy, SidebarItem } from './ProjectChatSidebar.logic'
import ProjectChatBotsGroup, { botGroupId } from './ProjectChatBotsGroup'
import ProjectChatGroup from './ProjectChatGroup'
import ProjectChatPeopleSection from './ProjectChatPeopleSection'
import ProjectChatSectionHeader from './ProjectChatSectionHeader'
import ProjectChatItemContextMenu from './ProjectChatItemContextMenu'
import type { ProjectChatContextMenuPosition } from './ProjectChatItemContextMenu'
import ProjectChatProjectContextMenu from './ProjectChatProjectContextMenu'
import ProjectChatGroupByControl from './ProjectChatGroupByControl'
import ProjectChatSidebarOptions from './ProjectChatSidebarOptions'
import ProjectChatSidebarProjectFilter from './ProjectChatSidebarProjectFilter'
import SortableProject from './SortableProject'
import useProjectChatSidebarDrag from './useProjectChatSidebarDrag'
import useProjectChatSidebarPreferences from './useProjectChatSidebarPreferences'
import ChatSidebarBrandHeader from './ChatSidebarBrandHeader'
import NewChatProjectDialog from './NewChatProjectDialog'
import type { NewChatTarget } from './NewChatProjectDialog'
import ProjectChatSidebarMobileBar, { MOBILE_BAR_CLEARANCE } from './ProjectChatSidebarMobileBar'
import { useChatSidebar } from '../../contexts/chatSidebar'

const RELATIVE_TIME_REFRESH_MS = 15000

const readCollapsedGroups = (storageKey: string): Set<string> => {
  try {
    return parseCollapsedGroupIds(window.localStorage.getItem(storageKey))
  } catch {
    return new Set()
  }
}

const readParticipantIds = (storageKey: string): string[] | null => {
  try {
    return parseSidebarParticipantIds(window.localStorage.getItem(storageKey))
  } catch {
    return null
  }
}

const readGroupBy = (storageKey: string): SidebarGroupBy => {
  try {
    return parseSidebarGroupBy(window.localStorage.getItem(storageKey))
  } catch {
    return 'project'
  }
}

const readProjectFilter = (storageKey: string): string => {
  try {
    return parseSidebarProjectFilter(window.localStorage.getItem(storageKey))
  } catch {
    return ALL_PROJECTS_FILTER
  }
}

const readUserFilter = (storageKey: string): string => {
  try {
    return parseSidebarUserFilter(window.localStorage.getItem(storageKey))
  } catch {
    return ALL_USERS_FILTER
  }
}

const ProjectChatSidebar: FC<{
  onCollapse: () => void
  onOpenSession: () => void
}> = ({ onCollapse, onOpenSession }) => {
  const account = useAccount()
  const router = useRouter()
  const isPhone = useIsPhone()
  const lightTheme = useLightTheme()
  const sidebarColors = getSidebarColors(lightTheme.isLight)
  const snackbar = useSnackbar()
  const { openDialog } = useSettingsDialog()
  const orgSlug = router.params.org_id || ''
  const orgId = account.organizationTools.organization?.id || ''
  // On an Org Bot chat link the sidebar waits for the bot read, so its
  // project, bot, pin and presence reads never delay the chat itself.
  const { readyOrgBotChat } = useChatSidebar()
  const sidebarReadsAllowed = router.name !== 'org_bot_session'
    || readyOrgBotChat === `${router.params.org_id || ''}:${router.params.bot_id || ''}`
  const currentUserId = account.user?.id || ''
  const storageKey = collapsedGroupsStorageKey(orgSlug)
  const preferencesStorageKey = sidebarPreferencesStorageKey(orgSlug)
  const projectFilterStorageKey = sidebarProjectFilterStorageKey(orgId)
  const userFilterStorageKey = sidebarUserFilterStorageKey(orgId)
  const groupByStorageKey = sidebarGroupByStorageKey(orgId)

  const [query, setQuery] = useState('')
  const [groupBy, setGroupBy] = useState<SidebarGroupBy>(() => readGroupBy(groupByStorageKey))
  const [projectFilter, setProjectFilter] = useState(() => readProjectFilter(projectFilterStorageKey))
  const [userFilter, setUserFilter] = useState(() => readUserFilter(userFilterStorageKey))
  const peopleFilterStorageKey = sidebarExpandedPeopleStorageKey(currentUserId, orgSlug)
  const [collapsedGroups, setCollapsedGroups] = useState<Set<string>>(() => readCollapsedGroups(storageKey))
  const [relativeTimeNow, setRelativeTimeNow] = useState(() => Date.now())
  const [archiveConfirmation, setArchiveConfirmation] = useState<SidebarItem | null>(null)
  // Archive stops the task's agent and frees its sandbox by default; the
  // dialog offers to keep it running instead. Reset on every open.
  const [stopAgentOnArchive, setStopAgentOnArchive] = useState(true)
  const [deleteInstanceConfirmation, setDeleteInstanceConfirmation] = useState<SidebarItem | null>(null)
  const deleteBotInstance = useDeleteBotInstance()
  const [contextMenuItem, setContextMenuItem] = useState<SidebarItem | null>(null)
  const [contextMenuPosition, setContextMenuPosition] = useState<ProjectChatContextMenuPosition | null>(null)
  const [projectContextMenuProject, setProjectContextMenuProject] = useState<TypesProject | null>(null)
  const [projectContextMenuPosition, setProjectContextMenuPosition] = useState<ProjectChatContextMenuPosition | null>(null)
  const [archivingItemId, setArchivingItemId] = useState<string | null>(null)
  const [createProjectOpen, setCreateProjectOpen] = useState(false)
  const [newBotOpen, setNewBotOpen] = useState(false)
  const [newChatPickerOpen, setNewChatPickerOpen] = useState(false)
  const [showArchived, setShowArchived] = useState(false)
  const [chatShortcutsVisible, setChatShortcutsVisible] = useState(false)
  const sidebarRef = useRef<HTMLDivElement | null>(null)
  const chatShortcutModifierHeldRef = useRef(false)
  const [participantIdsOverride, setParticipantIdsOverride] = useState<string[] | null>(() => (
    readParticipantIds(peopleFilterStorageKey)
  ))

  useEffect(() => {
    setCollapsedGroups(readCollapsedGroups(storageKey))
  }, [storageKey])

  useEffect(() => {
    setProjectFilter(readProjectFilter(projectFilterStorageKey))
  }, [projectFilterStorageKey])

  useEffect(() => {
    setUserFilter(readUserFilter(userFilterStorageKey))
  }, [userFilterStorageKey])

  useEffect(() => {
    setGroupBy(readGroupBy(groupByStorageKey))
  }, [groupByStorageKey])

  useEffect(() => {
    setParticipantIdsOverride(readParticipantIds(peopleFilterStorageKey))
  }, [peopleFilterStorageKey])

  useEffect(() => {
    const interval = window.setInterval(() => setRelativeTimeNow(Date.now()), RELATIVE_TIME_REFRESH_MS)
    return () => window.clearInterval(interval)
  }, [])

  const sidebarOwnerId = groupBy === 'project' && userFilter !== ALL_USERS_FILTER
    ? userFilter
    : undefined
  const {
    data: allProjects = [],
    isLoading: projectsLoading,
    isError: projectsError,
    refetch: refetchProjects,
  } = useSidebarProjectSummaries({
    userId: currentUserId,
    orgId,
    ownerId: sidebarOwnerId,
    archived: showArchived,
    enabled: sidebarReadsAllowed && !!currentUserId && !!orgId,
    refetchInterval: 30000,
    staleTime: 30000,
  })
  // Polled so a bot starting or stopping (and its session appearing) shows
  // without a reload; the same list drives the org chart's status dots.
  const { data: orgAgents = [], isLoading: botsLoading } = useListHelixOrgBots({
    enabled: sidebarReadsAllowed && !!account.user?.id && !!orgId,
    refetchInterval: 10000,
  })
  // Memoised on the query results (stable between fetches) so the project
  // list keeps its identity for the sort memo and drag handlers downstream.
  const sidebarBots = useMemo(() => toSidebarBots(orgAgents), [orgAgents])
  // An agent's own project is its chat; it is listed under Org agents, not Projects.
  const sidebarProjects = useMemo(() => withoutBotProjects(allProjects, sidebarBots), [allProjects, sidebarBots])
  const {
    preferences,
    sortedProjects,
    setProjectSortOrder,
    setThreadSortOrder,
    setVisibleThreadCount,
    setManualProjectOrder,
  } = useProjectChatSidebarPreferences(preferencesStorageKey, sidebarProjects)
  const focusedProject = projectFilter === ALL_PROJECTS_FILTER
    ? undefined
    : sidebarProjects.find((project) => project.id === projectFilter)
  const resolvedProjectFilter = resolveSidebarProjectFilter(projectFilter, sidebarProjects)
  const focusMode = projectFilter !== ALL_PROJECTS_FILTER && !!focusedProject
  const filterProjectsByWork = showArchived || !!sidebarOwnerId
  const matchingSortedProjects = filterProjectsByWork
    ? sortedProjects.filter((project) => project.has_matching_sidebar_work)
    : sortedProjects
  const displayedProjects = focusMode && focusedProject
    ? (!filterProjectsByWork || focusedProject.has_matching_sidebar_work ? [focusedProject] : [])
    : matchingSortedProjects

  useEffect(() => {
    if (projectsLoading || projectsError || resolvedProjectFilter === projectFilter) return
    setProjectFilter(resolvedProjectFilter)
    try {
      window.localStorage.setItem(projectFilterStorageKey, resolvedProjectFilter)
    } catch {
      // Persistence is optional when browser storage is unavailable.
    }
  }, [projectFilter, projectFilterStorageKey, projectsError, projectsLoading, resolvedProjectFilter])
  const orgAgentAppIds = new Set(orgAgents.flatMap((agent) => [
    agent.legacy_app_id,
  ]).filter((appId): appId is string => !!appId))
  const { data: repositories = [], isLoading: repositoriesLoading } = useGitRepositories({
    organizationId: orgId,
    enabled: createProjectOpen && !!account.user?.id && !!orgId,
  })
  const createGitRepository = useCreateGitRepository()
  const archiveSession = useArchiveSession()
  const archiveSpecTask = useArchiveSpecTask()
  const { data: pinnedChats = [] } = usePinnedChats(sidebarReadsAllowed && !!account.user?.id)
  const activeItemId = router.params.taskId || router.params.bot_id || router.params.session_id || ''
  // The account context loads memberships once; presence needs the polled
  // list, which also carries the `online` flag.
  const { data: liveMembers, isLoading: liveMembersLoading } = useOrganizationMembers(orgId, {
    enabled: sidebarReadsAllowed && !!account.user?.id && !!orgId,
    refetchInterval: 30000,
  })
  const organizationMembers = liveMembers ?? account.organizationTools.organization?.memberships ?? []
  const memberUserIds = new Set(organizationMembers.flatMap((member) => (
    member.user_id && member.user ? [member.user_id] : []
  )))
  const selectableMembers = currentUserId && !memberUserIds.has(currentUserId) && account.user
    ? [{ user_id: currentUserId, user: account.user }, ...organizationMembers]
    : organizationMembers
  const sidebarMembers = toSidebarMembers(organizationMembers, account.user)
  const sidebarMemberUserIds = new Set(sidebarMembers.map((member) => member.userId))
  // A stored filter for someone who has left the org falls back to everyone —
  // but only once the members list has actually loaded, so a fresh page load
  // cannot wipe the stored choice before it can be honoured.
  const resolvedUserFilter = !liveMembersLoading && sidebarMemberUserIds.size > 0
    ? resolveSidebarUserFilter(userFilter, sidebarMemberUserIds)
    : userFilter
  useEffect(() => {
    if (resolvedUserFilter === userFilter) return
    setUserFilter(resolvedUserFilter)
    try {
      window.localStorage.setItem(userFilterStorageKey, resolvedUserFilter)
    } catch {
      // Persistence is optional when browser storage is unavailable.
    }
  }, [resolvedUserFilter, userFilter, userFilterStorageKey])
  // Members whose work is expanded when grouping by person. Until the viewer
  // chooses, only their own group is open.
  const expandedPeopleIds = participantIdsOverride === null
    ? (currentUserId ? [currentUserId] : [])
    : participantIdsOverride.filter((userId) => userId === currentUserId || memberUserIds.has(userId))
  const {
    dragInProgressRef,
    suppressClickAfterDragRef,
    sensors: projectDragSensors,
    onDragStart: handleProjectDragStart,
    onDragCancel: handleProjectDragCancel,
    onDragEnd: handleProjectDragEnd,
  } = useProjectChatSidebarDrag(
    preferences.projectSortOrder,
    query,
    sortedProjects,
    setManualProjectOrder,
  )

  // Which project a chat belongs to is its first real decision, and picking it
  // up front doubles as the quickest way to move between projects — so the
  // compose affordances open the picker rather than dropping you into whichever
  // project you happened to be looking at.
  const openNewChatPicker = useCallback(() => setNewChatPickerOpen(true), [])

  const startNewChat = useCallback(({ projectId }: NewChatTarget) => {
    setShowArchived(false)
    account.orgNavigate('project-new', { id: projectId })
    onOpenSession()
  }, [account, onOpenSession])

  // openNewChatPicker is the only dependency; keeping it in the array (rather
  // than a route id) is what stops the listener from calling a stale closure.
  useEffect(() => {
    const handleNewThreadShortcut = (event: KeyboardEvent) => {
      if (!isNewThreadShortcut(event)) return

      event.preventDefault()
      openNewChatPicker()
    }

    window.addEventListener('keydown', handleNewThreadShortcut, { capture: true })
    return () => window.removeEventListener('keydown', handleNewThreadShortcut, { capture: true })
  }, [openNewChatPicker])

  useEffect(() => {
    const sidebar = sidebarRef.current
    if (!sidebar) return

    const assignShortcuts = () => {
      const items = sidebar.querySelectorAll<HTMLElement>('.project-chat-item')
      items.forEach((item, index) => {
        if (index < 9) item.dataset.chatShortcut = String(index + 1)
        else delete item.dataset.chatShortcut
      })
    }
    assignShortcuts()
    const observer = new MutationObserver(assignShortcuts)
    observer.observe(sidebar, { childList: true, subtree: true })
    return () => observer.disconnect()
  }, [])

  useEffect(() => {
    const isMac = /Mac|iPhone|iPad|iPod/.test(navigator.platform)
    const hideShortcuts = () => {
      chatShortcutModifierHeldRef.current = false
      setChatShortcutsVisible(false)
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      const modifierKey = isMac ? 'Meta' : 'Control'
      if (event.key === modifierKey) {
        chatShortcutModifierHeldRef.current = true
        setChatShortcutsVisible(true)
        return
      }
      const shortcutNumber = getChatShortcutNumber(
        event,
        isMac,
        chatShortcutModifierHeldRef.current,
      )
      if (shortcutNumber !== null) {
        const item = sidebarRef.current?.querySelector<HTMLElement>(
          `.project-chat-item[data-chat-shortcut="${shortcutNumber}"]`,
        )
        if (!item) return
        event.preventDefault()
        event.stopPropagation()
        item.click()
        return
      }
      if (isChatShortcutModifier(event, isMac)) {
        chatShortcutModifierHeldRef.current = true
        setChatShortcutsVisible(true)
      }
    }
    const handleKeyUp = (event: KeyboardEvent) => {
      if ((isMac && event.key === 'Meta') || (!isMac && event.key === 'Control')) hideShortcuts()
    }

    window.addEventListener('keydown', handleKeyDown, { capture: true })
    window.addEventListener('keyup', handleKeyUp, { capture: true })
    window.addEventListener('blur', hideShortcuts)
    return () => {
      window.removeEventListener('keydown', handleKeyDown, { capture: true })
      window.removeEventListener('keyup', handleKeyUp, { capture: true })
      window.removeEventListener('blur', hideShortcuts)
    }
  }, [])

  const createRepository = async (
    name: string,
    description: string,
  ): Promise<TypesGitRepository | null> => {
    if (!account.user?.id || !orgId) return null

    try {
      const repository = await createGitRepository.mutateAsync({
        name,
        description,
        owner_id: account.user.id,
        organization_id: orgId,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: 'main',
      })
      return repository || null
    } catch (error) {
      console.error('Failed to create repository:', error)
      return null
    }
  }

  const linkRepository = async (
    url: string,
    name: string,
    type: TypesExternalRepositoryType,
    username?: string,
    password?: string,
    azureDevOps?: TypesAzureDevOps,
    oauthConnectionId?: string,
    gitProviderConnectionId?: string,
  ): Promise<TypesGitRepository | null> => {
    if (!account.user?.id || !orgId) return null

    try {
      const repository = await createGitRepository.mutateAsync({
        name,
        description: `External ${type} repository`,
        owner_id: account.user.id,
        organization_id: orgId,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: 'main',
        is_external: true,
        external_url: url,
        external_type: type,
        username,
        password,
        azure_devops: azureDevOps,
        oauth_connection_id: oauthConnectionId,
        git_provider_connection_id: gitProviderConnectionId,
      })
      return repository || null
    } catch (error: any) {
      const message = error?.response?.data?.message
        || error?.response?.data
        || error?.message
        || 'Failed to link repository'
      throw new Error(typeof message === 'string' ? message : JSON.stringify(message))
    }
  }

  const openItem = (item: SidebarItem) => {
    if (item.kind === 'spec-task' && item.projectId) {
      account.orgNavigate('chat-task', { id: item.projectId, taskId: item.id })
    } else if (item.projectId) {
      account.orgNavigate('project-session', { id: item.projectId, session_id: item.id })
    } else {
      account.orgNavigate('session', { session_id: item.id })
    }
    onOpenSession()
  }

  const openItemContextMenu = (event: MouseEvent<HTMLElement>, item: SidebarItem) => {
    event.preventDefault()
    event.stopPropagation()
    setContextMenuItem(item)
    setContextMenuPosition({ mouseX: event.clientX, mouseY: event.clientY })
  }

  const closeItemContextMenu = () => {
    setContextMenuItem(null)
    setContextMenuPosition(null)
  }

  const openProjectContextMenu = (event: MouseEvent<HTMLElement>, project: TypesProject) => {
    event.preventDefault()
    event.stopPropagation()
    setProjectContextMenuProject(project)
    if (event.type === 'contextmenu') {
      setProjectContextMenuPosition({ mouseX: event.clientX, mouseY: event.clientY })
      return
    }
    const rect = event.currentTarget.getBoundingClientRect()
    setProjectContextMenuPosition({ mouseX: rect.left, mouseY: rect.bottom })
  }

  const closeProjectContextMenu = () => {
    setProjectContextMenuProject(null)
    setProjectContextMenuPosition(null)
  }

  const toggleGroup = (groupId: string) => {
    setCollapsedGroups((current) => {
      const next = new Set(current)
      if (next.has(groupId)) next.delete(groupId)
      else next.add(groupId)
      try {
        window.localStorage.setItem(storageKey, serializeCollapsedGroupIds(next))
      } catch {
        // Persistence is optional when browser storage is unavailable.
      }
      return next
    })
  }

  const leaveActiveItem = (item: SidebarItem) => {
    const target = chatRouteAfterLeavingItem(item.projectId)
    account.orgNavigate(target.name, target.params)
  }

  const performArchive = async (item: SidebarItem, stopAgent = stopAgentOnArchive) => {
    if (archivingItemId) return
    // In the Archived view the same control restores the item instead.
    const archived = !showArchived
    const label = item.kind === 'spec-task' ? 'task' : 'chat'
    setArchivingItemId(item.id)
    try {
      if (item.kind === 'spec-task') {
        await archiveSpecTask.mutateAsync({
          taskId: item.id,
          archived,
          // Only archiving takes the option; restoring never stops anything.
          stopAgent: archived ? stopAgent : undefined,
        })
      } else {
        await archiveSession.mutateAsync({ sessionId: item.id, archived })
      }
      setArchiveConfirmation(null)
      if (archived && item.id === activeItemId) leaveActiveItem(item)
    } catch (error: any) {
      const message = typeof error?.response?.data === 'string'
        ? error.response.data
        : error?.response?.data?.message
      snackbar.error(message || `Failed to ${archived ? 'archive' : 'restore'} ${label}`)
    } finally {
      setArchivingItemId(null)
    }
  }

  // Deleting an instance removes its sandbox, workspace and chat; the bot and
  // its other instances stay. It can't be undone, so it always confirms.
  const performDeleteInstance = async (item: SidebarItem) => {
    if (archivingItemId || !item.botInstanceOf) return
    setArchivingItemId(item.id)
    try {
      await deleteBotInstance.mutateAsync({ botId: item.botInstanceOf, sessionId: item.id })
      setDeleteInstanceConfirmation(null)
      if (item.id === activeItemId) leaveActiveItem(item)
    } catch (error: any) {
      snackbar.error(error?.response?.data?.error || error?.message || 'Failed to delete instance')
    } finally {
      setArchivingItemId(null)
    }
  }

  const requestArchive = (item: SidebarItem) => {
    if (item.botInstanceOf) {
      setDeleteInstanceConfirmation(item)
      return
    }
    if (shouldConfirmArchive(item, orgAgentAppIds, showArchived)) {
      setStopAgentOnArchive(true)
      setArchiveConfirmation(item)
      return
    }
    void performArchive(item)
  }

  const selectGroupBy = (value: SidebarGroupBy) => {
    setGroupBy(value)
    try {
      window.localStorage.setItem(groupByStorageKey, value)
    } catch {
      // Persistence is optional when browser storage is unavailable.
    }
  }

  const updateSelectedParticipantIds = (userIds: string[]) => {
    const selectedUserIds = userIds.filter((userId) => (
      userId === currentUserId || memberUserIds.has(userId)
    ))
    setParticipantIdsOverride(selectedUserIds)
    try {
      window.localStorage.setItem(
        peopleFilterStorageKey,
        serializeSidebarParticipantIds(selectedUserIds),
      )
    } catch {
      // Persistence is optional when browser storage is unavailable.
    }
  }

  const togglePerson = (userId: string) => {
    updateSelectedParticipantIds(expandedPeopleIds.includes(userId)
      ? expandedPeopleIds.filter((expandedId) => expandedId !== userId)
      : [...expandedPeopleIds, userId])
  }

  const selectUserFilter = (userId: string) => {
    setUserFilter(userId)
    try {
      window.localStorage.setItem(userFilterStorageKey, userId)
    } catch {
      // Persistence is optional when browser storage is unavailable.
    }
  }

  const selectProjectFilter = (projectId: string) => {
    setProjectFilter(projectId)
    if (projectId !== ALL_PROJECTS_FILTER) {
      setCollapsedGroups((current) => {
        if (!current.has(projectId)) return current
        const next = new Set(current)
        next.delete(projectId)
        try {
          window.localStorage.setItem(storageKey, serializeCollapsedGroupIds(next))
        } catch {
          // Persistence is optional when browser storage is unavailable.
        }
        return next
      })
    }
    try {
      window.localStorage.setItem(projectFilterStorageKey, projectId)
    } catch {
      // Persistence is optional when browser storage is unavailable.
    }
  }

  // Starting a chat has its own button in the phone's bottom bar, so a project
  // row there does not need to offer it a second time. Without a "new task"
  // handler the row goes back to collapsing the group — which is the only thing
  // left for it to do, and what the chevron beside it already suggests.
  const groupsOfferNewTask = !showArchived && !isPhone

  const effectiveCollapsedGroups = query ? new Set<string>() : collapsedGroups
  // The user filter narrows the project view to one member's chats and tasks;
  // it is chosen inside the project filter's menu. The person grouping already
  // is a per-user view, so it does not apply there.
  const userFilterId = sidebarOwnerId
  // The desktop toolbar's controls, reused verbatim in the phone's filter sheet
  // so the two surfaces cannot offer different filters.
  const filterControls = (
    <>
        <ProjectChatSidebarProjectFilter
          projects={sidebarProjects}
          selectedProjectId={projectFilter}
          archived={showArchived}
          members={sidebarMembers}
          selectedUserId={userFilter}
          showUserFilter={groupBy === 'project'}
          onChange={selectProjectFilter}
          onUserChange={selectUserFilter}
        />
        {!focusMode && (
          <ProjectChatSidebarOptions
            projectSortOrder={preferences.projectSortOrder}
            threadSortOrder={preferences.threadSortOrder}
            visibleThreadCount={preferences.visibleThreadCount}
            onProjectSortOrderChange={setProjectSortOrder}
            onThreadSortOrderChange={setThreadSortOrder}
            onVisibleThreadCountChange={setVisibleThreadCount}
          />
        )}
        <ProjectChatGroupByControl value={groupBy} onChange={selectGroupBy} />
        <Tooltip title={showArchived ? 'Back to active chats' : 'Show archived'}>
          <IconButton
            size="small"
            onClick={() => setShowArchived((current) => !current)}
            aria-label={showArchived ? 'Back to active chats' : 'Show archived'}
            aria-pressed={showArchived}
            sx={{
              color: showArchived
                ? sidebarColors.foreground
                : sidebarColors.subtleForeground,
            }}
          >
            <Archive size={15} strokeWidth={1.7} />
          </IconButton>
        </Tooltip>
        {!showArchived && (
          <Tooltip title="New project">
            <span>
              <IconButton
                size="small"
                onClick={() => setCreateProjectOpen(true)}
                disabled={!account.user?.id || !orgId}
                aria-label="New project"
                sx={{ color: sidebarColors.subtleForeground }}
              >
                <FolderPlus size={15} strokeWidth={1.7} />
              </IconButton>
            </span>
          </Tooltip>
        )}
    </>
  )
  const groupsEnabled = !!account.user?.id && !!orgId
  // Focus mode is "just this project" — it narrows what shows, never how it
  // is laid out, so the group-by choice survives filtering. The archived
  // view is only about threads, so agents stay out of it. Searching keeps
  // every section so a query can land on an agent, a thread, or a
  // colleague; each agent hides itself when nothing of its own matches.
  const showBotsSection = !focusMode && !showArchived
  const groupByPerson = groupBy === 'person'
  const showSectionHeaders = showBotsSection || groupByPerson

  return (
    <Box
      ref={sidebarRef}
      data-chat-shortcuts-visible={chatShortcutsVisible}
      sx={{
        height: '100%',
        minHeight: 0,
        display: 'flex',
        flexDirection: 'column',
        // Positioning context for the phone's floating bottom bar.
        position: 'relative',
        fontFamily: APP_FONT_FAMILY,
        color: sidebarColors.foreground,
        backgroundColor: sidebarColors.background,
        '& .MuiTypography-root': { fontFamily: 'inherit' },
        '&[data-chat-shortcuts-visible="true"] .project-chat-item[data-chat-shortcut]::after': {
          content: 'attr(data-chat-shortcut)',
          position: 'absolute',
          right: 42,
          top: 7,
          width: 14,
          height: 18,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          borderRadius: '4px',
          color: sidebarColors.primaryLabel,
          backgroundColor: sidebarColors.rowSelected,
          fontSize: TYPOGRAPHY.sidebar.statusFontSize,
          fontWeight: 600,
          lineHeight: 1,
          fontVariantNumeric: 'tabular-nums',
          pointerEvents: 'none',
          zIndex: 1,
        },
        '&[data-chat-shortcuts-visible="true"] .project-chat-item[data-chat-shortcut] .sidebar-item-pin': {
          opacity: 0,
        },
      }}
    >
      <ChatSidebarBrandHeader onCollapse={onCollapse} />

      {!isPhone && (
        <>
        <Box
          sx={{
            height: 60,
            minHeight: 60,
            px: 1.5,
            display: 'flex',
            alignItems: 'center',
            gap: 0.5,
          }}
        >
          <Search size={15} color="currentColor" style={{ opacity: 0.55, flexShrink: 0 }} />
          <InputBase
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder="Search"
            inputProps={{ 'aria-label': 'Search' }}
            sx={{
              flex: 1,
              minWidth: 0,
              color: 'inherit',
              fontFamily: 'inherit',
              fontSize: TYPOGRAPHY.sidebar.primaryFontSize,
              fontWeight: 500,
              '& input::placeholder': {
                color: sidebarColors.mutedForeground,
                opacity: 1,
              },
            }}
          />
          <Tooltip title="New task (⌘⇧O / Ctrl+Shift+O)">
            <IconButton
              size="small"
              onClick={openNewChatPicker}
              aria-label="New task"
              aria-keyshortcuts="Meta+Shift+O Control+Shift+O"
            >
              <SquarePen size={16} strokeWidth={1.7} />
            </IconButton>
          </Tooltip>
        </Box>
        <Box sx={{ pl: 0.75, pr: 0.75, pt: 1.25, pb: 0.5, display: 'flex', alignItems: 'center' }}>
          <ProjectChatSidebarProjectFilter
            projects={sidebarProjects}
            selectedProjectId={projectFilter}
            archived={showArchived}
            members={sidebarMembers}
            selectedUserId={userFilter}
            showUserFilter={groupBy === 'project'}
            onChange={selectProjectFilter}
            onUserChange={selectUserFilter}
          />
          {!focusMode && (
            <ProjectChatSidebarOptions
              projectSortOrder={preferences.projectSortOrder}
              threadSortOrder={preferences.threadSortOrder}
              visibleThreadCount={preferences.visibleThreadCount}
              onProjectSortOrderChange={setProjectSortOrder}
              onThreadSortOrderChange={setThreadSortOrder}
              onVisibleThreadCountChange={setVisibleThreadCount}
            />
          )}
          <ProjectChatGroupByControl value={groupBy} onChange={selectGroupBy} />
          <Tooltip title={showArchived ? 'Back to active chats' : 'Show archived'}>
            <IconButton
              size="small"
              onClick={() => setShowArchived((current) => !current)}
              aria-label={showArchived ? 'Back to active chats' : 'Show archived'}
              aria-pressed={showArchived}
              sx={{
                color: showArchived
                  ? sidebarColors.foreground
                  : sidebarColors.subtleForeground,
              }}
            >
              <Archive size={15} strokeWidth={1.7} />
            </IconButton>
          </Tooltip>
          {!showArchived && (
            <Tooltip title="New project">
              <span>
                <IconButton
                  size="small"
                  onClick={() => setCreateProjectOpen(true)}
                  disabled={!account.user?.id || !orgId}
                  aria-label="New project"
                  sx={{
                    color: sidebarColors.subtleForeground,
                  }}
                >
                  <FolderPlus size={15} strokeWidth={1.7} />
                </IconButton>
              </span>
            </Tooltip>
          )}
        </Box>
        </>
      )}

      <Box
        sx={{
          flex: 1,
          minHeight: 0,
          overflowY: 'auto',
          // Momentum scrolling, and a floor the floating bar cannot cover.
          WebkitOverflowScrolling: 'touch',
          overscrollBehavior: 'contain',
          px: 0.75,
          pb: isPhone ? `${MOBILE_BAR_CLEARANCE}px` : 1.5,
          scrollbarWidth: 'none',
          msOverflowStyle: 'none',
          '&::-webkit-scrollbar': { display: 'none' },
        }}
      >
        {projectsLoading || (botsLoading && sidebarBots.length === 0) ? (
          <Box sx={{ display: 'flex', justifyContent: 'center', py: 4 }}>
            <CircularProgress size={22} />
          </Box>
        ) : projectsError && allProjects.length === 0 ? (
          <Box sx={{ px: 1.25, py: 3, textAlign: 'center' }}>
            <Typography sx={{ color: sidebarColors.mutedForeground, fontSize: TYPOGRAPHY.sidebar.metadataFontSize }}>
              Projects could not be loaded
            </Typography>
            <Button size="small" onClick={() => refetchProjects()} sx={{ mt: 0.5, textTransform: 'none' }}>
              Retry
            </Button>
          </Box>
        ) : (
          <>
            {showBotsSection && (
              <>
                <ProjectChatSectionHeader
                  label="Org bots"
                  collapsed={collapsedGroups.has('bots')}
                  onToggle={() => toggleGroup('bots')}
                  actions={(
                    <Button
                      size="small"
                      variant="text"
                      onClick={() => setNewBotOpen(true)}
                      disabled={!groupsEnabled}
                      sx={{
                        minWidth: 0,
                        minHeight: 24,
                        height: 24,
                        px: 0.5,
                        py: 0,
                        display: 'inline-flex',
                        alignItems: 'center',
                        justifyContent: 'center',
                        gap: 0.25,
                        color: 'inherit',
                        fontSize: TYPOGRAPHY.sidebar.sectionFontSize,
                        lineHeight: TYPOGRAPHY.sidebar.sectionLineHeight,
                        textTransform: 'none',
                      }}
                    >
                      <Plus size={12} strokeWidth={1.8} aria-hidden="true" />
                      <Box component="span" sx={{ display: 'inline-flex', alignItems: 'center' }}>
                        New
                      </Box>
                    </Button>
                  )}
                />
                {!collapsedGroups.has('bots') && (
                  <ProjectChatBotsGroup
                    orgId={orgId}
                    bots={sidebarBots}
                    collapsedGroups={collapsedGroups}
                    onToggleBot={(botId) => toggleGroup(botGroupId(botId))}
                    onOpenSession={onOpenSession}
                    projects={allProjects}
                    query={query}
                    activeItemId={activeItemId}
                    relativeTimeNow={relativeTimeNow}
                    enabled={groupsEnabled}
                    threadSortOrder={preferences.threadSortOrder}
                    visibleThreadCount={preferences.visibleThreadCount}
                    organizationMembers={selectableMembers}
                    currentUser={account.user}
                    pinnedChats={pinnedChats}
                    archivingItemId={archivingItemId}
                    onOpenItem={openItem}
                    onOpenItemContextMenu={openItemContextMenu}
                    onArchiveItem={requestArchive}
                  />
                )}
              </>
            )}
            {showSectionHeaders && !groupByPerson && (
              <ProjectChatSectionHeader
                label={showArchived ? 'Archived' : 'Projects'}
                collapsed={collapsedGroups.has('projects')}
                onToggle={() => toggleGroup('projects')}
              />
            )}
            {!groupByPerson && !(showSectionHeaders && collapsedGroups.has('projects')) && (
            <>
            <DndContext
              sensors={projectDragSensors}
              collisionDetection={closestCenter}
              onDragStart={handleProjectDragStart}
              onDragCancel={handleProjectDragCancel}
              onDragEnd={handleProjectDragEnd}
            >
              <SortableContext
                items={displayedProjects.flatMap((project) => project.id ? [project.id] : [])}
                strategy={verticalListSortingStrategy}
              >
                {displayedProjects.flatMap((project) => project.id ? [(
                  <SortableProject
                    key={project.id}
                    projectId={project.id}
                    disabled={focusMode || preferences.projectSortOrder !== 'manual' || !!query}
                    render={(dragHandleProps) => (
                      <ProjectChatGroup
                        orgId={orgId}
                        project={project}
                        collapsed={effectiveCollapsedGroups.has(project.id!)}
                        query={query}
                        activeItemId={activeItemId}
                        relativeTimeNow={relativeTimeNow}
                        enabled={groupsEnabled}
                        threadSortOrder={preferences.threadSortOrder}
                        visibleThreadCount={preferences.visibleThreadCount}
                        allMembers
                        ownerId={userFilterId}
                        showTaskAvatars
                        organizationMembers={selectableMembers}
                        currentUser={account.user}
                        archived={showArchived}
                        pinnedChats={pinnedChats}
                        archivingItemId={archivingItemId}
                        onToggle={() => toggleGroup(project.id!)}
                        onNewTask={groupsOfferNewTask
                          ? () => account.orgNavigate('project-new', { id: project.id })
                          : undefined}
                        onOpenItem={openItem}
                        onOpenItemContextMenu={openItemContextMenu}
                        onOpenProjectContextMenu={openProjectContextMenu}
                        onArchiveItem={requestArchive}
                        manualSorting={!focusMode && preferences.projectSortOrder === 'manual' && !query}
                        dragHandleProps={dragHandleProps}
                        dragInProgressRef={dragInProgressRef}
                        suppressClickAfterDragRef={suppressClickAfterDragRef}
                      />
                    )}
                  />
                )] : [])}
              </SortableContext>
            </DndContext>
            </>
            )}
            {groupByPerson && (
              <>
                <ProjectChatSectionHeader
                  label={showArchived ? 'Archived' : 'People'}
                  collapsed={collapsedGroups.has('people')}
                  onToggle={() => toggleGroup('people')}
                />
                {!collapsedGroups.has('people') && (
                  <ProjectChatPeopleSection
                    orgId={orgId}
                    members={sidebarMembers}
                    selectedUserIds={expandedPeopleIds}
                    onToggleMember={togglePerson}
                    projects={allProjects}
                    projectId={focusMode ? focusedProject?.id : undefined}
                    query={query}
                    activeItemId={activeItemId}
                    relativeTimeNow={relativeTimeNow}
                    enabled={groupsEnabled}
                    threadSortOrder={preferences.threadSortOrder}
                    visibleThreadCount={preferences.visibleThreadCount}
                    archived={showArchived}
                    organizationMembers={selectableMembers}
                    currentUser={account.user}
                    pinnedChats={pinnedChats}
                    archivingItemId={archivingItemId}
                    onOpenItem={openItem}
                    onOpenItemContextMenu={openItemContextMenu}
                    onArchiveItem={requestArchive}
                  />
                )}
              </>
            )}
          </>
        )}
      </Box>

      {isPhone && (
        <ProjectChatSidebarMobileBar
          query={query}
          onQueryChange={setQuery}
          onNewChat={openNewChatPicker}
          filters={filterControls}
        />
      )}

      <NewChatProjectDialog
        open={newChatPickerOpen}
        projects={allProjects}
        onClose={() => setNewChatPickerOpen(false)}
        onCreateProject={() => setCreateProjectOpen(true)}
        onSelect={startNewChat}
      />

      <NewBotDialog open={newBotOpen} onClose={() => setNewBotOpen(false)} />

      <ProjectChatItemContextMenu
        item={contextMenuItem}
        position={contextMenuPosition}
        onClose={closeItemContextMenu}
        onOpenProjectBoard={(projectId) => {
          account.orgNavigate('project-specs', { id: projectId })
          onOpenSession()
        }}
        onOpenProjectSettings={(projectId) => {
          openDialog('project-settings', { projectId })
        }}
        onOpenProjectArtifacts={(projectId) => {
          account.orgNavigate('project-artifacts', { id: projectId })
          onOpenSession()
        }}
        onDeleteInstance={setDeleteInstanceConfirmation}
      />

      {deleteInstanceConfirmation && (
        <SimpleConfirmWindow
          title="Delete instance"
          message={`Delete “${deleteInstanceConfirmation.title}”? Its sandbox, workspace and chat are deleted and can't be restored. The bot and its other instances are not affected.`}
          confirmTitle={archivingItemId === deleteInstanceConfirmation.id ? 'Deleting…' : 'Delete'}
          onCancel={() => {
            if (!archivingItemId) setDeleteInstanceConfirmation(null)
          }}
          onSubmit={() => void performDeleteInstance(deleteInstanceConfirmation)}
        />
      )}

      <ProjectChatProjectContextMenu
        project={projectContextMenuProject}
        position={projectContextMenuPosition}
        onClose={closeProjectContextMenu}
        onOpenBoard={(project) => {
          if (!project.id) return
          account.orgNavigate('project-specs', { id: project.id })
          onOpenSession()
        }}
        onOpenSettings={(project) => {
          if (!project.id) return
          openDialog('project-settings', { projectId: project.id })
        }}
      />

      {archiveConfirmation && (
        <SimpleConfirmWindow
          title={archiveConfirmation.kind === 'spec-task' ? 'Archive spec task' : 'Archive chat'}
          // Only reached when archiving really can stop an agent — see
          // shouldConfirmArchive. Plain chats archive without a prompt.
          message={`Archive “${archiveConfirmation.title}”? ${archiveConfirmation.kind === 'spec-task'
            ? 'The task agent and its sandbox are stopped unless you keep them running.'
            : 'Its external agent is stopped.'} You can restore it from the Archived view.`}
          confirmTitle={archivingItemId === archiveConfirmation.id ? 'Archiving…' : 'Archive'}
          onCancel={() => {
            if (!archivingItemId) setArchiveConfirmation(null)
          }}
          onSubmit={() => void performArchive(archiveConfirmation, stopAgentOnArchive)}
        >
          {/* Only spec tasks carry stop_agent. Archiving a plain chat stops its
              external agent unconditionally, so the box would be dead UI there. */}
          {archiveConfirmation.kind === 'spec-task' && (
            <FormControlLabel
              sx={{ width: '100%', pl: 1, alignItems: 'flex-start' }}
              control={(
                <Checkbox
                  size="small"
                  checked={stopAgentOnArchive}
                  onChange={(e) => setStopAgentOnArchive(e.target.checked)}
                  inputProps={{ 'aria-describedby': 'archive-stop-agent-hint' }}
                  disabled={archivingItemId === archiveConfirmation.id}
                />
              )}
              label={(
                <Box>
                  <Typography variant="body2">Stop the agent and free its sandbox</Typography>
                  <Typography id="archive-stop-agent-hint" variant="caption" color="text.secondary">
                    Uncheck to archive without interrupting work that is in progress (bookkeeping only).
                  </Typography>
                </Box>
              )}
            />
          )}
        </SimpleConfirmWindow>
      )}

      {createProjectOpen && (
        <CreateProjectDialog
          open
          onClose={() => setCreateProjectOpen(false)}
          onSuccess={(projectId) => {
            account.orgNavigate('project-new', { id: projectId })
            onOpenSession()
          }}
          repositories={repositories}
          reposLoading={repositoriesLoading}
          onCreateRepo={createRepository}
          onLinkRepo={linkRepository}
        />
      )}
    </Box>
  )
}

export default ProjectChatSidebar
