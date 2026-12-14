import React, {
  FC,
  lazy,
  Suspense,
  useState,
  useEffect,
  useCallback,
  useMemo,
  useRef,
} from "react";
import Alert from "@mui/material/Alert";
import Box from "@mui/material/Box";
import Typography from "@mui/material/Typography";
import Chip from "@mui/material/Chip";
import Divider from "@mui/material/Divider";
import IconButton from "@mui/material/IconButton";
import TextField from "@mui/material/TextField";
import Button from "@mui/material/Button";
import Tooltip from "@mui/material/Tooltip";
import Select from "@mui/material/Select";
import CircularProgress from "@mui/material/CircularProgress";
import Menu from "@mui/material/Menu";
import MenuItem from "@mui/material/MenuItem";
import ListItemIcon from "@mui/material/ListItemIcon";
import ListItemText from "@mui/material/ListItemText";
import Dialog from "@mui/material/Dialog";
import DialogTitle from "@mui/material/DialogTitle";
import DialogContent from "@mui/material/DialogContent";
import DialogContentText from "@mui/material/DialogContentText";
import DialogActions from "@mui/material/DialogActions";
import Switch from "@mui/material/Switch";
import Autocomplete from "@mui/material/Autocomplete";
import ClickAwayListener from "@mui/material/ClickAwayListener";
import type { Theme } from "@mui/material";
import CloseIcon from "@mui/icons-material/Close";
import PlayArrow from "@mui/icons-material/PlayArrow";
import RestartAltIcon from "@mui/icons-material/RestartAlt";
import StopIcon from "@mui/icons-material/Stop";
import LaunchIcon from "@mui/icons-material/Launch";
import LinkIcon from "@mui/icons-material/Link";
import AccountTree from "@mui/icons-material/AccountTree";
import {
  TypesCodeAgentOverrides,
  TypesSandboxDisplay,
  TypesSandboxResourceOverrides,
  TypesSandboxRuntime,
  TypesSpecTaskStatus,
  TypesSpecTaskExecutionConfigUpdateRequest,
} from "../../api/api";
import ExternalAgentDesktopViewer from "../external-agent/ExternalAgentDesktopViewer";
import { useSandboxState } from "../external-agent/useSandboxState";
import DiffViewer from "./DiffViewer";
import TaskSessionPlaceholder from "./TaskSessionPlaceholder";
import PlanningDocumentsPlaceholder from "./PlanningDocumentsPlaceholder";
import {
  subscriptionRequirementFromTask,
  subscriptionRequirementMessage,
} from "./taskLaunchFailure";
import { getCSRFToken } from "../../utils/csrf";
import SpecTaskActionButtons from "./SpecTaskActionButtons";
import TaskAttachmentsPanel from "./TaskAttachmentsPanel";
import useSnackbar from "../../hooks/useSnackbar";
import useCodeAgentConfigChange from "../../hooks/useCodeAgentConfigChange";
import useAccount from "../../hooks/useAccount";
import useApi from "../../hooks/useApi";
import useRouter from "../../hooks/useRouter";
import { useOAuthFlow } from "../../hooks/useOAuthFlow";
import { useListOAuthProviders } from "../../services/oauthProvidersService";
import { findOAuthProviderForType, vcsScopesForProvider } from "../../utils/oauthProviders";
import { readResponseError } from "../../utils/responseError";
import { getBrowserLocale } from "../../hooks/useBrowserLocale";
import { deriveDisplaySettings, sandboxResolutionLabel } from "../../services/externalAgentDisplay";
import { useNativeDisplay } from "../../hooks/useNativeDisplay";
import { useStreaming } from "../../contexts/streaming";
import { useQueryClient, useMutation } from "@tanstack/react-query";
import {
  useGetSession,
  GET_SESSION_QUERY_KEY,
} from "../../services/sessionService";
import {
  useUpdateSpecTask,
  useSpecTask,
  useForegroundSpecTaskPRRefresh,
  useCloneGroups,
  useZedThreads,
  useSpecTasks,
  useProjectLabels,
  useAddLabel,
  useRemoveLabel,
  useGetSpecTaskExecutionConfig,
  useUpdateSpecTaskExecutionConfig,
  invalidateSpecTaskStatusQueries,
} from "../../services/specTaskService";
import {
  useGetProject,
  useGetProjectRepositories,
} from "../../services/projectService";
import { useMoveToBacklog } from "../../services/specTaskWorkflowService";
import { getUserById } from "../../services/userService";
import { restartSessionWithCheckIn } from "../../services/restartCheckInService";
import CloneTaskDialog from "../specTask/CloneTaskDialog";
import SpecTaskShareDialog from "./SpecTaskShareDialog";
import AssigneeSelector from "./AssigneeSelector";
import OrganizationUserAvatar, { resolveOrganizationUser } from "../widgets/OrganizationUserAvatar";
import CloneGroupProgressFull from "../specTask/CloneGroupProgress";
import ArchiveConfirmDialog from "./ArchiveConfirmDialog";
import { optimisticallyMarkSessionStarting } from "../../utils/optimisticSessionStarting";
import AgentChat from "../session/AgentChat";
import DesignReviewContent from "../spec-tasks/DesignReviewContent";
import SubagentsPanel from "../session/SubagentsPanel";
import { mergeStreamingInteraction } from "../session/subagentActivity";
import { getChatColors } from "../session/chatStyles";
import {
  appendWorkspaceReviewComments,
  type WorkspaceReviewComment,
} from "../workspace-inspector/workspaceReviewComments";
import CodeAgentExecutionControls from "../agent/CodeAgentExecutionControls";
import AgentToolsPicker from "../tools/AgentToolsPicker";
import SandboxStatusIndicator, {
  type SandboxIndicatorState,
} from "./SandboxStatusIndicator";
import SharePreviewSection from "./SharePreviewSection";
import SandboxBrowser from "./SandboxBrowser";
import SpecTaskLaunchWindow, {
  getSpecTaskLaunchPhase,
} from "./SpecTaskLaunchWindow";
import TaskChatMetadata from "./TaskChatMetadata";
import {
  Panel,
  Group as PanelGroup,
  Separator as PanelResizeHandle,
} from "react-resizable-panels";
import type { PanelImperativeHandle } from "react-resizable-panels";
import useIsBigScreen from "../../hooks/useIsBigScreen";
import useIsPhone from "../../hooks/useIsPhone";
import useLightTheme from "../../hooks/useLightTheme";
import {
  ArchiveRestore,
  ChartNoAxesCombined,
  MonitorPlay,
  PanelLeft,
  PanelRight,
  Wand2,
  Share,
  Flag,
  Trash2,
  Undo2,
} from "lucide-react";
import { buildTaskUsageQuery } from "../../utils/usageDateRange";
import SessionUsagePanel from "../usage/SessionUsagePanel";
import {
  ACTION_BUTTON_SX,
  NEUTRAL_ACTION_BUTTON_SX,
} from "../../styles/actionButtons";
import SpecTaskViewToolbar, {
  TaskView,
  ToolbarDensity,
} from "./SpecTaskViewToolbar";

import { getAutoOpenedSpecTasks, addAutoOpenedSpecTask } from "../../lib/specTaskAutoOpen";
import { loadPanelLayout, savePanelLayout } from "../../lib/panelLayoutStorage";
import {
  loadSpecTaskContentPanelOpen,
  resolveSpecTaskChatDefaultLayout,
  saveSpecTaskContentPanelOpen,
  shouldStartSpecTaskContentPanelCollapsed,
} from "./specTaskPanelLayout";
import {
  isSpecTaskTerminalToggleShortcut,
  loadSpecTaskTerminalDrawerState,
  saveSpecTaskTerminalDrawerState,
} from "./specTaskTerminalDrawerState";
import { useDesignReviews } from "../../services/designReviewService";
import {
  ACTIONABLE_PR_PROPOSAL_STATUSES,
  projectHasPullRequests,
  proposalsToReveal,
  useSpecTaskPRProposals,
} from "../../services/specTaskPRProposalService";
import PRProposalCard from "./PRProposalCard";
import CompletionRequestCard from "./CompletionRequestCard";
import MarkDoneDialog from "./MarkDoneDialog";
import {
  canMarkDone,
  completionRequestKey,
  openPullRequestCount,
} from "../../services/specTaskCompletionService";
import {
  isSpecTaskPlanningWorkspace,
  shouldLoadSpecTaskDesignReviews,
} from "./specTaskPlanningWorkspace";
import { SESSION_TYPE_TEXT } from "../../types";

const SpecTaskTerminalDrawer = lazy(() => import("./SpecTaskTerminalDrawer"));

const SPEC_TASK_CHAT_PANEL_IDS = ["spec-task-chat", "spec-task-content"] as const;
const SPEC_TASK_CHAT_LAYOUT_KEY = "helix.specTaskChat.layout";
const NO_WORKSPACE_REVIEW_COMMENTS: readonly WorkspaceReviewComment[] = [];
const taskToolbarIconButtonSx = {
  width: 30,
  height: 30,
  minWidth: 30,
  minHeight: 30,
  p: 0.75,
  flexShrink: 0,
  color: "text.secondary",
  "& svg": {
    width: 18,
    height: 18,
  },
  "&:hover": {
    color: "text.primary",
    backgroundColor: "action.hover",
  },
  '&[aria-pressed="true"]': {
    backgroundColor: "action.selected",
  },
} as const;

const taskDetailsSectionSx = {
  border: "1px solid",
  borderColor: "divider",
  borderRadius: 2,
  backgroundColor: "background.paper",
  p: 2,
} as const;

const taskDetailsTextSx = {
  color: (theme: Theme) => getChatColors(theme).assistantForeground,
  fontSize: "0.875rem",
  lineHeight: 1.625,
} as const;

const taskDetailsTextFieldSx = {
  "& .MuiInputBase-input": taskDetailsTextSx,
} as const;

type TaskTextField = "name" | "description";
type TaskTextSaveStatus = "idle" | "saving" | "saved" | "error";

interface SpecTaskDetailContentProps {
  taskId: string;
  initialView?: TaskView;
  /** Keep standalone task content inset while allowing sibling drawers to span the workspace. */
  padContent?: boolean;
  /** Replace route close with reversible content-panel collapse. */
  allowContentCollapse?: boolean;
  /** Poll GitHub while this task is visible. Disabled for read-only embeds. */
  enableForegroundPRRefresh?: boolean;
  onClose?: () => void;
  /** Called when task is archived - parent should close all tabs showing this task */
  onTaskArchived?: (taskId: string) => void;
  /**
   * Whether to sync the active view (chat/desktop/browser/changes/details) with the URL `view` query param.
   * Defaults to true. Set to false when this component is rendered inside a multi-panel container
   * (e.g. TabsView split-screen) where each panel must own its view independently — otherwise all
   * visible instances mirror the same URL param.
   */
  syncViewWithUrl?: boolean;
  /**
   * Hide everything that operates the TASK (accept, start/stop/restart the
   * desktop, the actions menu, the terminal). For embeds whose viewer may chat
   * and watch or drive the desktop but not manage the task — an embed key
   * cannot, so those controls would only fail.
   */
  hideControls?: boolean;
}

const URL_TASK_VIEWS: readonly TaskView[] = [
  "chat",
  "plan",
  "agents",
  "desktop",
  "browser",
  "changes",
  "files",
  "usage",
  "details",
];

// Views a restricted embed (?controls=0) never shows, even when asked for by
// URL: Usage exposes spend.
const CONTROL_VIEWS: readonly TaskView[] = ["usage"];

/** The view a `?view=` parameter selects, or undefined when it selects none. */
export const allowedUrlView = (view: string | undefined, hideControls: boolean): TaskView | undefined => {
  const known = !!view && (URL_TASK_VIEWS as readonly string[]).includes(view);
  if (!known) return undefined;
  if (hideControls && (CONTROL_VIEWS as readonly string[]).includes(view)) return undefined;
  return view as TaskView;
};

// What hideControls switches off on the view toolbar.
const embedControlOverrides = {
  showStart: false,
  showStop: false,
  showRestart: false,
  showKeepAlive: false,
  showUpload: false,
  showUsage: false,
  renderMenuItems: undefined,
  onToggleTerminal: undefined,
};

const SpecTaskDetailContent: FC<SpecTaskDetailContentProps> = ({
  taskId,
  initialView,
  padContent = false,
  allowContentCollapse = false,
  enableForegroundPRRefresh = true,
  onClose,
  onTaskArchived,
  syncViewWithUrl = true,
  hideControls = false,
}) => {
  const api = useApi();
  const snackbar = useSnackbar();
  const account = useAccount();
  const streaming = useStreaming();
  const updateSpecTask = useUpdateSpecTask();
  const updateExecutionConfig = useUpdateSpecTaskExecutionConfig(taskId);

  // Task-scoped tool grant. The project's list is the floor (shown locked in
  // the picker), so this only ever persists the extras.
  const handleAgentToolsChange = async (tools: string[]) => {
    try {
      await updateSpecTask.mutateAsync({ taskId, updates: { agent_tools: tools } });
      snackbar.success("Agent tools updated");
    } catch (err) {
      snackbar.error(err instanceof Error ? err.message : "Failed to update agent tools");
    }
  };
  const autoSaveSpecTask = useUpdateSpecTask();
  const moveToBacklogMutation = useMoveToBacklog(taskId);
  const queryClient = useQueryClient();
  const router = useRouter();

  // OAuth flow is needed when a user lacks the repository provider connection.
  const { startOAuthFlow } = useOAuthFlow();
  const { data: oauthProviders } = useListOAuthProviders();

  // Use md breakpoint (900px) to enable split view on tablets
  const isBigScreen = useIsBigScreen({ breakpoint: "md" });
  const isPhone = useIsPhone();
  const lightTheme = useLightTheme();
  const savedSpecTaskChatLayout = loadPanelLayout(
    SPEC_TASK_CHAT_LAYOUT_KEY,
    SPEC_TASK_CHAT_PANEL_IDS,
  );
  const lastExpandedContentSizeRef = useRef(
    savedSpecTaskChatLayout?.["spec-task-content"] ?? 50,
  );

  // Fetch task data
  const { data: task } = useSpecTask(taskId, {
    enabled: !!taskId,
    refetchInterval: 2300, // 2.3s - prime to avoid sync with other polling
  });
  const planningWorkspace = isSpecTaskPlanningWorkspace(task?.status);
  const loadDesignReviews = shouldLoadSpecTaskDesignReviews(
    task?.status,
    task?.design_docs_pushed_at,
  );
  const { data: designReviewsData } = useDesignReviews(loadDesignReviews ? taskId : "");
  const designReviews = designReviewsData?.reviews || [];
  const latestDesignReview =
    designReviews.find((review) => review.status !== "superseded") || designReviews[0];
  useForegroundSpecTaskPRRefresh(
    taskId,
    enableForegroundPRRefresh && task?.status === TypesSpecTaskStatus.TaskStatusPullRequest,
  );
  const isHeadless = task?.sandbox_runtime === TypesSandboxRuntime.SandboxRuntimeHeadlessUbuntu;
  const { data: currentExecutionConfig } = useGetSpecTaskExecutionConfig(
    taskId,
    !!task,
  );
  const { data: projectTasks = [] } = useSpecTasks({
    projectId: task?.project_id,
    withDependsOn: true,
    enabled: !!task?.project_id,
  });

  const { data: taskAuthor } = getUserById(task?.created_by || "", !!task?.created_by);
  const authorDisplay =
    taskAuthor?.full_name ||
    taskAuthor?.username ||
    taskAuthor?.email ||
    task?.created_by;

  // Label state
  const { data: projectLabels = [] } = useProjectLabels(
    task?.project_id || "",
  );
  const addLabelMutation = useAddLabel();
  const removeLabelMutation = useRemoveLabel();
  const [labelInput, setLabelInput] = useState("");

  // Fetch zed threads for thread switching
  const { data: zedThreadsData } = useZedThreads(taskId);

  // Fetch project and repositories to get default branch
  const { data: project } = useGetProject(
    task?.project_id || "",
    !!task?.project_id,
  );
  const { data: projectRepositories = [] } = useGetProjectRepositories(
    task?.project_id || "",
    !!task?.project_id,
  );

  const primaryRepository = useMemo(
    () => projectRepositories.find(
      (r) => r.id === project?.default_repo_id,
    ),
    [projectRepositories, project?.default_repo_id],
  );

  const defaultBranchName = useMemo(() => {
    return primaryRepository?.default_branch || "main";
  }, [primaryRepository?.default_branch]);

  // Name and description edit independently and save when focus leaves the field.
  const [editingTextField, setEditingTextField] =
    useState<TaskTextField | null>(null);
  const [editFormData, setEditFormData] = useState({
    name: "",
    description: "",
  });
  const [textSaveStatus, setTextSaveStatus] = useState<
    Record<TaskTextField, TaskTextSaveStatus>
  >({ name: "idle", description: "idle" });
  const textSaveInFlightRef = useRef<Set<TaskTextField>>(new Set());

  // Name and description are task metadata, so their editability should not
  // depend on the task's workflow stage.
  const isTaskDetailsEditable = Boolean(task && !task.archived);

  useEffect(() => {
    if (editingTextField) return;
    setEditFormData({
      name: task?.user_short_title || task?.name || "",
      description: task?.description || task?.original_prompt || "",
    });
  }, [
    editingTextField,
    task?.user_short_title,
    task?.name,
    task?.description,
    task?.original_prompt,
  ]);

  const [assigneeAnchorEl, setAssigneeAnchorEl] = useState<HTMLElement | null>(null);
  const orgMembers = account.organizationTools.organization?.memberships || [];
  const assignedUser = resolveOrganizationUser(task?.assignee_id, orgMembers, account.user);
  const autoApprover = resolveOrganizationUser(
    task?.auto_approve_pull_requests_by,
    orgMembers,
    account.user,
  );

  // Start planning state - prevents double-click
  const [isStartingPlanning, setIsStartingPlanning] = useState(false);

  // Chat panel collapse state - when true, uses mobile-style tab layout even on desktop
  const [chatCollapsed, setChatCollapsed] = useState(false);
  const contentPanelRef = useRef<PanelImperativeHandle>(null);
  const collapseContentAfterSplitRef = useRef(false);
  const [contentPanelPreference, setContentPanelPreference] = useState(() => ({
    taskId,
    open: loadSpecTaskContentPanelOpen(taskId),
  }));
  const contentPanelPreferenceOpen = contentPanelPreference.taskId === taskId
    ? contentPanelPreference.open
    : loadSpecTaskContentPanelOpen(taskId);
  const preferredContentCollapsed = shouldStartSpecTaskContentPanelCollapsed({
    allowContentCollapse,
    collapseAfterSplit: false,
    isHeadless,
    isPlanningWorkspace: planningWorkspace,
    preferenceOpen: contentPanelPreferenceOpen,
  });
  const [contentPanelCollapseState, setContentPanelCollapseState] = useState(() => ({
    taskId,
    isHeadless,
    planningWorkspace,
    preferenceOpen: contentPanelPreferenceOpen,
    collapsed: preferredContentCollapsed,
  }));
  const collapseStateMatchesTask =
    contentPanelCollapseState.taskId === taskId &&
    contentPanelCollapseState.isHeadless === isHeadless &&
    contentPanelCollapseState.planningWorkspace === planningWorkspace &&
    contentPanelCollapseState.preferenceOpen === contentPanelPreferenceOpen;
  const contentCollapsed = collapseStateMatchesTask
    ? contentPanelCollapseState.collapsed
    : preferredContentCollapsed;
  const setContentCollapsed = (collapsed: boolean) => {
    setContentPanelCollapseState({
      taskId,
      isHeadless,
      planningWorkspace,
      preferenceOpen: contentPanelPreferenceOpen,
      collapsed,
    });
  };

  useEffect(() => {
    setContentCollapsed(preferredContentCollapsed);
  }, [
    allowContentCollapse,
    contentPanelPreferenceOpen,
    isHeadless,
    planningWorkspace,
    preferredContentCollapsed,
    taskId,
  ]);

  const [terminalDrawerState, setTerminalDrawerState] = useState(() =>
    loadSpecTaskTerminalDrawerState(taskId),
  );
  const terminalChatAppendSequence = useRef(0);
  const [terminalChatAppend, setTerminalChatAppend] = useState<{
    text: string;
    sequence: number;
  } | null>(null);

  useEffect(() => {
    setTerminalDrawerState(loadSpecTaskTerminalDrawerState(taskId));
    terminalChatAppendSequence.current = 0;
    setTerminalChatAppend(null);
  }, [taskId]);

  const toggleTerminalDrawer = useCallback(() => {
    setTerminalDrawerState((current) => {
      const next = { ...current, open: !current.open };
      saveSpecTaskTerminalDrawerState(taskId, next);
      return next;
    });
  }, [taskId]);

  const setTerminalDrawerHeight = useCallback((height: number) => {
    setTerminalDrawerState((current) => {
      const next = { ...current, height };
      saveSpecTaskTerminalDrawerState(taskId, next);
      return next;
    });
  }, [taskId]);

  const closeTerminalDrawer = useCallback(() => {
    setTerminalDrawerState((current) => {
      const next = { ...current, open: false };
      saveSpecTaskTerminalDrawerState(taskId, next);
      return next;
    });
  }, [taskId]);

  const copyTerminalSelectionToChat = useCallback((text: string) => {
    terminalChatAppendSequence.current += 1;
    setTerminalChatAppend({
      text,
      sequence: terminalChatAppendSequence.current,
    });
  }, []);

  const terminalChatAppendText = terminalChatAppend
    ? terminalChatAppend.text + "#" + terminalChatAppend.sequence
    : undefined;

  const handleAgentModelChange = useCodeAgentConfigChange(updateExecutionConfig.mutateAsync);
  const updatePhaseAgentConfig = async (
    phase: NonNullable<TypesSpecTaskExecutionConfigUpdateRequest["phase"]>,
    codeAgentConfig: NonNullable<typeof task>["code_agent_config"],
  ) => {
    if (!codeAgentConfig) return;
    const result = await updateExecutionConfig.mutateAsync({
      phase,
      code_agent_config: codeAgentConfig,
    });
    snackbar.success(
      result.agent_thread_restarted
        ? "Agent updated on a fresh thread"
        : `${phase === "planning" ? "Planning" : "Implementation"} agent updated`,
    );
  };

  const handleSandboxResourcesChange = useCallback(async (sandboxResourceOverrides: TypesSandboxResourceOverrides) => {
    const result = await updateExecutionConfig.mutateAsync({
      sandbox_resource_overrides: sandboxResourceOverrides,
    });
    snackbar.success(
      result?.sandbox_resources_applied
        ? "Running sandbox resized"
        : "Sandbox size will apply when the task starts",
    );
  }, [updateExecutionConfig, snackbar]);

  const nativeDisplay = useNativeDisplay();
  const displayResolution = task?.sandbox_display?.resolution;
  const displaySettings = useMemo(
    () => deriveDisplaySettings({ resolution: displayResolution }, nativeDisplay),
    [displayResolution, nativeDisplay],
  );

  // Check the task-owned execution config for Claude subscription credentials.

  // On mobile, 'chat' is a separate tab; on desktop, chat is always visible
  // Initialize from URL query param 'view' if present (only when syncing with URL)
  const getInitialView = (): TaskView => {
    if (!syncViewWithUrl) {
      return initialView || "desktop";
    }
    const urlView = allowedUrlView(router.params.view, hideControls);
    if (urlView) {
      return urlView;
    }
    // On mobile (below md breakpoint / 900px), default to chat view
    // since the desktop stream is less useful on small screens.
    // This matches the breakpoint used for split-view switching (isBigScreen).
    const isMobile = window.matchMedia("(max-width: 899.95px)").matches;
    return isMobile ? "chat" : "desktop";
  };
  const [currentView, setCurrentView] = useState<TaskView>(getInitialView);
  const planningDefaultAppliedForTaskRef = useRef<string | null>(null);
  const [clientUniqueId, setClientUniqueId] = useState<string>("");

  // Sync currentView with URL query param (only when syncing with URL).
  // When rendered inside a multi-panel container (split-screen), this sync is
  // disabled so each panel owns its own view independently.
  useEffect(() => {
    if (!syncViewWithUrl) return;
    const urlView = allowedUrlView(router.params.view, hideControls);
    if (urlView && urlView !== currentView) {
      setCurrentView(urlView);
    }
  }, [router.params.view, syncViewWithUrl, hideControls]);

  // Update URL when view changes (only when syncing with URL)
  const handleViewChange = useCallback(
    (newView: TaskView | null) => {
      if (newView && newView !== currentView) {
        setCurrentView(newView);
        if (syncViewWithUrl) {
          router.mergeParams({ view: newView });
        }
      }
    },
    [currentView, router, syncViewWithUrl],
  );

  const rememberContentPanelOpen = (open: boolean) => {
    if (!allowContentCollapse) return;
    setContentPanelPreference((current) => (
      current.taskId === taskId && current.open === open
        ? current
        : { taskId, open }
    ));
    saveSpecTaskContentPanelOpen(taskId, open);
  };

  const collapseContentPanel = () => {
    rememberContentPanelOpen(false);
    if (chatCollapsed) {
      collapseContentAfterSplitRef.current = true;
      setContentCollapsed(true);
      setChatCollapsed(false);
      return;
    }
    const currentSize = contentPanelRef.current?.getSize().asPercentage;
    if (currentSize && currentSize > 0) {
      lastExpandedContentSizeRef.current = currentSize;
    }
    contentPanelRef.current?.collapse();
  };

  const showContentPanel = () => {
    const panel = contentPanelRef.current;
    if (!panel) return;
    rememberContentPanelOpen(true);
    if (isHeadless) handleViewChange(planningWorkspace ? "plan" : "changes");
    const restoredSize = lastExpandedContentSizeRef.current || 50;
    panel.expand();
    panel.resize(`${restoredSize}%`);
  };


  // Design review state
  const [docViewerOpen, setDocViewerOpen] = useState(false);
  const [implementationReviewMessageSent, setImplementationReviewMessageSent] =
    useState(false);

  // Session restart state
  const [restartConfirmOpen, setRestartConfirmOpen] = useState(false);
  const [isRestarting, setIsRestarting] = useState(false);

  // Session stop state
  const [stopConfirmOpen, setStopConfirmOpen] = useState(false);
  const [isStopping, setIsStopping] = useState(false);
  const [isStarting, setIsStarting] = useState(false);

  // Just Do It mode state
  const [justDoItMode, setJustDoItMode] = useState(false);
  const [updatingJustDoIt, setUpdatingJustDoIt] = useState(false);

  // File upload state
  const fileInputRef = useRef<HTMLInputElement>(null);
  const [isUploading, setIsUploading] = useState(false);

  // (auto-open tracking is handled by sessionStorage so it persists across page refreshes)

  const [markDoneOpen, setMarkDoneOpen] = useState(false);
  // Clone dialog state
  const [showCloneDialog, setShowCloneDialog] = useState(false);
  const [selectedCloneGroupId, setSelectedCloneGroupId] = useState<
    string | null
  >(null);

  // Archive state
  const [archiveConfirmOpen, setArchiveConfirmOpen] = useState(false);
  const [isArchiving, setIsArchiving] = useState(false);
  const [isUnarchiving, setIsUnarchiving] = useState(false);

  // Public design docs state
  const [isPublicDesignDocs, setIsPublicDesignDocs] = useState(
    task?.public_design_docs ?? false,
  );
  const [updatingPublic, setUpdatingPublic] = useState(false);
  const [shareDialogOpen, setShareDialogOpen] = useState(false);

  // Sync public state when task data changes
  useEffect(() => {
    if (task?.public_design_docs !== undefined) {
      setIsPublicDesignDocs(task.public_design_docs);
    }
  }, [task?.public_design_docs]);

  // Points at the unauthenticated, server-rendered public viewer
  // (subRouter route GET /api/v1/spec-tasks/{id}/view). The /api/v1 prefix is
  // required — without it the URL hits the SPA and forces an OIDC login.
  const publicLink = `${window.location.origin}/api/v1/spec-tasks/${taskId}/view`;

  const handlePublicToggle = async (
    event: React.ChangeEvent<HTMLInputElement>,
  ) => {
    const newValue = event.target.checked;
    setUpdatingPublic(true);
    try {
      await api.getApiClient().v1SpecTasksUpdate(taskId, {
        public_design_docs: newValue,
      });
      setIsPublicDesignDocs(newValue);
      snackbar.success(
        newValue ? "Design docs are now public" : "Design docs are now private",
      );
    } catch (err: any) {
      snackbar.error(err.message || "Failed to update visibility");
    } finally {
      setUpdatingPublic(false);
    }
  };

  // Fetch clone groups where this task was the source
  const { data: cloneGroups } = useCloneGroups(taskId);

  const currentTaskDependencies = useMemo(
    () =>
      projectTasks.find((projectTask) => projectTask.id === task?.id)
        ?.depends_on ||
      task?.depends_on ||
      [],
    [projectTasks, task?.id, task?.depends_on],
  );

  // Check if task is completed/merged - container is shut down so desktop view won't work
  const isTaskCompleted = task?.status === "done" || task?.merged_to_main;

  // Check if task is archived/rejected - container is shut down so desktop view won't work
  const isTaskArchived = task?.archived;

  // Check if task can be moved to backlog (not in backlog or queued)
  const isQueued =
    task?.status === "queued_implementation" ||
    task?.status === "queued_spec_generation" ||
    task?.status === "spec_approved";
  const canMoveToBacklog =
    task && !isQueued && task.status !== "backlog" && !isTaskArchived;

  // Thread selection state for switching between planning and implementation threads
  const [selectedThreadSessionId, setSelectedThreadSessionId] = useState<
    string | null
  >(null);

  // Get the active session ID - keep it available for chat history even when task is completed
  const activeSessionId = selectedThreadSessionId || task?.planning_session_id;

  // A stale implementation URL (for example ?view=changes) is common when a
  // headless task moves back into planning. Default the newly opened task to
  // its plan once, while still allowing the user to select Diff or Files.
  useEffect(() => {
    if (!task?.id || !isHeadless || !planningWorkspace) return;
    if (planningDefaultAppliedForTaskRef.current === task.id) return;
    planningDefaultAppliedForTaskRef.current = task.id;
    if (currentView === "plan") return;
    setCurrentView("plan");
    if (syncViewWithUrl) router.mergeParams({ view: "plan" });
  }, [currentView, isHeadless, planningWorkspace, syncViewWithUrl, task?.id]);

  useEffect(() => {
    if (!isHeadless || currentView !== "desktop") return;
    const nextView: TaskView = planningWorkspace
      ? "plan"
      : activeSessionId
        ? "changes"
        : "details";
    setCurrentView(nextView);
    if (syncViewWithUrl) router.mergeParams({ view: nextView });
  }, [activeSessionId, currentView, isHeadless, planningWorkspace, syncViewWithUrl]);
  const [workspaceCommentsBySession, setWorkspaceCommentsBySession] = useState<
    Record<string, WorkspaceReviewComment[]>
  >({});
  const activeWorkspaceComments = activeSessionId
    ? workspaceCommentsBySession[activeSessionId] || NO_WORKSPACE_REVIEW_COMMENTS
    : NO_WORKSPACE_REVIEW_COMMENTS;
  const upsertWorkspaceComment = useCallback((comment: WorkspaceReviewComment) => {
    if (!activeSessionId) return;
    setWorkspaceCommentsBySession((current) => {
      const existing = current[activeSessionId] || [];
      return {
        ...current,
        [activeSessionId]: [...existing.filter((entry) => entry.id !== comment.id), comment],
      };
    });
  }, [activeSessionId]);
  const removeWorkspaceComment = useCallback((commentId: string) => {
    if (!activeSessionId) return;
    setWorkspaceCommentsBySession((current) => ({
      ...current,
      [activeSessionId]: (current[activeSessionId] || []).filter((entry) => entry.id !== commentId),
    }));
  }, [activeSessionId]);
  const clearWorkspaceComments = useCallback(() => {
    if (!activeSessionId) return;
    setWorkspaceCommentsBySession((current) => ({ ...current, [activeSessionId]: [] }));
  }, [activeSessionId]);

  useEffect(() => {
    const handleTerminalShortcut = (event: KeyboardEvent) => {
      if (!activeSessionId || !isSpecTaskTerminalToggleShortcut(event)) return;
      event.preventDefault();
      event.stopPropagation();
      setTerminalDrawerState((current) => {
        const next = { ...current, open: !current.open };
        saveSpecTaskTerminalDrawerState(taskId, next);
        return next;
      });
    };
    window.addEventListener("keydown", handleTerminalShortcut);
    return () => window.removeEventListener("keydown", handleTerminalShortcut);
  }, [activeSessionId, taskId]);

  // Track sandbox/desktop state for stop/start buttons
  const {
    isRunning: isDesktopRunning,
    isPaused: isDesktopPaused,
    isStarting: isDesktopStarting,
    hasDesktopLifecycleState,
  } = useSandboxState(activeSessionId || "");

  const launchPhase = getSpecTaskLaunchPhase({
    status: task?.status,
    queueReason: task?.queue_reason,
    activeSessionId,
    hasDesktopLifecycleState,
  });

  // When the task is queued for planning, the backend hasn't created the session yet (or the
  // planning_session_id still points to a previously-stopped session). In either case, suppress
  // the "paused/stopped" UI and treat the desktop as starting so the user sees "Starting Desktop"
  // immediately after clicking "Start Planning" rather than a confusing flash of the stopped state.
  const isQueuedForPlanning = task?.status === "queued_spec_generation";
  const effectiveIsDesktopPaused = isDesktopPaused && !isQueuedForPlanning;
  const sandboxIndicatorState: SandboxIndicatorState = isDesktopRunning
    ? "running"
    : isDesktopStarting
      ? "starting"
      : "stopped";

  // Keep session events flowing while either the chat or agents view is visible.
  const shouldSubscribeToSession = isBigScreen
    ? !chatCollapsed || currentView === "agents"
    : currentView === "chat" || currentView === "agents";

  useEffect(() => {
    if (activeSessionId && shouldSubscribeToSession) {
      streaming.setCurrentSessionId(activeSessionId);
    } else {
      // Clear subscription when chat is hidden to disconnect WebSocket
      streaming.setCurrentSessionId(null);
    }
  }, [activeSessionId, shouldSubscribeToSession]);

  // Optimistic UI hook fired the moment the user hits Send: flips the cached
  // session config to external_agent_status="starting" so a paused desktop
  // shows the spinner immediately instead of waiting up to 3s for the next
  // session poll. Polling reconciles to the authoritative backend value.
  const handleWillSend = useCallback(() => {
    if (!activeSessionId) return;
    optimisticallyMarkSessionStarting(queryClient, activeSessionId);
  }, [queryClient, activeSessionId]);

  const sendWorkspaceComment = async (comment: WorkspaceReviewComment) => {
    if (!activeSessionId) {
      throw new Error("No active agent session");
    }
    const startedAt = Date.now();
    const promptMessage = appendWorkspaceReviewComments("", [comment]);
    handleWillSend();
    const session = await streaming.NewInference({
      type: SESSION_TYPE_TEXT,
      message: promptMessage,
      sessionId: activeSessionId,
      interrupt: true,
    });
    const interactions = session.interactions || [];
    const sentInteraction = [...interactions].reverse().find(
      (interaction) => interaction.prompt_message === promptMessage,
    );
    return {
      sessionId: activeSessionId,
      interactionId: sentInteraction?.id,
      promptMessage,
      startedAt,
    };
  };

  // Default to appropriate view based on session state and screen size
  useEffect(() => {
    if (activeSessionId && currentView === "details") {
      // If there's an active session and we're on details, switch to appropriate view
      // Planning keeps chat visible beside the plan; implementation opens its live workspace.
      const newView = planningWorkspace
        ? "plan"
        : isBigScreen
          ? (isHeadless ? "changes" : "desktop")
          : "chat";
      setCurrentView(newView);
      if (syncViewWithUrl) {
        router.mergeParams({ view: newView });
      }
    } else if (!activeSessionId && currentView !== "details") {
      // If no active session, switch to details view
      setCurrentView("details");
      if (syncViewWithUrl) {
        router.mergeParams({ view: "details" });
      }
    }
  }, [activeSessionId, isBigScreen, isHeadless, planningWorkspace]);

  // Browser is an implementation preview. A bookmarked Browser URL should not
  // leave planning on a hidden tab with content that cannot be useful yet.
  useEffect(() => {
    if (!planningWorkspace || currentView !== "browser") return;
    setCurrentView("plan");
    if (syncViewWithUrl) {
      router.mergeParams({ view: "plan" });
    }
  }, [currentView, planningWorkspace, syncViewWithUrl]);

  // Fetch session data
  const { data: sessionResponse } = useGetSession(activeSessionId || "", {
    enabled: !!activeSessionId,
    refetchInterval: 3000,
  });
  const sessionData = sessionResponse?.data;
  const subagentInteractions = mergeStreamingInteraction(
    sessionData?.interactions || [],
    activeSessionId ? streaming.currentResponses.get(activeSessionId) : undefined,
  );

  // Keep the streamed Zed desktop foregrounded on the thread of the session the
  // user is actually viewing. A spec task can have multiple sessions/threads
  // sharing ONE desktop; the chat panel and message routing are session-scoped,
  // but selecting a thread previously only re-bound the chat panel — nothing told
  // the desktop to open that session's thread. So the desktop could show one
  // thread while messages went to another ("opened != sent-to") with no session
  // switch. Driving this off the derived activeSessionId covers both thread
  // selectors and initial mount. Backend no-ops (and never auto-starts a
  // container) when the desktop isn't connected. See
  // design/2026-06-22-zed-open-thread-send-mismatch.md.
  const foregroundThread = useMutation({
    mutationFn: (sessionId: string) =>
      api.getApiClient().v1SessionsForegroundThreadCreate(sessionId),
  });
  const isSessionPaused = !!sessionData?.config?.paused;
  useEffect(() => {
    if (!activeSessionId) return;
    if (!isDesktopRunning) return; // nothing to foreground; also avoids waking a stopped desktop
    if (isSessionPaused) return;
    // foregroundThread.mutate is a stable React Query fn; per frontend/CLAUDE.md
    // the dependency array carries only the primitives that should retrigger this.
    foregroundThread.mutate(activeSessionId);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeSessionId, isDesktopRunning, isSessionPaused]);

  const taskMetadataError =
    typeof task?.metadata?.error === "string" ? task.metadata.error : "";

  // A launch refused for a missing subscription is not retryable: send the user
  // to the provider login instead of offering a start button that fails again.
  const subscriptionRequirement = subscriptionRequirementFromTask(
    task?.metadata as Record<string, unknown> | undefined,
  );
  const desktopStartupMessage = subscriptionRequirement
    ? subscriptionRequirementMessage(subscriptionRequirement)
    : taskMetadataError;
  const connectSubscriptionLabel = subscriptionRequirement
    ? `Connect ${subscriptionRequirement.label}`
    : undefined;
  const connectSubscription = useCallback(() => {
    const organizationId = project?.organization_id;
    if (organizationId) router.navigate("org_providers", { org_id: organizationId });
  }, [project?.organization_id, router]);

  // Sync justDoItMode when task changes
  useEffect(() => {
    if (task?.just_do_it_mode !== undefined) {
      setJustDoItMode(task.just_do_it_mode);
    }
  }, [task?.just_do_it_mode]);

  const getPriorityColor = (priority: string) => {
    switch (priority?.toLowerCase()) {
      case "critical":
        return "error";
      case "high":
        return "warning";
      case "medium":
        return "info";
      case "low":
        return "success";
      default:
        return "default";
    }
  };

  const getStatusColor = (status: string) => {
    switch (status) {
      case "spec_approved":
      case "implementation_complete":
      case "completed":
        return "success";
      case "in_progress":
      case "spec_generation":
      case "implementation_in_progress":
        return "primary";
      case "spec_review":
        return "warning";
      case "backlog":
        return "default";
      default:
        return "default";
    }
  };

  const formatStatus = (status: string) => {
    return status
      ?.split("_")
      .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
      .join(" ");
  };

  const handleStartPlanning = async () => {
    if (!task?.id || isStartingPlanning) return;

    setIsStartingPlanning(true);
    try {
      const { keyboardLayout, timezone, languages, isOverridden } = getBrowserLocale();
      const queryParams = new URLSearchParams();
      if (keyboardLayout) queryParams.set("keyboard", keyboardLayout);
      if (timezone) queryParams.set("timezone", timezone);
      if (languages) queryParams.set("languages", languages);
      const queryString = queryParams.toString();
      const url = `/api/v1/spec-tasks/${task.id}/start-planning${queryString ? `?${queryString}` : ""}`;

      const csrfToken = getCSRFToken();
      const response = await fetch(url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          ...(csrfToken && { "X-CSRF-Token": csrfToken }),
        },
        credentials: "include",
      });
      if (!response.ok) {
        const errorData = await readResponseError(response);
        // Open the matching provider connection flow on OAuth enforcement.
        if (
          response.status === 422 &&
          errorData?.error === "oauth_required"
        ) {
          const providerType = errorData?.provider_type === "gitlab" ? "gitlab" : "github";
          const providerName = providerType === "gitlab" ? "GitLab" : "GitHub";
          const oauthProvider = findOAuthProviderForType(oauthProviders, providerType);
          if (oauthProvider?.id) {
            snackbar.info(`Connect ${providerName} to start planning this task.`);
            startOAuthFlow({
              providerId: oauthProvider.id,
              scopes: vcsScopesForProvider(oauthProvider.type, oauthProvider.name),
              onSuccess: () => {
                snackbar.success(
                  `${providerName} connected. Click Start Planning again to continue.`,
                );
              },
              onError: (oauthError) => {
                snackbar.error(`${providerName} connection failed: ${oauthError}`);
              },
            });
          } else {
            // No GitHub provider is configured system-wide. The backend's
            // error message is PR-centric and actionless for this user, so
            // override it with admin-direction guidance.
            snackbar.error(
              `${providerName} OAuth is not configured on this Helix instance. Ask your administrator to set it up before starting planning.`,
            );
          }
          return;
        }
        throw new Error(
          errorData.message ||
            errorData.error ||
            `Failed to start planning: ${response.statusText || `HTTP ${response.status}`}`,
        );
      }

      snackbar.success("Planning started! Agent session will begin shortly.");
      handleViewChange(isHeadless ? "changes" : "desktop");
    } catch (err: any) {
      console.error("Failed to start planning:", err);
      snackbar.error(
        err?.message || "Failed to start planning. Please try again.",
      );
    } finally {
      setIsStartingPlanning(false);
    }
  };

  // Handle session restart
  const handleRestartSession = useCallback(async () => {
    if (!activeSessionId || isRestarting) return;

    setIsRestarting(true);
    setRestartConfirmOpen(false);

    // Show the spinner on the very next render rather than waiting up to 3s for
    // the next useSandboxState poll. The backend writes the same "restarting"
    // status synchronously before it tears the container down, so the poll that
    // follows agrees with this patch. force: true because the desktop is
    // running right now — the helper's default idle guard would skip the write.
    optimisticallyMarkSessionStarting(queryClient, activeSessionId, {
      status: "restarting",
      force: true,
    });

    try {
      snackbar.info("Restarting agent session...");
      // The restart-agent endpoint recreates the desktop while preserving the
      // thread, then the normal prompt queue delivers the progress check-in.
      const result = await restartSessionWithCheckIn(
        api.getApiClient(),
        activeSessionId,
      );
      queryClient.invalidateQueries({
        queryKey: GET_SESSION_QUERY_KEY(activeSessionId),
      });
      if (result.status === "failed") {
        snackbar.warning(
          "Session restarted, but the progress summary could not be requested. Send a message to continue.",
        );
      } else {
        snackbar.success(
          "Session restarted. Progress summary requested.",
        );
      }
    } catch (err: any) {
      console.error("Failed to restart session:", err);
      // Drop the optimistic "restarting" value so the UI falls back to the real
      // (paused) state with the error, instead of a spinner that never resolves.
      queryClient.invalidateQueries({
        queryKey: GET_SESSION_QUERY_KEY(activeSessionId),
      });
      snackbar.error(err?.message || "Failed to restart session");
    } finally {
      setIsRestarting(false);
    }
  }, [activeSessionId, isRestarting, api, snackbar, queryClient]);

  // The desktop size is fixed when the container starts, so changing it on a
  // running desktop asks before restarting rather than silently doing nothing.
  const [pendingSandboxDisplay, setPendingSandboxDisplay] = useState<TypesSandboxDisplay | null>(null);
  const saveSandboxDisplay = useCallback(async (sandboxDisplay: TypesSandboxDisplay) => {
    await updateExecutionConfig.mutateAsync({ sandbox_display: sandboxDisplay });
  }, [updateExecutionConfig]);
  const handleSandboxDisplayChange = useCallback(async (sandboxDisplay: TypesSandboxDisplay) => {
    if (isDesktopRunning) {
      setPendingSandboxDisplay(sandboxDisplay);
      return;
    }
    try {
      await saveSandboxDisplay(sandboxDisplay);
      snackbar.success(`Display set to ${sandboxResolutionLabel(sandboxDisplay, nativeDisplay)}; applies when the desktop starts`);
    } catch (err: any) {
      snackbar.error(err?.message || "Failed to update display");
    }
  }, [isDesktopRunning, saveSandboxDisplay, snackbar, nativeDisplay]);
  const applyPendingSandboxDisplay = useCallback(async (restartNow: boolean) => {
    if (!pendingSandboxDisplay) return;
    const sandboxDisplay = pendingSandboxDisplay;
    setPendingSandboxDisplay(null);
    try {
      await saveSandboxDisplay(sandboxDisplay);
    } catch (err: any) {
      snackbar.error(err?.message || "Failed to update display");
      return;
    }
    if (restartNow) {
      await handleRestartSession();
    } else {
      snackbar.success(`Display set to ${sandboxResolutionLabel(sandboxDisplay, nativeDisplay)}; applies on the next desktop restart`);
    }
  }, [pendingSandboxDisplay, saveSandboxDisplay, handleRestartSession, snackbar, nativeDisplay]);

  // Handle session stop
  const handleStopSession = useCallback(async () => {
    if (!activeSessionId || isStopping) return;

    setIsStopping(true);
    setStopConfirmOpen(false);

    try {
      snackbar.info("Stopping desktop...");
      await api
        .getApiClient()
        .v1SessionsStopExternalAgentDelete(activeSessionId);
      queryClient.invalidateQueries({
        queryKey: GET_SESSION_QUERY_KEY(activeSessionId),
      });
      snackbar.success("Desktop stopped");
    } catch (err: any) {
      console.error("Failed to stop session:", err);
      snackbar.error(err?.message || "Failed to stop desktop");
    } finally {
      setIsStopping(false);
    }
  }, [activeSessionId, isStopping, api, snackbar, queryClient]);

  // Handle session start (resume from stopped state)
  const handleStartSession = useCallback(async () => {
    if (!activeSessionId || isStarting) return;

    setIsStarting(true);

    try {
      snackbar.info("Starting desktop...");
      await api.getApiClient().v1SessionsResumeCreate(activeSessionId);
      queryClient.invalidateQueries({
        queryKey: GET_SESSION_QUERY_KEY(activeSessionId),
      });
      snackbar.success("Desktop started");
    } catch (err: any) {
      console.error("Failed to start session:", err);
      snackbar.error(err?.message || "Failed to start desktop");
    } finally {
      setIsStarting(false);
    }
  }, [activeSessionId, isStarting, api, snackbar, queryClient]);

  // Toggle keep alive (prevent auto-idle-shutdown)
  const handleToggleKeepAlive = useCallback(async () => {
    if (!task?.id) return;

    const newValue = !task.keep_alive;
    try {
      await updateSpecTask.mutateAsync({
        taskId: task.id,
        updates: { keep_alive: newValue },
      });
      snackbar.success(
        newValue
          ? "Keep Alive enabled — container won't auto-sleep"
          : "Keep Alive disabled — container will auto-sleep when idle",
      );
    } catch (err) {
      console.error("Failed to toggle Keep Alive:", err);
      snackbar.error("Failed to toggle Keep Alive");
    }
  }, [task?.id, task?.keep_alive, updateSpecTask, snackbar]);

  // Toggle Just Do It mode
  const handleToggleJustDoIt = useCallback(async () => {
    if (!task?.id || updatingJustDoIt) return;

    const newValue = !justDoItMode;
    setUpdatingJustDoIt(true);

    try {
      await updateSpecTask.mutateAsync({
        taskId: task.id,
        updates: { just_do_it_mode: newValue },
      });
      setJustDoItMode(newValue);
      snackbar.success(
        newValue ? "Just Do It mode enabled" : "Just Do It mode disabled",
      );
    } catch (err) {
      console.error("Failed to update Just Do It mode:", err);
      snackbar.error("Failed to update Just Do It mode");
    } finally {
      setUpdatingJustDoIt(false);
    }
  }, [task?.id, justDoItMode, updatingJustDoIt, updateSpecTask, snackbar]);

  const handleAssigneeChange = useCallback(
    async (userId: string | null) => {
      if (!task?.id || updateSpecTask.isPending) return;

      try {
        await updateSpecTask.mutateAsync({
          taskId: task.id,
          updates: { assignee_id: userId || "" },
        });
        snackbar.success(userId ? "Assignee updated" : "Task unassigned");
      } catch (err) {
        console.error("Failed to update assignee:", err);
        snackbar.error("Failed to update assignee");
      }
    },
    [task?.id, updateSpecTask.isPending, updateSpecTask, snackbar],
  );

  const handleTextFieldEdit = (field: TaskTextField) => {
    if (!task || !isTaskDetailsEditable) return;

    setEditFormData((current) => ({
      ...current,
      [field]:
        field === "name"
          ? task.user_short_title || task.name || ""
          : task.description || task.original_prompt || "",
    }));
    setTextSaveStatus((current) => ({ ...current, [field]: "idle" }));
    setEditingTextField(field);
  };

  const handleTextFieldCancel = (field: TaskTextField) => {
    const currentValue =
      field === "name"
        ? task?.user_short_title || task?.name || ""
        : task?.description || task?.original_prompt || "";
    setEditFormData((current) => ({ ...current, [field]: currentValue }));
    setTextSaveStatus((current) => ({ ...current, [field]: "idle" }));
    setEditingTextField((current) => (current === field ? null : current));
  };

  const handleTextFieldBlur = async (field: TaskTextField) => {
    if (!task?.id) return;

    if (textSaveInFlightRef.current.has(field)) {
      setEditingTextField((current) => (current === field ? null : current));
      return;
    }

    const currentValue =
      field === "name"
        ? task.user_short_title || task.name || ""
        : task.description || task.original_prompt || "";
    const nextValue =
      field === "name"
        ? editFormData.name.trim()
        : editFormData.description;

    if (field === "name" && !nextValue) {
      setEditFormData((current) => ({ ...current, name: currentValue }));
      setTextSaveStatus((current) => ({ ...current, name: "error" }));
      setEditingTextField((current) => (current === field ? null : current));
      snackbar.error("Task name cannot be empty");
      return;
    }

    // Leaving the field ends editing immediately. Persistence continues in the
    // background and its state is shown alongside the field label.
    setEditingTextField((current) => (current === field ? null : current));

    if (nextValue === currentValue) {
      setTextSaveStatus((current) => ({ ...current, [field]: "idle" }));
      return;
    }

    setTextSaveStatus((current) => ({ ...current, [field]: "saving" }));
    textSaveInFlightRef.current.add(field);
    try {
      await autoSaveSpecTask.mutateAsync({
        taskId: task.id,
        updates:
          field === "name"
            ? { name: nextValue, user_short_title: nextValue }
            : { description: nextValue },
      });
      setTextSaveStatus((current) => ({ ...current, [field]: "saved" }));
    } catch (err) {
      console.error(`Failed to auto-save task ${field}:`, err);
      setEditFormData((current) => ({
        ...current,
        [field]: currentValue,
      }));
      setTextSaveStatus((current) => ({ ...current, [field]: "error" }));
      snackbar.error(`Failed to save task ${field}`);
    } finally {
      textSaveInFlightRef.current.delete(field);
    }
  };

  const getTextSaveHelper = (field: TaskTextField) => {
    switch (textSaveStatus[field]) {
      case "saving":
        return "Saving…";
      case "saved":
        return "Saved";
      case "error":
        return "Not saved";
      default:
        return "Saves when you leave the field";
    }
  };

  // Auto-open spec review when the task is ready for review.
  // The sessionStorage marker limits auto-open to once per SPA session/task.
  // The spec_approved_at guard prevents bouncing the user back to the review page in the
  // brief window between approval and the cached task.status transitioning away from spec_review.
  useEffect(() => {
    if (
      task?.id &&
      !getAutoOpenedSpecTasks().has(task.id) &&
      !task?.spec_approved_at &&
      task?.design_docs_pushed_at &&
      latestDesignReview?.id &&
      account.organizationTools.organization?.name &&
      (task?.status === TypesSpecTaskStatus.TaskStatusSpecReview ||
        task?.status === TypesSpecTaskStatus.TaskStatusSpecRevision)
    ) {
      addAutoOpenedSpecTask(task.id);
      setCurrentView("plan");
      if (syncViewWithUrl) {
        router.mergeParams({ view: "plan" });
      }
    }
  }, [
    syncViewWithUrl,
    task?.id,
    task?.status,
    task?.spec_approved_at,
    task?.design_docs_pushed_at,
    latestDesignReview?.id,
    account.organizationTools.organization?.name,
  ]);

  // Handle file upload to sandbox
  const handleUploadClick = useCallback(() => {
    if (!activeSessionId) {
      snackbar.error("Please start the task first before uploading files");
      return;
    }
    fileInputRef.current?.click();
  }, [activeSessionId, snackbar]);

  const handleFileChange = useCallback(
    async (e: React.ChangeEvent<HTMLInputElement>) => {
      const files = e.target.files;
      if (!files || files.length === 0 || !activeSessionId) return;

      setIsUploading(true);
      let successCount = 0;
      let errorCount = 0;

      for (const file of Array.from(files)) {
        try {
          const formData = new FormData();
          formData.append("file", file);

          const csrfToken = getCSRFToken();
          const response = await fetch(
            `/api/v1/external-agents/${activeSessionId}/upload?open_file_manager=false`,
            {
              method: "POST",
              body: formData,
              headers: csrfToken ? { "X-CSRF-Token": csrfToken } : undefined,
            },
          );

          if (response.ok) {
            successCount++;
          } else {
            errorCount++;
          }
        } catch (error) {
          console.error(`Failed to upload ${file.name}:`, error);
          errorCount++;
        }
      }

      setIsUploading(false);

      if (successCount > 0 && errorCount === 0) {
        snackbar.success(
          `Uploaded ${successCount} file${successCount > 1 ? "s" : ""} to ~/work/incoming`,
        );
      } else if (successCount > 0 && errorCount > 0) {
        snackbar.info(`Uploaded ${successCount}, ${errorCount} failed`);
      } else if (errorCount > 0) {
        snackbar.error(
          `Failed to upload ${errorCount} file${errorCount > 1 ? "s" : ""}`,
        );
      }

      // Clear the input so the same file can be uploaded again
      if (fileInputRef.current) {
        fileInputRef.current.value = "";
      }
    },
    [activeSessionId, snackbar],
  );

  // Handle archive task
  const handleArchiveClick = useCallback((e: React.MouseEvent) => {
    if (e.shiftKey) {
      // Shift+click bypasses confirmation
      performArchive();
    } else {
      setArchiveConfirmOpen(true);
    }
  }, []);

  const performArchive = useCallback(async () => {
    if (!task?.id || isArchiving) return;

    setIsArchiving(true);
    setArchiveConfirmOpen(false);

    try {
      await api
        .getApiClient()
        .v1SpecTasksArchivePartialUpdate(task.id, { archived: true });
      snackbar.success("Task archived");
      // If parent handles task archival (TabsView), let it close all tabs
      if (onTaskArchived) {
        onTaskArchived(task.id);
      } else {
        // Fallback: navigate back to the project specs page (standalone usage)
        if (task.project_id) {
          account.orgNavigate("project-specs", { id: task.project_id });
        }
        if (onClose) onClose();
      }
    } catch (err) {
      console.error("Failed to archive task:", err);
      snackbar.error("Failed to archive task");
    } finally {
      setIsArchiving(false);
    }
  }, [
    task?.id,
    task?.project_id,
    isArchiving,
    api,
    snackbar,
    account,
    onClose,
    onTaskArchived,
  ]);

  // Unarchiving is non-destructive, so it skips the confirmation dialog. It must
  // not navigate away either: the user got here from a direct link to an
  // archived task and wants to keep working on it.
  const performUnarchive = useCallback(async () => {
    if (!task?.id || isUnarchiving) return;

    setIsUnarchiving(true);
    try {
      await api
        .getApiClient()
        .v1SpecTasksArchivePartialUpdate(task.id, { archived: false });
      snackbar.success("Task unarchived");
      // Refresh the task itself plus every task list (kanban, sidebar) so
      // editability and desktop availability recover without a reload.
      await invalidateSpecTaskStatusQueries(queryClient, task.id);
    } catch (err) {
      console.error("Failed to unarchive task:", err);
      snackbar.error("Failed to unarchive task");
    } finally {
      setIsUnarchiving(false);
    }
  }, [task?.id, isUnarchiving, api, snackbar, queryClient]);

  const renderTaskActions = (
    variant: "inline" | "stacked",
    density: ToolbarDensity = "comfortable",
  ) => {
    if (!task || hideControls) return null;

    return (
      <SpecTaskActionButtons
        density={density}
        task={{
          id: task.id || "",
          status: task.status || "",
          design_docs_pushed_at: task.design_docs_pushed_at,
          repo_pull_requests: task.repo_pull_requests,
          repo_pull_request_history: task.repo_pull_request_history,
          base_branch: task.base_branch,
          branch_name: task.branch_name,
          archived: task.archived,
          just_do_it_mode: justDoItMode,
          planning_session_id: task.planning_session_id,
          metadata: task.metadata as { error?: string },
          last_push_at: task.last_push_at,
          merged_at: task.merged_at,
          completed_at: task.completed_at,
          rebase_requested_at: task.rebase_requested_at,
          sandbox_state: task.sandbox_state,
        }}
        variant={variant}
        onStartPlanning={handleStartPlanning}
        hasExternalRepo={projectRepositories.some(
          (repository) =>
            repository.is_external ||
            repository.external_type ||
            repository.external_url,
        )}
        isStartingPlanning={isStartingPlanning}
        onUnarchive={performUnarchive}
        isUnarchiving={isUnarchiving}
      />
    );
  };

  // Render the details content (used in both desktop left panel and mobile/no-session view)
  const renderDetailsContent = () => (
    <Box sx={{ containerType: "inline-size", maxWidth: 1180, mx: "auto" }}>
      {/* Queued task block reason — explains why a queued task hasn't started yet
          (WIP capacity / dependency). Recomputed server-side each read, so it
          clears automatically as the queue drains. */}
      {(task?.status === "queued_spec_generation" ||
        task?.status === "queued_implementation") &&
        task?.queue_reason && (
          <Alert severity="info" sx={{ mb: 3 }}>
            <Typography variant="body2" sx={{ fontWeight: 500 }}>
              Waiting to start
            </Typography>
            <Typography
              variant="caption"
              sx={{ display: "block", color: "text.secondary" }}
            >
              {task.queue_reason}
            </Typography>
          </Alert>
        )}

      {/* Completed task message */}
      {isTaskCompleted && (
        <Alert severity="success" sx={{ mb: 3 }}>
          <Typography variant="body2" sx={{ fontWeight: 500 }}>
            Task finished
          </Typography>
          <Typography
            variant="caption"
            sx={{ display: "block", color: "text.secondary" }}
          >
            Merged to default branch
          </Typography>
        </Alert>
      )}

      {/* Archived/rejected task message */}
      {isTaskArchived && !isTaskCompleted && (
        <Alert severity="warning" sx={{ mb: 3 }}>
          <Typography variant="body2" sx={{ fontWeight: 500 }}>
            Task archived
          </Typography>
          <Typography
            variant="caption"
            sx={{ display: "block", color: "text.secondary" }}
          >
            This task has been archived
          </Typography>
        </Alert>
      )}

      {!activeSessionId && task?.status === "backlog" && (
        <Box
          sx={{
            ...taskDetailsSectionSx,
            mb: 2,
            p: { xs: 2, sm: 2.5 },
            display: "flex",
            flexDirection: { xs: "column", sm: "row" },
            alignItems: { xs: "stretch", sm: "center" },
            justifyContent: "space-between",
            gap: 2,
            borderColor: "warning.main",
            backgroundColor: "action.hover",
          }}
        >
          <Box sx={{ minWidth: 0 }}>
            <Typography variant="subtitle1" sx={{ fontWeight: 700 }}>
              {justDoItMode ? "Ready for implementation" : "Ready for planning"}
            </Typography>
            <Typography variant="body2" color="text.secondary" sx={{ mt: 0.5 }}>
              {justDoItMode
                ? "Launch the selected agent to begin implementing this task."
                : "Start a planning session to turn this task into an implementation-ready spec."}
            </Typography>
          </Box>
          <Box
            sx={{
              width: { xs: "100%", sm: 240 },
              flexShrink: 0,
              "& .MuiButton-root": {
                minHeight: 40,
                fontWeight: 600,
                textTransform: "none",
              },
            }}
          >
            {renderTaskActions("stacked")}
          </Box>
        </Box>
      )}

      <Box
        sx={{
          display: "grid",
          gridTemplateColumns: "minmax(0, 1fr)",
          gap: 2,
          alignItems: "start",
          "@container (min-width: 520px)": {
            gridTemplateColumns: "minmax(0, 1.45fr) minmax(210px, 0.9fr)",
          },
        }}
      >
        <Box
          sx={{
            display: "flex",
            flexDirection: "column",
            gap: 2,
            minWidth: 0,
            "& > .MuiBox-root": { mb: 0 },
          }}
        >
          {/* Task name and description */}
          <Box sx={taskDetailsSectionSx}>
            <Box
              sx={{ display: "flex", justifyContent: "space-between", gap: 1 }}
            >
              <Typography variant="subtitle2" color="text.secondary" gutterBottom>
                Task name
              </Typography>
              {editingTextField !== "name" &&
                textSaveStatus.name !== "idle" && (
                  <Typography
                    variant="caption"
                    color={
                      textSaveStatus.name === "error"
                        ? "error.main"
                        : "text.secondary"
                    }
                  >
                    {getTextSaveHelper("name")}
                  </Typography>
                )}
            </Box>
            {editingTextField === "name" ? (
              <ClickAwayListener
                onClickAway={() => void handleTextFieldBlur("name")}
              >
                <Box>
                  <TextField
                    fullWidth
                    size="small"
                    value={editFormData.name}
                    onChange={(e) => {
                      setEditFormData((current) => ({
                        ...current,
                        name: e.target.value,
                      }));
                      setTextSaveStatus((current) => ({
                        ...current,
                        name: "idle",
                      }));
                    }}
                    onBlur={() => void handleTextFieldBlur("name")}
                    onKeyDown={(event) => {
                      if (event.key === "Enter") {
                        event.currentTarget.querySelector("input")?.blur();
                      } else if (event.key === "Escape") {
                        handleTextFieldCancel("name");
                      }
                    }}
                    error={textSaveStatus.name === "error"}
                    helperText={getTextSaveHelper("name")}
                    autoFocus
                    placeholder="Task name"
                    sx={taskDetailsTextFieldSx}
                  />
                </Box>
              </ClickAwayListener>
            ) : (
              <Box
                role={isTaskDetailsEditable ? "button" : undefined}
                tabIndex={isTaskDetailsEditable ? 0 : undefined}
                onClick={() => handleTextFieldEdit("name")}
                onKeyDown={(event) => {
                  if (event.key === "Enter" || event.key === " ") {
                    event.preventDefault();
                    handleTextFieldEdit("name");
                  }
                }}
                sx={{
                  cursor: isTaskDetailsEditable ? "text" : "default",
                  borderRadius: 1,
                  mx: -1,
                  px: 1,
                  py: 0.5,
                  "&:hover": isTaskDetailsEditable
                    ? { backgroundColor: "action.hover" }
                    : {},
                }}
              >
                <Typography variant="body2" sx={taskDetailsTextSx}>
                  {textSaveStatus.name === "saving" ||
                  textSaveStatus.name === "saved"
                    ? editFormData.name.trim()
                    : task?.user_short_title || task?.name || "Untitled task"}
                </Typography>
              </Box>
            )}

            <Divider sx={{ my: 2 }} />

            <Box
              sx={{ display: "flex", justifyContent: "space-between", gap: 1 }}
            >
              <Typography variant="subtitle2" color="text.secondary" gutterBottom>
                Description
              </Typography>
              {editingTextField !== "description" &&
                textSaveStatus.description !== "idle" && (
                  <Typography
                    variant="caption"
                    color={
                      textSaveStatus.description === "error"
                        ? "error.main"
                        : "text.secondary"
                    }
                  >
                    {getTextSaveHelper("description")}
                  </Typography>
                )}
            </Box>
            {editingTextField === "description" ? (
              <ClickAwayListener
                onClickAway={() => void handleTextFieldBlur("description")}
              >
                <Box>
                  <TextField
                    fullWidth
                    multiline
                    minRows={4}
                    maxRows={20}
                    value={editFormData.description}
                    onChange={(e) => {
                      setEditFormData((prev) => ({
                        ...prev,
                        description: e.target.value,
                      }));
                      setTextSaveStatus((current) => ({
                        ...current,
                        description: "idle",
                      }));
                    }}
                    onBlur={() => void handleTextFieldBlur("description")}
                    onKeyDown={(event) => {
                      if (event.key === "Escape") {
                        handleTextFieldCancel("description");
                      }
                    }}
                    error={textSaveStatus.description === "error"}
                    helperText={getTextSaveHelper("description")}
                    placeholder="Task description"
                    sx={taskDetailsTextFieldSx}
                  />
                </Box>
              </ClickAwayListener>
            ) : (
              <Box
                role={isTaskDetailsEditable ? "button" : undefined}
                tabIndex={isTaskDetailsEditable ? 0 : undefined}
                onClick={() => handleTextFieldEdit("description")}
                onKeyDown={(event) => {
                  if (event.key === "Enter" || event.key === " ") {
                    event.preventDefault();
                    handleTextFieldEdit("description");
                  }
                }}
                sx={{
                  cursor: isTaskDetailsEditable ? "text" : "default",
                  borderRadius: 1,
                  mx: -1,
                  px: 1,
                  py: 0.5,
                  transition: "background-color 0.15s ease",
                  "&:hover": isTaskDetailsEditable
                    ? {
                        backgroundColor: "action.hover",
                      }
                    : {},
                }}
              >
                <Typography
                  variant="body2"
                  sx={{
                    ...taskDetailsTextSx,
                    whiteSpace: "pre-wrap",
                    wordBreak: "break-word",
                    overflow: "visible",
                  }}
                >
                  {textSaveStatus.description === "saving" ||
                  textSaveStatus.description === "saved"
                    ? editFormData.description
                    : task?.description ||
                      task?.original_prompt ||
                      "No description provided"}
                </Typography>
              </Box>
            )}
          </Box>

          {task?.id && (
            <TaskAttachmentsPanel
              taskId={task.id}
              status={task.status as TypesSpecTaskStatus}
            />
          )}

          {/* Share preview URLs — only meaningful once a session exists */}
          {activeSessionId && (
            <Box
              sx={{
                ...taskDetailsSectionSx,
                "& > .MuiBox-root": { mb: 0 },
              }}
            >
              <SharePreviewSection sessionId={activeSessionId} />
            </Box>
          )}
        </Box>

        <Box
          sx={{
            display: "flex",
            flexDirection: "column",
            gap: 2,
            minWidth: 0,
          }}
        >
          <Box sx={{ ...taskDetailsSectionSx, p: 1.5 }}>
            <Typography variant="subtitle1" sx={{ fontWeight: 600, mb: 1.5 }}>
              Task setup
            </Typography>

      {/* Priority */}
      <Box sx={{ mb: 2 }}>
        <Typography variant="subtitle2" color="text.secondary" gutterBottom>
          Priority
        </Typography>
        <Chip
          label={task?.priority || "Medium"}
          color={getPriorityColor(task?.priority)}
          size="small"
        />
      </Box>

      {/* Labels */}
      <Box sx={{ mb: 2 }}>
        <Typography variant="subtitle2" color="text.secondary" gutterBottom>
          Labels
        </Typography>
        <Box sx={{ display: "flex", flexWrap: "wrap", gap: 0.5, mb: 1 }}>
          {(task?.labels || []).map((label) => (
            <Chip
              key={label}
              label={label}
              size="small"
              onDelete={() =>
                removeLabelMutation.mutate({ taskId, label })
              }
            />
          ))}
        </Box>
        <Autocomplete
          freeSolo
          options={projectLabels.filter(
            (l) => !(task?.labels || []).includes(l),
          )}
          inputValue={labelInput}
          onInputChange={(_, value) => setLabelInput(value)}
          filterOptions={(options, params) => {
            const filtered = options.filter((o) =>
              o.toLowerCase().includes(params.inputValue.toLowerCase()),
            );
            const trimmed = params.inputValue.trim();
            if (
              trimmed &&
              !options.some((o) => o.toLowerCase() === trimmed.toLowerCase())
            ) {
              filtered.push(`__create__:${trimmed}`);
            }
            return filtered;
          }}
          onChange={(_, value) => {
            if (value && typeof value === "string") {
              const label = value.startsWith("__create__:")
                ? value.slice("__create__:".length)
                : value.trim();
              if (label) {
                addLabelMutation.mutate({ taskId, label });
                setLabelInput("");
              }
            }
          }}
          getOptionLabel={(option) =>
            option.startsWith("__create__:")
              ? option.slice("__create__:".length)
              : option
          }
          renderOption={(props, option) => {
            if (option.startsWith("__create__:")) {
              const label = option.slice("__create__:".length);
              return (
                <li {...props} key="__create__">
                  <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
                    <Typography variant="body2" color="primary">
                      + Create &ldquo;{label}&rdquo;
                    </Typography>
                  </Box>
                </li>
              );
            }
            return <li {...props} key={option}>{option}</li>;
          }}
          renderInput={(params) => (
            <TextField
              {...params}
              size="small"
              placeholder="Add label..."
            />
          )}
        />
      </Box>

      <Box sx={{ mb: 2 }}>
        <Typography variant="subtitle2" color="text.secondary" gutterBottom>
          Depends on
        </Typography>
        {currentTaskDependencies.length > 0 ? (
          <Box sx={{ display: "flex", flexWrap: "wrap", gap: 0.75 }}>
            {currentTaskDependencies.map((dependencyTask) => (
              <Chip
                key={dependencyTask.id}
                size="small"
                clickable={!!dependencyTask.id && !!task?.project_id}
                onClick={() => {
                  if (!dependencyTask.id || !task?.project_id) {
                    return;
                  }
                  account.orgNavigate("project-task-detail", {
                    id: task.project_id,
                    taskId: dependencyTask.id,
                  });
                }}
                label={
                  dependencyTask.name ||
                  dependencyTask.short_title ||
                  `Task #${dependencyTask.task_number || "?"}`
                }
              />
            ))}
          </Box>
        ) : (
          <Typography variant="body2" color="text.secondary">
            No task dependencies
          </Typography>
        )}
      </Box>

      {/* Assignee */}
      <Box sx={{ mb: 2 }}>
        <Typography variant="subtitle2" color="text.secondary" gutterBottom>
          Assignee
        </Typography>
        <Button
          variant="outlined"
          fullWidth
          disabled={updateSpecTask.isPending || !isTaskDetailsEditable}
          onClick={(event) => setAssigneeAnchorEl(event.currentTarget)}
          sx={{
            justifyContent: "flex-start",
            textTransform: "none",
            color: "text.primary",
            minHeight: 40,
            px: 1.25,
            gap: 1,
          }}
        >
          <OrganizationUserAvatar
            userId={task?.assignee_id}
            members={orgMembers}
            currentUser={account.user}
            size={24}
            fontSize="0.7rem"
            iconSize={20}
          />
          <Typography variant="body2" noWrap>
            {assignedUser?.full_name ||
              assignedUser?.username ||
              assignedUser?.email ||
              "Unassigned"}
          </Typography>
        </Button>
        <AssigneeSelector
          assigneeId={task?.assignee_id}
          members={orgMembers}
          currentUser={account.user}
          onAssigneeChange={handleAssigneeChange}
          isLoading={updateSpecTask.isPending}
          anchorEl={assigneeAnchorEl}
          onClose={() => setAssigneeAnchorEl(null)}
        />
      </Box>

      {/* Pull request auto-approval (external repositories only) */}
      {projectHasPullRequests(projectRepositories) && (
        <Box sx={{ mb: 2 }}>
          <Typography variant="subtitle2" color="text.secondary" gutterBottom>
            Pull requests
          </Typography>
          <Box sx={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 1 }}>
            <Box sx={{ minWidth: 0 }}>
              <Typography variant="body2">Auto-approve pull requests</Typography>
              <Typography variant="caption" color="text.secondary">
                {task?.auto_approve_pull_requests
                  ? `The agent's proposals open without asking, using ${
                      autoApprover?.full_name || autoApprover?.email || "the approver"
                    }'s credentials, and the task is marked done as soon as the agent says it is finished.`
                  : "You're asked to approve each pull request the agent proposes, and to confirm when it says the task is finished."}
              </Typography>
            </Box>
            <Switch
              checked={!!task?.auto_approve_pull_requests}
              disabled={updateSpecTask.isPending || !isTaskDetailsEditable}
              inputProps={{ "aria-label": "Auto-approve pull requests" }}
              onChange={async (e) => {
                if (!task?.id) return;
                const enabled = e.target.checked;
                try {
                  await updateSpecTask.mutateAsync({
                    taskId: task.id,
                    updates: { auto_approve_pull_requests: enabled },
                  });
                  snackbar.success(
                    enabled
                      ? "Pull requests will be approved without asking"
                      : "You'll be asked to approve each pull request",
                  );
                } catch {
                  snackbar.error("Failed to update pull request approval");
                }
              }}
            />
          </Box>
        </Box>
      )}

      {/* Phase agent selection */}
      <Box sx={{ mb: 2 }}>
        <Typography variant="subtitle2" color="text.secondary" gutterBottom>
          Planning agent
        </Typography>
        <CodeAgentExecutionControls
          value={task?.planning_code_agent_config || task?.code_agent_config}
          sandboxResourceOverrides={task?.sandbox_resource_overrides}
          sandboxRuntime={task?.sandbox_runtime}
          sandboxDisplay={task?.sandbox_display}
          onChange={(config) =>
            updatePhaseAgentConfig("planning", config)
          }
          onSandboxResourceOverridesChange={handleSandboxResourcesChange}
          onSandboxDisplayChange={handleSandboxDisplayChange}
          disabled={updateExecutionConfig.isPending || !!task?.archived}
          grouped
        />
      </Box>

      <Box sx={{ mb: 2 }}>
        <Typography variant="subtitle2" color="text.secondary" gutterBottom>
          Implementation agent
        </Typography>
        <CodeAgentExecutionControls
          value={task?.code_agent_config}
          onChange={(config) =>
            updatePhaseAgentConfig("implementation", config)
          }
          disabled={updateExecutionConfig.isPending || !!task?.archived}
          grouped
        />
      </Box>

      {/* Helix tools this task's agent can call */}
      <Box sx={{ mb: 2 }}>
        <AgentToolsPicker
          label="Agent tools"
          selectedTools={task?.agent_tools ?? []}
          lockedTools={project?.agent_tools ?? []}
          onChange={handleAgentToolsChange}
          disabled={updateSpecTask.isPending || !!task?.archived}
          helperText="Extra tools for this task only. Project tools are always on and cannot be removed here."
        />
      </Box>

      <Box
        sx={{
          display: "flex",
          alignItems: "center",
          justifyContent: "space-between",
          gap: 1,
          mb: 2,
        }}
      >
        <Typography variant="subtitle2" color="text.secondary">
          Usage
        </Typography>
        <Button
          variant="text"
          size="small"
          startIcon={<ChartNoAxesCombined size={16} />}
          onClick={() =>
            account.orgNavigate("usage", {}, buildTaskUsageQuery(taskId))
          }
          sx={{ ...NEUTRAL_ACTION_BUTTON_SX, flexShrink: 0 }}
        >
          View task usage
        </Button>
      </Box>

      {/* Timestamps */}
      <Box sx={{ mt: 2 }}>
        {task?.created_by && (
          <Typography variant="caption" color="text.secondary" display="block">
            Author: {authorDisplay}
          </Typography>
        )}
        <Typography variant="caption" color="text.secondary" display="block">
          Created:{" "}
          {task?.created_at
            ? new Date(task.created_at).toLocaleString()
            : "N/A"}
        </Typography>
        <Typography variant="caption" color="text.secondary" display="block">
          Updated:{" "}
          {task?.updated_at
            ? new Date(task.updated_at).toLocaleString()
            : "N/A"}
        </Typography>
      </Box>

      {/* Clone Info - Bidirectional links */}
      {(task?.cloned_from_id || (cloneGroups && cloneGroups.length > 0)) && (
        <Box sx={{ mt: 2 }}>
          <Typography variant="subtitle2" color="text.secondary" gutterBottom>
            Clone Info
          </Typography>

          {/* Link to source task and batch progress if this was cloned */}
          {task?.cloned_from_id && (
            <Box sx={{ display: "flex", gap: 1, mb: 1 }}>
              <Box
                sx={{
                  flex: 1,
                  display: "flex",
                  alignItems: "center",
                  gap: 1,
                  p: 1,
                  bgcolor: "action.hover",
                  borderRadius: 1,
                  cursor: "pointer",
                  "&:hover": { bgcolor: "action.selected" },
                }}
                onClick={() => {
                  if (task.cloned_from_project_id && task.cloned_from_id) {
                    account.orgNavigate("project-task-detail", {
                      id: task.cloned_from_project_id,
                      taskId: task.cloned_from_id,
                    });
                  }
                }}
              >
                <LinkIcon sx={{ fontSize: 16, color: "text.secondary" }} />
                <Typography variant="caption" color="text.secondary">
                  Cloned from another task
                </Typography>
              </Box>
              {task.clone_group_id && (
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    gap: 1,
                    p: 1,
                    bgcolor: "action.hover",
                    borderRadius: 1,
                    cursor: "pointer",
                    "&:hover": { bgcolor: "action.selected" },
                  }}
                  onClick={() =>
                    setSelectedCloneGroupId(task.clone_group_id || null)
                  }
                >
                  <AccountTree
                    sx={{ fontSize: 16, color: "inherit", opacity: 0.7 }}
                  />
                  <Typography variant="caption" color="text.secondary">
                    Batch Progress
                  </Typography>
                </Box>
              )}
            </Box>
          )}

          {/* Links to clone groups if this task was cloned to others */}
          {cloneGroups && cloneGroups.length > 0 && (
            <Box>
              <Typography
                variant="caption"
                color="text.secondary"
                display="block"
                sx={{ mb: 0.5 }}
              >
                Cloned to {cloneGroups.length} batch
                {cloneGroups.length > 1 ? "es" : ""}:
              </Typography>
              {cloneGroups.map((group) => (
                <Box
                  key={group.id}
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    gap: 1,
                    p: 1,
                    bgcolor: "action.hover",
                    borderRadius: 1,
                    cursor: "pointer",
                    mb: 0.5,
                    "&:hover": { bgcolor: "action.selected" },
                  }}
                  onClick={() => setSelectedCloneGroupId(group.id || null)}
                >
                  <Wand2 size={16} style={{ color: "inherit", opacity: 0.7 }} />
                  <Typography variant="caption">
                    {group.total_targets} project
                    {group.total_targets !== 1 ? "s" : ""} •{" "}
                    {new Date(group.created_at || "").toLocaleDateString()}
                  </Typography>
                </Box>
              ))}
            </Box>
          )}
        </Box>
      )}

          </Box>

      {/* Debug Info */}
      <Box
        component="details"
        sx={{
          ...taskDetailsSectionSx,
          p: 0,
          overflow: "hidden",
          bgcolor: lightTheme.isLight ? "grey.50" : "grey.900",
          "&[open] > summary": {
            borderBottom: "1px solid",
            borderColor: "divider",
          },
        }}
      >
        <Box
          component="summary"
          sx={{
            px: 1.5,
            py: 1.25,
            cursor: "pointer",
            color: "text.secondary",
            fontSize: "0.8125rem",
            fontWeight: 600,
            userSelect: "none",
            "&:hover": { color: "text.primary" },
          }}
        >
          Debug information
        </Box>
        <Box sx={{ p: 1.5 }}>
        <Typography
          variant="caption"
          color={lightTheme.isLight ? "grey.800" : "grey.300"}
          sx={{ fontFamily: "monospace", display: "block" }}
        >
          Task ID: {task?.id || "N/A"}
        </Typography>
        <Typography
          variant="caption"
          color={lightTheme.isLight ? "grey.800" : "grey.300"}
          sx={{ fontFamily: "monospace", display: "block" }}
        >
          Task #:{" "}
          {task?.task_number
            ? `#${String(task.task_number).padStart(6, "0")}`
            : "N/A"}
        </Typography>
        {task?.branch_name && (
          <Tooltip title="Spectask branches push changes to upstream repository">
            <Typography
              variant="caption"
              color={lightTheme.isLight ? "grey.800" : "grey.300"}
              sx={{ fontFamily: "monospace", display: "block" }}
            >
              Branch: {task.branch_name}{" "}
              <Box component="span" sx={{ color: "success.main" }}>
                → PUSH
              </Box>
            </Typography>
          </Tooltip>
        )}
        {task?.base_branch && task.base_branch !== task.branch_name && (
          <Tooltip title="Base branch pulls updates from upstream repository">
            <Typography
              variant="caption"
              color={lightTheme.isLight ? "grey.800" : "grey.300"}
              sx={{ fontFamily: "monospace", display: "block" }}
            >
              Base: {task.base_branch}{" "}
              <Box component="span" sx={{ color: "info.main" }}>
                ← PULL
              </Box>
            </Typography>
          </Tooltip>
        )}
        <Typography
          variant="caption"
          color={lightTheme.isLight ? "grey.800" : "grey.300"}
          sx={{ fontFamily: "monospace", display: "block" }}
        >
          Specs Folder: {task?.design_doc_path || "N/A"}
        </Typography>
        {activeSessionId && (
          <Typography
            variant="caption"
            color={lightTheme.isLight ? "grey.800" : "grey.300"}
            sx={{ fontFamily: "monospace", display: "block" }}
          >
            Session ID: {activeSessionId}
          </Typography>
        )}
        {sessionData?.config?.sway_version && (
          <Typography
            variant="caption"
            color={lightTheme.isLight ? "grey.800" : "grey.300"}
            sx={{ fontFamily: "monospace", display: "block" }}
          >
            Desktop: {sessionData.config.sway_version}
          </Typography>
        )}
        {sessionData?.config?.gpu_vendor && (
          <Typography
            variant="caption"
            color={lightTheme.isLight ? "grey.800" : "grey.300"}
            sx={{ fontFamily: "monospace", display: "block" }}
          >
            GPU: {sessionData.config.gpu_vendor.toUpperCase()}
          </Typography>
        )}
        {sessionData?.config?.render_node && (
          <Typography
            variant="caption"
            color={lightTheme.isLight ? "grey.800" : "grey.300"}
            sx={{ fontFamily: "monospace", display: "block" }}
          >
            Render: {sessionData.config.render_node}
          </Typography>
        )}
        </Box>
      </Box>

        <Box sx={{ ...taskDetailsSectionSx, p: 1.5 }}>
        {/* Share Design Docs */}
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            flexWrap: "wrap",
            gap: 1,
            mb: 0.5,
          }}
        >
          <Box>
            <Typography variant="subtitle2">Share Design Docs</Typography>
            <Typography variant="caption" color="text.secondary">
              {isPublicDesignDocs
                ? "Anyone with the link can view"
                : "Only people with project access can view"}
            </Typography>
          </Box>
          <Button
            size="small"
            variant="text"
            startIcon={<Share size={16} />}
            onClick={() => setShareDialogOpen(true)}
            sx={{ ...NEUTRAL_ACTION_BUTTON_SX, ml: "auto" }}
          >
            Share
          </Button>
        </Box>

        {/* Lifecycle actions share one right-aligned row so they read as a
            group rather than as unrelated stacked blocks. */}
        <Box
          sx={{
            mt: 2,
            display: "flex",
            justifyContent: "flex-end",
            alignItems: "center",
            gap: 0.75,
            flexWrap: "wrap",
          }}
        >
          {canMoveToBacklog && (
            <Button
              size="small"
              variant="text"
              color="warning"
              startIcon={
                moveToBacklogMutation.isPending ? (
                  <CircularProgress size={16} color="inherit" />
                ) : (
                  <Undo2 size={16} />
                )
              }
              onClick={() => moveToBacklogMutation.mutate()}
              disabled={moveToBacklogMutation.isPending}
              sx={ACTION_BUTTON_SX}
            >
              {moveToBacklogMutation.isPending
                ? "Moving..."
                : "Move to Backlog"}
            </Button>
          )}

          {/* An archived task swaps Archive for Unarchive rather than showing a
              disabled button, so a direct link to an archived task is not a
              dead end. */}
          {isTaskArchived ? (
            <>
              <Chip
                size="small"
                variant="outlined"
                color="warning"
                icon={<Trash2 size={14} />}
                label="This task is archived"
                sx={{ mr: "auto" }}
              />
              <Button
                size="small"
                variant="text"
                color="inherit"
                startIcon={
                  isUnarchiving ? (
                    <CircularProgress size={16} color="inherit" />
                  ) : (
                    <ArchiveRestore size={16} />
                  )
                }
                onClick={performUnarchive}
                disabled={isUnarchiving}
                sx={ACTION_BUTTON_SX}
              >
                {isUnarchiving ? "Unarchiving..." : "Unarchive Task"}
              </Button>
            </>
          ) : (
            <Tooltip title="Hold Shift to skip confirmation">
              <Button
                size="small"
                variant="text"
                color="error"
                startIcon={
                  isArchiving ? (
                    <CircularProgress size={16} color="inherit" />
                  ) : (
                    <Trash2 size={16} />
                  )
                }
                onClick={handleArchiveClick}
                disabled={isArchiving}
                sx={ACTION_BUTTON_SX}
              >
                {isArchiving ? "Archiving..." : "Archive Task"}
              </Button>
            </Tooltip>
          )}
        </Box>
      </Box>
        </Box>
      </Box>
    </Box>
  );

  // Pull requests open only from agent proposals the user approves; the ones
  // still awaiting a decision (or a retry) sit above the composer.
  const { data: prProposals } = useSpecTaskPRProposals(task?.id);
  const actionablePRProposals = hideControls
    ? []
    : (prProposals ?? []).filter((p) =>
        ACTIONABLE_PR_PROPOSAL_STATUSES.has(p.status ?? ""),
      );
  // A proposal waiting on the user is only visible in the chat panel, so open
  // it (or switch to the Chat tab) once per new proposal. Once per proposal,
  // so a user who collapses the panel again is not fought on every poll.
  // The agent's request to finish the task is revealed the same way.
  const revealedProposalIdsRef = useRef<Set<string>>(new Set());
  const pendingCompletionKey = completionRequestKey(task, hideControls);
  const proposalsToRevealKey = [
    ...proposalsToReveal(prProposals ?? [], revealedProposalIdsRef.current, hideControls),
    ...(pendingCompletionKey && !revealedProposalIdsRef.current.has(pendingCompletionKey)
      ? [pendingCompletionKey]
      : []),
  ].join(",");
  useEffect(() => {
    if (!proposalsToRevealKey) return;
    proposalsToRevealKey
      .split(",")
      .forEach((id) => revealedProposalIdsRef.current.add(id));
    if (isBigScreen) {
      setChatCollapsed(false); // restores the split: chat sits on the left
    } else {
      handleViewChange("chat");
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [proposalsToRevealKey]);

  const prProposalHeader =
    task?.id && (actionablePRProposals.length > 0 || pendingCompletionKey) ? (
      <>
        {actionablePRProposals.map((proposal) => (
          <PRProposalCard
            key={proposal.id}
            owner={{ kind: "task", specTaskId: task.id! }}
            proposal={proposal}
          />
        ))}
        {pendingCompletionKey && (
          <CompletionRequestCard
            specTaskId={task.id}
            summary={task.completion_request_summary ?? ""}
            openPullRequests={openPullRequestCount(task)}
          />
        )}
      </>
    ) : undefined;

  // Project, repo and branch are reference, not controls, and on a phone they
  // cost a whole row directly under the composer — where the space is worth
  // more to the message being written. They stay one tap away in Details.
  const taskChatMetadata = task?.project_id && !isPhone ? (
    <TaskChatMetadata
      projectName={project?.name}
      onOpenProject={() => account.orgNavigate("project-specs", { id: task.project_id })}
      primaryRepository={primaryRepository}
      branchName={task.branch_name}
      pullRequests={task.repo_pull_requests}
    />
  ) : undefined;

  // Task-level actions that live in the toolbar's overflow menu alongside the
  // desktop controls that fold into it on narrow layouts.
  const renderTaskMenuItems = (closeMenu: () => void) => {
    const items: React.ReactNode[] = [];
    if (task?.design_docs_pushed_at) {
      items.push(
        <MenuItem
          key="share-design-docs"
          onClick={() => {
            closeMenu();
            setShareDialogOpen(true);
          }}
        >
          <ListItemIcon>
            <Share size={18} />
          </ListItemIcon>
          <ListItemText>Share Design Docs</ListItemText>
        </MenuItem>,
        <MenuItem
          key="clone-task"
          onClick={() => {
            closeMenu();
            setShowCloneDialog(true);
          }}
        >
          <ListItemIcon>
            <Wand2 size={18} />
          </ListItemIcon>
          <ListItemText>Clone Task</ListItemText>
        </MenuItem>,
      );
    }
    if (task && canMarkDone(task)) {
      items.push(
        <MenuItem
          key="mark-done"
          onClick={() => {
            closeMenu();
            setMarkDoneOpen(true);
          }}
        >
          <ListItemIcon>
            <Flag size={18} />
          </ListItemIcon>
          <ListItemText>Mark done</ListItemText>
        </MenuItem>,
      );
    }
    if (task?.clone_group_id) {
      items.push(
        <MenuItem
          key="clone-group"
          onClick={() => {
            closeMenu();
            setSelectedCloneGroupId(task.clone_group_id || null);
          }}
        >
          <ListItemIcon>
            <AccountTree sx={{ fontSize: 18 }} />
          </ListItemIcon>
          <ListItemText>View Batch Clone Progress</ListItemText>
        </MenuItem>,
      );
    }
    return items.length > 0 ? items : null;
  };

  if (!task) {
    return (
      <Box
        sx={{
          display: "flex",
          alignItems: "center",
          justifyContent: "center",
          height: "100%",
        }}
      >
        <CircularProgress />
      </Box>
    );
  }

  return (
    <Box
      sx={{
        display: "flex",
        flexDirection: "column",
        height: "100%",
        overflow: "hidden",
      }}
    >
      {/* Hidden file input for upload */}
      <input
        type="file"
        ref={fileInputRef}
        onChange={handleFileChange}
        style={{ display: "none" }}
        multiple
      />

      {/* Claude subscription token expiry warning */}

      {/* Tab Content */}
      <Box
        sx={{
          flex: 1,
          overflow: "hidden",
          display: "flex",
          flexDirection: "column",
          px: padContent ? { xs: 0, sm: 3 } : 0,
        }}
      >
        {/* Desktop layout: left panel (chat always visible) + right panel (content toggleable) */}
        {/* When chatCollapsed is true, use mobile-style tab layout even on desktop */}
        {launchPhase ? (
          <SpecTaskLaunchWindow
            phase={launchPhase}
            mode={task.just_do_it_mode ? "implementation" : "planning"}
            queueReason={task.queue_reason}
            onMoveToBacklog={
              launchPhase === "queued"
                ? () => moveToBacklogMutation.mutate()
                : undefined
            }
            isMovingToBacklog={moveToBacklogMutation.isPending}
          />
        ) : activeSessionId && isBigScreen && !chatCollapsed ? (
          <PanelGroup
            id={`spec-task-chat-layout-${taskId}`}
            key={`spec-task-chat-layout-${taskId}-${isHeadless ? "headless" : "desktop"}`}
            orientation="horizontal"
            defaultLayout={resolveSpecTaskChatDefaultLayout(
              savedSpecTaskChatLayout,
              shouldStartSpecTaskContentPanelCollapsed({
                allowContentCollapse,
                collapseAfterSplit: collapseContentAfterSplitRef.current,
                isHeadless,
                isPlanningWorkspace: planningWorkspace,
                preferenceOpen: contentPanelPreferenceOpen,
              }),
            )}
            onLayoutChange={(layout) => {
              if (layout["spec-task-content"] === 0) {
                collapseContentAfterSplitRef.current = false;
                rememberContentPanelOpen(false);
              }
              // Keep the last useful split separate from the task-specific
              // visibility preference.
              if (layout["spec-task-chat"] > 0 && layout["spec-task-content"] > 0) {
                lastExpandedContentSizeRef.current = layout["spec-task-content"];
                rememberContentPanelOpen(true);
                savePanelLayout(SPEC_TASK_CHAT_LAYOUT_KEY, layout, SPEC_TASK_CHAT_PANEL_IDS);
              }
            }}
            style={{ height: "100%", flex: 1 }}
          >
            {/* Left: Chat panel - always visible on desktop */}
            <Panel id="spec-task-chat" defaultSize="50%" minSize="15%" style={{ overflow: "hidden" }}>
              <Box
                sx={{
                  height: "100%",
                  display: "flex",
                  flexDirection: "column",
                  minHeight: 0,
                }}
              >
                {/* Chat panel header with collapse button */}
                <Box
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    px: 1,
                    minHeight: 48,
                    borderBottom: "1px solid",
                    borderColor: "divider",
                    backgroundColor: "background.paper",
                    flexShrink: 0,
                  }}
                >
                  <Box sx={{ display: "flex", alignItems: "center", gap: 1, flex: 1, minWidth: 0 }}>
                    {/* Thread selector (shown alongside tabs when multiple threads exist) */}
                    {(() => {
                      // Filter out threads that point to the same session as planning (they're the same conversation)
                      const extraThreads = zedThreadsData?.zed_threads?.filter(
                        t => t.work_session?.helix_session_id && t.work_session.helix_session_id !== task?.planning_session_id
                      ) || [];
                      if (extraThreads.length === 0) return null;
                      return (
                        <Select
                          size="small"
                          variant="standard"
                          value={selectedThreadSessionId || "planning"}
                          onChange={(e) => {
                            const val = e.target.value as string;
                            setSelectedThreadSessionId(
                              val === "planning" ? null : val,
                            );
                          }}
                          sx={{
                            fontSize: "0.8rem",
                            fontWeight: 500,
                            color: "text.secondary",
                            minWidth: 80,
                            maxWidth: 140,
                            ml: 1,
                            "&:before": { display: "none" },
                            "&:after": { display: "none" },
                            "& .MuiSelect-select": { py: 0 },
                          }}
                        >
                          <MenuItem value="planning">Main thread</MenuItem>
                          {extraThreads.map((thread, index) => {
                            const sessionId = thread.work_session?.helix_session_id;
                            if (!sessionId) return null;
                            const label =
                              thread.work_session?.name ||
                              thread.work_session?.implementation_task_title ||
                              `Thread ${index + 2}`;
                            return (
                              <MenuItem key={sessionId} value={sessionId}>
                                {label}
                              </MenuItem>
                            );
                          })}
                        </Select>
                      );
                    })()}
                  </Box>
                  <SandboxStatusIndicator state={sandboxIndicatorState} />
                  {contentCollapsed ? (
                    <Tooltip
                      title={
                        !isHeadless && (currentView === "desktop" || currentView === "chat")
                          ? "Desktop stream is paused while hidden"
                          : "Show task panel"
                      }
                    >
                      <Button
                        size="small"
                        variant="outlined"
                        aria-label={
                          !isHeadless && (currentView === "desktop" || currentView === "chat")
                            ? "Show desktop panel"
                            : "Show task panel"
                        }
                        onClick={showContentPanel}
                        startIcon={
                          !isHeadless && (currentView === "desktop" || currentView === "chat")
                            ? <MonitorPlay size={18} />
                            : <PanelRight size={18} />
                        }
                        sx={{
                          ml: 0.75,
                          minWidth: 0,
                          px: 1,
                          height: 40,
                          flexShrink: 0,
                          whiteSpace: "nowrap",
                          color: "text.secondary",
                          borderColor: "divider",
                          "&:hover": {
                            color: "text.primary",
                            borderColor: "text.secondary",
                          },
                        }}
                      >
                        {!isHeadless && (currentView === "desktop" || currentView === "chat")
                          ? "Show desktop"
                          : "Show task panel"}
                      </Button>
                    </Tooltip>
                  ) : (
                    <Tooltip title="Collapse chat panel">
                      <IconButton
                        size="small"
                        aria-label="Collapse chat panel"
                        onClick={() => {
                          setChatCollapsed(true);
                          // Switch to desktop view when collapsing chat
                          if (currentView === "chat") {
                            handleViewChange(isHeadless ? "changes" : "desktop");
                          }
                        }}
                        sx={taskToolbarIconButtonSx}
                      >
                        <PanelLeft size={18} />
                      </IconButton>
                    </Tooltip>
                  )}
                </Box>
                <AgentChat
                  sessionId={activeSessionId}
                  specTaskId={task.id}
                  projectId={task.project_id}
                  appendText={terminalChatAppendText}
                  enableInteractionDebugCopy
                  onWillSend={handleWillSend}
                  leadingActions={(
                    <CodeAgentExecutionControls
                      value={currentExecutionConfig?.code_agent_config || task.code_agent_config}
                      interactiveEmbedTaskId={hideControls ? task.id : undefined}
                      sandboxResourceOverrides={task.sandbox_resource_overrides}
                      sandboxRuntime={task.sandbox_runtime}
                      sandboxDisplay={task.sandbox_display}
                      onChange={(config) => handleAgentModelChange("", {}, config)}
                      onSandboxResourceOverridesChange={handleSandboxResourcesChange}
                      onSandboxDisplayChange={handleSandboxDisplayChange}
                      disabled={updateExecutionConfig.isPending}
                      compact
                    />
                  )}
                  footerContent={taskChatMetadata}
                  actionCards={prProposalHeader}
                  placeholder={
                    sessionData?.config?.paused
                      ? "This session is paused — open the forked child to keep chatting"
                      : "Send message to agent..."
                  }
                  disabled={!!sessionData?.config?.paused}
                  reviewComments={activeWorkspaceComments}
                  onRemoveReviewComment={removeWorkspaceComment}
                  onReviewCommentsSent={clearWorkspaceComments}
                />
              </Box>
            </Panel>

            {/* Resize handle */}
            <PanelResizeHandle
              style={{
                width: contentCollapsed ? 0 : 6,
                background: lightTheme.isLight ? 'rgba(0, 0, 0, 0.06)' : 'rgba(255, 255, 255, 0.08)',
                cursor: contentCollapsed ? "default" : "col-resize",
                transition: "background 0.15s",
                overflow: "hidden",
              }}
            >
              <div
                style={{
                  width: 2,
                  height: "100%",
                  margin: "0 auto",
                  background: lightTheme.isLight ? 'rgba(0, 0, 0, 0.12)' : 'rgba(255, 255, 255, 0.12)',
                  borderRadius: 1,
                }}
              />
            </PanelResizeHandle>

            {/* Right: Content panel - switches between desktop/changes/details */}
            <Panel
              id="spec-task-content"
              defaultSize="50%"
              minSize="25%"
              collapsible={allowContentCollapse}
              collapsedSize={0}
              panelRef={contentPanelRef}
              onResize={(size) => setContentCollapsed(size.asPercentage === 0)}
              style={{
                overflow: "hidden",
                visibility: contentCollapsed ? "hidden" : "visible",
              }}
            >
              <Box
                sx={{
                  height: "100%",
                  display: "flex",
                  flexDirection: "column",
                  overflow: "hidden",
                }}
              >
                {/* View toggle header - above content area only */}
                <SpecTaskViewToolbar
                  currentView={currentView}
                  onViewChange={handleViewChange}
                  hasSession
                  showPlan={planningWorkspace || !!latestDesignReview?.id}
                  showDesktop={!isHeadless}
                  showBrowser={!planningWorkspace}
                  showUsage
                  renderActions={(density) =>
                    renderTaskActions("inline", density)
                  }
                  onToggleTerminal={toggleTerminalDrawer}
                  terminalOpen={terminalDrawerState.open}
                  showStart={effectiveIsDesktopPaused}
                  onStart={handleStartSession}
                  startBusy={isStarting || isDesktopStarting}
                  showStop={isDesktopRunning}
                  onStop={() => setStopConfirmOpen(true)}
                  stopBusy={isStopping}
                  showRestart={isDesktopRunning}
                  onRestart={() => setRestartConfirmOpen(true)}
                  restartBusy={isRestarting || isDesktopStarting}
                  showKeepAlive={isDesktopRunning}
                  keepAlive={task.keep_alive}
                  onToggleKeepAlive={handleToggleKeepAlive}
                  keepAliveBusy={updateSpecTask.isPending}
                  showUpload={isDesktopRunning}
                  onUpload={handleUploadClick}
                  uploadBusy={isUploading}
                  renderMenuItems={renderTaskMenuItems}
                  onCollapsePanel={
                    allowContentCollapse ? collapseContentPanel : undefined
                  }
                  onClosePanel={allowContentCollapse ? undefined : onClose}
                  {...(hideControls ? embedControlOverrides : {})}
                />

                {/* In split-view layout, "chat" falls through to desktop since chat
                    is already visible in the left panel */}
                {currentView === "agents" && (
                  <SubagentsPanel interactions={subagentInteractions} />
                )}
                {currentView === "plan" && (
                  <Box sx={{ flex: 1, minHeight: 0, overflow: "hidden" }}>
                    {latestDesignReview?.id ? (
                      <DesignReviewContent
                        specTaskId={task.id}
                        reviewId={latestDesignReview.id}
                        onClose={() => handleViewChange(isHeadless ? "changes" : "desktop")}
                        onImplementationStarted={() => {
                          void queryClient.invalidateQueries({ queryKey: ["spec-tasks", task.id] });
                          handleViewChange(isHeadless ? "changes" : "desktop");
                        }}
                        hideTitle
                        hideReviewActions={hideControls}
                        onQueueComment={upsertWorkspaceComment}
                        onSendComment={sendWorkspaceComment}
                      />
                    ) : (
                      <PlanningDocumentsPlaceholder pushError={task.last_push_error} />
                    )}
                  </Box>
                )}
                {!contentCollapsed && !isHeadless && (currentView === "desktop" || currentView === "chat") &&
                  (isTaskCompleted && isDesktopPaused ? (
                    <TaskSessionPlaceholder
                      tone="finished"
                      title="Task finished"
                      description="This task has been merged to the default branch. Its sandbox is stopped."
                      onStart={handleStartSession}
                      starting={isStarting || isDesktopStarting}
                    />
                  ) : isTaskArchived ? (
                    <TaskSessionPlaceholder
                      tone="archived"
                      title="Task archived"
                      description="This task has been archived. The agent session has ended."
                    />
                  ) : (
                    <ExternalAgentDesktopViewer
                      sessionId={activeSessionId}
                      sandboxId={activeSessionId}
                      mode="stream"
                      onClientIdCalculated={setClientUniqueId}
                      displayWidth={displaySettings.width}
                      displayHeight={displaySettings.height}
                      displayFps={displaySettings.fps}
                      startupErrorMessage={desktopStartupMessage}
                      connectSubscriptionLabel={connectSubscriptionLabel}
                      onConnectSubscription={connectSubscription}
                      initialSandboxState={isQueuedForPlanning ? "starting" : undefined}
                    />
                  ))}
                {currentView === "browser" &&
                  (isTaskArchived ? (
                    <TaskSessionPlaceholder
                      tone="archived"
                      title="Task archived"
                      description="This task has been archived. The agent session has ended."
                    />
                  ) : effectiveIsDesktopPaused ? (
                    <TaskSessionPlaceholder
                      tone={isTaskCompleted ? "finished" : "paused"}
                      title={isTaskCompleted ? "Task finished" : "Desktop not running"}
                      description={
                        isTaskCompleted
                          ? "This task has been merged to the default branch. Start the desktop to preview its web apps."
                          : "Start the desktop to preview a localhost web app from this sandbox."
                      }
                      detail={desktopStartupMessage}
                      onStart={handleStartSession}
                      starting={isStarting || isDesktopStarting}
                    />
                  ) : (
                    <SandboxBrowser sessionId={activeSessionId} />
                  ))}
                {(currentView === "changes" || currentView === "files") && (
                  <DiffViewer
                    sessionId={activeSessionId}
                    baseBranch={defaultBranchName}
                    pollInterval={3000}
                    primarySurface={currentView === "files" ? "files" : "changes"}
                    onPrimarySurfaceChange={handleViewChange}
                    onStartDesktop={handleStartSession}
                    connectSubscriptionLabel={connectSubscriptionLabel}
                    onConnectSubscription={connectSubscription}
                    desktopUnavailableDetail={desktopStartupMessage}
                    desktopRunning={!effectiveIsDesktopPaused}
                    isDesktopStarting={isStarting || isDesktopStarting}
                    desktopUnavailableTitle={isTaskCompleted ? "Task finished" : undefined}
                    desktopUnavailableDescription={
                      isTaskCompleted
                        ? "This task has been merged to the default branch. Start the desktop to review its workspace."
                        : undefined
                    }
                    comments={activeWorkspaceComments}
                    onUpsertComment={upsertWorkspaceComment}
                    onRemoveComment={removeWorkspaceComment}
                  />
                )}
                {currentView === "usage" && activeSessionId && !hideControls && (
                  <Box sx={{ flex: 1, overflow: "auto", p: { xs: 1.5, sm: 2 } }}>
                    <SessionUsagePanel sessionId={activeSessionId} />
                  </Box>
                )}
                {currentView === "details" && (
                  <Box
                    sx={{
                      flex: 1,
                      overflow: "auto",
                      p: { xs: 1.5, sm: 2 },
                    }}
                  >
                    {renderDetailsContent()}
                  </Box>
                )}
              </Box>
            </Panel>
          </PanelGroup>
        ) : (
          <>
            {/* Mobile layout OR no active session: single view at a time */}
            {/* A toolbar is useful only when there are multiple session views. */}
            {activeSessionId && (
              <SpecTaskViewToolbar
                currentView={currentView}
                onViewChange={handleViewChange}
                hasSession
                showChatTab
                showPlan={planningWorkspace || !!latestDesignReview?.id}
                showDesktop={!isHeadless}
                showBrowser={!planningWorkspace}
                showUsage
                renderActions={(density) =>
                  renderTaskActions("inline", density)
                }
                onToggleTerminal={toggleTerminalDrawer}
                terminalOpen={terminalDrawerState.open}
                showStart={effectiveIsDesktopPaused}
                onStart={handleStartSession}
                startBusy={isStarting || isDesktopStarting}
                showStop={isDesktopRunning}
                onStop={() => setStopConfirmOpen(true)}
                stopBusy={isStopping}
                showRestart={isDesktopRunning}
                onRestart={() => setRestartConfirmOpen(true)}
                restartBusy={isRestarting || isDesktopStarting}
                showKeepAlive={isDesktopRunning}
                keepAlive={task.keep_alive}
                onToggleKeepAlive={handleToggleKeepAlive}
                keepAliveBusy={updateSpecTask.isPending}
                showUpload={isDesktopRunning}
                onUpload={handleUploadClick}
                uploadBusy={isUploading}
                renderMenuItems={renderTaskMenuItems}
                onRestoreSplit={
                  isBigScreen && chatCollapsed
                    ? () => setChatCollapsed(false)
                    : undefined
                }
                onCollapsePanel={
                  allowContentCollapse && isBigScreen
                    ? collapseContentPanel
                    : undefined
                }
                onClosePanel={
                  allowContentCollapse && isBigScreen ? undefined : onClose
                }
                {...(hideControls ? embedControlOverrides : {})}
              />
            )}

            {/* Chat View - mobile only */}
            {activeSessionId && currentView === "chat" && (
              <Box
                sx={{
                  flex: 1,
                  display: "flex",
                  flexDirection: "column",
                  minHeight: 0,
                  overflow: "hidden",
                }}
              >
                {(() => {
                  const extraThreads = zedThreadsData?.zed_threads?.filter(
                    t => t.work_session?.helix_session_id && t.work_session.helix_session_id !== task?.planning_session_id
                  ) || [];
                  if (extraThreads.length === 0) return null;
                  return (
                    <Box
                      sx={{
                        px: 1.5,
                        py: 0.5,
                        borderBottom: "1px solid",
                        borderColor: "divider",
                        flexShrink: 0,
                      }}
                    >
                      <Select
                        size="small"
                        variant="standard"
                        value={selectedThreadSessionId || "planning"}
                        onChange={(e) => {
                          const val = e.target.value as string;
                          setSelectedThreadSessionId(
                            val === "planning" ? null : val,
                          );
                        }}
                        sx={{
                          fontSize: "0.875rem",
                          fontWeight: 500,
                          color: "text.secondary",
                          minWidth: 100,
                          "&:before": { display: "none" },
                          "&:after": { display: "none" },
                          "& .MuiSelect-select": { py: 0 },
                        }}
                      >
                        <MenuItem value="planning">Main thread</MenuItem>
                        {extraThreads.map((thread, index) => {
                          const sessionId =
                            thread.work_session?.helix_session_id;
                          if (!sessionId) return null;
                          const label =
                            thread.work_session?.name ||
                            thread.work_session?.implementation_task_title ||
                            `Thread ${index + 2}`;
                          return (
                            <MenuItem key={sessionId} value={sessionId}>
                              {label}
                            </MenuItem>
                          );
                        })}
                      </Select>
                    </Box>
                  );
                })()}
                <AgentChat
                  sessionId={activeSessionId}
                  specTaskId={task.id}
                  projectId={task.project_id}
                  appendText={terminalChatAppendText}
                  enableInteractionDebugCopy
                  onWillSend={handleWillSend}
                  leadingActions={(
                    <CodeAgentExecutionControls
                      value={currentExecutionConfig?.code_agent_config || task.code_agent_config}
                      interactiveEmbedTaskId={hideControls ? task.id : undefined}
                      sandboxResourceOverrides={task.sandbox_resource_overrides}
                      sandboxRuntime={task.sandbox_runtime}
                      sandboxDisplay={task.sandbox_display}
                      onChange={(config) => handleAgentModelChange("", {}, config)}
                      onSandboxResourceOverridesChange={handleSandboxResourcesChange}
                      onSandboxDisplayChange={handleSandboxDisplayChange}
                      disabled={updateExecutionConfig.isPending}
                      compact
                    />
                  )}
                  footerContent={taskChatMetadata}
                  actionCards={prProposalHeader}
                  placeholder={
                    sessionData?.config?.paused
                      ? "This session is paused — open the forked child to keep chatting"
                      : "Send message to agent..."
                  }
                  disabled={!!sessionData?.config?.paused}
                  reviewComments={activeWorkspaceComments}
                  onRemoveReviewComment={removeWorkspaceComment}
                  onReviewCommentsSent={clearWorkspaceComments}
                />
              </Box>
            )}

            {/* Agents View - mobile */}
            {activeSessionId && currentView === "agents" && (
              <SubagentsPanel interactions={subagentInteractions} />
            )}

            {activeSessionId && currentView === "plan" && (
              <Box sx={{ flex: 1, overflow: "hidden" }}>
                {latestDesignReview?.id ? (
                  <DesignReviewContent
                    specTaskId={task.id}
                    reviewId={latestDesignReview.id}
                    onClose={() => handleViewChange("chat")}
                    onImplementationStarted={() => {
                      void queryClient.invalidateQueries({ queryKey: ["spec-tasks", task.id] });
                      handleViewChange("chat");
                    }}
                    hideTitle
                    hideReviewActions={hideControls}
                    onQueueComment={upsertWorkspaceComment}
                    onSendComment={sendWorkspaceComment}
                  />
                ) : (
                  <PlanningDocumentsPlaceholder pushError={task.last_push_error} />
                )}
              </Box>
            )}

            {/* Desktop View - mobile */}
            {activeSessionId && !isHeadless && currentView === "desktop" && (
              <Box
                sx={{
                  flex: 1,
                  display: "flex",
                  flexDirection: "column",
                  overflow: "hidden",
                }}
              >
                {isTaskCompleted && isDesktopPaused ? (
                  <TaskSessionPlaceholder
                    tone="finished"
                    title="Task finished"
                    description="This task has been merged to the default branch. Its sandbox is stopped."
                    onStart={handleStartSession}
                    starting={isStarting || isDesktopStarting}
                  />
                ) : isTaskArchived ? (
                  <TaskSessionPlaceholder
                    tone="archived"
                    title="Task archived"
                    description="This task has been archived. The agent session has ended."
                  />
                ) : (
                  <ExternalAgentDesktopViewer
                    sessionId={activeSessionId}
                    sandboxId={activeSessionId}
                    mode="stream"
                    onClientIdCalculated={setClientUniqueId}
                    displayWidth={displaySettings.width}
                    displayHeight={displaySettings.height}
                    displayFps={displaySettings.fps}
                    startupErrorMessage={desktopStartupMessage}
                    connectSubscriptionLabel={connectSubscriptionLabel}
                    onConnectSubscription={connectSubscription}
                    initialSandboxState={isQueuedForPlanning ? "starting" : undefined}
                  />
                )}
              </Box>
            )}

            {/* Browser View - mobile */}
            {activeSessionId && currentView === "browser" && (
              <Box
                sx={{
                  flex: 1,
                  display: "flex",
                  flexDirection: "column",
                  minHeight: 0,
                  overflow: "hidden",
                }}
              >
                {isTaskArchived ? (
                  <TaskSessionPlaceholder
                    tone="archived"
                    title="Task archived"
                    description="This task has been archived. The agent session has ended."
                  />
                ) : effectiveIsDesktopPaused ? (
                  <TaskSessionPlaceholder
                    tone={isTaskCompleted ? "finished" : "paused"}
                    title={isTaskCompleted ? "Task finished" : "Desktop not running"}
                    description={
                      isTaskCompleted
                        ? "This task has been merged to the default branch. Start the desktop to preview its web apps."
                        : "Start the desktop to preview a localhost web app from this sandbox."
                    }
                    detail={desktopStartupMessage}
                    onStart={handleStartSession}
                    starting={isStarting || isDesktopStarting}
                  />
                ) : (
                  <SandboxBrowser sessionId={activeSessionId} />
                )}
              </Box>
            )}

            {/* Workspace review - mobile */}
            {activeSessionId && (currentView === "changes" || currentView === "files") && (
              <Box sx={{ flex: 1, overflow: "hidden" }}>
                <DiffViewer
                  sessionId={activeSessionId}
                  baseBranch={defaultBranchName}
                  pollInterval={3000}
                  primarySurface={currentView === "files" ? "files" : "changes"}
                  onPrimarySurfaceChange={handleViewChange}
                  onStartDesktop={handleStartSession}
                  connectSubscriptionLabel={connectSubscriptionLabel}
                  onConnectSubscription={connectSubscription}
                  desktopUnavailableDetail={desktopStartupMessage}
                  desktopRunning={!effectiveIsDesktopPaused}
                  isDesktopStarting={isStarting || isDesktopStarting}
                  desktopUnavailableTitle={isTaskCompleted ? "Task finished" : undefined}
                  desktopUnavailableDescription={
                    isTaskCompleted
                      ? "This task has been merged to the default branch. Start the desktop to review its workspace."
                      : undefined
                  }
                  comments={activeWorkspaceComments}
                  onUpsertComment={upsertWorkspaceComment}
                  onRemoveComment={removeWorkspaceComment}
                />
              </Box>
            )}

            {activeSessionId && currentView === "usage" && !hideControls && (
              <Box sx={{ flex: 1, overflow: "auto", p: { xs: 1.5, sm: 2 } }}>
                <SessionUsagePanel sessionId={activeSessionId} />
              </Box>
            )}

            {/* Details View - mobile/no session */}
            {currentView === "details" && (
              <Box
                sx={{
                  flex: 1,
                  overflow: "auto",
                  p: { xs: 1.5, sm: 2 },
                }}
              >
                {renderDetailsContent()}
              </Box>
            )}
          </>
        )}
      </Box>

      {terminalDrawerState.open && activeSessionId && (
        <Suspense
          fallback={(
            <Box role="status" sx={{ height: 64, display: "grid", placeItems: "center" }}>
              <Typography color="text.secondary">Loading terminal...</Typography>
            </Box>
          )}
        >
          <SpecTaskTerminalDrawer
            sessionId={activeSessionId}
            running={isDesktopRunning}
            height={terminalDrawerState.height}
            onHeightChange={setTerminalDrawerHeight}
            onClose={closeTerminalDrawer}
            onCopyToChat={copyTerminalSelectionToChat}
          />
        </Suspense>
      )}

      {/* Display change on a running desktop */}
      <Dialog
        open={!!pendingSandboxDisplay}
        onClose={() => setPendingSandboxDisplay(null)}
      >
        <DialogTitle>
          Restart the desktop to switch to {sandboxResolutionLabel(pendingSandboxDisplay || undefined, nativeDisplay)}?
        </DialogTitle>
        <DialogContent>
          <DialogContentText>
            The desktop resolution is set when the desktop starts. Restarting
            stops the current agent container and starts a fresh one; any
            unsaved files in the sandbox may be lost. Choose Later to apply it
            on the next restart instead.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setPendingSandboxDisplay(null)}>Cancel</Button>
          <Button onClick={() => void applyPendingSandboxDisplay(false)}>Later</Button>
          <Button
            onClick={() => void applyPendingSandboxDisplay(true)}
            color="warning"
            variant="contained"
            disabled={isRestarting}
            startIcon={<RestartAltIcon />}
          >
            Restart now
          </Button>
        </DialogActions>
      </Dialog>

      {/* Restart Session Confirmation */}
      <Dialog
        open={restartConfirmOpen}
        onClose={() => setRestartConfirmOpen(false)}
      >
        <DialogTitle>Restart Agent Session?</DialogTitle>
        <DialogContent>
          <DialogContentText>
            This will stop the current agent container and start a fresh one.
            Any unsaved files in the sandbox may be lost. A progress summary
            request will be queued; existing recovery work may run first. When
            the agent handles the summary request, it will wait for you to
            reply "Continue" before doing more work.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setRestartConfirmOpen(false)}>Cancel</Button>
          <Button
            onClick={handleRestartSession}
            color="warning"
            variant="contained"
            disabled={isRestarting}
            startIcon={
              isRestarting ? <CircularProgress size={16} /> : <RestartAltIcon />
            }
          >
            Restart
          </Button>
        </DialogActions>
      </Dialog>

      {/* Stop Session Confirmation */}
      <Dialog open={stopConfirmOpen} onClose={() => setStopConfirmOpen(false)}>
        <DialogTitle>Stop Desktop?</DialogTitle>
        <DialogContent>
          <DialogContentText>
            This will stop the desktop environment. Any unsaved files in memory
            (e.g., IDE buffers) may be lost. You can start it again later.
          </DialogContentText>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setStopConfirmOpen(false)}>Cancel</Button>
          <Button
            onClick={handleStopSession}
            color="error"
            variant="contained"
            disabled={isStopping}
            startIcon={
              isStopping ? <CircularProgress size={16} /> : <StopIcon />
            }
          >
            Stop
          </Button>
        </DialogActions>
      </Dialog>

      <MarkDoneDialog
        open={markDoneOpen}
        onClose={() => setMarkDoneOpen(false)}
        taskId={task.id || ""}
        openPullRequests={openPullRequestCount(task)}
      />

      {/* Clone Task Dialog */}
      <CloneTaskDialog
        open={showCloneDialog}
        onClose={() => setShowCloneDialog(false)}
        taskId={taskId}
        taskName={task?.name || ""}
        sourceProjectId={task?.project_id || ""}
      />

      <SpecTaskShareDialog
        open={shareDialogOpen}
        onClose={() => setShareDialogOpen(false)}
        shareUrl={publicLink}
        isPublic={isPublicDesignDocs}
        updating={updatingPublic}
        onToggle={handlePublicToggle}
      />

      {/* Clone Group Progress Dialog */}
      <Dialog
        open={selectedCloneGroupId !== null}
        onClose={() => setSelectedCloneGroupId(null)}
        maxWidth="md"
        fullWidth
      >
        <DialogTitle
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
          }}
        >
          Clone Batch Progress
          <IconButton
            size="small"
            onClick={() => setSelectedCloneGroupId(null)}
          >
            <CloseIcon />
          </IconButton>
        </DialogTitle>
        <DialogContent>
          {selectedCloneGroupId && (
            <CloneGroupProgressFull groupId={selectedCloneGroupId} />
          )}
        </DialogContent>
      </Dialog>

      {/* Archive Confirmation Dialog */}
      <ArchiveConfirmDialog
        open={archiveConfirmOpen}
        onClose={() => setArchiveConfirmOpen(false)}
        onConfirm={performArchive}
        taskName={task?.name}
        isArchiving={isArchiving}
      />
    </Box>
  );
};

export default SpecTaskDetailContent;
