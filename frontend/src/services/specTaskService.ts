import { keepPreviousData, useQuery, useQueries, useMutation, useQueryClient, type QueryClient } from "@tanstack/react-query";
import {
  Api,
  TypesCreateTaskRequest,
  TypesSpecTaskExecutionConfigUpdateRequest,
  TypesSpecTaskUpdateRequest,
} from "../api/api";
import useApi from "../hooks/useApi";

// Re-export generated types for convenience
export type {
  TypesSpecTask as SpecTask,
  TypesSpecTaskWorkSession as WorkSession,
  TypesSpecTaskZedThread as ZedThread,
  TypesZedInstanceStatus,
  TypesSpecTaskUpdateRequest as SpecTaskUpdateRequest,
  TypesZedInstanceEvent as ZedInstanceEvent,
  TypesCloneTaskRequest as CloneTaskRequest,
  TypesCloneTaskResponse as CloneTaskResponse,
  TypesCloneGroup as CloneGroup,
  TypesCloneGroupProgress as CloneGroupProgress,
} from "../api/api";

// Query keys
const QUERY_KEYS = {
  specTasksBase: ["spec-tasks"] as const,
  specTaskLists: ["spec-tasks", "list"] as const,
  specTasks: (
    projectId?: string,
    archivedOnly?: boolean,
    withDependsOn?: boolean,
    labels?: string[],
    limit?: number,
    offset?: number,
    sort?: 'created' | 'updated' | 'last_message',
    participantIds?: string[],
    organizationId?: string,
    createdByOrgBot?: string,
  ) =>
    [
      "spec-tasks",
      "list",
      { projectId, archivedOnly, withDependsOn, labels, limit, offset, sort, participantIds, organizationId, createdByOrgBot },
    ] as const,
  specTask: (id: string) => ["spec-tasks", id] as const,
  foregroundPRRefresh: (id: string) =>
    ["spec-task-pr-refresh", id] as const,
  executionConfig: (id: string) => ["spec-tasks", id, "execution-config"] as const,
  specTaskUsage: (id: string) => ["spec-tasks", id, "usage"] as const,
  taskProgress: (id: string) => ["spec-tasks", id, "progress"] as const,
  workSessions: (id: string) => ["spec-tasks", id, "work-sessions"] as const,
  implementationTasks: (id: string) =>
    ["spec-tasks", id, "implementation-tasks"] as const,
  coordinationLog: (id: string) =>
    ["spec-tasks", id, "coordination-log"] as const,
  zedInstanceStatus: (id: string) =>
    ["spec-tasks", id, "zed-instance"] as const,
  sessionHistory: (sessionId: string) =>
    ["work-sessions", sessionId, "history"] as const,
  cloneGroups: (taskId: string) =>
    ["spec-tasks", taskId, "clone-groups"] as const,
  cloneGroupProgress: (groupId: string) =>
    ["clone-groups", groupId, "progress"] as const,
  reposWithoutProjects: (orgId?: string) =>
    ["repositories", "without-projects", orgId] as const,
  zedThreads: (id: string) => ["spec-tasks", id, "zed-threads"] as const,
  batchTaskProgress: (projectId: string) =>
    ["projects", projectId, "tasks-progress"] as const,
  batchTaskUsage: (projectId: string) =>
    ["projects", projectId, "tasks-usage"] as const,
  projectLabels: (projectId: string) =>
    ["projects", projectId, "labels"] as const,
};

export async function invalidateSpecTaskStatusQueries(
  queryClient: QueryClient,
  taskId: string,
): Promise<void> {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTask(taskId) }),
    queryClient.invalidateQueries({ queryKey: QUERY_KEYS.executionConfig(taskId) }),
    queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTaskLists }),
  ]);
}

export function useRefreshSpecTaskStatus(taskId?: string) {
  const queryClient = useQueryClient();

  return () => taskId
    ? invalidateSpecTaskStatusQueries(queryClient, taskId)
    : Promise.resolve();
}

// Hook to fetch all spec tasks with react-query
export function useSpecTasks(options?: {
  projectId?: string;
  archivedOnly?: boolean;
  withDependsOn?: boolean;
  labels?: string[];
  limit?: number;
  offset?: number;
  sort?: 'created' | 'updated' | 'last_message';
  participantIds?: string[];
  /**
   * List across every project the caller can read instead of one project.
   * Mutually exclusive with projectId.
   */
  organizationId?: string;
  /** Only tasks created by this Org Bot handle. */
  createdByOrgBot?: string;
  enabled?: boolean;
  refetchInterval?: number | false;
  /** Keep showing the previous result while a new key (e.g. a larger limit) loads. */
  keepPreviousData?: boolean;
}) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.specTasks(
      options?.projectId,
      options?.archivedOnly,
      options?.withDependsOn,
      options?.labels,
      options?.limit,
      options?.offset,
      options?.sort,
      options?.participantIds,
      options?.organizationId,
      options?.createdByOrgBot,
    ),
    queryFn: async () => {
      const response = await api.getApiClient().v1SpecTasksList({
        project_id: options?.organizationId ? undefined : options?.projectId || "default",
        organization_id: options?.organizationId,
        created_by_org_bot: options?.createdByOrgBot,
        include_archived: options?.archivedOnly,
        with_depends_on: options?.withDependsOn,
        labels:
          options?.labels && options.labels.length > 0
            ? options.labels.join(",")
            : undefined,
        limit: options?.limit,
        offset: options?.offset,
        sort: options?.sort,
        participant_ids: options?.participantIds?.join(','),
      });
      return response.data || [];
    },
    enabled: options?.enabled !== false,
    refetchInterval:
      options?.refetchInterval !== undefined ? options.refetchInterval : 10000,
    placeholderData: options?.keepPreviousData ? keepPreviousData : undefined,
  });
}

export function useCreateSpecTaskFromPrompt() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (request: TypesCreateTaskRequest) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksFromPromptCreate(request);
      return response.data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
      queryClient.invalidateQueries({ queryKey: ["projects"] });
    },
  });
}

export function useStartSpecTaskPlanning() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      taskId,
      keyboard,
      timezone,
      languages,
    }: {
      taskId: string;
      keyboard?: string;
      timezone?: string;
      languages?: string;
    }) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksStartPlanningCreate(taskId, { keyboard, timezone, languages });
      return response.data;
    },
    onSuccess: (_, { taskId }) => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTask(taskId) });
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
    },
  });
}

export function useUpdateSpecTaskExecutionConfig(taskId: string) {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (request: TypesSpecTaskExecutionConfigUpdateRequest) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksExecutionConfigPartialUpdate(taskId, request);
      return response.data;
    },
    onSuccess: async () => {
      await invalidateSpecTaskStatusQueries(queryClient, taskId);
    },
  });
}

export function useGetSpecTaskExecutionConfig(taskId: string, enabled = true) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.executionConfig(taskId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1SpecTasksExecutionConfigDetail(taskId);
      return response.data;
    },
    enabled: enabled && !!taskId,
  });
}

// Fetch the task lists for several projects in parallel. The org chart uses
// this to show work attached to each bot without making one request depend on
// another project's response.
export function useSpecTasksForProjects(
  projectIds: string[],
  options?: { enabled?: boolean; refetchInterval?: number | false },
) {
  const api = useApi();
  const enabled = options?.enabled !== false;
  const results = useQueries({
    queries: projectIds.map((projectId) => ({
      queryKey: QUERY_KEYS.specTasks(projectId),
      queryFn: async () => {
        const response = await api.getApiClient().v1SpecTasksList({
          project_id: projectId,
        });
        return response.data || [];
      },
      enabled: enabled && !!projectId,
      refetchInterval: options?.refetchInterval,
    })),
  });

  return results.flatMap((result) => result.data || []);
}

// Custom hooks for SpecTask operations
export function useSpecTask(
  taskId: string,
  options?: { enabled?: boolean; refetchInterval?: number | false },
) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.specTask(taskId),
    queryFn: async () => {
      const response = await api.getApiClient().v1SpecTasksDetail(taskId);
      return response.data;
    },
    enabled: options?.enabled !== false && !!taskId,
    refetchInterval:
      options?.refetchInterval !== undefined ? options.refetchInterval : 10000,
  });
}

// Keep external PR and CI state fresh while a task detail surface is mounted.
// React Query pauses this interval for background browser tabs and shares one
// request between duplicate views of the same task.
export function useForegroundSpecTaskPRRefresh(taskId: string, enabled: boolean) {
  const api = useApi();
  const queryClient = useQueryClient();

  return useQuery({
    queryKey: QUERY_KEYS.foregroundPRRefresh(taskId),
    queryFn: async () => {
      await api.getApiClient().v1SpecTasksRefreshPullRequestCreate(taskId);
      await queryClient.invalidateQueries({
        queryKey: QUERY_KEYS.specTask(taskId),
        exact: true,
      });
      return null;
    },
    enabled: enabled && !!taskId,
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
    retry: false,
  });
}

// Hook to fetch task checklist progress from tasks.md in helix-specs branch
export function useTaskProgress(
  taskId: string,
  options?: { enabled?: boolean; refetchInterval?: number },
) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.taskProgress(taskId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1SpecTasksProgressDetail(taskId);
      return response.data;
    },
    enabled: options?.enabled !== false && !!taskId,
    refetchInterval: options?.refetchInterval ?? 10000, // Refresh every 10 seconds by default
  });
}

// Batch fetch progress for ALL tasks in a project - single request instead of N requests
export function useBatchTaskProgress(
  projectId: string,
  options?: {
    enabled?: boolean;
    refetchInterval?: number | false;
    includeChecklist?: boolean;
  },
) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.batchTaskProgress(projectId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1ProjectsTasksProgressDetail(projectId, {
          include_checklist: options?.includeChecklist ?? true,
        });
      return response.data;
    },
    enabled: options?.enabled !== false && !!projectId,
    refetchInterval: options?.refetchInterval ?? 10000, // Single poll for all tasks
  });
}

// Batch fetch usage for ALL tasks in a project - single request instead of N requests
export function useBatchTaskUsage(
  projectId: string,
  options?: {
    enabled?: boolean;
    refetchInterval?: number | false;
  },
) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.batchTaskUsage(projectId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1ProjectsTasksUsageDetail(projectId);
      return response.data;
    },
    enabled: options?.enabled !== false && !!projectId,
    refetchInterval: options?.refetchInterval ?? 10000, // Single poll for all tasks
  });
}

export function useZedInstanceStatus(taskId: string) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.zedInstanceStatus(taskId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1SpecTasksZedInstanceDetail(taskId);
      return response.data;
    },
    enabled: !!taskId,
    refetchInterval: 10000, // Refresh every 10 seconds
  });
}

export function useZedThreads(taskId: string, options?: { enabled?: boolean }) {
  const api = useApi();
  return useQuery({
    queryKey: QUERY_KEYS.zedThreads(taskId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1SpecTasksZedThreadsDetail(taskId);
      return response.data;
    },
    enabled: options?.enabled !== false && !!taskId,
    refetchInterval: 5000,
  });
}

export function useSpecTaskUsage(
  taskId: string,
  options?: {
    from?: string;
    to?: string;
    aggregationLevel?: "hourly" | "daily" | "5min";
    enabled?: boolean;
    refetchInterval?: number | false;
  },
) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.specTaskUsage(taskId),
    queryFn: async () => {
      const response = await api.getApiClient().v1SpecTasksUsageDetail(taskId, {
        from: options?.from,
        to: options?.to,
        aggregation_level: options?.aggregationLevel,
      });
      return response.data;
    },
    enabled: options?.enabled !== false && !!taskId,
    refetchInterval: options?.refetchInterval,
  });
}

export function useUpdateSpecTask() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      taskId,
      updates,
    }: {
      taskId: string;
      updates: TypesSpecTaskUpdateRequest & { depends_on?: string[] };
    }) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksUpdate(taskId, updates);
      return response.data;
    },
    onSuccess: (_, { taskId }) => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTask(taskId) });
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
      queryClient.invalidateQueries({ queryKey: ["projects"] });
    },
  });
}

export function useApproveSpecTask() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (taskId: string) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksApproveSpecsCreate(taskId, {
          approved: true,
          comments: "Approved via UI",
        });
      return response.data;
    },
    onSuccess: (_, taskId) => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTask(taskId) });
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
    },
  });
}

export function useArchiveSpecTask() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      taskId,
      archived,
      stopAgent,
    }: {
      taskId: string;
      archived: boolean;
      // Omitted keeps the server default (stop the agent and free the sandbox).
      stopAgent?: boolean;
    }) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksArchivePartialUpdate(taskId, {
          archived,
          ...(stopAgent === undefined ? {} : { stop_agent: stopAgent }),
        });
      return response.data;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
      queryClient.invalidateQueries({ queryKey: ["projects"] });
    },
  });
}

export function useSendZedEvent() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (event: any) => {
      // TypesZedInstanceEvent
      const response = await api.getApiClient().v1ZedEventsCreate(event);
      return response.data;
    },
    onSuccess: (_, event) => {
      // Invalidate coordination events for the affected SpecTask
      if (event.spec_task_id) {
        queryClient.invalidateQueries({
          queryKey: QUERY_KEYS.coordinationLog(event.spec_task_id),
        });
      }
    },
  });
}

// Clone-related hooks
export function useCloneGroups(taskId: string) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.cloneGroups(taskId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1SpecTasksCloneGroupsDetail(taskId);
      return response.data;
    },
    enabled: !!taskId,
  });
}

export function useCloneGroupProgress(groupId: string) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.cloneGroupProgress(groupId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1CloneGroupsProgressDetail(groupId);
      return response.data;
    },
    enabled: !!groupId,
    refetchInterval: 5000, // Refresh every 5 seconds during cloning
  });
}

export function useReposWithoutProjects(orgId?: string, enabled: boolean = true) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.reposWithoutProjects(orgId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1RepositoriesWithoutProjectsList({ organization_id: orgId });
      return response.data;
    },
    enabled,
  });
}

export function useCloneTask() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      taskId,
      request,
    }: {
      taskId: string;
      request: {
        target_project_ids?: string[];
        create_projects?: { repo_id: string; name?: string }[];
        auto_start?: boolean;
      };
    }) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksCloneCreate(taskId, request);
      return response.data;
    },
    onSuccess: (data, { taskId }) => {
      queryClient.invalidateQueries({
        queryKey: QUERY_KEYS.cloneGroups(taskId),
      });
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
    },
  });
}

export function useProjectLabels(projectId: string) {
  const api = useApi();

  return useQuery({
    queryKey: QUERY_KEYS.projectLabels(projectId),
    queryFn: async () => {
      const response = await api
        .getApiClient()
        .v1ProjectsLabelsDetail(projectId);
      return (response.data as string[]) || [];
    },
    enabled: !!projectId,
  });
}

export function useAddLabel() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      taskId,
      label,
    }: {
      taskId: string;
      label: string;
    }) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksLabelsCreate(taskId, { label });
      return response.data;
    },
    onSuccess: (data, { taskId }) => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTask(taskId) });
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
      if (data?.project_id) {
        queryClient.invalidateQueries({
          queryKey: QUERY_KEYS.projectLabels(data.project_id),
        });
      }
    },
  });
}

export function useRemoveLabel() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({
      taskId,
      label,
    }: {
      taskId: string;
      label: string;
    }) => {
      const response = await api
        .getApiClient()
        .v1SpecTasksLabelsDelete(taskId, label);
      return response.data;
    },
    onSuccess: (data, { taskId }) => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTask(taskId) });
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
      if (data?.project_id) {
        queryClient.invalidateQueries({
          queryKey: QUERY_KEYS.projectLabels(data.project_id),
        });
      }
    },
  });
}

export function useDeleteSpecTask() {
  const api = useApi();
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (taskId: string) => {
      await api.getApiClient().v1SpecTasksDelete(taskId);
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEYS.specTasksBase });
    },
  });
}

// Helper functions
export function getSessionStatusColor(
  status: string,
): "success" | "primary" | "error" | "warning" | "default" {
  switch (status) {
    case "active":
      return "success";
    case "completed":
      return "primary";
    case "failed":
    case "cancelled":
      return "error";
    case "blocked":
      return "warning";
    case "pending":
    default:
      return "default";
  }
}

export function getSpecTaskStatusColor(
  status: string,
): "success" | "primary" | "error" | "warning" | "default" {
  switch (status) {
    case "active":
    case "implementing":
      return "success";
    case "completed":
      return "primary";
    case "failed":
    case "cancelled":
      return "error";
    case "blocked":
    case "pending_approval":
      return "warning";
    case "draft":
    case "planning":
    default:
      return "default";
  }
}

export function formatTimestamp(timestamp: string | undefined): string {
  if (!timestamp) return "N/A";
  return new Date(timestamp).toLocaleString();
}

// Default export for the service
const specTaskService = {
  // Query functions
  useSpecTask,
  useSpecTaskUsage,
  useTaskProgress,
  useBatchTaskProgress,
  useBatchTaskUsage,
  useZedInstanceStatus,
  useZedThreads,
  useCloneGroups,
  useCloneGroupProgress,
  useReposWithoutProjects,

  // Label hooks
  useProjectLabels,
  useAddLabel,
  useRemoveLabel,

  // Mutation functions
  useUpdateSpecTask,
  useUpdateSpecTaskExecutionConfig,
  useGetSpecTaskExecutionConfig,
  useApproveSpecTask,
  useArchiveSpecTask,
  useSendZedEvent,
  useCloneTask,
  useDeleteSpecTask,

  // Helper functions
  getSessionStatusColor,
  getSpecTaskStatusColor,
  formatTimestamp,

  // Query keys for external use
  QUERY_KEYS,
};

export default specTaskService;
