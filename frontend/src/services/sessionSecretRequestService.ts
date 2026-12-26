import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import useApi from "../hooks/useApi";

export function sessionSecretRequestsQueryKey(sessionId: string) {
  return ["sessionSecretRequests", sessionId] as const;
}

export function useSessionSecretRequests(
  sessionId: string,
  options?: { enabled?: boolean; refetchInterval?: number | false },
) {
  const api = useApi();
  const enabled = Boolean(sessionId) && (options?.enabled ?? true);
  return useQuery({
    queryKey: sessionSecretRequestsQueryKey(sessionId),
    queryFn: () =>
      api.getApiClient().v1SessionsSecretRequestsDetail(sessionId),
    enabled,
    refetchInterval: options?.refetchInterval ?? 3000,
  });
}

export function useSubmitSessionSecretRequest() {
  const api = useApi();
  const queryClient = useQueryClient();
  return useMutation({
    // Never retain submitted plaintext credentials in React Query's mutation cache.
    gcTime: 0,
    mutationFn: ({
      sessionId,
      requestId,
      values,
      ttlSeconds,
    }: {
      sessionId: string;
      requestId: string;
      values: Record<string, string>;
      ttlSeconds?: number;
    }) =>
      api
        .getApiClient()
        .v1SessionsSecretRequestsSubmitCreate(sessionId, requestId, {
          values,
          ...(ttlSeconds ? { ttl_seconds: ttlSeconds } : {}),
        }),
    onSuccess: (_data, variables) => {
      void queryClient.invalidateQueries({
        queryKey: sessionSecretRequestsQueryKey(variables.sessionId),
      });
    },
  });
}

export function useCancelSessionSecretRequest() {
  const api = useApi();
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({
      sessionId,
      requestId,
    }: {
      sessionId: string;
      requestId: string;
    }) =>
      api
        .getApiClient()
        .v1SessionsSecretRequestsCancelCreate(sessionId, requestId),
    onSuccess: (_data, variables) => {
      void queryClient.invalidateQueries({
        queryKey: sessionSecretRequestsQueryKey(variables.sessionId),
      });
    },
  });
}
