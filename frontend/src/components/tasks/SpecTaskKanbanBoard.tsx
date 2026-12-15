import React, { useState, useEffect, useMemo, useCallback, useLayoutEffect, useRef } from "react";
import { matchesAllTokens } from "../../utils/searchUtils";
import {
  getKanbanScrollState,
  saveKanbanHorizontalScroll,
  saveKanbanColumnScroll,
} from "./kanbanScrollMemory";
import Box from "@mui/material/Box";
import Typography from "@mui/material/Typography";
import Card from "@mui/material/Card";
import CardContent from "@mui/material/CardContent";
import CardHeader from "@mui/material/CardHeader";
import Grid from "@mui/material/Grid";
import Button from "@mui/material/Button";
import Chip from "@mui/material/Chip";
import LinearProgress from "@mui/material/LinearProgress";
import CircularProgress from "@mui/material/CircularProgress";
import Alert from "@mui/material/Alert";
import Dialog from "@mui/material/Dialog";
import DialogTitle from "@mui/material/DialogTitle";
import DialogContent from "@mui/material/DialogContent";
import DialogActions from "@mui/material/DialogActions";
import TextField from "@mui/material/TextField";
import IconButton from "@mui/material/IconButton";
import Collapse from "@mui/material/Collapse";
import Stack from "@mui/material/Stack";
import Divider from "@mui/material/Divider";
import Badge from "@mui/material/Badge";
import Tooltip from "@mui/material/Tooltip";
import Select from "@mui/material/Select";
import FormControl from "@mui/material/FormControl";
import InputLabel from "@mui/material/InputLabel";
import Avatar from "@mui/material/Avatar";
import InputAdornment from "@mui/material/InputAdornment";
import Autocomplete from "@mui/material/Autocomplete";
import { useSortable } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import { getCSRFToken } from "../../utils/csrf";
import ExpandMoreIcon from "@mui/icons-material/ExpandMore";
import ExpandLessIcon from "@mui/icons-material/ExpandLess";
import GitIcon from "@mui/icons-material/Source";
import SpecIcon from "@mui/icons-material/Description";
import PlayIcon from "@mui/icons-material/PlayArrow";
import ApproveIcon from "@mui/icons-material/CheckCircle";
import CancelIcon from "@mui/icons-material/Cancel";
import MoreIcon from "@mui/icons-material/MoreVert";
import CodeIcon from "@mui/icons-material/Code";
import TimelineIcon from "@mui/icons-material/Timeline";
import TreeIcon from "@mui/icons-material/AccountTree";
import EditIcon from "@mui/icons-material/Edit";
import DeleteIcon from "@mui/icons-material/Delete";
import CloseIcon from "@mui/icons-material/Close";
import RefreshIcon from "@mui/icons-material/Refresh";
import RestoreIcon from "@mui/icons-material/Restore";
import VisibilityOffIcon from "@mui/icons-material/VisibilityOff";
import CircleIcon from "@mui/icons-material/Circle";
import DesignDocsIcon from "@mui/icons-material/MenuBook";
import StopIcon from "@mui/icons-material/Stop";
import LaunchIcon from "@mui/icons-material/RocketLaunch";
import InfoIcon from "@mui/icons-material/InfoOutlined";
import AutoPlayIcon from "@mui/icons-material/PlayArrowRounded";
import SearchIcon from "@mui/icons-material/Search";
import ClearIcon from "@mui/icons-material/Clear";
import CelebrationIcon from "@mui/icons-material/Celebration";
import KeyboardReturnIcon from "@mui/icons-material/KeyboardReturn";
// Removed drag-and-drop imports to prevent infinite loops
import { useTheme } from "@mui/material/styles";
import useMediaQuery from "@mui/material/useMediaQuery";
import MobileColumnSidebar from "./MobileColumnSidebar";
// Removed date-fns dependency - using native JavaScript instead

import useApi from "../../hooks/useApi";
import useAccount from "../../hooks/useAccount";
import useRouter from "../../hooks/useRouter";
import { getBrowserLocale } from "../../hooks/useBrowserLocale";
import ArchiveConfirmDialog from "./ArchiveConfirmDialog";
import TaDaAnimation from "./TaDaAnimation";
import TaskCard, {
  SpecTaskWithExtras,
  KanbanColumn as TaskCardKanbanColumn,
  TaskDependency,
} from "./TaskCard";
import { useQueryClient } from "@tanstack/react-query";
import {
  SpecTask,
  useArchiveSpecTask,
  useSpecTasks,
  useBatchTaskProgress,
  useBatchTaskUsage,
} from "../../services/specTaskService";
import {
  ServerTaskProgressResponse,
  ServerBatchTaskUsageMetric,
} from "../../api/api";
import { useGetProject, useUpdateProject } from "../../services/projectService";
import useSnackbar from "../../hooks/useSnackbar";
import { useOAuthFlow } from "../../hooks/useOAuthFlow";
import { useListOAuthProviders } from "../../services/oauthProvidersService";
import { findOAuthProviderForType, vcsScopesForProvider } from "../../utils/oauthProviders";
import { readResponseError } from "../../utils/responseError";
import BacklogTableView from "./BacklogTableView";
import VCSConnectionLozenges from "./VCSConnectionLozenges";
import { useCreateSampleRepository } from "../../services/gitRepositoryService";
import { useSampleTypes } from "../../hooks/useSampleTypes";
import { useAttentionEvents, AttentionEvent } from "../../hooks/useAttentionEvents";
import { getNewTaskShortcutLabel } from "./specTaskKeyboardShortcuts";
import { NO_MEMBERS, useOrganizationMembers } from "../../services/orgService";

// SpecTask types and statuses
type SpecTaskPhase =
  | "backlog"
  | "planning"
  | "review"
  | "implementation"
  | "pull_request"
  | "completed";
type SpecTaskPriority = "low" | "medium" | "high" | "critical";

// Helper function to map backend status to frontend phase
// IMPORTANT: This must be used consistently everywhere to prevent tasks from disappearing
function mapStatusToPhase(status: string): {
  phase: SpecTaskPhase;
  planningStatus:
    | "none"
    | "active"
    | "pending_review"
    | "completed"
    | "failed"
    | "queued";
  hasSpecs: boolean;
} {
  let phase: SpecTaskPhase = "backlog";
  let planningStatus:
    | "none"
    | "active"
    | "pending_review"
    | "completed"
    | "failed"
    | "queued" = "none";
  let hasSpecs = status !== "backlog";

  // Queued states - show in planning/implementation (user clicked Start, waiting for orchestrator)
  if (status === "queued_spec_generation") {
    phase = "planning";
    planningStatus = "queued";
    hasSpecs = false;
  } else if (status === "queued_implementation") {
    phase = "implementation";
    planningStatus = "queued";
    hasSpecs = false;
  }
  // Spec generation phase
  else if (status === "spec_generation") {
    phase = "planning";
    planningStatus = "active";
  }
  // Spec review/revision phase
  else if (
    status === "spec_review" ||
    status === "spec_revision" ||
    status === "spec_approved"
  ) {
    phase = "review";
    planningStatus = "pending_review";
  }
  // Implementation phase (all implementation-related statuses)
  else if (
    status === "implementation_queued" ||
    status === "implementation" ||
    status === "implementing" ||
    status === "implementation_review" ||
    status === "implementation_failed"
  ) {
    phase = "implementation";
    planningStatus = "completed";
  }
  // Pull Request phase (external repos - awaiting merge)
  else if (status === "pull_request") {
    phase = "pull_request";
    planningStatus = "completed";
  }
  // Completed/Merged phase
  else if (status === "done" || status === "completed") {
    phase = "completed";
    planningStatus = "completed";
  }
  // Failed spec generation - show in backlog with error state
  else if (status === "spec_failed") {
    phase = "backlog";
    planningStatus = "failed";
    hasSpecs = false;
  }
  // Default: backlog (for 'backlog' status and any unknown status)
  // hasSpecs is already set based on status !== 'backlog'

  return { phase, planningStatus, hasSpecs };
}

// HelixOS names its unattended bot-run tasks with this prefix; hidden by default
const HELIXOS_BOT_TASK_PREFIX = "[helixos:bot=";

// Board-specific extensions of SpecTaskWithExtras (imported from TaskCard)
// Use type alias to avoid TS2719 "two different types with this name" error
type BoardTask = SpecTaskWithExtras & {
  hasSpecs?: boolean;
  completed_at?: string;
  branch_prefix?: string;
  planning_options?: Record<string, unknown>;
  spec_approval?: Record<string, unknown>;
  design_review_id?: string;
  external_agent_id?: string;
  estimated_hours?: number;
  last_push_at?: string;
  last_push_commit_hash?: string;
  merge_commit_hash?: string;
  merged_at?: string;
  original_prompt?: string;
  last_prompt_content?: string;
  implementation_plan?: string;
  design_doc_path?: string;
  description?: string;
  priority?: string;
  organization_id?: string;
  project_id?: string;
  user_id?: string;
  created_at?: string;
  created_by?: string;
  gitRepositoryId?: string;
  gitRepositoryUrl?: string;
  lastActivity?: string;
  activeSessionsCount?: number;
  completedSessionsCount?: number;
  specApprovalNeeded?: boolean;
  onReviewDocs?: (task: BoardTask) => void;
};

interface KanbanColumn extends TaskCardKanbanColumn {
  title: string;
  color: string;
  backgroundColor: string;
  description: string;
  tasks: BoardTask[];
}

interface SpecTaskKanbanBoardProps {
  userId?: string;
  projectId?: string; // Filter tasks by project ID
  onCreateTask?: () => void;
  onTaskClick?: (task: any) => void;
  onRefresh?: () => void;
  refreshing?: boolean;
  refreshTrigger?: number;
  wipLimits?: {
    planning: number;
    review: number;
    implementation: number;
  };
  focusTaskId?: string; // Task ID to focus "Start Planning" button on (for newly created tasks)
  hasExternalRepo?: boolean; // When true, project uses external repo (ADO) - Accept button becomes "Open PR"
  showArchived?: boolean; // Show archived tasks instead of active tasks
  showMetrics?: boolean; // Show metrics in task cards
  showMerged?: boolean; // Show merged column
  showBotTasks?: boolean; // Show HelixOS bot-run tasks (name starts with "[helixos:bot=")
}

const DroppableColumn: React.FC<{
  column: KanbanColumn;
  columns: KanbanColumn[];
  onStartPlanning?: (task: SpecTaskWithExtras) => Promise<void>;
  onArchiveTask?: (
    task: SpecTaskWithExtras,
    archived: boolean,
    shiftKey?: boolean,
  ) => Promise<void>;
  onTaskClick?: (task: SpecTaskWithExtras) => void;
  onReviewDocs?: (task: SpecTaskWithExtras) => void;
  projectId?: string;
  focusTaskId?: string;
  archivingTaskIds?: ReadonlyMap<string, boolean>;
  hasExternalRepo?: boolean;
  showMetrics?: boolean;
  theme: any;
  onHeaderClick?: () => void;
  /** Batch progress data keyed by task ID - avoids per-card polling */
  batchProgressData?: Record<string, ServerTaskProgressResponse>;
  /** Batch usage data keyed by task ID - avoids per-card polling */
  batchUsageData?: Record<string, ServerBatchTaskUsageMetric[]>;
  autoStartBacklogTasks?: boolean;
  onToggleAutoStart?: () => void;
  onArchiveAllMerged?: () => void;
  highlightedTaskIds?: string[] | null;
  onDependencyHoverStart?: (taskIds: string[]) => void;
  onDependencyHoverEnd?: () => void;
  fullWidth?: boolean;
  searchFilter?: string;
  columnBodyRef?: (node: HTMLDivElement | null) => void;
  onColumnScroll?: (e: React.UIEvent<HTMLDivElement>) => void;
}> = ({
  column,
  columns,
  onStartPlanning,
  onArchiveTask,
  onTaskClick,
  onReviewDocs,
  projectId,
  focusTaskId,
  archivingTaskIds,
  hasExternalRepo,
  showMetrics,
  theme,
  onHeaderClick,
  batchProgressData,
  batchUsageData,
  autoStartBacklogTasks,
  onToggleAutoStart,
  onArchiveAllMerged,
  highlightedTaskIds,
  onDependencyHoverStart,
  onDependencyHoverEnd,
  fullWidth,
  searchFilter,
  columnBodyRef,
  onColumnScroll,
}): JSX.Element => {

  const { events: attentionEvents } = useAttentionEvents();
  const taskAttentionEventsMap = useMemo(() => {
    const map: Record<string, AttentionEvent[]> = {};
    for (const event of attentionEvents) {
      if (event.event_type === 'agent_interaction_completed' && !event.acknowledged_at) {
        if (!map[event.spec_task_id]) map[event.spec_task_id] = [];
        map[event.spec_task_id].push(event);
      }
    }
    return map;
  }, [attentionEvents]);

  // Render task card wrapper - simplified
  const renderTaskCard = (task: SpecTaskWithExtras, index: number) => {
    return (
      <TaskCard
        key={task.id || `task-${index}`}
        task={task}
        index={index}
        columns={columns}
        onStartPlanning={onStartPlanning}
        onArchiveTask={onArchiveTask}
        onTaskClick={onTaskClick}
        onReviewDocs={onReviewDocs}
        projectId={projectId}
        focusStartPlanning={task.id === focusTaskId}
        isArchiving={!!task.id && archivingTaskIds?.has(task.id)}
        hasExternalRepo={hasExternalRepo}
        showMetrics={showMetrics}
        progressData={batchProgressData?.[task.id]}
        usageData={batchUsageData?.[task.id]}
        highlightedTaskIds={highlightedTaskIds}
        onDependencyHoverStart={onDependencyHoverStart}
        onDependencyHoverEnd={onDependencyHoverEnd}
        attentionEvents={taskAttentionEventsMap[task.id] || []}
      />
    );
  };

  // Column color mapping
  const getColumnAccent = (id: string) => {
    switch (id) {
      case "backlog":
        return { color: "#6b7280", bg: "transparent" };
      case "planning":
        return { color: "#f59e0b", bg: "rgba(245, 158, 11, 0.08)" };
      case "review":
        return { color: "#3b82f6", bg: "rgba(59, 130, 246, 0.08)" };
      case "implementation":
        return { color: "#10b981", bg: "rgba(16, 185, 129, 0.08)" };
      case "pull_request":
        return { color: "#8b5cf6", bg: "rgba(139, 92, 246, 0.08)" }; // Purple for PR
      case "completed":
        return { color: "#6b7280", bg: "transparent" };
      default:
        return { color: "#6b7280", bg: "transparent" };
    }
  };

  const accent = getColumnAccent(column.id);

  return (
    <Box
      key={column.id}
      sx={{
        width: fullWidth ? "calc(100% - 24px)" : 300,
        flexShrink: 0,
        height: "100%",
      }}
    >
      <Box
        sx={{
          height: "100%",
          display: "flex",
          flexDirection: "column",
          border: "1px solid",
          borderColor: "rgba(0, 0, 0, 0.1)",
          borderRadius: 2,
          backgroundColor: "background.paper",
          boxShadow:
            "0 1px 3px 0 rgba(0, 0, 0, 0.04), inset 0 1px 0 0 rgba(255, 255, 255, 0.5)",
        }}
      >
        {/* Column header - Linear style */}
        <Box
          onClick={onHeaderClick}
          sx={{
            px: 2.5,
            py: 2,
            borderBottom: "1px solid",
            borderColor: "rgba(0, 0, 0, 0.06)",
            flexShrink: 0,
            cursor: onHeaderClick ? "pointer" : "default",
            "&:hover": onHeaderClick
              ? {
                  backgroundColor: "action.hover",
                }
              : {},
          }}
        >
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
            }}
          >
            <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
              <Typography
                variant="body2"
                sx={{
                  fontWeight: 600,
                  color: "text.primary",
                  fontSize: "0.8125rem",
                }}
              >
                {column.title}
              </Typography>
              <Box
                sx={{
                  display: "inline-flex",
                  alignItems: "center",
                  justifyContent: "center",
                  minWidth: "20px",
                  height: "20px",
                  px: 0.75,
                  borderRadius: "10px",
                  backgroundColor: accent.bg || "rgba(0, 0, 0, 0.04)",
                  border: "1px solid",
                  borderColor: accent.bg
                    ? `${accent.color}20`
                    : "rgba(0, 0, 0, 0.06)",
                }}
              >
                <Typography
                  variant="caption"
                  sx={{
                    fontSize: "0.7rem",
                    fontWeight: 600,
                    color: accent.color || "text.secondary",
                    lineHeight: 1,
                  }}
                >
                  {column.tasks.length}
                </Typography>
              </Box>
              {column.limit && column.tasks.length >= column.limit && (
                <Box
                  sx={{
                    px: 0.75,
                    py: 0.25,
                    borderRadius: "4px",
                    backgroundColor: "rgba(239, 68, 68, 0.1)",
                    border: "1px solid rgba(239, 68, 68, 0.2)",
                  }}
                >
                  <Typography
                    variant="caption"
                    sx={{
                      fontSize: "0.65rem",
                      fontWeight: 600,
                      color: "#ef4444",
                    }}
                  >
                    FULL
                  </Typography>
                </Box>
              )}
            </Box>
            {column.id === "backlog" && onToggleAutoStart && (
              <Tooltip
                title={
                  autoStartBacklogTasks
                    ? "Auto-start is ON — automatically picking up the next available task"
                    : "Auto-start is OFF — click to automatically pick up backlog tasks"
                }
                arrow
              >
                <Box
                  onClick={(e) => {
                    e.stopPropagation();
                    onToggleAutoStart();
                  }}
                  sx={{
                    position: "relative",
                    width: 24,
                    height: 24,
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "center",
                    cursor: "pointer",
                    borderRadius: "50%",
                    transition: "background-color 0.2s ease",
                    "&:hover": {
                      backgroundColor: "rgba(16, 185, 129, 0.1)",
                    },
                  }}
                >
                  <AutoPlayIcon
                    sx={{
                      fontSize: 16,
                      color: autoStartBacklogTasks ? "#34d399" : "#10b981",
                      position: "relative",
                      zIndex: 1,
                    }}
                  />
                  {autoStartBacklogTasks && (
                    <>
                      {/* Fading trail ring */}
                      <Box
                        sx={{
                          position: "absolute",
                          top: 0,
                          left: 0,
                          width: 24,
                          height: 24,
                          borderRadius: "50%",
                          background:
                            "conic-gradient(from 0deg, transparent 0%, transparent 60%, rgba(16, 185, 129, 0.03) 68%, rgba(16, 185, 129, 0.1) 78%, rgba(16, 185, 129, 0.3) 88%, #10b981 97%, transparent 98%)",
                          mask: "radial-gradient(transparent 8px, black 9px, black 11px, transparent 12px)",
                          WebkitMask:
                            "radial-gradient(transparent 8px, black 9px, black 11px, transparent 12px)",
                          animation: "autostart-orbit 2s linear infinite",
                          "@keyframes autostart-orbit": {
                            "0%": { transform: "rotate(0deg)" },
                            "100%": { transform: "rotate(360deg)" },
                          },
                        }}
                      />
                      {/* Leading dot */}
                      <Box
                        sx={{
                          position: "absolute",
                          width: 4,
                          height: 4,
                          borderRadius: "50%",
                          backgroundColor: "#10b981",
                          boxShadow: "0 0 4px 1px rgba(16, 185, 129, 0.6)",
                          top: 0,
                          left: 10,
                          animation: "autostart-orbit 2s linear infinite",
                          transformOrigin: "2px 12px",
                        }}
                      />
                    </>
                  )}
                </Box>
              </Tooltip>
            )}
            {column.id === "completed" &&
              onArchiveAllMerged &&
              column.tasks.length > 0 && (
                <Tooltip
                  title={`Archive all ${column.tasks.length} done task${column.tasks.length === 1 ? "" : "s"}`}
                  arrow
                >
                  <Box
                    onClick={(e) => {
                      e.stopPropagation();
                      onArchiveAllMerged();
                    }}
                    sx={{
                      width: 24,
                      height: 24,
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "center",
                      cursor: "pointer",
                      borderRadius: "50%",
                      transition: "background-color 0.2s ease",
                      "&:hover": {
                        backgroundColor: "rgba(245, 158, 11, 0.12)",
                      },
                    }}
                  >
                    <CelebrationIcon
                      sx={{
                        fontSize: 16,
                        color: "#f59e0b",
                      }}
                    />
                  </Box>
                </Tooltip>
              )}
          </Box>
        </Box>

        {/* Column content */}
        <Box
          ref={columnBodyRef}
          onScroll={onColumnScroll}
          sx={{
            flex: 1,
            minHeight: 0,
            overflowY: "auto",
            overflowX: "hidden",
            px: 2,
            pt: 2,
            pb: 1,
            "&::-webkit-scrollbar": {
              width: "6px",
            },
            "&::-webkit-scrollbar-track": {
              background: "transparent",
            },
            "&::-webkit-scrollbar-thumb": {
              background: "rgba(0, 0, 0, 0.1)",
              borderRadius: "3px",
              "&:hover": {
                background: "rgba(0, 0, 0, 0.15)",
              },
            },
          }}
        >
          {column.tasks.map((task, index) => renderTaskCard(task, index))}
          {column.tasks.length === 0 && (
            <Box
              sx={{
                textAlign: "center",
                py: 6,
                color: "text.disabled",
              }}
            >
              <Typography
                variant="caption"
                sx={{ fontSize: "0.75rem", fontWeight: 500 }}
              >
                {searchFilter ? "No matching tasks" : "No tasks"}
              </Typography>
            </Box>
          )}
        </Box>
      </Box>
    </Box>
  );
};

const SpecTaskKanbanBoard: React.FC<SpecTaskKanbanBoardProps> = ({
  userId,
  projectId,
  onCreateTask,
  onTaskClick,
  onRefresh,
  refreshing = false,
  refreshTrigger,
  wipLimits = { planning: 3, review: 2, implementation: 5 },
  focusTaskId,
  hasExternalRepo = false,
  showArchived: showArchivedProp = false,
  showMetrics: showMetricsProp,
  showMerged: showMergedProp = true,
  showBotTasks = false,
}) => {
  const theme = useTheme();
  const isMobile = useMediaQuery(theme.breakpoints.down("md"));
  const api = useApi();
  const account = useAccount();
  const snackbar = useSnackbar();
  const queryClient = useQueryClient();
  const router = useRouter();
  const newTaskShortcutLabel = getNewTaskShortcutLabel();

  // Open the matching repository provider when planning requires OAuth.
  const { startOAuthFlow } = useOAuthFlow();
  const { data: oauthProviders } = useListOAuthProviders();

  // Track initial load to avoid showing loading spinner on refreshes
  const hasLoadedOnceRef = React.useRef(false);

  // Scroll-position restoration: preserve the user's place when they navigate
  // to a task detail page and come back. State is held in a module-scoped Map
  // keyed by projectId (see kanbanScrollMemory.ts).
  const outerScrollRef = useRef<HTMLDivElement | null>(null);
  const columnBodyRefs = useRef<Map<string, HTMLDivElement>>(new Map());
  const columnRefSettersRef = useRef<
    Map<string, (node: HTMLDivElement | null) => void>
  >(new Map());
  const hasRestoredRef = useRef(false);
  const userHasScrolledRef = useRef(false);
  const isRestoringRef = useRef(false);

  const getColumnRefSetter = useCallback(
    (columnId: string) => {
      let setter = columnRefSettersRef.current.get(columnId);
      if (!setter) {
        setter = (node: HTMLDivElement | null) => {
          if (node) columnBodyRefs.current.set(columnId, node);
          else columnBodyRefs.current.delete(columnId);
        };
        columnRefSettersRef.current.set(columnId, setter);
      }
      return setter;
    },
    [],
  );

  // Saves happen synchronously on every scroll event — Map.set is trivially
  // cheap, and any throttling would risk losing the last value when the user
  // scrolls then immediately navigates away (an rAF would be cancelled on
  // unmount before firing).
  const handleOuterScroll = useCallback(
    (e: React.UIEvent<HTMLDivElement>) => {
      const scrollLeft = e.currentTarget.scrollLeft;
      if (!hasRestoredRef.current && !isRestoringRef.current) {
        userHasScrolledRef.current = true;
      }
      if (!projectId) return;
      saveKanbanHorizontalScroll(projectId, scrollLeft);
    },
    [projectId],
  );

  const makeColumnScrollHandler = useCallback(
    (columnId: string) => (e: React.UIEvent<HTMLDivElement>) => {
      const scrollTop = e.currentTarget.scrollTop;
      if (!hasRestoredRef.current && !isRestoringRef.current) {
        userHasScrolledRef.current = true;
      }
      if (!projectId) return;
      saveKanbanColumnScroll(projectId, columnId, scrollTop);
    },
    [projectId],
  );

  // Reset restoration guards when the projectId changes — visiting a
  // different project's board is a fresh mount semantically.
  useEffect(() => {
    hasRestoredRef.current = false;
    userHasScrolledRef.current = false;
  }, [projectId]);

  const [mobileColumnIndex, setMobileColumnIndex] = useState(0);

  // State
  const [tasks, setTasks] = useState<BoardTask[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [planningDialogOpen, setPlanningDialogOpen] = useState(false);
  const [selectedTask, setSelectedTask] = useState<BoardTask | null>(
    null,
  );
  const [archiveConfirmOpen, setArchiveConfirmOpen] = useState(false);
  const [taskToArchive, setTaskToArchive] = useState<BoardTask | null>(
    null,
  );
  const [highlightedDependencyTaskIds, setHighlightedDependencyTaskIds] =
    useState<string[] | null>(null);
  const [pendingArchives, setPendingArchives] = useState<Map<string, boolean>>(
    new Map(),
  );
  const [archiveAllConfirmOpen, setArchiveAllConfirmOpen] = useState(false);
  const [archivingAllMerged, setArchivingAllMerged] = useState(false);
  const [showTaDa, setShowTaDa] = useState(false);

  // Search filter — persisted in the URL (?search=...) so Back / refresh
  // restore the filtered view. We keep a local controlled-input value for
  // snappy typing and debounce the URL write to avoid history churn.
  const urlSearch = (router.params.search as string | undefined) || "";
  const [searchFilter, setSearchFilter] = useState(urlSearch);
  useEffect(() => {
    if (searchFilter === urlSearch) return;
    const handle = setTimeout(() => {
      if (searchFilter) {
        router.mergeParams({ search: searchFilter });
      } else {
        // Drop the param entirely when empty so the URL stays clean.
        // replaceParams replaces the full param set in replace mode.
        const next: Record<string, string> = {};
        for (const k of Object.keys(router.params)) {
          if (k === "search") continue;
          next[k] = router.params[k] as string;
        }
        router.replaceParams(next);
      }
    }, 250);
    return () => clearTimeout(handle);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchFilter, urlSearch]);

  // Label filter state — persisted to localStorage per project
  const labelStorageKey = projectId ? `helix-label-filter-${projectId}` : null;
  const [labelFilter, setLabelFilter] = useState<string[]>(() => {
    if (!labelStorageKey) return [];
    try {
      const stored = localStorage.getItem(labelStorageKey);
      return stored ? JSON.parse(stored) : [];
    } catch {
      return [];
    }
  });
  useEffect(() => {
    if (!labelStorageKey) return;
    if (labelFilter.length === 0) {
      localStorage.removeItem(labelStorageKey);
    } else {
      localStorage.setItem(labelStorageKey, JSON.stringify(labelFilter));
    }
  }, [labelFilter, labelStorageKey]);

  // Assignee filter state — persisted to localStorage per project
  const assigneeStorageKey = projectId ? `helix-assignee-filter-${projectId}` : null;
  const [assigneeFilter, setAssigneeFilter] = useState<string[]>(() => {
    if (!assigneeStorageKey) return [];
    try {
      const stored = localStorage.getItem(assigneeStorageKey);
      return stored ? JSON.parse(stored) : [];
    } catch {
      return [];
    }
  });
  useEffect(() => {
    if (!assigneeStorageKey) return;
    if (assigneeFilter.length === 0) {
      localStorage.removeItem(assigneeStorageKey);
    } else {
      localStorage.setItem(assigneeStorageKey, JSON.stringify(assigneeFilter));
    }
  }, [assigneeFilter, assigneeStorageKey]);

  // Backlog table view state
  const [backlogExpanded, setBacklogExpanded] = useState(false);

  // Auto-start backlog tasks
  const { data: project } = useGetProject(projectId || "", !!projectId);
  const updateProjectMutation = useUpdateProject(projectId || "");
  const autoStartBacklogTasks = project?.auto_start_backlog_tasks || false;
  const handleToggleAutoStart = useCallback(() => {
    const newValue = !autoStartBacklogTasks;
    updateProjectMutation.mutate(
      { auto_start_backlog_tasks: newValue },
      {
        onSuccess: () => {
          snackbar.success(
            newValue
              ? "Auto-start enabled — backlog tasks will be picked up automatically"
              : "Auto-start disabled",
          );
        },
        onError: () => {
          snackbar.error("Failed to update auto-start setting");
        },
      },
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [autoStartBacklogTasks]);

  // Use props for showArchived and showMetrics (controlled from parent)
  const showArchived = showArchivedProp;
  const showMetrics = showMetricsProp !== undefined ? showMetricsProp : true;

  // Batch fetch progress for ALL tasks in project - single request instead of N requests
  const { data: batchProgressResponse } = useBatchTaskProgress(
    projectId || "",
    {
      enabled: !!projectId,
      refetchInterval: 10000, // Poll every 10 seconds for all tasks
      includeChecklist: true,
    },
  );
  const batchProgressData = batchProgressResponse?.tasks;

  // Batch fetch usage for ALL tasks in project - single request instead of N requests
  const { data: batchUsageResponse } = useBatchTaskUsage(projectId || "", {
    enabled: !!projectId,
    refetchInterval: 60000, // Poll every 60 seconds for usage (less frequent than progress)
  });
  const batchUsageData = batchUsageResponse?.tasks;




  // Planning form state
  const [newTaskRequirements, setNewTaskRequirements] = useState("");
  const [selectedSampleType, setSelectedSampleType] = useState("");

  // Available sample types for planning
  const [sampleTypes, setSampleTypes] = useState<any[]>([]);

  // WIP limits for kanban columns (use prop values or defaults)
  const WIP_LIMITS = {
    backlog: undefined,
    planning: wipLimits.planning,
    review: wipLimits.review,
    implementation: wipLimits.implementation,
    completed: undefined,
  };

  // Filter tasks based on search filter
  const filterTasks = (
    taskList: BoardTask[],
    filter: string,
  ): BoardTask[] => {
    if (!filter.trim()) return taskList;
    const trimmedFilter = filter.trim();
    const numericFilter = /^\d+$/.test(trimmedFilter)
      ? parseInt(trimmedFilter, 10)
      : null;

    return taskList.filter((task) => {
      if (numericFilter !== null && task.task_number === numericFilter)
        return true;
      return matchesAllTokens(
        filter,
        task.name,
        task.description,
        task.implementation_plan,
      );
    });
  };

  // Derive available labels from all loaded tasks
  const availableLabels = useMemo(() => {
    const labelSet = new Set<string>();
    tasks.forEach((task) => (task.labels || []).forEach((l) => labelSet.add(l)));
    return Array.from(labelSet).sort();
  }, [tasks]);

  // Derive available assignee IDs from all loaded tasks (including "__unassigned__")
  const availableAssigneeIds = useMemo(() => {
    const ids = new Set<string>();
    tasks.forEach((task) => ids.add(task.assignee_id || "__unassigned__"));
    return Array.from(ids);
  }, [tasks]);

  // Org members for resolving assignee names/avatars
  const { data: orgMembers = NO_MEMBERS } = useOrganizationMembers(account.organizationTools.organization?.id || '');

  // Apply bot + search + label + assignee filters to tasks
  const matchingTasks = useMemo(() => {
    let result = filterTasks(tasks, searchFilter);
    if (!showBotTasks) {
      result = result.filter(
        (task) => !task.name?.startsWith(HELIXOS_BOT_TASK_PREFIX),
      );
    }
    if (labelFilter.length > 0) {
      result = result.filter((task) =>
        labelFilter.every((l) => (task.labels || []).includes(l)),
      );
    }
    if (assigneeFilter.length > 0) {
      result = result.filter((task) =>
        assigneeFilter.includes(task.assignee_id || "__unassigned__"),
      );
    }
    return result;
  }, [tasks, searchFilter, labelFilter, assigneeFilter, showBotTasks]);
  const filteredTasks = matchingTasks.filter((task) => {
    const targetArchived = pendingArchives.get(task.id || "");
    return targetArchived === undefined || targetArchived === showArchived;
  });

  // Kanban columns configuration - Linear color scheme
  // Pull Request column only shown for external repos (ADO)
  // Sort helper: tasks needing human attention (agent finished) float to top
  const sortWithAttentionFirst = (tasks: SpecTaskWithExtras[]) => {
    return [...tasks].sort((a, b) => {
      const aNeedsAttention = a.agent_work_state !== undefined && a.agent_work_state !== "working" && !!a.planning_session_id;
      const bNeedsAttention = b.agent_work_state !== undefined && b.agent_work_state !== "working" && !!b.planning_session_id;
      if (aNeedsAttention && !bNeedsAttention) return -1;
      if (!aNeedsAttention && bNeedsAttention) return 1;
      return 0; // preserve existing order for same-attention tasks
    });
  };

  const columns: KanbanColumn[] = useMemo(() => {
    const baseColumns: KanbanColumn[] = [
      {
        id: "backlog",
        title: "Backlog",
        color: "#6b7280",
        backgroundColor: "transparent",
        description: "Tasks without specifications",
        tasks: filteredTasks
          .filter((t) => (t as any).phase === "backlog" && !t.hasSpecs)
          .sort((a, b) => {
            // Sort by priority (critical first), then by created date (newest first)
            const PRIORITY_ORDER: Record<string, number> = {
              critical: 0,
              high: 1,
              medium: 2,
              low: 3,
            };
            const priorityA = PRIORITY_ORDER[a.priority || "medium"] ?? 2;
            const priorityB = PRIORITY_ORDER[b.priority || "medium"] ?? 2;
            if (priorityA !== priorityB) return priorityA - priorityB;
            return (
              new Date((b.created_at as string) || 0).getTime() -
              new Date((a.created_at as string) || 0).getTime()
            );
          }),
      },
      {
        id: "planning",
        title: "Planning",
        color: "#f59e0b",
        backgroundColor: "rgba(245, 158, 11, 0.08)",
        description: "Specs being generated",
        limit: WIP_LIMITS.planning,
        tasks: sortWithAttentionFirst(filteredTasks.filter(
          (t) =>
            (t as any).phase === "planning" || t.planningStatus === "active",
        )),
      },
      {
        id: "review",
        title: "Spec Review",
        color: "#3b82f6",
        backgroundColor: "rgba(59, 130, 246, 0.08)",
        description: "Ready for review",
        limit: WIP_LIMITS.review,
        tasks: sortWithAttentionFirst(filteredTasks.filter(
          (t) => (t as any).phase === "review" || t.specApprovalNeeded,
        )),
      },
      {
        id: "implementation",
        title: "In Progress",
        color: "#10b981",
        backgroundColor: "rgba(16, 185, 129, 0.08)",
        description: "Implementation active",
        limit: WIP_LIMITS.implementation,
        tasks: sortWithAttentionFirst(filteredTasks.filter(
          (t) => (t as any).phase === "implementation",
        )),
      },
    ];

    // Only show Pull Request column for external repos (ADO)
    if (hasExternalRepo) {
      baseColumns.push({
        id: "pull_request",
        title: "Pull Request",
        color: "#8b5cf6",
        backgroundColor: "rgba(139, 92, 246, 0.08)",
        description: "Has one or more pull requests — open, merged or closed",
        tasks: sortWithAttentionFirst(filteredTasks.filter(
          (t) =>
            (t as any).phase === "pull_request" || t.status === "pull_request",
        )),
      });
    }

    if (showMergedProp) {
      baseColumns.push({
        id: "completed",
        title: "Done",
        color: "#6b7280",
        backgroundColor: "transparent",
        description: "Finished — marked done",
        tasks: filteredTasks.filter(
          (t) => (t as any).phase === "completed" || t.status === "done",
        ),
      });
    }

    return baseColumns;
  }, [filteredTasks, theme, wipLimits, hasExternalRepo, showMergedProp]);

  useEffect(() => {
    if (mobileColumnIndex >= columns.length && columns.length > 0) {
      setMobileColumnIndex(columns.length - 1);
    }
  }, [columns.length, mobileColumnIndex]);

  // Load sample types using generated client
  const { data: sampleTypesData, loading: sampleTypesLoading } =
    useSampleTypes();

  // Fetch tasks using react-query with automatic polling
  const {
    data: specTasksData,
    dataUpdatedAt: specTasksDataUpdatedAt,
    isLoading: loading,
    error: queryError,
  } = useSpecTasks({
    projectId: projectId || "default",
    archivedOnly: showArchived,
    withDependsOn: true,
    enabled: !!account.user?.id,
    refetchInterval: 3100, // 3.1s - prime to avoid sync with other polling
  });
  const archiveSpecTask = useArchiveSpecTask();

  // Restore saved scroll positions once the board has rendered with data.
  // Re-runs on every render until all saved targets have been satisfied; this
  // matters because on remount with a warm react-query cache, render 1 has
  // empty columns (local `tasks` state hasn't been populated from cache yet)
  // — column bodies have no scrollable height. Render 2 has the data; we
  // satisfy then.
  useLayoutEffect(() => {
    if (!projectId) return;
    if (hasRestoredRef.current) return;
    if (userHasScrolledRef.current) {
      hasRestoredRef.current = true;
      return;
    }
    if (loading) return;
    if (columns.length === 0) return;

    const saved = getKanbanScrollState(projectId);
    if (!saved) {
      hasRestoredRef.current = true;
      return;
    }

    const outer = outerScrollRef.current;
    // If the board is hidden (display:none ancestor, paywall), scrollWidth is
    // 0 — skip this run and wait for a re-render where layout is real.
    if (outer && outer.scrollWidth === 0) return;

    // Distinguish "data not loaded yet" from "data loaded but column shrunk".
    // If at least one visible column has tasks, we trust that data has
    // populated and clamp to current max instead of deferring forever.
    const dataLoaded = columns.some((c) => c.tasks.length > 0);

    isRestoringRef.current = true;
    let allSatisfied = true;
    try {
      if (outer && !isMobile && saved.horizontal > 0) {
        const max = Math.max(0, outer.scrollWidth - outer.clientWidth);
        if (max >= saved.horizontal) {
          outer.scrollLeft = saved.horizontal;
        } else if (dataLoaded) {
          outer.scrollLeft = max; // clamp
        } else {
          allSatisfied = false;
        }
      }
      for (const col of columns) {
        const savedTop = saved.columns[col.id];
        if (savedTop === undefined || savedTop <= 0) continue;
        const node = columnBodyRefs.current.get(col.id);
        if (!node) {
          allSatisfied = false;
          continue;
        }
        const max = Math.max(0, node.scrollHeight - node.clientHeight);
        if (max >= savedTop) {
          node.scrollTop = savedTop;
        } else if (dataLoaded) {
          node.scrollTop = max; // clamp to current bottom
        } else {
          // Wait for tasks state to populate.
          allSatisfied = false;
        }
      }
    } finally {
      if (allSatisfied) {
        hasRestoredRef.current = true;
      }
      // Clear isRestoring after the scroll events triggered by our
      // programmatic writes have settled.
      requestAnimationFrame(() => {
        isRestoringRef.current = false;
      });
    }
  }, [projectId, loading, columns, isMobile]);

  // Transform tasks data when it changes
  useEffect(() => {
    if (!specTasksData) return;

    const specTasks: SpecTask[] = Array.isArray(specTasksData)
      ? specTasksData
      : [];

    const enhancedTasks: BoardTask[] = specTasks.map((task) => {
      const {
        phase,
        planningStatus: mappedStatus,
        hasSpecs,
      } = mapStatusToPhase(task.status || "backlog");
      const planningStatus =
        task.status === "backlog" && task.metadata?.error
          ? "failed"
          : mappedStatus;

      return {
        ...task,
        hasSpecs,
        phase,
        planningStatus,
        activeSessionsCount: 0,
        completedSessionsCount: 0,
        onReviewDocs: handleReviewDocs,
      } as unknown as BoardTask;
    });

    setTasks(enhancedTasks);
    setPendingArchives((current) => {
      if (current.size === 0) return current;
      const returnedTaskIds = new Set(specTasks.map((task) => task.id));
      const next = new Map(current);
      for (const taskId of current.keys()) {
        if (!returnedTaskIds.has(taskId)) next.delete(taskId);
      }
      return next.size === current.size ? current : next;
    });
    hasLoadedOnceRef.current = true;
  }, [showArchived, specTasksDataUpdatedAt]);

  // Set error from query
  useEffect(() => {
    if (queryError) {
      console.error("Failed to load tasks:", queryError);
      setError("Failed to load tasks");
    }
  }, [queryError]);

  // Update sample types when data loads
  useEffect(() => {
    if (sampleTypesData && sampleTypesData.length > 0) {
      setSampleTypes(sampleTypesData);
    }
  }, [sampleTypesData]);

  // Removed auto-refresh to prevent infinite loops

  // Update sample types when data loads
  useEffect(() => {
    if (sampleTypesData && sampleTypesData.length > 0) {
      setSampleTypes(sampleTypesData);
    }
  }, [sampleTypesData]);

  // Start planning session for a task
  const createSampleRepoMutation = useCreateSampleRepository();

  const startPlanning = async (
    task: BoardTask,
    sampleType?: string,
  ) => {
    try {
      if (!sampleType || !account.user?.id) {
        setError("Sample type and user ID are required");
        return;
      }

      // First create the sample repository
      const sampleRepo = await createSampleRepoMutation.mutateAsync({
        name: `${task.name} - ${sampleType}`,
        description: task.description,
        owner_id: account.user.id,
        sample_type: sampleType,
      });

      if (sampleRepo) {
        // Update task with repository info
        setTasks((prev) =>
          prev.map((t) =>
            t.id === task.id
              ? {
                  ...t,
                  phase: "planning",
                  planningStatus: "active",
                  gitRepositoryId: sampleRepo.id,
                  gitRepositoryUrl: sampleRepo.clone_url,
                }
              : t,
          ),
        );

        setPlanningDialogOpen(false);
        setSelectedTask(null);
        setNewTaskRequirements("");
        setSelectedSampleType("");
      }
    } catch (err) {
      console.error("Failed to start planning:", err);
      setError("Failed to start planning session. Please try again.");
    }
  };

  // Handle archiving/unarchiving a task
  const handleArchiveTask = async (
    task: BoardTask,
    archived: boolean,
    shiftKey?: boolean,
  ) => {
    // If archiving (not unarchiving), show confirmation dialog unless shift is held
    if (archived) {
      if (shiftKey) {
        // Shift+click bypasses confirmation
        await performArchive(task, archived);
        return;
      }
      setTaskToArchive(task);
      setArchiveConfirmOpen(true);
      return;
    }

    // Unarchiving doesn't need confirmation
    await performArchive(task, archived);
  };

  // Actually perform the archive operation (called after confirmation or for unarchive)
  const performArchive = async (
    task: BoardTask,
    archived: boolean,
  ) => {
    if (!task.id || pendingArchives.has(task.id)) return;
    const taskId = task.id;
    setPendingArchives((current) => new Map(current).set(taskId, archived));
    setArchiveConfirmOpen(false);
    setTaskToArchive(null);
    snackbar.info(`${archived ? "Archiving" : "Restoring"} task...`);
    try {
      await archiveSpecTask.mutateAsync({ taskId, archived });
      snackbar.success(`${archived ? "Archived" : "Restored"} task`);
    } catch (error) {
      console.error("Failed to archive task:", error);
      setPendingArchives((current) => {
        const next = new Map(current);
        next.delete(taskId);
        return next;
      });
      snackbar.error(`Failed to ${archived ? "archive" : "restore"} task`);
    }
  };

  const mergedTasks = useMemo(
    () =>
      tasks.filter(
        (t) => (t as any).phase === "completed" || t.status === "done",
      ),
    [tasks],
  );

  const handleArchiveAllMerged = () => {
    if (mergedTasks.length === 0) return;
    setArchiveAllConfirmOpen(true);
  };

  const performArchiveAllMerged = async () => {
    if (mergedTasks.length === 0) return;
    setArchiveAllConfirmOpen(false);
    setShowTaDa(true);
    setArchivingAllMerged(true);
    try {
      await Promise.all(
        mergedTasks.map((t) =>
          api
            .getApiClient()
            .v1SpecTasksArchivePartialUpdate(t.id!, { archived: true }),
        ),
      );

      const response = await api.get("/api/v1/spec-tasks", {
        params: {
          project_id: projectId || "default",
          archived_only: showArchived,
          with_depends_on: true,
        },
      });
      const tasksData = response.data || response;
      const specTasks: SpecTask[] = Array.isArray(tasksData) ? tasksData : [];
      const enhancedTasks: BoardTask[] = specTasks.map((t) => {
        const { phase, planningStatus, hasSpecs } = mapStatusToPhase(
          t.status || "backlog",
        );
        return {
          ...t,
          hasSpecs,
          planningStatus,
          phase,
          activeSessionsCount: 0,
          completedSessionsCount: 0,
        } as unknown as BoardTask;
      });
      setTasks(enhancedTasks);
      snackbar.success(
        `Archived ${mergedTasks.length} merged task${mergedTasks.length === 1 ? "" : "s"}`,
      );
    } catch (error) {
      console.error("Failed to archive merged tasks:", error);
      setError("Failed to archive merged tasks");
    } finally {
      setArchivingAllMerged(false);
    }
  };

  // Handle starting planning for a task
  const handleStartPlanning = async (task: BoardTask) => {
    // Check WIP limit
    const planningColumn = columns.find((col) => col.id === "planning");
    const isPlanningFull =
      planningColumn && planningColumn.limit
        ? planningColumn.tasks.length >= planningColumn.limit
        : false;

    if (isPlanningFull) {
      setError(
        `Planning column is full (${planningColumn?.limit} tasks max). Please complete existing planning tasks first.`,
      );
      return;
    }

    try {
      // Call the start-planning endpoint which actually starts spec generation
      // Include keyboard layout from browser locale detection (or ?keyboard= override)
      const { keyboardLayout, timezone, languages, isOverridden } = getBrowserLocale();
      const queryParams = new URLSearchParams();
      if (keyboardLayout) queryParams.set("keyboard", keyboardLayout);
      if (timezone) queryParams.set("timezone", timezone);
      if (languages) queryParams.set("languages", languages);
      const queryString = queryParams.toString();
      const url = `/api/v1/spec-tasks/${task.id}/start-planning${queryString ? `?${queryString}` : ""}`;

      // Log keyboard layout being sent to API
      console.log(
        `%c[Start Planning] Keyboard: ${keyboardLayout}${isOverridden ? " (from URL override)" : " (from browser)"}`,
        "color: #2196F3; font-weight: bold;",
      );
      console.log(`[Start Planning] API URL: ${url}`);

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

      // Immediately invalidate so the task list refetches right away, causing
      // ExternalAgentDesktopViewer to mount and show "Starting Desktop..." without
      // waiting for the next background poll interval (default 10s).
      queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });

      // Aggressive polling after starting planning to catch planning_session_id update
      // Poll at 1s, 2s, 4s, 6s intervals to catch the async session creation
      const pollForSessionId = async (retryCount = 0, maxRetries = 6) => {
        const response = await api.getApiClient().v1SpecTasksList({
          project_id: projectId || "default",
          with_depends_on: true,
        });

        const tasksData = response.data || response;
        const specTasks: SpecTask[] = Array.isArray(tasksData) ? tasksData : [];

        // Use consistent phase mapping helper
        const enhancedTasks: BoardTask[] = specTasks.map((t) => {
          const { phase, planningStatus, hasSpecs } = mapStatusToPhase(
            t.status || "backlog",
          );

          return {
            ...t,
            hasSpecs,
            phase,
            planningStatus,
            activeSessionsCount: 0,
            completedSessionsCount: 0,
          } as unknown as BoardTask;
        });

        setTasks(enhancedTasks);

        // Check if the task has planning_session_id now
        const updatedTask = specTasks.find((t) => t.id === task.id);

        // Check if task failed during async agent launch (error stored in metadata)
        if (updatedTask?.status === "backlog" && updatedTask?.metadata?.error) {
          console.error("❌ Planning failed:", updatedTask.metadata.error);
          setError(updatedTask.metadata.error as string);
          return;
        }

        if (updatedTask?.planning_session_id) {
          console.log(
            "✅ Planning session ID populated:",
            updatedTask.planning_session_id,
          );
          return; // Session ID found, stop polling
        }

        // If session ID not found and we haven't exhausted retries, poll again
        if (retryCount < maxRetries) {
          const delay = retryCount < 3 ? 1000 : 2000; // 1s for first 3 retries, 2s after
          console.log(
            `⏳ Polling for session ID (attempt ${retryCount + 1}/${maxRetries}), waiting ${delay}ms...`,
          );
          setTimeout(() => pollForSessionId(retryCount + 1, maxRetries), delay);
        } else {
          console.warn("⚠️ Session ID not populated after max retries");
        }
      };

      // Start aggressive polling
      await pollForSessionId();
    } catch (err: any) {
      console.error("Failed to start planning:", err);
      // Extract error message from API response
      const errorMessage =
        err?.response?.data?.message ||
        err?.response?.data?.error ||
        err?.message ||
        "Failed to start planning. Please try again.";
      setError(errorMessage);
    }
  };

  // Handle reviewing documents - navigates to the review page
  const handleReviewDocs = async (task: BoardTask) => {
    // Fetch the latest design review for this task using generated client
    try {
      const response = await api
        .getApiClient()
        .v1SpecTasksDesignReviewsDetail(task.id);
      const reviews = response.data?.reviews || [];

      if (reviews.length > 0) {
        // Get the latest non-superseded review
        const latestReview =
          reviews.find((r: any) => r.status !== "superseded") || reviews[0];
        // Navigate to the review page
        account.orgNavigate("project-task-review", {
          id: projectId,
          taskId: task.id,
          reviewId: latestReview.id,
        });
      } else {
        // This shouldn't happen since we auto-create reviews on push
        console.error("No design review found for task:", task.id);
        setError("No design review found. Please try starting planning again.");
      }
    } catch (error) {
      console.error("Failed to fetch design reviews:", error);
      setError("Failed to load design review");
    }
  };

  if (loading) {
    return (
      <Box
        sx={{
          display: "flex",
          flexDirection: "column",
          justifyContent: "center",
          alignItems: "center",
          height: 400,
          gap: 2,
        }}
      >
        <CircularProgress size={32} sx={{ color: "text.secondary" }} />
        <Typography
          variant="body2"
          color="text.secondary"
          sx={{ fontSize: "0.8125rem" }}
        >
          Loading tasks...
        </Typography>
      </Box>
    );
  }

  if (error) {
    return (
      <Box
        sx={{
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          height: 400,
          gap: 2,
          p: 4,
        }}
      >
        <Alert severity="error" sx={{ width: "100%", maxWidth: 600 }}>
          {error}
        </Alert>
        <Button variant="outlined" onClick={() => window.location.reload()}>
          Retry
        </Button>
      </Box>
    );
  }

  if (!account.user?.id) {
    return (
      <Box
        sx={{
          display: "flex",
          flexDirection: "column",
          alignItems: "center",
          height: 400,
          gap: 2,
          p: 4,
        }}
      >
        <Typography variant="h6" color="text.secondary">
          Please log in to view spec tasks
        </Typography>
      </Box>
    );
  }

  return (
    <Box
      sx={{ flex: 1, display: "flex", flexDirection: "column", minHeight: 0 }}
    >
      {/* Header - Linear style (hidden on mobile) */}
      <Box
        sx={{
          flexShrink: 0,
          display: { xs: "none", md: "flex" },
          justifyContent: "space-between",
          alignItems: "center",
          mb: 3,
          pb: 2,
          borderBottom: "1px solid",
          borderColor: "rgba(0, 0, 0, 0.06)",
        }}
      >
        <Box sx={{ display: "flex", alignItems: "center", gap: 2 }}>
          <Box sx={{ display: "flex", alignItems: "center", gap: 0.5 }}>
            <Typography
              variant="h5"
              sx={{
                fontWeight: 600,
                fontSize: "1.25rem",
                color: "text.primary",
              }}
            >
              Agent Team
            </Typography>
            <Tooltip title="Each task gets its own Agent Desktop with a dedicated AI agent. The Project Desktop is for exploring the codebase and testing your app.">
              <InfoIcon
                sx={{ fontSize: 16, color: "text.secondary", cursor: "help" }}
              />
            </Tooltip>
          </Box>
          {onCreateTask && (
            <Tooltip title={`New task (${newTaskShortcutLabel})`}>
              <Button
                variant="contained"
                color="secondary"
                onClick={onCreateTask}
                aria-keyshortcuts={
                  navigator.platform.includes("Mac")
                    ? "Meta+Enter"
                    : "Control+Enter"
                }
              >
                New Task
                <Box
                  component="span"
                  aria-hidden="true"
                  sx={{
                    display: "inline-flex",
                    alignItems: "center",
                    gap: 0.5,
                    ml: 1,
                    px: 0.75,
                    height: 20,
                    borderRadius: 0.75,
                    border: "1px solid rgba(0, 0, 0, 0.18)",
                    bgcolor: "rgba(0, 0, 0, 0.1)",
                    fontSize: "0.7rem",
                    fontWeight: 600,
                    lineHeight: 1,
                    letterSpacing: 0,
                    whiteSpace: "nowrap",
                  }}
                >
                  <Box component="span">
                    {navigator.platform.includes("Mac") ? "⌘" : "Ctrl"}
                  </Box>
                  <KeyboardReturnIcon sx={{ fontSize: 14 }} />
                </Box>
              </Button>
            </Tooltip>
          )}
          {/* Search filter */}
          <TextField
            size="small"
            placeholder="Search tasks..."
            value={searchFilter}
            onChange={(e) => setSearchFilter(e.target.value)}
            sx={{
              width: 200,
              "& .MuiOutlinedInput-root": {
                height: 36,
              },
            }}
            InputProps={{
              startAdornment: (
                <InputAdornment position="start">
                  <SearchIcon sx={{ fontSize: 18, color: "text.secondary" }} />
                </InputAdornment>
              ),
              endAdornment: searchFilter && (
                <InputAdornment position="end">
                  <IconButton
                    size="small"
                    onClick={() => setSearchFilter("")}
                    sx={{ padding: 0.25 }}
                  >
                    <ClearIcon sx={{ fontSize: 16 }} />
                  </IconButton>
                </InputAdornment>
              ),
            }}
          />
          {/* Label filter */}
          {availableLabels.length > 0 && (
            <Autocomplete
              multiple
              size="small"
              options={availableLabels}
              value={labelFilter}
              onChange={(_, value) => setLabelFilter(value)}
              renderInput={(params) => (
                <TextField
                  {...params}
                  placeholder={labelFilter.length === 0 ? "Filter labels..." : ""}
                  sx={{
                    "& .MuiOutlinedInput-root": { height: "auto", minHeight: 36 },
                  }}
                />
              )}
              renderTags={(value, getTagProps) =>
                value.map((option, index) => (
                  <Chip
                    {...getTagProps({ index })}
                    key={option}
                    label={option}
                    size="small"
                    sx={{ height: 20, fontSize: "0.7rem" }}
                  />
                ))
              }
              sx={{ width: 200 }}
            />
          )}
          {/* Assignee filter */}
          {availableAssigneeIds.length > 1 && (
            <Autocomplete
              multiple
              size="small"
              options={availableAssigneeIds}
              value={assigneeFilter}
              onChange={(_, value) => setAssigneeFilter(value)}
              getOptionLabel={(id) => {
                if (id === "__unassigned__") return "Unassigned";
                const member = orgMembers.find((m: any) => m.user_id === id);
                const user = member?.user as any;
                return user?.full_name || user?.username || user?.email || id;
              }}
              renderOption={(props, id) => {
                if (id === "__unassigned__") {
                  return (
                    <li {...props} key={id}>
                      <Avatar sx={{ width: 24, height: 24, mr: 1, fontSize: "0.7rem", bgcolor: "grey.400" }}>?</Avatar>
                      Unassigned
                    </li>
                  );
                }
                const member = orgMembers.find((m: any) => m.user_id === id);
                const user = member?.user as any;
                const name = user?.full_name || user?.username || user?.email || id;
                const initials = name.slice(0, 2).toUpperCase();
                return (
                  <li {...props} key={id}>
                    <Avatar sx={{ width: 24, height: 24, mr: 1, fontSize: "0.7rem" }}>{initials}</Avatar>
                    {name}
                  </li>
                );
              }}
              renderInput={(params) => (
                <TextField
                  {...params}
                  placeholder={assigneeFilter.length === 0 ? "Filter assignee..." : ""}
                  sx={{
                    "& .MuiOutlinedInput-root": { height: "auto", minHeight: 36 },
                  }}
                />
              )}
              renderTags={(value, getTagProps) =>
                value.map((id, index) => {
                  const label = id === "__unassigned__"
                    ? "Unassigned"
                    : (() => {
                        const member = orgMembers.find((m: any) => m.user_id === id);
                        const user = member?.user as any;
                        return user?.full_name || user?.username || user?.email || id;
                      })();
                  return (
                    <Chip
                      {...getTagProps({ index })}
                      key={id}
                      label={label}
                      size="small"
                      sx={{ height: 20, fontSize: "0.7rem" }}
                    />
                  );
                })
              }
              sx={{ width: 200 }}
            />
          )}
        </Box>
        {projectId && <VCSConnectionLozenges projectId={projectId} />}
      </Box>

      {/* Mobile search bar */}
      <Box
        sx={{
          display: { xs: "flex", md: "none" },
          flexShrink: 0,
          p: 1,
          gap: 1,
          alignItems: "center",
        }}
      >
        <TextField
          size="small"
          placeholder="Search tasks..."
          value={searchFilter}
          onChange={(e) => setSearchFilter(e.target.value)}
          fullWidth
          sx={{
            "& .MuiOutlinedInput-root": {
              height: 36,
            },
          }}
          InputProps={{
            startAdornment: (
              <InputAdornment position="start">
                <SearchIcon sx={{ fontSize: 18, color: "text.secondary" }} />
              </InputAdornment>
            ),
            endAdornment: searchFilter && (
              <InputAdornment position="end">
                <IconButton
                  size="small"
                  onClick={() => setSearchFilter("")}
                  sx={{ padding: 0.25 }}
                >
                  <ClearIcon sx={{ fontSize: 16 }} />
                </IconButton>
              </InputAdornment>
            ),
          }}
        />
      </Box>

      {error && (
        <Alert
          severity="error"
          sx={{
            flexShrink: 0,
            mb: 2,
            border: "1px solid rgba(239, 68, 68, 0.2)",
            backgroundColor: "rgba(239, 68, 68, 0.08)",
          }}
          onClose={() => setError(null)}
        >
          {error}
        </Alert>
      )}

      {/* Kanban Board */}
      <Box
        ref={outerScrollRef}
        onScroll={isMobile ? undefined : handleOuterScroll}
        sx={{
          flex: 1,
          display: "flex",
          gap: isMobile ? 0 : 2,
          overflowX: isMobile ? "hidden" : "auto",
          overflowY: "hidden",
          minHeight: 0,
          pb: 2,
          position: "relative",
          "&::-webkit-scrollbar": {
            height: "8px",
          },
          "&::-webkit-scrollbar-track": {
            background: "rgba(0, 0, 0, 0.02)",
            borderRadius: "4px",
          },
          "&::-webkit-scrollbar-thumb": {
            background: "rgba(0, 0, 0, 0.1)",
            borderRadius: "4px",
            "&:hover": {
              background: "rgba(0, 0, 0, 0.15)",
            },
          },
        }}
      >
        {backlogExpanded ? (
          <BacklogTableView
            tasks={(columns.find((c) => c.id === "backlog")?.tasks || []) as any}
            onClose={() => setBacklogExpanded(false)}
            autoStartBacklogTasks={autoStartBacklogTasks}
            onToggleAutoStart={handleToggleAutoStart}
          />
        ) : isMobile ? (
          <>
            {columns[mobileColumnIndex] && (
              <DroppableColumn
                key={columns[mobileColumnIndex].id}
                column={columns[mobileColumnIndex]}
                columns={columns}
                onStartPlanning={handleStartPlanning}
                onArchiveTask={handleArchiveTask}
                onTaskClick={onTaskClick}
                onReviewDocs={handleReviewDocs}
                projectId={projectId}
                focusTaskId={focusTaskId}
                archivingTaskIds={pendingArchives}
                hasExternalRepo={hasExternalRepo}
                showMetrics={showMetrics}
                highlightedTaskIds={highlightedDependencyTaskIds}
                onDependencyHoverStart={setHighlightedDependencyTaskIds}
                onDependencyHoverEnd={() =>
                  setHighlightedDependencyTaskIds(null)
                }
                theme={theme}
                onHeaderClick={
                  columns[mobileColumnIndex].id === "backlog"
                    ? () => setBacklogExpanded(true)
                    : undefined
                }
                batchProgressData={batchProgressData}
                batchUsageData={batchUsageData}
                autoStartBacklogTasks={autoStartBacklogTasks}
                onToggleAutoStart={handleToggleAutoStart}
                onArchiveAllMerged={handleArchiveAllMerged}
                fullWidth
                searchFilter={searchFilter}
                columnBodyRef={getColumnRefSetter(columns[mobileColumnIndex].id)}
                onColumnScroll={makeColumnScrollHandler(
                  columns[mobileColumnIndex].id,
                )}
              />
            )}
            <MobileColumnSidebar
              columns={columns}
              currentColumnIndex={mobileColumnIndex}
              onColumnClick={setMobileColumnIndex}
            />
          </>
        ) : (
          columns.map((column) => (
            <DroppableColumn
              key={column.id}
              column={column}
              columns={columns}
              onStartPlanning={handleStartPlanning}
              onArchiveTask={handleArchiveTask}
              onTaskClick={onTaskClick}
              onReviewDocs={handleReviewDocs}
              projectId={projectId}
              focusTaskId={focusTaskId}
              archivingTaskIds={pendingArchives}
              hasExternalRepo={hasExternalRepo}
              showMetrics={showMetrics}
              highlightedTaskIds={highlightedDependencyTaskIds}
              onDependencyHoverStart={setHighlightedDependencyTaskIds}
              onDependencyHoverEnd={() => setHighlightedDependencyTaskIds(null)}
              theme={theme}
              onHeaderClick={
                column.id === "backlog"
                  ? () => setBacklogExpanded(true)
                  : undefined
              }
              batchProgressData={batchProgressData}
              batchUsageData={batchUsageData}
              autoStartBacklogTasks={autoStartBacklogTasks}
              onToggleAutoStart={handleToggleAutoStart}
              onArchiveAllMerged={handleArchiveAllMerged}
              searchFilter={searchFilter}
              columnBodyRef={getColumnRefSetter(column.id)}
              onColumnScroll={makeColumnScrollHandler(column.id)}
            />
          ))
        )}
      </Box>

      {/* Planning Dialog */}
      <Dialog
        open={planningDialogOpen}
        onClose={() => setPlanningDialogOpen(false)}
        maxWidth="md"
        fullWidth
      >
        <DialogTitle>Start Planning Session</DialogTitle>
        <DialogContent>
          <Stack spacing={2} sx={{ mt: 1 }}>
            <Typography variant="body2" color="text.secondary">
              Start a Zed planning session for:{" "}
              <strong>{selectedTask?.name}</strong>
            </Typography>

            <TextField
              label="Requirements"
              fullWidth
              multiline
              rows={4}
              value={newTaskRequirements}
              onChange={(e) => setNewTaskRequirements(e.target.value)}
              helperText="Describe what you want the planning agent to implement"
            />

            <Button
              variant="outlined"
              onClick={() =>
                console.log("🔥 TEST BUTTON CLICKED - EVENTS WORK!")
              }
              sx={{ mt: 2 }}
            >
              TEST BUTTON - Click Me
            </Button>

            <FormControl fullWidth>
              <InputLabel>Project Template</InputLabel>
              <Select
                value={selectedSampleType}
                onChange={(e) => {
                  console.log(
                    "🔥 CREATE DIALOG SELECT ONCHANGE FIRED!",
                    e.target.value,
                  );
                  setSelectedSampleType(e.target.value as string);
                }}
                native
              >
                <option value="">Select a project template</option>
                {sampleTypes.map((type, index) => {
                  const typeId = type.id || `sample-${index}`;

                  return (
                    <option key={typeId} value={typeId}>
                      {type.name}
                    </option>
                  );
                })}
              </Select>
            </FormControl>
          </Stack>
        </DialogContent>
        <DialogActions>
          <Button onClick={() => setPlanningDialogOpen(false)}>Cancel</Button>
          <Button
            onClick={() =>
              selectedTask && startPlanning(selectedTask, selectedSampleType)
            }
            variant="contained"
            disabled={!newTaskRequirements.trim() || !selectedSampleType}
          >
            Start Planning
          </Button>
        </DialogActions>
      </Dialog>

      {/* Archive Confirmation Dialog */}
      <ArchiveConfirmDialog
        open={archiveConfirmOpen}
        onClose={() => {
          setArchiveConfirmOpen(false);
          setTaskToArchive(null);
        }}
        onConfirm={() => {
          if (taskToArchive) {
            void performArchive(taskToArchive, true);
          }
        }}
        taskName={taskToArchive?.name}
      />

      {/* Archive All Merged Confirmation Dialog */}
      <Dialog
        open={archiveAllConfirmOpen}
        onClose={() =>
          !archivingAllMerged && setArchiveAllConfirmOpen(false)
        }
        maxWidth="xs"
        fullWidth
      >
        <DialogTitle>
          Archive all {mergedTasks.length} merged task
          {mergedTasks.length === 1 ? "" : "s"}?
        </DialogTitle>
        <DialogContent>
          <Typography variant="body2" color="text.secondary">
            This will archive every task currently in the Merged column.
            They can be restored later from the archive view. Time to
            celebrate!
          </Typography>
        </DialogContent>
        <DialogActions>
          <Button
            onClick={() => setArchiveAllConfirmOpen(false)}
            disabled={archivingAllMerged}
          >
            Cancel
          </Button>
          <Button
            onClick={performArchiveAllMerged}
            variant="contained"
            color="warning"
            disabled={archivingAllMerged}
            startIcon={<CelebrationIcon />}
          >
            {archivingAllMerged ? "Archiving..." : "Archive All"}
          </Button>
        </DialogActions>
      </Dialog>

      <TaDaAnimation
        show={showTaDa}
        onComplete={() => setShowTaDa(false)}
      />
    </Box>
  );
};

export default SpecTaskKanbanBoard;
