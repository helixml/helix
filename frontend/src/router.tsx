import React from 'react'
import createRouter, { Route } from 'router5'
import { useRoute } from 'react-router5'
import browserPlugin from 'router5-plugin-browser'

import Login from './pages/Login'
import useRouter from './hooks/useRouter'
import { recordNavRoute } from './lib/navHistory'
import { orgLandingParams, orgLandingRoute } from './utils/organizations'
import { getSelectedOrg } from './utils/localStorage'

const Session = React.lazy(() => import('./pages/Session'))
const AdminRunnerLogsPage = React.lazy(() => import('./pages/AdminRunnerLogsPage'))
const Apps = React.lazy(() => import('./pages/Apps'))
const Providers = React.lazy(() => import('./pages/Providers'))
const ProviderDetail = React.lazy(() => import('./pages/ProviderDetail'))
const Orgs = React.lazy(() => import('./pages/Orgs'))
const OrgSettings = React.lazy(() => import('./pages/OrgSettings'))
const OrgTeams = React.lazy(() => import('./pages/OrgTeams'))
const OrgPeople = React.lazy(() => import('./pages/OrgPeople'))
const TeamPeople = React.lazy(() => import('./pages/TeamPeople'))
const OrgApiKeys = React.lazy(() => import('./pages/OrgApiKeys'))
const OrgBilling = React.lazy(() => import('./components/orgs/OrgBilling'))
const OrgUsage = React.lazy(() => import('./components/orgs/OrgUsage'))
const App = React.lazy(() => import('./pages/App'))
const Create = React.lazy(() => import('./pages/Create'))
const Home = React.lazy(() => import('./pages/Home'))
const OpenAPI = React.lazy(() => import('./pages/OpenAPI'))
const Secrets = React.lazy(() => import('./pages/Secrets'))
const ImportAgent = React.lazy(() => import('./pages/ImportAgent'))
const Tasks = React.lazy(() => import('./pages/Tasks'))
const Jobs = React.lazy(() => import('./pages/Jobs'))
const SpecTasksPage = React.lazy(() => import('./pages/SpecTasksPage'))
const Artifacts = React.lazy(() => import('./pages/Artifacts'))
const ArtifactViewer = React.lazy(() => import('./pages/ArtifactViewer'))
const SpecTaskDetailPage = React.lazy(() => import('./pages/SpecTaskDetailPage'))
const SpecTaskReviewPage = React.lazy(() => import('./pages/SpecTaskReviewPage'))
const TeamDesktopPage = React.lazy(() => import('./pages/TeamDesktopPage'))
const EmbedTaskPage = React.lazy(() => import('./pages/EmbedTaskPage'))
const EmbedSessionPage = React.lazy(() => import('./pages/EmbedSessionPage'))
const EmbedProjectPage = React.lazy(() => import('./pages/EmbedProjectPage'))
const Projects = React.lazy(() => import('./pages/Projects'))
const Sandboxes = React.lazy(() => import('./pages/Sandboxes'))
const SandboxDetail = React.lazy(() => import('./pages/SandboxDetail'))
const OrgWebSearchUsage = React.lazy(() => import('./components/websearch/OrgWebSearchUsage'))
const FilestoreContextProvider = React.lazy(() => import('./contexts/filestore').then((module) => ({
  default: module.FilestoreContextProvider,
})))
const Files = React.lazy(() => import('./pages/Files'))
const GitRepoDetail = React.lazy(() => import('./pages/GitRepoDetail'))
const PasswordReset = React.lazy(() => import('./pages/PasswordReset'))
const PasswordResetComplete = React.lazy(() => import('./pages/PasswordResetComplete'))
const DesignDocPage = React.lazy(() => import('./pages/DesignDocPage'))
const Onboarding = React.lazy(() => import('./pages/Onboarding'))
const OrgBotSessionResolver = React.lazy(() => import('./pages/OrgBotSessionResolver'))
const Waitlist = React.lazy(() => import('./pages/Waitlist'))
const NotFound = React.lazy(() => import('./pages/NotFound'))
const HelixOrgChart = React.lazy(() => import('./pages/HelixOrgChart'))
const HelixOrgBots = React.lazy(() => import('./pages/HelixOrgBots'))
const HelixOrgBotDetail = React.lazy(() => import('./pages/HelixOrgBotDetail'))
const HelixOrgTriggers = React.lazy(() => import('./pages/HelixOrgTriggers'))
const HelixOrgAssets = React.lazy(() => import('./pages/HelixOrgAssets'))
const HelixOrgTriggerDetail = React.lazy(() => import('./pages/HelixOrgTriggerDetail'))
const HelixOrgTopicsRetired = React.lazy(() => import('./pages/HelixOrgTopicsRetired'))
const HelixOrgProcessorDetail = React.lazy(() => import('./pages/HelixOrgProcessorDetail'))

// extend the base router5 route to add metadata and self rendering
export interface IApplicationRoute extends Route {
  render: () => JSX.Element,
  meta: Record<string, any>,
}

export const NOT_FOUND_ROUTE: IApplicationRoute = {
  name: 'notfound',
  path: '/notfound',
  meta: {},
  render: () => <NotFound />,
}

const RouteRedirect = ({ route, mapParams }: { route: string; mapParams?: (params: Record<string, any>) => Record<string, any> }) => {
  const { navigateReplace, params } = useRouter()
  React.useEffect(() => {
    navigateReplace(route, mapParams ? mapParams(params) : params)
  }, [])
  return null
}

// A Topic kept its id when it became a Trigger, so an old per-topic link
// resolves to exactly the same thing under the new URL — send the user
// straight there instead of to a generic "Topics are now Triggers" page.
const topicIDToTriggerID = ({ topic_id, ...rest }: Record<string, any>) => ({ ...rest, trigger_id: topic_id })


const routes: IApplicationRoute[] = [
{
  name: 'artifact_viewer',
  path: '/artifacts/:artifact_id',
  meta: {
    drawer: false,
    title: 'Artifact',
  },
  render: () => (
    <ArtifactViewer />
  ),
},
{
  name: 'org_projects',
  path: '/orgs/:org_id',
  meta: {
    title: 'Projects',
    drawer: true,
  },
  render: () => (
    <Projects />
  ),
}, {
  name: 'org_project-new',
  path: '/orgs/:org_id/projects/:id/new',
  meta: {
    title: 'New Task',
    drawer: true,
  },
  render: () => (
    <Home />
  ),
}, {
  name: 'org_bot_session',
  path: '/orgs/:org_id/chat/bots/:bot_id',
  meta: {
    drawer: true,
    topbar: false,
    title: 'Bot Chat',
  },
  render: () => <OrgBotSessionResolver />,
}, {
  name: 'org_bot_session_legacy',
  path: '/orgs/:org_id/chat/agents/:bot_id',
  meta: { drawer: false },
  render: () => <RouteRedirect route="org_bot_session" />,
}, {
  name: 'org_session',
  path: '/orgs/:org_id/chat/session/:session_id',
  meta: {
    drawer: true,
    topbar: false,
    title: 'Session',
  },
  render: () => (
    <Session orgChatView />
  ),
}, {
  name: 'org_chat-task',
  path: '/orgs/:org_id/chat/projects/:id/tasks/:taskId',
  meta: {
    title: 'Task Details',
    drawer: true,
  },
  render: () => (
    <SpecTaskDetailPage />
  ),
}, {
  name: 'org_new',
  path: '/orgs/:org_id/new',
  meta: {
    title: 'New Session',
    drawer: true,
  },
  render: () => (
    <Create />
  ),
}, {
  name: 'org_agents',
  path: '/orgs/:org_id/agents',
  meta: {
    drawer: false,
  },
  render: () => (
    <Apps />
  ),
}, {
  name: 'org_jobs',
  path: '/orgs/:org_id/jobs',
  meta: {
    drawer: false,
    title: 'Jobs',
  },
  render: () => (
    <Jobs />
  ),
}, {
  name: 'org_sandboxes',
  path: '/orgs/:org_id/sandboxes',
  meta: {
    drawer: true,
    menu: 'orgs',
    title: 'Sandboxes',
  },
  render: () => (
    <Sandboxes />
  ),
}, {
  name: 'org_sandbox_detail',
  path: '/orgs/:org_id/sandboxes/:sandbox_id',
  meta: {
    drawer: true,
    menu: 'orgs',
    title: 'Sandbox',
  },
  render: () => (
    <SandboxDetail />
  ),
}, {
  name: 'org_websearch',
  path: '/orgs/:org_id/search',
  meta: {
    drawer: true,
    menu: 'orgs',
    title: 'Search',
  },
  render: () => (
    <OrgWebSearchUsage />
  ),
}, {
  // Backward compat: redirect /apps to /agents
  name: 'org_apps',
  path: '/orgs/:org_id/apps',
  meta: { drawer: false },
  render: () => {
    const { navigateReplace, params } = useRouter()
    React.useEffect(() => {
      navigateReplace('org_agents', { org_id: params.org_id })
    }, [])
    return null
  },
}, {
  name: 'org_git-repos',
  path: '/orgs/:org_id/git-repos',
  meta: {
    drawer: false,
    title: 'Git Repositories',
  },
  render: () => {
    // Redirect to Projects page with repositories tab
    const { navigateReplace, params } = useRouter()
    React.useEffect(() => {
      navigateReplace('org_projects', { org_id: params.org_id, tab: 'repositories' })
    }, [])
    return null
  },
}, {
  name: 'org_git-repo-detail',
  path: '/orgs/:org_id/git-repos/:repoId',
  meta: {
    drawer: false,
    title: 'Repository',
  },
  render: () => (
    <GitRepoDetail />
  ),
}, {
  name: 'org_provider_detail',
  path: '/orgs/:org_id/providers/:provider_id',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <ProviderDetail />
  ),
}, {
  name: 'org_providers',
  path: '/orgs/:org_id/providers',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <Providers />
  ),
}, {
  name: 'org_tasks',
  path: '/orgs/:org_id/tasks',
  meta: {
    drawer: false,
  },
  render: () => (
    <Tasks />
  ),
}, {
  name: 'org_spec-tasks',
  path: '/orgs/:org_id/spec-tasks',
  meta: {
    drawer: false,
    title: 'SpecTasks',
  },
  render: () => (
    <SpecTasksPage />
  ),
}, {
  name: 'org_project-specs',
  path: '/orgs/:org_id/projects/:id/specs',
  meta: {
    drawer: false,
    title: 'Project Tasks',
  },
  render: () => (
    <SpecTasksPage />
  ),
}, {
  name: 'org_project-artifacts',
  path: '/orgs/:org_id/projects/:id/artifacts',
  meta: {
    drawer: false,
    title: 'Project Artifacts',
  },
  render: () => (
    <Artifacts />
  ),
}, {
  name: 'org_project-task-detail',
  path: '/orgs/:org_id/projects/:id/tasks/:taskId',
  meta: {
    drawer: false,
    title: 'Task Details',
  },
  render: () => (
    <SpecTaskDetailPage />
  ),
}, {
  name: 'org_project-task-review',
  path: '/orgs/:org_id/projects/:id/tasks/:taskId/review/:reviewId',
  meta: {
    drawer: false,
    title: 'Spec Review',
  },
  render: () => (
    <SpecTaskReviewPage />
  ),
}, {
  name: 'org_project-team-desktop',
  path: '/orgs/:org_id/projects/:id/desktop/:sessionId',
  meta: {
    drawer: false,
    title: 'Project Desktop',
  },
  render: () => (
    <TeamDesktopPage />
  ),
}, {
  name: 'org_project-settings',
  path: '/orgs/:org_id/projects/:id/settings',
  meta: {
    drawer: false,
    title: 'Project Settings',
  },
  render: () => {
    // Redirect to kanban board with project settings dialog open
    const { params } = useRouter()
    React.useEffect(() => {
      const url = new URL(window.location.href)
      // Build the kanban URL with dialog params
      const kanbanPath = `/orgs/${params.org_id}/projects/${params.id}/specs`
      url.pathname = kanbanPath
      url.searchParams.set('dialog', 'project-settings')
      url.searchParams.set('dialog_project_id', params.id)
      window.location.replace(url.toString())
    }, [])
    return null
  },
}, {
  name: 'org_project-session',
  path: '/orgs/:org_id/projects/:id/session/:session_id',
  meta: {
    drawer: true,
    topbar: false,
    title: 'Project Session',
  },
  render: () => (
    <Session />
  ),
}, {
  name: 'org_agent',
  path: '/orgs/:org_id/agents/:app_id',
  meta: {
    drawer: true,
  },
  render: () => (
    <App />
  ),
}, {
  name: 'org_agent_legacy',
  path: '/orgs/:org_id/agent/:app_id',
  meta: { drawer: true },
  render: () => <RouteRedirect route="org_agent" />,
}, {
  // Backward compat: redirect /app/:app_id to /agent/:app_id
  name: 'org_app',
  path: '/orgs/:org_id/app/:app_id',
  meta: { drawer: true },
  render: () => {
    const { navigateReplace, params } = useRouter()
    React.useEffect(() => {
      navigateReplace('org_agent', { org_id: params.org_id, app_id: params.app_id })
    }, [])
    return null
  },
}, {
  name: 'org_new-agent',
  path: '/orgs/:org_id/new-agent',
  meta: {
    drawer: false,
  },
  render: () => (
    <Apps />
  ),
}, {
  name: 'org_session_legacy',
  path: '/orgs/:org_id/session/:session_id',
  meta: {
    drawer: true,
    topbar: false,
  },
  render: () => <RouteRedirect route="org_session" />,
}, {
  name: 'import-agent',
  path: '/import-agent',
  meta: {
    drawer: false,
    title: 'Import Agent',
  },
  render: () => (
    <ImportAgent />
  ),
}, {
  name: 'orgs',
  path: '/orgs',
  meta: {
    drawer: false,
  },
  render: () => (
    <Orgs />
  ),
}, {
  name: 'org_general',
  path: '/orgs/:org_id/general',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgSettings />
  ),
}, {
  // Backward compat: redirect /settings to /general
  name: 'org_settings',
  path: '/orgs/:org_id/settings',
  meta: { drawer: false },
  render: () => {
    const { navigateReplace, params } = useRouter()
    React.useEffect(() => {
      navigateReplace('org_general', { org_id: params.org_id })
    }, [])
    return null
  },
}, {
  name: 'org_usage',
  path: '/orgs/:org_id/usage',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgUsage />
  ),
}, {
  // One Usage section (tokens, performance, compute, breakdowns); the overview is org_usage.
  name: 'org_usage_section',
  path: '/orgs/:org_id/usage/:section',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgUsage />
  ),
}, {
  name: 'org_people',
  path: '/orgs/:org_id/people',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgPeople />
  ),
}, {
  name: 'org_teams',
  path: '/orgs/:org_id/teams',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgTeams />
  ),
}, {
  name: 'org_api_keys',
  path: '/orgs/:org_id/api-keys',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgApiKeys />
  ),
}, {
  name: 'org_billing',
  path: '/orgs/:org_id/billing',
  meta: {
    drawer: true,
    menu: 'orgs',
  },
  render: () => (
    <OrgBilling />
  ),
}, {
  name: 'team_people',
  path: '/orgs/:org_id/teams/:team_id/people',
  meta: {
    drawer: true,
    menu: 'orgs',
    orgRouteName: 'org_teams',
  },
  render: () => (
    <TeamPeople />
  ),
}, {
  name: 'files',
  path: '/files',
  meta: {
    drawer: true,
  },
  render: () => (
    <FilestoreContextProvider>
      <Files />
    </FilestoreContextProvider>
  ),
}, {
  name: 'secrets',
  path: '/secrets',
  meta: {
    drawer: true,
  },
  render: () => (
    <Secrets />
  ),
}, {
  name: 'api-reference',
  path: '/api-reference',
  meta: {
    drawer: false,
  },
  render: () => <OpenAPI />,
}, {
  name: 'password-reset',
  path: '/password-reset',
  meta: {
    auth: true,
    drawer: false,
    title: 'Reset Password',
  },
  render: () => <PasswordReset />,
}, {
  name: 'password-reset-complete',
  path: '/password-reset-complete',
  meta: {
    auth: true,
    drawer: false,
    title: 'Set New Password',
  },
  render: () => <PasswordResetComplete />,
}, {
  name: 'design-doc',
  path: '/design-doc/:specTaskId/:reviewId',
  meta: {
    drawer: false,
    title: 'Design Document',
  },
  render: () => <DesignDocPage />,
}, {
  name: 'onboarding',
  path: '/onboarding',
  meta: {
    drawer: false,
    fullscreen: true,
    title: 'Get Started',
  },
  render: () => <Onboarding />,
}, {
  name: 'waitlist',
  path: '/waitlist',
  meta: {
    drawer: false,
    fullscreen: true,
    title: 'Waitlist',
  },
  render: () => <Waitlist />,
}, {
  name: 'embed_task',
  path: '/embed/task/:taskId',
  meta: {
    drawer: false,
    fullscreen: true,
    title: 'Task',
  },
  render: () => <EmbedTaskPage />,
}, {
  name: 'embed_session',
  path: '/embed/session/:sessionId',
  meta: {
    drawer: false,
    fullscreen: true,
    title: 'Session',
  },
  render: () => <EmbedSessionPage />,
}, {
  name: 'embed_project',
  path: '/embed/project/:projectId',
  meta: {
    drawer: false,
    fullscreen: true,
    title: 'Project',
  },
  render: () => <EmbedProjectPage />,
}, {
  name: 'login',
  path: '/login',
  meta: {
    auth: true,
    drawer: false,
    fullscreen: true,
    title: 'Login',
  },
  render: () => <Login />,
}, {
  // Standalone live-tail of one Runner's hydra-aggregated logs. Opened from
  // the admin "Runner Logs" card via target="_blank". No drawer / no nav,
  // so the viewer takes the full viewport. Admin auth still applies via
  // the standard cookie session.
  name: 'admin_runner_logs',
  path: '/admin/runner-logs/:runner_id',
  meta: {
    drawer: false,
    fullscreen: true,
    title: 'Runner Logs',
  },
  render: () => <AdminRunnerLogsPage />,
}, {
  // Backward-compatible redirects for the old /helix-org URLs.
  name: 'helix_org_root',
  path: '/orgs/:org_id/helix-org',
  meta: { drawer: false, title: 'Helix Org' },
  render: () => <RouteRedirect route="helix_org_chart" />,
}, {
  name: 'helix_org_chart',
  path: '/orgs/:org_id/chart',
  // Reached from the org settings sidebar ("Org Chart"), so it keeps that
  // sidebar rather than standing alone like the other helix-org pages.
  meta: { drawer: true, menu: 'orgs', title: 'Org Chart' },
  render: () => <HelixOrgChart />,
}, {
  name: 'helix_org_chart_legacy',
  path: '/orgs/:org_id/helix-org/chart',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_chart" />,
}, {
  name: 'helix_org_bots',
  path: '/orgs/:org_id/bots',
  meta: { drawer: false, title: 'Org Bots' },
  render: () => <HelixOrgBots />,
}, {
  name: 'helix_org_bot_detail',
  path: '/orgs/:org_id/bots/:bot_id',
  meta: { drawer: false, title: 'Org Bot' },
  render: () => <HelixOrgBotDetail />,
}, {
  name: 'helix_org_bots_legacy',
  path: '/orgs/:org_id/helix-org/bots',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_bots" />,
}, {
  name: 'helix_org_bot_detail_legacy',
  path: '/orgs/:org_id/helix-org/bots/:bot_id',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_bot_detail" />,
}, {
  name: 'helix_org_agents_legacy',
  path: '/orgs/:org_id/helix-org/agents',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_bots" />,
}, {
  name: 'helix_org_agent_detail_legacy',
  path: '/orgs/:org_id/helix-org/agents/:bot_id',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_bot_detail" />,
}, {
  name: 'helix_org_settings',
  path: '/orgs/:org_id/helix-org/settings',
  meta: { drawer: false },
  render: () => <RouteRedirect route="org_general" />,
}, {
  name: 'helix_org_triggers',
  path: '/orgs/:org_id/triggers',
  meta: { drawer: false, title: 'Triggers' },
  render: () => <HelixOrgTriggers />,
}, {
  name: 'helix_org_topics',
  path: '/orgs/:org_id/topics',
  meta: { drawer: false, title: 'Topics retired' },
  render: () => <HelixOrgTopicsRetired />,
}, {
  name: 'helix_org_topics_legacy',
  path: '/orgs/:org_id/helix-org/topics',
  meta: { drawer: false },
  render: () => <HelixOrgTopicsRetired />,
}, {
  name: 'helix_org_assets',
  path: '/orgs/:org_id/assets',
  meta: { drawer: false, title: 'Assets' },
  render: () => <HelixOrgAssets />,
}, {
  name: 'helix_org_assets_legacy',
  path: '/orgs/:org_id/helix-org/assets',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_assets" />,
}, {
  name: 'helix_org_processor_detail',
  path: '/orgs/:org_id/processors/:processor_id',
  meta: { drawer: false, title: 'Processor' },
  render: () => <HelixOrgProcessorDetail />,
}, {
  name: 'helix_org_processor_detail_legacy',
  path: '/orgs/:org_id/helix-org/processors/:processor_id',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_processor_detail" />,
}, {
  name: 'helix_org_trigger_detail',
  path: '/orgs/:org_id/triggers/:trigger_id',
  meta: { drawer: false, title: 'Trigger' },
  render: () => <HelixOrgTriggerDetail />,
}, {
  name: 'helix_org_topic_detail',
  path: '/orgs/:org_id/topics/:topic_id',
  meta: { drawer: false, title: 'Trigger' },
  render: () => <RouteRedirect route="helix_org_trigger_detail" mapParams={topicIDToTriggerID} />,
}, {
  name: 'helix_org_topic_detail_legacy',
  path: '/orgs/:org_id/helix-org/topics/:topic_id',
  meta: { drawer: false },
  render: () => <RouteRedirect route="helix_org_trigger_detail" mapParams={topicIDToTriggerID} />,
}, NOT_FOUND_ROUTE]

export const router = createRouter(routes, {
  defaultRoute: 'notfound',
  queryParamsMode: 'loose',
})

router.usePlugin(browserPlugin())
router.subscribe((state) => {
  const win = (window as any)
  if(win.viewPage) {
    win.viewPage(state)
  }
  if (state.route) {
    recordNavRoute(state.route.name, state.route.params as Record<string, string>)
  }
})

// The stored org is only a hint: it is written per browser, so it may name an
// org belonging to a user who signed in here earlier. We can't validate it at
// module load — the org list needs an authenticated request — so useOrganizations
// re-checks it once the list arrives and redirects away (clearing the value) if
// it turns out to be inaccessible.
const getStoredOrg = (): string | undefined => {
  const currentPath = window.location.pathname
  if (currentPath !== '/' && currentPath !== '') return undefined

  return getSelectedOrg()
}

const storedOrg = getStoredOrg()
// Capture path before router.start() changes it (router activates defaultRoute which rewrites URL)
const initialPath = window.location.pathname

/**
 * The query string exactly as the browser received it, snapshotted before
 * router.start() rewrites it.
 *
 * WHY THIS IS NEEDED. router5 re-serialises the query on start, and its
 * serialiser form-encodes a space as "+". A host that correctly sent %20 gets
 * its value rewritten to %2B, which then reads back as a literal plus. Find
 * AI's embedded agent greeted candidates with "What+are+you+looking+for?" in
 * front of the client for exactly this reason, and the host was already
 * encoding correctly — the damage happens here.
 *
 * It cannot be repaired downstream: after the round trip a space and a real
 * "+" are indistinguishable, so the value has to be read before the router
 * touches it. URLSearchParams decodes both %20 and "+" as a space, which is
 * the right reading of a query string under either convention.
 *
 * Only for values that are DISPLAYED verbatim. Anything the router owns should
 * still come from route.params.
 */
export const initialQueryParams: Record<string, string> = (() => {
  const out: Record<string, string> = {}
  try {
    new URLSearchParams(window.location.search).forEach((value, key) => {
      out[key] = value
    })
  } catch {
    // A malformed query string must not stop the app booting.
  }
  return out
})()

router.start()

if (storedOrg) {
  router.navigate(orgLandingRoute(), orgLandingParams(storedOrg), { replace: true })
} else if (initialPath === '/' || initialPath === '') {
  // On mobile, UserOrgSelector may not be mounted (temporary Drawer is closed),
  // so its auto-select effect won't fire. Redirect to /orgs so users can pick one.
  router.navigate('orgs', {}, { replace: true })
}

export function useApplicationRoute(): IApplicationRoute {
  const { route } = useRoute()
  return getApplicationRoute(route?.name)
}

export function getApplicationRoute(name?: string): IApplicationRoute {
  return routes.find(r => r.name === name) || NOT_FOUND_ROUTE
}

export default router
