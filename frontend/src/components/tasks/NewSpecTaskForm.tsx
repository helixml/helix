import React, {
  useState,
  useEffect,
  useRef,
  useMemo,
  useCallback,
} from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import Box from "@mui/material/Box";
import Button from "@mui/material/Button";
import Typography from "@mui/material/Typography";
import Chip from "@mui/material/Chip";
import Stack from "@mui/material/Stack";
import TextField from "@mui/material/TextField";
import FormControl from "@mui/material/FormControl";
import InputLabel from "@mui/material/InputLabel";
import Select from "@mui/material/Select";
import MenuItem from "@mui/material/MenuItem";
import CircularProgress from "@mui/material/CircularProgress";
import Checkbox from "@mui/material/Checkbox";
import FormControlLabel from "@mui/material/FormControlLabel";
import Autocomplete from "@mui/material/Autocomplete";
import Tooltip from "@mui/material/Tooltip";
import IconButton from "@mui/material/IconButton";
import Fade from "@mui/material/Fade";
import AddIcon from "@mui/icons-material/Add";
import AttachFileIcon from "@mui/icons-material/AttachFile";
import CloseIcon from "@mui/icons-material/Close";
import CloudUploadIcon from "@mui/icons-material/CloudUpload";
import { useDropzone } from "react-dropzone";
import { ChevronDown, X } from "lucide-react";
import AssigneeSelector from "./AssigneeSelector";
import OrganizationUserAvatar, { resolveOrganizationUser } from "../widgets/OrganizationUserAvatar";
import GooseRecipeSelector from "./GooseRecipeSelector";
import {
  TypesCodeAgentExecutionConfig,
  TypesCreateTaskRequest,
  TypesSpecTaskPriority,
  TypesBranchMode,
  TypesSandboxDisplay,
  TypesSandboxResourceOverrides,
  TypesSandboxRuntime,
  TypesSpecTask,
  TypesSpecTaskStatus,
} from "../../api/api";
import useAccount from "../../hooks/useAccount";
import useApi from "../../hooks/useApi";
import useSnackbar from "../../hooks/useSnackbar";
import { useGetProject, useGetProjectRepositories } from "../../services";
import { projectHasPullRequests } from "../../services/specTaskPRProposalService";
import { useSpecTasks, useProjectLabels, useAddLabel } from "../../services/specTaskService";
import {
  SPEC_TASK_ATTACHMENT_MAX_BYTES,
  SPEC_TASK_ATTACHMENT_MAX_PER_TASK,
  useUploadSpecTaskAttachments,
} from "../../services/specTaskAttachmentsService";
import CodeAgentExecutionControls from "../agent/CodeAgentExecutionControls";
import { useSeedProjectCodeAgentConfig } from "../../hooks/useSeedProjectCodeAgentConfig";
import { CodeAgentConfigChangeSource } from "../../utils/codeAgentExecutionConfig";
import NoCodeAgentsDialog from "../agent/NoCodeAgentsDialog";
import { useHasEnabledCodeAgentHarnesses } from "../../services/codeAgentHarnessesService";
import {
  preferredSpecTaskSandboxResources,
  preferredSpecTaskSandboxRuntime,
  saveSpecTaskSandboxResourcesPreference,
  saveSpecTaskSandboxRuntimePreference,
} from "../../utils/specTaskSandboxRuntime";
import { DEFAULT_SANDBOX_PRESET, defaultSandboxResourceOverrides } from "../../constants/sandboxPresets";
import { NO_MEMBERS, useOrganizationMembers } from "../../services/orgService";
import { filesFromClipboard, withoutPlaceholderImages } from "../common/chatAttachments";
import { mightBePlaceholderClipboardImage } from "../../utils/clipboardPlaceholder";

function humanAttachmentSize(n: number): string {
  if (n >= 1024 * 1024) return `${(n / 1024 / 1024).toFixed(1)} MB`;
  if (n >= 1024) return `${Math.round(n / 1024)} KB`;
  return `${n} B`;
}

// Browsers name every clipboard image "image.png", and the attachment upload
// rejects duplicate filenames, so give each pasted image a unique name. The
// counter persists across pastes: two pastes within the same second must not
// collide.
let pastedImageCount = 0;
function renamePastedImages(files: File[]): File[] {
  const timestamp = new Date().toISOString().replace(/[:.]/g, "-").slice(0, 19);
  return files.map((f) => {
    if (!f.type.startsWith("image/")) return f;
    const n = ++pastedImageCount;
    const ext = f.type.split("/")[1]?.split("+")[0] || "png";
    return new File([f], `pasted-image-${timestamp}-${n}.${ext}`, { type: f.type });
  });
}

const LAST_LABELS_KEY = "helix_last_task_labels";
const DRAFT_KEY_PREFIX = "helix_new_spectask_draft_";
const LAST_JUST_DO_IT_KEY = "helix_new_spectask_just_do_it";
const LAST_AUTO_START_KEY = "helix_new_spectask_auto_start";



interface NewSpecTaskFormProps {
  projectId: string;
  onTaskCreated: (task: TypesSpecTask) => void;
  onClose?: () => void;
  showHeader?: boolean; // Show header with close button (for panel mode)
  embedded?: boolean; // Embedded in tab (affects styling)
}

const NewSpecTaskForm: React.FC<NewSpecTaskFormProps> = ({
  projectId,
  onTaskCreated,
  onClose,
  showHeader = true,
  embedded = false,
}) => {
  const account = useAccount();
  const api = useApi();
  const snackbar = useSnackbar();
  const queryClient = useQueryClient();

  // Fetch project data
  const { data: project } = useGetProject(projectId, !!projectId);
  const { data: projectRepositories = [] } = useGetProjectRepositories(
    projectId,
    !!projectId,
  );
  // PR auto-approval only applies when the project has an external repo; it
  // starts from the project's default and resets if the project changes.
  const showAutoApprovePRs = projectHasPullRequests(projectRepositories);
  const projectAutoApprovesPRs = !!project?.auto_approve_pull_requests;
  const [autoApprovePRs, setAutoApprovePRs] = useState(projectAutoApprovesPRs);
  useEffect(() => {
    setAutoApprovePRs(projectAutoApprovesPRs);
  }, [projectId, projectAutoApprovesPRs]);
  const { data: projectTasks = [] } = useSpecTasks({
    projectId,
    withDependsOn: true,
    enabled: !!projectId,
  });

  const { data: projectLabels = [] } = useProjectLabels(projectId);
  const addLabelMutation = useAddLabel();

  const draftKey = `${DRAFT_KEY_PREFIX}${projectId}`;

  // Form state
  const [taskPrompt, setTaskPrompt] = useState<string>(() => {
    try {
      const raw = localStorage.getItem(`${DRAFT_KEY_PREFIX}${projectId}`);
      if (!raw) return "";
      const { content } = JSON.parse(raw);
      return content || "";
    } catch {
      return "";
    }
  });
  const draftTimer = useRef<ReturnType<typeof setTimeout>>();
  const [taskPriority, setTaskPriority] = useState("medium");
  const [taskLabels, setTaskLabels] = useState<string[]>(() => {
    try {
      return JSON.parse(localStorage.getItem(LAST_LABELS_KEY) || "[]");
    } catch {
      return [];
    }
  });
  const [selectedDependencyTaskIds, setSelectedDependencyTaskIds] = useState<
    string[]
  >([]);
  // A task cannot start without a coding agent, so an org with none configured
  // gets an explanation and a route to settings rather than a Create button
  // that is simply dead.
  const { hasAny: hasCodeAgents, loading: loadingCodeAgents } = useHasEnabledCodeAgentHarnesses();
  const [noAgentsOpen, setNoAgentsOpen] = useState(false);
  const missingCodeAgents = !loadingCodeAgents && !hasCodeAgents;

  const [codeAgentConfig, setCodeAgentConfig] = useState<TypesCodeAgentExecutionConfig>();
  const [planningCodeAgentConfig, setPlanningCodeAgentConfig] =
    useState<TypesCodeAgentExecutionConfig>();
  const [sandboxResourceOverrides, setSandboxResourceOverrides] =
    useState<TypesSandboxResourceOverrides | undefined>();
  // One-off per task (e.g. 4K for a demo recording); not remembered for the next task.
  const [sandboxDisplay, setSandboxDisplay] = useState<TypesSandboxDisplay | undefined>();
  const [sandboxRuntime, setSandboxRuntime] = useState<TypesSandboxRuntime>(() =>
    preferredSpecTaskSandboxRuntime(projectId),
  );
  // Goose recipe selection — only meaningful when the selected agent's runtime
  // is goose_code. Empty selectedRecipeName means "use vanilla goose"; the
  // backend skips baking and the agent's declared recipes are still available
  // as runtime /<name> slash commands inside the desktop.
  const [selectedRecipeName, setSelectedRecipeName] = useState<string>("");
  const [recipeParams, setRecipeParams] = useState<Record<string, string>>({});
  const [planningRecipeName, setPlanningRecipeName] = useState<string>("");
  const [planningRecipeParams, setPlanningRecipeParams] = useState<Record<string, string>>({});
  const [justDoItMode, setJustDoItMode] = useState<boolean>(() => {
    try {
      return JSON.parse(localStorage.getItem(LAST_JUST_DO_IT_KEY) || "false");
    } catch {
      return false;
    }
  });
  const [autoStart, setAutoStart] = useState<boolean>(() => {
    try {
      return JSON.parse(localStorage.getItem(LAST_AUTO_START_KEY) || "false");
    } catch {
      return false;
    }
  });
  const [isCreating, setIsCreating] = useState(false);
  const [pendingAttachments, setPendingAttachments] = useState<File[]>([]);
  const attachmentInput = useRef<HTMLInputElement | null>(null);
  const uploadAttachments = useUploadSpecTaskAttachments();

  // Shared by both the file picker and the drag-and-drop zone so they apply
  // identical validation (remaining-slot count + per-file size limit).
  const handleAddFiles = useCallback(
    (files: File[]) => {
      if (!files.length) return;
      setPendingAttachments((prev) => {
        const remaining = SPEC_TASK_ATTACHMENT_MAX_PER_TASK - prev.length;
        if (files.length > remaining) {
          snackbar.error(
            `Can only attach ${remaining} more file(s) — limit is ${SPEC_TASK_ATTACHMENT_MAX_PER_TASK}.`,
          );
          return prev;
        }
        const accepted: File[] = [];
        for (const f of files) {
          if (f.size > SPEC_TASK_ATTACHMENT_MAX_BYTES) {
            snackbar.error(`${f.name} is too large (max ${humanAttachmentSize(SPEC_TASK_ATTACHMENT_MAX_BYTES)}).`);
            continue;
          }
          accepted.push(f);
        }
        return accepted.length ? [...prev, ...accepted] : prev;
      });
    },
    [snackbar],
  );

  const attachmentsFull = pendingAttachments.length >= SPEC_TASK_ATTACHMENT_MAX_PER_TASK;
  const {
    getRootProps: getAttachmentRootProps,
    isDragActive: isAttachmentDragActive,
  } = useDropzone({
    onDrop: handleAddFiles,
    noClick: true,
    noKeyboard: true,
    disabled: attachmentsFull,
  });

  // Empty string = "Unassigned". Pre-filled with the current user below.
  const [assigneeId, setAssigneeId] = useState<string>("");
  const [assigneeTouched, setAssigneeTouched] = useState(false);
  const [assigneeAnchorEl, setAssigneeAnchorEl] =
    useState<HTMLElement | null>(null);

  const { data: orgMembers = NO_MEMBERS } = useOrganizationMembers(
    account.organizationTools.organization?.id || "",
  );
  const currentUserId = account.user?.id;

  // Pre-fill with current user once known. Don't overwrite a user choice
  // (including an explicit "Unassigned"), tracked via assigneeTouched.
  useEffect(() => {
    if (!assigneeTouched && currentUserId) {
      setAssigneeId(currentUserId);
    }
  }, [currentUserId, assigneeTouched]);

  const assignedUser = useMemo(() => {
    return resolveOrganizationUser(assigneeId, orgMembers, account.user);
  }, [assigneeId, orgMembers, account.user?.id]);

  // Branch configuration state
  const [branchMode, setBranchMode] = useState<TypesBranchMode>(
    TypesBranchMode.BranchModeNew,
  );
  const [baseBranch, setBaseBranch] = useState("");
  const [branchPrefix, setBranchPrefix] = useState("");
  const [workingBranch, setWorkingBranch] = useState("");
  const [showBranchCustomization, setShowBranchCustomization] = useState(false);

  // Get the default repository ID from the project
  const defaultRepoId = project?.default_repo_id;

  // Fetch branches for the default repository
  const { data: branchesData } = useQuery({
    queryKey: ["repository-branches", defaultRepoId],
    queryFn: async () => {
      if (!defaultRepoId) return [];
      const response = await api
        .getApiClient()
        .listGitRepositoryBranches(defaultRepoId);
      return response.data || [];
    },
    enabled: !!defaultRepoId,
    staleTime: 30000,
  });

  // Get the default branch name from the repository
  const defaultBranchName = useMemo(() => {
    const defaultRepo = projectRepositories.find((r) => r.id === defaultRepoId);
    return defaultRepo?.default_branch || "main";
  }, [projectRepositories, defaultRepoId]);

  const existingBranchOptions = useMemo(
    () =>
      (branchesData || [])
        .filter((branch: string) => branch !== defaultBranchName)
        .sort((a: string, b: string) =>
          a.localeCompare(b, undefined, { sensitivity: "base" }),
        ),
    [branchesData, defaultBranchName],
  );

  const dependencyTaskOptions = useMemo(
    () =>
      projectTasks.filter(
        (task) =>
          !!task.id && task.status !== TypesSpecTaskStatus.TaskStatusDone,
      ),
    [projectTasks],
  );

  const selectedDependencyTasks = useMemo(() => {
    const taskById = new Map(
      dependencyTaskOptions.map((task) => [task.id, task]),
    );
    return selectedDependencyTaskIds
      .map((taskId) => taskById.get(taskId))
      .filter((task): task is NonNullable<typeof task> => !!task);
  }, [dependencyTaskOptions, selectedDependencyTaskIds]);

  // Set baseBranch to default when component mounts
  useEffect(() => {
    if (defaultBranchName && !baseBranch) {
      setBaseBranch(defaultBranchName);
    }
  }, [defaultBranchName, baseBranch]);

  // Ref for task prompt text field
  const taskPromptRef = useRef<HTMLTextAreaElement>(null);

  // Ctrl/Cmd+V of an image (or any copied file) into the description attaches
  // it. Text-only pastes fall through to the default behaviour.
  const handlePromptPaste = useCallback(
    (e: React.ClipboardEvent<HTMLDivElement>) => {
      const files = filesFromClipboard(e.clipboardData);
      if (!files.length) return;
      const text = e.clipboardData.getData("text/plain");
      e.preventDefault();
      if (text && files.some(mightBePlaceholderClipboardImage)) {
        // A desktop-stream copy on Safari carries a 1x1 placeholder PNG next to
        // its text (see utils/clipboardPlaceholder.ts). Drop the placeholder and
        // make sure the text still lands if nothing real was attached.
        void withoutPlaceholderImages(files)
          .catch(() => files.filter((f) => !mightBePlaceholderClipboardImage(f)))
          .then((real) => {
            if (real.length) {
              handleAddFiles(renamePastedImages(real));
              return;
            }
            taskPromptRef.current?.focus();
            if (!document.execCommand("insertText", false, text)) {
              setTaskPrompt((prev) => prev + text);
            }
          });
        return;
      }
      handleAddFiles(renamePastedImages(files));
    },
    [handleAddFiles],
  );

  // Determine whether the selected agent is a goose_code agent. We check
  // the zed_external assistant's code_agent_runtime — without this gate the
  // recipe selector would render for non-goose agents and just show "no
  // recipes" forever, which is noisy.
  const implementationAgentIsGoose = codeAgentConfig?.runtime === "goose_code";
  const planningAgentIsGoose = planningCodeAgentConfig?.runtime === "goose_code";

  // Reset recipe selection when the chosen agent changes — recipe names are
  // scoped to the agent, so a leftover selection from a previous agent would
  // be silently ignored at session start.
  useEffect(() => {
    setSelectedRecipeName("");
    setRecipeParams({});
  }, [codeAgentConfig?.runtime]);

  useEffect(() => {
    setPlanningRecipeName("");
    setPlanningRecipeParams({});
  }, [planningCodeAgentConfig?.runtime]);

  useEffect(() => {
    setSandboxRuntime(
      preferredSpecTaskSandboxRuntime(
        projectId,
        project?.default_sandbox_runtime,
      ),
    );
  }, [projectId, project?.default_sandbox_runtime]);

  // A user-selected size is remembered per project. Without one, the project
  // default is used; undefined means both are absent and lets the server resolve
  // its live global default when the task starts.
  const projectDefaultSandboxVCPUs = project?.default_sandbox_resource_overrides?.vcpus;
  const projectDefaultSandboxMemoryMB = project?.default_sandbox_resource_overrides?.memory_mb;
  const projectCodeAgentConfigKey = JSON.stringify(
    project?.code_agent_config ?? null,
  );
  const projectPlanningCodeAgentConfigKey = JSON.stringify(
    project?.planning_code_agent_config ?? project?.code_agent_config ?? null,
  );

  useEffect(() => {
    setSandboxResourceOverrides(
      preferredSpecTaskSandboxResources(
        projectId,
        projectDefaultSandboxVCPUs && projectDefaultSandboxMemoryMB
          ? { vcpus: projectDefaultSandboxVCPUs, memory_mb: projectDefaultSandboxMemoryMB }
          : undefined,
      ),
    );
  }, [projectId, projectDefaultSandboxVCPUs, projectDefaultSandboxMemoryMB]);

  const handleSandboxResourceOverridesChange = (
    resources: TypesSandboxResourceOverrides,
  ) => {
    setSandboxResourceOverrides(resources);
    saveSpecTaskSandboxResourcesPreference(projectId, resources);
  };

  const handleSandboxRuntimeChange = (runtime: TypesSandboxRuntime) => {
    setSandboxRuntime(runtime);
    saveSpecTaskSandboxRuntimePreference(projectId, runtime);
  };

  const seedProjectCodeAgentConfig = useSeedProjectCodeAgentConfig(project);

  const handleCodeAgentConfigChange = (
    next: TypesCodeAgentExecutionConfig,
    source: CodeAgentConfigChangeSource,
  ) => {
    setCodeAgentConfig(next);
    seedProjectCodeAgentConfig(next, source);
  };

  useEffect(() => {
    setCodeAgentConfig(project?.code_agent_config);
    setPlanningCodeAgentConfig(
      project?.planning_code_agent_config || project?.code_agent_config,
    );
  }, [projectId, projectCodeAgentConfigKey, projectPlanningCodeAgentConfigKey]);

  // Focus text field on mount
  useEffect(() => {
    setTimeout(() => {
      taskPromptRef.current?.focus();
    }, 0);
  }, []);

  // Clear debounce timer on unmount to prevent post-unmount writes
  useEffect(() => {
    return () => {
      clearTimeout(draftTimer.current);
    };
  }, []);

  // Persist the two workflow toggles to localStorage on every change so they
  // remember their state from one use of the form to the next.
  const handleJustDoItChange = useCallback((checked: boolean) => {
    setJustDoItMode(checked);
    try {
      localStorage.setItem(LAST_JUST_DO_IT_KEY, JSON.stringify(checked));
    } catch {
      /* localStorage may be unavailable (quota, private mode) — ignore */
    }
  }, []);
  const handleAutoStartChange = useCallback((checked: boolean) => {
    setAutoStart(checked);
    try {
      localStorage.setItem(LAST_AUTO_START_KEY, JSON.stringify(checked));
    } catch {
      /* ignore */
    }
  }, []);

  // Handle inline agent creation
  // Reset form
  const resetForm = useCallback(() => {
    setTaskPrompt("");
    localStorage.removeItem(draftKey);
    setTaskPriority("medium");
    setPendingAttachments([]);
    // Labels intentionally kept — they persist to the next task via localStorage
    setSelectedDependencyTaskIds([]);
    setCodeAgentConfig(project?.code_agent_config);
    setPlanningCodeAgentConfig(
      project?.planning_code_agent_config || project?.code_agent_config,
    );
    setSandboxDisplay(undefined);
    setSandboxResourceOverrides(
      preferredSpecTaskSandboxResources(
        projectId,
        projectDefaultSandboxVCPUs && projectDefaultSandboxMemoryMB
          ? { vcpus: projectDefaultSandboxVCPUs, memory_mb: projectDefaultSandboxMemoryMB }
          : undefined,
      ),
    );
    setSandboxRuntime(
      preferredSpecTaskSandboxRuntime(
        projectId,
        project?.default_sandbox_runtime,
      ),
    );
    setSelectedRecipeName("");
    setRecipeParams({});
    // justDoItMode and autoStart intentionally kept — they persist to the next
    // task via localStorage (see handleJustDoItChange / handleAutoStartChange)
    setBranchMode(TypesBranchMode.BranchModeNew);
    setBaseBranch(defaultBranchName);
    setBranchPrefix("");
    setWorkingBranch("");
    setShowBranchCustomization(false);
    setAssigneeId(currentUserId || "");
    setAssigneeTouched(false);
  }, [
    defaultBranchName,
    currentUserId,
    projectId,
    projectCodeAgentConfigKey,
    projectPlanningCodeAgentConfigKey,
    project?.default_sandbox_runtime,
    projectDefaultSandboxVCPUs,
    projectDefaultSandboxMemoryMB,
  ]);

  // Handle task creation
  const handleCreateTask = async () => {
    if (!account.user) {
      account.setShowLoginWindow(true);
      return;
    }

    if (!taskPrompt.trim()) {
      snackbar.error("Please describe what you want to get done");
      return;
    }

    setIsCreating(true);

    try {
      if (!codeAgentConfig) {
        snackbar.error("Select a coding runtime and model");
        setIsCreating(false);
        return;
      }
      if (!justDoItMode && !planningCodeAgentConfig) {
        snackbar.error("Select a planning runtime and model");
        setIsCreating(false);
        return;
      }

      const createTaskRequest: TypesCreateTaskRequest = {
        prompt: taskPrompt,
        priority: taskPriority as TypesSpecTaskPriority,
        project_id: projectId,
        code_agent_config: codeAgentConfig,
        planning_code_agent_config: planningCodeAgentConfig,
        assignee_id: assigneeId || undefined,
        just_do_it_mode: justDoItMode,
        auto_start: autoStart,
        ...(showAutoApprovePRs
          ? { auto_approve_pull_requests: autoApprovePRs }
          : {}),
        depends_on: selectedDependencyTasks
          .map((task) => task.id || "")
          .filter((taskId) => !!taskId),
        branch_mode: branchMode,
        base_branch:
          branchMode === TypesBranchMode.BranchModeNew ? baseBranch : undefined,
        branch_prefix:
          branchMode === TypesBranchMode.BranchModeNew && branchPrefix
            ? branchPrefix
            : undefined,
        working_branch:
          branchMode === TypesBranchMode.BranchModeExisting
            ? workingBranch
            : undefined,
        goose_recipe_name: selectedRecipeName || undefined,
        goose_recipe_params:
          selectedRecipeName && Object.keys(recipeParams).length > 0
            ? recipeParams
            : undefined,
        planning_goose_recipe_name: planningRecipeName || undefined,
        planning_goose_recipe_params:
          planningRecipeName && Object.keys(planningRecipeParams).length > 0
            ? planningRecipeParams
            : undefined,
        sandbox_resource_overrides: sandboxResourceOverrides,
        sandbox_runtime: sandboxRuntime,
        sandbox_display: sandboxDisplay,
      };

      const response = await api
        .getApiClient()
        .v1SpecTasksFromPromptCreate(createTaskRequest);

      if (response.data) {
        // Invalidate immediately so the task appears in the list without waiting for polling
        queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });

        // Persist labels to localStorage for next task
        localStorage.setItem(LAST_LABELS_KEY, JSON.stringify(taskLabels));

        // Add labels to the newly created task
        const taskId = response.data.id;
        if (taskId && taskLabels.length > 0) {
          for (const label of taskLabels) {
            await addLabelMutation.mutateAsync({ taskId, label });
          }
        }

        // Upload any pending attachments. We do this AFTER task creation so the
        // task always exists even if attachment upload fails — the user can retry
        // from the detail page.
        if (taskId && pendingAttachments.length > 0) {
          try {
            await uploadAttachments.mutateAsync({ taskId, files: pendingAttachments });
          } catch (e: any) {
            snackbar.error(
              `Task created but attachment upload failed: ${e?.response?.data || e?.message || 'unknown error'}. You can retry from the task detail page.`,
            );
          }
        }

        snackbar.success(
          "SpecTask created! Planning agent will generate specifications.",
        );
        // Invalidate task list to update kanban board immediately
        queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });
        resetForm();
        onTaskCreated(response.data);
      }
    } catch (error: any) {
      console.error("Failed to create SpecTask:", error);
      const errorMessage =
        error?.response?.data?.message ||
        error?.message ||
        "Failed to create SpecTask. Please try again.";
      snackbar.error(errorMessage);
    } finally {
      setIsCreating(false);
    }
  };

  // Keyboard shortcut: Ctrl/Cmd+Enter to submit
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "Enter") {
        if (taskPrompt.trim()) {
          e.preventDefault();
          handleCreateTask();
        }
      }
    };

    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [
    taskPrompt,
    justDoItMode,
    codeAgentConfig?.runtime,
    codeAgentConfig?.model,
    planningCodeAgentConfig?.runtime,
    planningCodeAgentConfig?.model,
    selectedDependencyTaskIds,
  ]);

  // Keyboard shortcut: Ctrl/Cmd+J to toggle Just Do It mode
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key === "j") {
        e.preventDefault();
        handleJustDoItChange(!justDoItMode);
      }
    };

    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [justDoItMode, handleJustDoItChange]);

  return (
    <Box sx={{ height: "100%", display: "flex", flexDirection: "column" }}>
      {/* Header */}
      {showHeader && (
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            justifyContent: "space-between",
            p: 2,
            borderBottom: 1,
            borderColor: "divider",
          }}
        >
          <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
            <AddIcon />
            <Typography variant="h6">New SpecTask</Typography>
          </Box>
          <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
            {onClose && (
              <IconButton onClick={onClose}>
                <X size={20} />
              </IconButton>
            )}
          </Box>
        </Box>
      )}

      {/* Content */}
      <Box sx={{ flex: 1, overflow: "auto", p: 2 }}>
        <Stack spacing={2}>
          {/* Priority Selector */}
          <FormControl fullWidth size="small">
            <InputLabel>Priority</InputLabel>
            <Select
              value={taskPriority}
              onChange={(e) => setTaskPriority(e.target.value)}
              label="Priority"
            >
              <MenuItem value="low">Low</MenuItem>
              <MenuItem value="medium">Medium</MenuItem>
              <MenuItem value="high">High</MenuItem>
              <MenuItem value="critical">Critical</MenuItem>
            </Select>
          </FormControl>

          {/* Assignee Selector */}
          <Button
            variant="outlined"
            fullWidth
            onClick={(e) => setAssigneeAnchorEl(e.currentTarget)}
            endIcon={<ChevronDown size={16} />}
            sx={{
              justifyContent: "space-between",
              textTransform: "none",
              color: "text.primary",
              borderColor: "rgba(255,255,255,0.23)",
              px: 1.5,
              py: 1,
              "&:hover": { borderColor: "text.primary" },
            }}
          >
            <Box sx={{ display: "flex", alignItems: "center", gap: 1, minWidth: 0 }}>
              <OrganizationUserAvatar
                userId={assigneeId || undefined}
                members={orgMembers}
                currentUser={account.user}
                size={24}
                fontSize="0.7rem"
                iconSize={20}
              />
              <Typography variant="body2" sx={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
                {assignedUser
                  ? `Assignee: ${assignedUser.full_name || assignedUser.username || assignedUser.email}`
                  : "Assignee: Unassigned"}
              </Typography>
            </Box>
          </Button>
          <AssigneeSelector
            assigneeId={assigneeId || undefined}
            members={orgMembers}
            currentUser={account.user}
            onAssigneeChange={(userId) => {
              setAssigneeId(userId || "");
              setAssigneeTouched(true);
            }}
            anchorEl={assigneeAnchorEl}
            onClose={() => setAssigneeAnchorEl(null)}
          />

          {/* Labels */}
          <Autocomplete
            multiple
            freeSolo
            options={projectLabels.filter((l) => !taskLabels.includes(l))}
            value={taskLabels}
            filterOptions={(options, params) => {
              const filtered = options.filter((o) =>
                o.toLowerCase().includes(params.inputValue.toLowerCase()),
              );
              const trimmed = params.inputValue.trim();
              if (
                trimmed &&
                !taskLabels.some(
                  (l) => l.toLowerCase() === trimmed.toLowerCase(),
                ) &&
                !options.some(
                  (o) => o.toLowerCase() === trimmed.toLowerCase(),
                )
              ) {
                filtered.push(`__create__:${trimmed}`);
              }
              return filtered;
            }}
            onChange={(_, newValue) => {
              const resolved = (newValue as string[]).map((v) =>
                v.startsWith("__create__:") ? v.slice("__create__:".length) : v,
              );
              setTaskLabels(resolved);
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
            renderTags={(value, getTagProps) =>
              value.map((label, index) => (
                <Chip
                  key={label}
                  label={label}
                  size="small"
                  {...getTagProps({ index })}
                />
              ))
            }
            renderInput={(params) => (
              <TextField
                {...params}
                label="Labels"
                placeholder={taskLabels.length === 0 ? "Add label..." : ""}
                size="small"
                helperText="Optional: labels are remembered for your next task"
              />
            )}
          />

          {/* Single text box for everything */}
          <TextField
            label="Describe what you want to get done"
            fullWidth
            required
            multiline
            rows={embedded ? 6 : 9}
            value={taskPrompt}
            onChange={(e) => {
              const value = e.target.value;
              setTaskPrompt(value);
              clearTimeout(draftTimer.current);
              draftTimer.current = setTimeout(() => {
                if (value) {
                  localStorage.setItem(draftKey, JSON.stringify({ content: value }));
                } else {
                  localStorage.removeItem(draftKey);
                }
              }, 300);
            }}
            placeholder={
              justDoItMode
                ? "Describe what you want the agent to do. It will start immediately without planning."
                : "Describe the task - the AI will generate specs from this."
            }
            helperText={
              justDoItMode
                ? "Planning will be skipped — agent starts implementation immediately"
                : "Planning agent extracts task name, description, and generates specifications"
            }
            inputRef={taskPromptRef}
            onPaste={handlePromptPaste}
            size="small"
          />

          {/* Attachment picker.
              IMPORTANT: do NOT wrap MUI Button around the input. Multiple iterations
              of `<Button component="label">` failed to open the native file dialog
              because MUI's button wrapping intercepts the click before the label
              fires. Use a plain styled <label htmlFor> pointing at a sibling <input>
              elsewhere on the page — the browser's label-for-input mechanism opens
              the dialog reliably with no JS involvement.

              Uploads happen after task creation in handleCreateTask. */}
          <Box {...getAttachmentRootProps()} sx={{ position: "relative" }}>
            <input
              ref={attachmentInput}
              id="new-spectask-attach-input"
              type="file"
              multiple
              style={{ display: "none" }}
              onChange={(e) => {
                const files = Array.from(e.target.files || []);
                e.target.value = "";
                handleAddFiles(files);
              }}
            />
            <Fade in={isAttachmentDragActive}>
              <Box
                sx={{
                  position: "absolute",
                  inset: 0,
                  m: -1,
                  borderRadius: 1,
                  border: "2px dashed",
                  borderColor: "primary.main",
                  backgroundColor: "rgba(25, 118, 210, 0.12)",
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "center",
                  gap: 1,
                  zIndex: 2,
                  pointerEvents: "none",
                }}
              >
                <CloudUploadIcon sx={{ color: "primary.main" }} />
                <Typography variant="body2" color="primary">
                  Drop files to attach
                </Typography>
              </Box>
            </Fade>
            <Stack direction="row" spacing={1} alignItems="center" sx={{ flexWrap: "wrap", gap: 1 }}>
              <Box
                component="label"
                htmlFor="new-spectask-attach-input"
                sx={{
                  display: "inline-flex",
                  alignItems: "center",
                  gap: 0.75,
                  px: 1.5,
                  py: 0.5,
                  border: "1px solid",
                  borderColor: pendingAttachments.length >= SPEC_TASK_ATTACHMENT_MAX_PER_TASK ? "action.disabled" : "primary.main",
                  color: pendingAttachments.length >= SPEC_TASK_ATTACHMENT_MAX_PER_TASK ? "action.disabled" : "primary.main",
                  borderRadius: 1,
                  fontSize: "0.8125rem",
                  fontWeight: 500,
                  textTransform: "uppercase",
                  letterSpacing: "0.02857em",
                  cursor: pendingAttachments.length >= SPEC_TASK_ATTACHMENT_MAX_PER_TASK ? "not-allowed" : "pointer",
                  userSelect: "none",
                  "&:hover": {
                    backgroundColor: pendingAttachments.length >= SPEC_TASK_ATTACHMENT_MAX_PER_TASK ? "transparent" : "action.hover",
                  },
                }}
              >
                <AttachFileIcon sx={{ fontSize: 18 }} />
                Attach files
              </Box>
              {pendingAttachments.map((f, idx) => (
                <Chip
                  key={`${f.name}-${idx}`}
                  size="small"
                  label={`${f.name} (${humanAttachmentSize(f.size)})`}
                  onDelete={() =>
                    setPendingAttachments((prev) => prev.filter((_, i) => i !== idx))
                  }
                />
              ))}
              {pendingAttachments.length === 0 && (
                <Typography variant="caption" color="text.secondary">
                  Optional — drag &amp; drop, paste, or click to add screenshots / PDFs /
                  text the agent should look at. Max{" "}
                  {SPEC_TASK_ATTACHMENT_MAX_PER_TASK} files,{" "}
                  {humanAttachmentSize(SPEC_TASK_ATTACHMENT_MAX_BYTES)} each.
                </Typography>
              )}
            </Stack>
          </Box>

          <Autocomplete
            multiple
            options={dependencyTaskOptions}
            value={selectedDependencyTasks}
            onChange={(_, selectedTasks) => {
              setSelectedDependencyTaskIds(
                selectedTasks
                  .map((task) => task.id || "")
                  .filter((taskId) => !!taskId),
              );
            }}
            isOptionEqualToValue={(option, value) => option.id === value.id}
            getOptionLabel={(task) =>
              task.name ||
              task.short_title ||
              task.description ||
              task.original_prompt ||
              task.id ||
              "Untitled task"
            }
            filterSelectedOptions
            clearOnBlur={false}
            renderInput={(params) => (
              <TextField
                {...params}
                label="Depends on"
                placeholder="Search and select tasks"
                size="small"
                helperText="Optional: this task will be blocked until selected dependencies are done"
              />
            )}
            renderOption={(props, option) => (
              <li {...props} key={option.id}>
                <Box
                  sx={{ display: "flex", flexDirection: "column", py: 0.25 }}
                >
                  <Typography variant="body2">
                    {option.name ||
                      option.short_title ||
                      `Task #${option.task_number || "?"}`}
                  </Typography>
                  <Typography variant="caption" color="text.secondary">
                    {`#${option.task_number || "?"} • ${option.status || "unknown"}`}
                  </Typography>
                </Box>
              </li>
            )}
          />

          {/* Branch Configuration */}
          {defaultRepoId && (
            <Box
              sx={{ border: 1, borderColor: "divider", borderRadius: 1, p: 2 }}
            >
              <Typography variant="subtitle2" gutterBottom>
                Where do you want to work?
              </Typography>

              {/* Mode Selection - Two Cards */}
              <Box sx={{ display: "flex", gap: 1, mb: 2 }}>
                <Box
                  onClick={() => setBranchMode(TypesBranchMode.BranchModeNew)}
                  sx={{
                    flex: 1,
                    p: 1.5,
                    border: 2,
                    borderColor:
                      branchMode === TypesBranchMode.BranchModeNew
                        ? "primary.main"
                        : "divider",
                    borderRadius: 1,
                    cursor: "pointer",
                    bgcolor:
                      branchMode === TypesBranchMode.BranchModeNew
                        ? "action.selected"
                        : "transparent",
                    "&:hover": { bgcolor: "action.hover" },
                  }}
                >
                  <Typography variant="body2" fontWeight={600}>
                    Start fresh
                  </Typography>
                  <Typography variant="caption" color="text.secondary">
                    Create a new branch
                  </Typography>
                </Box>
                <Box
                  onClick={() =>
                    setBranchMode(TypesBranchMode.BranchModeExisting)
                  }
                  sx={{
                    flex: 1,
                    p: 1.5,
                    border: 2,
                    borderColor:
                      branchMode === TypesBranchMode.BranchModeExisting
                        ? "primary.main"
                        : "divider",
                    borderRadius: 1,
                    cursor: "pointer",
                    bgcolor:
                      branchMode === TypesBranchMode.BranchModeExisting
                        ? "action.selected"
                        : "transparent",
                    "&:hover": { bgcolor: "action.hover" },
                  }}
                >
                  <Typography variant="body2" fontWeight={600}>
                    Continue existing
                  </Typography>
                  <Typography variant="caption" color="text.secondary">
                    Resume work on a branch
                  </Typography>
                </Box>
              </Box>

              {/* Mode-specific options */}
              {branchMode === TypesBranchMode.BranchModeNew ? (
                <Stack spacing={1.5}>
                  {!showBranchCustomization ? (
                    <Box>
                      <Typography variant="caption" color="text.secondary">
                        New branch from{" "}
                        <strong>{baseBranch || defaultBranchName}</strong>
                      </Typography>
                      <Button
                        size="small"
                        onClick={() => setShowBranchCustomization(true)}
                        sx={{
                          display: "block",
                          textTransform: "none",
                          fontSize: "0.75rem",
                          p: 0,
                          mt: 0.5,
                        }}
                      >
                        Customize branches
                      </Button>
                    </Box>
                  ) : (
                    <Box
                      sx={{
                        display: "flex",
                        flexDirection: "column",
                        gap: 1.5,
                      }}
                    >
                      <Box>
                        <FormControl fullWidth size="small">
                          <InputLabel>Base branch</InputLabel>
                          <Select
                            value={baseBranch}
                            onChange={(e) => setBaseBranch(e.target.value)}
                            label="Base branch"
                          >
                            {branchesData
                              ?.slice()
                              .sort((a: string, b: string) => a.localeCompare(b, undefined, { sensitivity: 'base' }))
                              .map((branch: string) => (
                              <MenuItem key={branch} value={branch}>
                                {branch}
                                {branch === defaultBranchName && (
                                  <Chip
                                    label="default"
                                    size="small"
                                    sx={{ ml: 1, height: 18 }}
                                  />
                                )}
                              </MenuItem>
                            ))}
                          </Select>
                        </FormControl>
                        <Typography
                          variant="caption"
                          color="text.secondary"
                          sx={{ mt: 0.5, ml: 1.75, display: "block" }}
                        >
                          New branch will be created from this base. Use to
                          build on existing work.
                        </Typography>
                      </Box>
                      <TextField
                        label="Working branch name"
                        size="small"
                        fullWidth
                        value={branchPrefix}
                        onChange={(e) => setBranchPrefix(e.target.value)}
                        placeholder="feature/user-auth"
                        helperText={
                          branchPrefix
                            ? `Work will be done on: ${branchPrefix}-{task#}`
                            : "Leave empty to auto-generate. This is where the agent commits changes."
                        }
                      />
                      <Button
                        size="small"
                        onClick={() => {
                          setShowBranchCustomization(false);
                          setBaseBranch(defaultBranchName);
                          setBranchPrefix("");
                        }}
                        sx={{
                          alignSelf: "flex-start",
                          textTransform: "none",
                          fontSize: "0.75rem",
                        }}
                      >
                        Use defaults
                      </Button>
                    </Box>
                  )}
                </Stack>
              ) : (
                <Autocomplete
                  fullWidth
                  size="small"
                  options={existingBranchOptions}
                  value={workingBranch || null}
                  onChange={(_, branch) => setWorkingBranch(branch || "")}
                  noOptionsText={
                    existingBranchOptions.length === 0
                      ? "No feature branches available"
                      : "No matching branches"
                  }
                  componentsProps={{
                    popper: {
                      placement: "bottom-start",
                      modifiers: [{ name: "flip", enabled: false }],
                    },
                  }}
                  ListboxProps={{
                    sx: {
                      maxHeight: 240,
                      overflowY: "auto",
                      py: 0.5,
                      "& .MuiAutocomplete-option": {
                        minHeight: 32,
                        py: 0.5,
                        px: 1.5,
                        overflow: "hidden",
                        textOverflow: "ellipsis",
                        whiteSpace: "nowrap",
                      },
                    },
                  }}
                  renderInput={(params) => (
                    <TextField
                      {...params}
                      label="Select branch"
                      placeholder="Search branches"
                    />
                  )}
                />
              )}
            </Box>
          )}

          {/* Phase-owned agent and execution configuration */}
          <Stack spacing={1.5}>
            {!justDoItMode && (
              <Box>
                <Typography
                  variant="subtitle2"
                  color="text.secondary"
                  sx={{ mb: 0.5 }}
                >
                  Planning agent
                </Typography>
                <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                  <CodeAgentExecutionControls
                    value={planningCodeAgentConfig}
                    onChange={setPlanningCodeAgentConfig}
                    autoSelectDefault
                  />
                  {planningAgentIsGoose && (
                    <GooseRecipeSelector
                      projectId={projectId}
                      selectedRecipeName={planningRecipeName}
                      onSelectedRecipeNameChange={setPlanningRecipeName}
                      params={planningRecipeParams}
                      onParamsChange={setPlanningRecipeParams}
                      pendingAttachments={pendingAttachments}
                    />
                  )}
                </Box>
              </Box>
            )}
            <Box>
              <Typography
                variant="subtitle2"
                color="text.secondary"
                sx={{ mb: 0.5 }}
              >
                {justDoItMode ? "Agent" : "Implementation agent"}
              </Typography>
              <Box sx={{ display: "flex", flexDirection: "column", gap: 1 }}>
                <CodeAgentExecutionControls
                  value={codeAgentConfig}
                  onChange={handleCodeAgentConfigChange}
                  sandboxResourceOverrides={sandboxResourceOverrides}
                  sandboxRuntime={sandboxRuntime}
                  onSandboxResourceOverridesChange={handleSandboxResourceOverridesChange}
                  onSandboxRuntimeChange={handleSandboxRuntimeChange}
                  sandboxDisplay={sandboxDisplay}
                  onSandboxDisplayChange={setSandboxDisplay}
                  autoSelectDefault
                />
                {implementationAgentIsGoose && (
                  <GooseRecipeSelector
                    projectId={projectId}
                    selectedRecipeName={selectedRecipeName}
                    onSelectedRecipeNameChange={setSelectedRecipeName}
                    params={recipeParams}
                    onParamsChange={setRecipeParams}
                    pendingAttachments={pendingAttachments}
                  />
                )}
              </Box>
            </Box>
          </Stack>

          {/* Skip Spec Checkbox */}
          <FormControl fullWidth>
            <Tooltip
              title={`Skip planning and go straight to implementation (${navigator.platform.includes("Mac") ? "⌘J" : "Ctrl+J"})`}
              placement="top"
            >
              <FormControlLabel
                control={
                  <Checkbox
                    checked={justDoItMode}
                    onChange={(e) => handleJustDoItChange(e.target.checked)}
                    color="warning"
                  />
                }
                label={
                  <Box>
                    <Box sx={{ display: "flex", alignItems: "center", gap: 1 }}>
                      <Typography variant="body2" sx={{ fontWeight: 600 }}>
                        Skip planning
                      </Typography>
                      <Box
                        component="span"
                        sx={{
                          fontSize: "0.65rem",
                          opacity: 0.6,
                          fontFamily: "monospace",
                          border: "1px solid",
                          borderColor: "divider",
                          borderRadius: "3px",
                          px: 0.5,
                        }}
                      >
                        {navigator.platform.includes("Mac") ? "⌘J" : "Ctrl+J"}
                      </Box>
                    </Box>
                    <Typography variant="caption" color="text.secondary">
                      Skip planning — go straight to implementation
                    </Typography>
                  </Box>
                }
              />
            </Tooltip>
          </FormControl>

          {showAutoApprovePRs && (
            <FormControl fullWidth>
              <FormControlLabel
                control={
                  <Checkbox
                    checked={autoApprovePRs}
                    onChange={(e) => setAutoApprovePRs(e.target.checked)}
                  />
                }
                label={
                  <Box>
                    <Typography variant="body2" sx={{ fontWeight: 600 }}>
                      Auto-approve PRs
                    </Typography>
                    <Typography variant="caption" color="text.secondary">
                      Open this task&apos;s pull requests, and mark it done when
                      the agent says it is finished, without asking you first.
                      You can change it later in the task&apos;s details.
                    </Typography>
                  </Box>
                }
              />
            </FormControl>
          )}

          {/* Start Immediately Checkbox */}
          <FormControl fullWidth>
            <Tooltip
              title="Start the task immediately on creation, regardless of the project's auto-start setting"
              placement="top"
            >
              <FormControlLabel
                control={
                  <Checkbox
                    checked={autoStart}
                    onChange={(e) => handleAutoStartChange(e.target.checked)}
                    color="primary"
                  />
                }
                label={
                  <Box>
                    <Typography variant="body2" sx={{ fontWeight: 600 }}>
                      Start immediately
                    </Typography>
                    <Typography variant="caption" color="text.secondary">
                      Skip the backlog — start as soon as the task is created
                    </Typography>
                  </Box>
                }
              />
            </Tooltip>
          </FormControl>
        </Stack>
      </Box>

      {/* Footer Actions */}
      <Box
        sx={{
          p: 2,
          borderTop: 1,
          borderColor: "divider",
          display: "flex",
          gap: 2,
          justifyContent: "flex-end",
        }}
      >
        {onClose && (
          <Button
            onClick={() => {
              resetForm();
              onClose();
            }}
          >
            Cancel
          </Button>
        )}
        <Tooltip
          title={missingCodeAgents
            ? "No coding agents are configured for this organization yet"
            : ""}
        >
          <span onClick={() => { if (missingCodeAgents) setNoAgentsOpen(true) }}>
        <Button
          onClick={handleCreateTask}
          variant="contained"
          color="secondary"
          disabled={
            !taskPrompt.trim() ||
            isCreating ||
            missingCodeAgents ||
            !codeAgentConfig?.model ||
            (!justDoItMode && !planningCodeAgentConfig?.model) ||
            (branchMode === TypesBranchMode.BranchModeExisting &&
              !workingBranch)
          }
          startIcon={
            isCreating ? (
              <CircularProgress size={16} />
            ) : (
              <AddIcon />
            )
          }
          sx={{
            "& .MuiButton-endIcon": {
              ml: 1,
              opacity: 0.6,
              fontSize: "0.75rem",
            },
          }}
          endIcon={
            <Box
              component="span"
              sx={{
                fontSize: "0.75rem",
                opacity: 0.6,
                fontFamily: "monospace",
                ml: 1,
              }}
            >
              {navigator.platform.includes("Mac") ? "⌘↵" : "Ctrl+↵"}
            </Box>
          }
        >
          Create Task
        </Button>
          </span>
        </Tooltip>
      </Box>
      <NoCodeAgentsDialog open={noAgentsOpen} onClose={() => setNoAgentsOpen(false)} />
    </Box>
  );
};

export default NewSpecTaskForm;
