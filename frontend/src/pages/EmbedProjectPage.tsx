import React, { FC, useState } from 'react'
import { useRoute } from 'react-router5'
import Box from '@mui/material/Box'
import Button from '@mui/material/Button'
import CircularProgress from '@mui/material/CircularProgress'
import Typography from '@mui/material/Typography'
import { useTheme } from '@mui/material/styles'
import { Panel, Group as PanelGroup, Separator as PanelResizeHandle } from 'react-resizable-panels'
import { ArrowLeft, Bot, ExternalLink, KanbanSquare } from 'lucide-react'
import AgentChat from '../components/session/AgentChat'
import ExternalAgentDesktopViewer from '../components/external-agent/ExternalAgentDesktopViewer'
import SpecTaskKanbanBoard from '../components/tasks/SpecTaskKanbanBoard'
import SpecTaskDetailContent from '../components/tasks/SpecTaskDetailContent'
import NewSpecTaskForm from '../components/tasks/NewSpecTaskForm'
import EmbedOrgBotWorkspace from '../components/helix-org/EmbedOrgBotWorkspace'
import { useGetProject, useGetProjectExploratorySession } from '../services'
import { initialQueryParams } from '../router'
import PageLoader from '../components/widgets/PageLoader'

// EmbedProjectPage is the token-authenticated embed for a PROJECT and the agent that
// lives in it — built for an org bot, which owns exactly one project and one durable
// exploratory session. HelixOS embeds it in an iframe (see /embed/project/:projectId).
//
// Two views, because an org bot is both a colleague you talk to and the manager of its
// own coding work:
//
//   - Bot:   the project's exploratory session — the full operator chat beside the live
//            desktop, the same split the task embed gives a spec task. EmbedSessionPage
//            cannot serve this: it shows the desktop OR a customer-tuned minimal chat.
//   - Board: the project's Kanban board. Spec tasks the bot creates (create_spectask)
//            land here, and a person can add one with the board's New task button;
//            clicking one opens the same task view /embed/task renders, with a way back.
//
// Navigation stays inside this page (state, seeded from ?view= and ?task=) rather than
// moving between routes, so the iframe never leaves /embed/*. Auth is the usual embed
// flow: ?access_token= is lifted into the Authorization header by useApi, which also
// patches fetch, WebSocket and EventSource, so every reused component authenticates.
type View = 'bot' | 'board'

// ?task= (and the project id) come from the host page's URL, and router5's buildPath
// THROWS on some characters, e.g. parentheses — which would take the whole embed down
// to a white iframe. So only build the link for ids shaped like real Helix ids.
const HELIX_ID = /^[A-Za-z0-9_-]+$/

export function openInHelixPath(
  buildPath: (name: string, params: Record<string, string>) => string,
  orgId: string | undefined,
  projectId: string,
  taskId: string | null,
): string | undefined {
  if (!orgId || !taskId || ![orgId, projectId, taskId].every((id) => HELIX_ID.test(id))) {
    return undefined
  }
  try {
    return buildPath('org_project-task-detail', { org_id: orgId, id: projectId, taskId })
  } catch {
    return undefined
  }
}

const EmbedProjectPage: FC = () => {
  const { route, router } = useRoute()
  const theme = useTheme()
  const projectId = route.params.projectId as string
  const initialView: View = (initialQueryParams.view || route.params.view) === 'board' ? 'board' : 'bot'
  const [view, setView] = useState<View>(initialView)
  const [taskId, setTaskId] = useState<string | null>(
    (initialQueryParams.task as string) || (route.params.task as string) || null,
  )

  // New-task panel on the board: the same form and slide-in panel the project page
  // uses, so a person can add work directly as well as by asking the bot in chat.
  const [createOpen, setCreateOpen] = useState(false)
  const [refreshTrigger, setRefreshTrigger] = useState(0)
  const [focusTaskId, setFocusTaskId] = useState<string | undefined>(undefined)

  const { data: project, isLoading: projectLoading } = useGetProject(projectId, !!projectId)
  // Polls (5.3s): a bot's session is created asynchronously after it is hired or run.
  const { data: session } = useGetProjectExploratorySession(projectId, !!projectId)
  const sessionId = session?.id
  // An org bot's session gets the full bot workspace; any other project
  // session keeps the plain chat + desktop split.
  const orgWorkerId = session?.config?.org_worker_id

  const openHref = openInHelixPath(
    (name, params) => router.buildPath(name, params),
    project?.organization_id,
    projectId,
    taskId,
  )

  // Embed contexts have no parent body background; paint the theme's.
  const bg = theme.palette.background.default

  if (projectLoading) {
    return (
      <Box sx={{ display: 'flex', height: '100dvh', backgroundColor: bg }}>
        <PageLoader fill />
      </Box>
    )
  }

  const tab = (value: View, label: string, Icon: typeof Bot) => (
    <Button
      size="small"
      onClick={() => {
        setView(value)
        setTaskId(null)
      }}
      startIcon={<Icon size={16} />}
      color={view === value ? 'primary' : 'inherit'}
      variant={view === value ? 'contained' : 'text'}
      disableElevation
      sx={{ textTransform: 'none' }}
    >
      {label}
    </Button>
  )

  return (
    <Box sx={{ height: '100dvh', overflow: 'hidden', backgroundColor: bg, display: 'flex', flexDirection: 'column' }}>
      <Box
        sx={{
          display: 'flex',
          alignItems: 'center',
          gap: 1,
          px: 1.5,
          minHeight: 44,
          flexShrink: 0,
          borderBottom: 1,
          borderColor: 'divider',
        }}
      >
        {tab('bot', 'Bot', Bot)}
        {tab('board', 'Board', KanbanSquare)}
        {view === 'board' && taskId && (
          <Button
            size="small"
            onClick={() => setTaskId(null)}
            startIcon={<ArrowLeft size={16} />}
            color="inherit"
            sx={{ textTransform: 'none', ml: 1 }}
          >
            Back to board
          </Button>
        )}
        {/* The embed is a slice of Helix for another product's page. The full task
            page (PR review, every agent setting) is in Helix itself, so link out to
            it in a new tab rather than navigating the iframe away from /embed/*.
            The new tab uses the person's own Helix login, not the embed token. */}
        {view === 'board' && openHref && (
          <Button
            size="small"
            component="a"
            href={openHref}
            target="_blank"
            rel="noopener noreferrer"
            startIcon={<ExternalLink size={16} />}
            color="inherit"
            sx={{ textTransform: 'none' }}
          >
            Open in Helix
          </Button>
        )}
        <Typography variant="body2" color="text.secondary" sx={{ ml: 'auto' }} noWrap>
          {project?.name}
        </Typography>
      </Box>

      <Box sx={{ flex: 1, minHeight: 0, display: 'flex', flexDirection: 'column' }}>
        {view === 'bot' &&
          (sessionId && orgWorkerId && project?.organization_id ? (
            <EmbedOrgBotWorkspace
              sessionId={sessionId}
              projectId={projectId}
              organizationId={project.organization_id}
              botId={orgWorkerId}
            />
          ) : sessionId ? (
            <PanelGroup id={`embed-project-${projectId}`} orientation="horizontal" style={{ height: '100%', flex: 1 }}>
              <Panel id="embed-project-chat" defaultSize="40%" minSize="20%" style={{ overflow: 'hidden' }}>
                <Box sx={{ height: '100%', display: 'flex', flexDirection: 'column', minHeight: 0 }}>
                  <AgentChat sessionId={sessionId} projectId={projectId} placeholder="Send message to agent..." />
                </Box>
              </Panel>
              <PanelResizeHandle style={{ width: 6, cursor: 'col-resize', background: theme.palette.divider }} />
              <Panel id="embed-project-desktop" defaultSize="60%" minSize="20%" style={{ overflow: 'hidden' }}>
                <Box sx={{ height: '100%', display: 'flex', flexDirection: 'column' }}>
                  <ExternalAgentDesktopViewer sessionId={sessionId} sandboxId={sessionId} mode="stream" />
                </Box>
              </Panel>
            </PanelGroup>
          ) : (
            <Box sx={{ display: 'flex', flexDirection: 'column', justifyContent: 'center', alignItems: 'center', flex: 1, gap: 1 }}>
              <CircularProgress size={24} />
              <Typography variant="body2" color="text.secondary">
                Waiting for the agent&apos;s session — it starts the first time the bot runs.
              </Typography>
            </Box>
          ))}

        {view === 'board' && !taskId && (
          <Box sx={{ flex: 1, minHeight: 0, display: 'flex' }}>
            <Box sx={{ flex: 1, minWidth: 0, overflow: 'auto', display: 'flex', flexDirection: 'column', px: 1.5, pt: 1 }}>
              <SpecTaskKanbanBoard
                projectId={projectId}
                onTaskClick={(task) => setTaskId(task.id)}
                onCreateTask={() => setCreateOpen(true)}
                refreshTrigger={refreshTrigger}
                focusTaskId={focusTaskId}
              />
            </Box>
            {createOpen && (
              <Box
                sx={{
                  width: { xs: '100%', sm: 450, md: 500 },
                  flexShrink: 0,
                  borderLeft: 1,
                  borderColor: 'divider',
                  display: 'flex',
                  flexDirection: 'column',
                  backgroundColor: 'background.paper',
                }}
              >
                <NewSpecTaskForm
                  projectId={projectId}
                  onTaskCreated={(task) => {
                    setCreateOpen(false)
                    if (task.id) {
                      setFocusTaskId(task.id)
                      setTimeout(() => setFocusTaskId(undefined), 5000)
                    }
                    setRefreshTrigger((n) => n + 1)
                  }}
                  onClose={() => setCreateOpen(false)}
                  showHeader
                />
              </Box>
            )}
          </Box>
        )}

        {view === 'board' && taskId && (
          <Box sx={{ flex: 1, minHeight: 0, overflow: 'hidden' }}>
            <SpecTaskDetailContent taskId={taskId} enableForegroundPRRefresh={false} allowContentCollapse />
          </Box>
        )}
      </Box>
    </Box>
  )
}

export default EmbedProjectPage
