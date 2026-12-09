import { useMutation, useQueryClient } from "@tanstack/react-query";
import useApi from "../hooks/useApi";
import useSnackbar from "../hooks/useSnackbar";
import { TypesSpecTask, TypesSpecTaskStatus } from "../api/api";
import { useSettingsDialog } from "../contexts/settingsDialog";

export function useApproveImplementation(specTaskId: string) {
  const api = useApi();
  const apiClient = api.getApiClient();
  const queryClient = useQueryClient();
  const snackbar = useSnackbar();

  return useMutation({
    mutationFn: async () => {
      const response =
        await apiClient.v1SpecTasksApproveImplementationCreate(specTaskId);
      return response.data;
    },
    onSuccess: (response: TypesSpecTask) => {
      if (response.status === "done") {
        // Internal repo - merge succeeded
        snackbar.success("Implementation approved and merged!");
      } else if (response.status === "implementation_review") {
        // Merge failed - agent needs to rebase. The server records
        // rebase_requested_at on the first divergence and short-circuits
        // subsequent clicks, so this snackbar fires at most once per
        // divergence event. The auto-retry on agent push then transitions
        // the task to done without further user action.
        snackbar.info(
          "Branch has diverged from main. Agent is rebasing — the merge will complete automatically once it finishes.",
        );
      } else {
        snackbar.success("Implementation approved!");
      }
      // Invalidate queries to refetch task
      queryClient.invalidateQueries({ queryKey: ["spec-tasks", specTaskId] });
      queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });
    },
    onError: (error: any) => {
      const responseData = error?.response?.data;
      if (responseData?.error === "oauth_required") {
        // Let the component handle this via mutation.error
        return;
      }
      snackbar.error(
        responseData?.message || "Failed to approve implementation",
      );
    },
  });
}

export function useStopAgent(specTaskId: string) {
  const api = useApi();
  const apiClient = api.getApiClient();
  const queryClient = useQueryClient();
  const snackbar = useSnackbar();

  return useMutation({
    mutationFn: async () => {
      const response = await apiClient.v1SpecTasksStopAgentCreate(specTaskId);
      return response.data;
    },
    onSuccess: () => {
      snackbar.success("Agent stop requested");
      queryClient.invalidateQueries({ queryKey: ["spec-tasks", specTaskId] });
      queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });
    },
    onError: (error: any) => {
      snackbar.error(error?.response?.data?.message || "Failed to stop agent");
    },
  });
}

export function useMoveToBacklog(specTaskId: string) {
  const api = useApi();
  const apiClient = api.getApiClient();
  const queryClient = useQueryClient();
  const snackbar = useSnackbar();

  return useMutation({
    mutationFn: async () => {
      // First, try to stop the agent (ignore errors if no agent running)
      try {
        await apiClient.v1SpecTasksStopAgentCreate(specTaskId);
      } catch {
        // Agent may not be running, that's fine
      }
      // Then update status to backlog
      const response = await apiClient.v1SpecTasksUpdate(specTaskId, {
        status: TypesSpecTaskStatus.TaskStatusBacklog,
      });
      return response.data;
    },
    onSuccess: () => {
      snackbar.success("Task moved to backlog");
      queryClient.invalidateQueries({ queryKey: ["spec-tasks", specTaskId] });
      queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });
    },
    onError: (error: any) => {
      snackbar.error(
        error?.response?.data?.message || "Failed to move task to backlog",
      );
    },
  });
}

export function useSkipSpec(specTaskId: string) {
  const api = useApi();
  const apiClient = api.getApiClient();
  const queryClient = useQueryClient();
  const snackbar = useSnackbar();
  const { openDialog } = useSettingsDialog();

  return useMutation({
    mutationFn: async () => {
      await apiClient.v1SpecTasksUpdate(specTaskId, {
        just_do_it_mode: true,
      });

      const response = await apiClient.v1SpecTasksApproveSpecsCreate(specTaskId, {
        approved: true,
        comments: "Planning skipped via UI",
      });
      return response.data;
    },
    onSuccess: () => {
      snackbar.success("Planning skipped");
      queryClient.invalidateQueries({ queryKey: ["spec-tasks", specTaskId] });
      queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });
    },
    onError: (error: any) => {
      if (error?.response?.data?.error === "oauth_required") {
        openDialog("connected-services");
        snackbar.info(
          "Connect your repository provider in Connected Services, then click Skip Planning again.",
        );
        return;
      }
      snackbar.error(
        error?.response?.data?.message || "Failed to skip planning",
      );
    },
  });
}

export function useReopenTask(specTaskId: string) {
  const api = useApi();
  const apiClient = api.getApiClient();
  const queryClient = useQueryClient();
  const snackbar = useSnackbar();

  return useMutation({
    // A task with pull requests goes back to Pull Request, where its PRs are
    // tracked; one without goes back to implementation.
    mutationFn: async ({ hasPullRequests }: { hasPullRequests: boolean }) => {
      const response = await apiClient.v1SpecTasksUpdate(specTaskId, {
        status: hasPullRequests
          ? TypesSpecTaskStatus.TaskStatusPullRequest
          : TypesSpecTaskStatus.TaskStatusImplementation,
      });
      return response.data;
    },
    onSuccess: () => {
      snackbar.success("Task reopened");
      queryClient.invalidateQueries({ queryKey: ["spec-tasks", specTaskId] });
      queryClient.invalidateQueries({ queryKey: ["spec-tasks"] });
    },
    onError: (error: any) => {
      snackbar.error(
        error?.response?.data?.message || "Failed to reopen task",
      );
    },
  });
}
