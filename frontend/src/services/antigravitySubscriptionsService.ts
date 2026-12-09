import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ContentType, TypesStartAntigravityLoginRequest } from '../api/api'
import useApi from '../hooks/useApi'

export const antigravitySubscriptionsQueryKey = ['antigravity-subscriptions']

export function useAntigravitySubscriptions() {
  const apiClient = useApi().getApiClient()
  return useQuery({
    queryKey: antigravitySubscriptionsQueryKey,
    queryFn: async () => (await apiClient.v1AntigravitySubscriptionsList()).data,
  })
}

export function useDeleteAntigravitySubscription() {
  const apiClient = useApi().getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (id: string) => (await apiClient.v1AntigravitySubscriptionsDelete(id)).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: antigravitySubscriptionsQueryKey }),
  })
}

export function useStartAntigravityLogin() {
  const apiClient = useApi().getApiClient()
  return useMutation({
    mutationFn: async (body: TypesStartAntigravityLoginRequest) => (
      await apiClient.v1AntigravitySubscriptionsStartLoginCreate(body, { type: ContentType.Json })
    ).data,
  })
}

export function useCancelAntigravityLogin() {
  const apiClient = useApi().getApiClient()
  return useMutation({
    mutationFn: async (sessionId: string) => (
      await apiClient.v1AntigravitySubscriptionsLoginDelete(sessionId)
    ).data,
  })
}

export function useSubmitAntigravityLoginCode() {
  const apiClient = useApi().getApiClient()
  return useMutation({
    mutationFn: async ({ sessionId, code }: { sessionId: string, code: string }) => (
      await apiClient.v1AntigravitySubscriptionsLoginCodeCreate(sessionId, { code }, { type: ContentType.Json })
    ).data,
  })
}

export function usePollAntigravityLogin(sessionId: string) {
  const apiClient = useApi().getApiClient()
  return useQuery({
    queryKey: ['antigravity-subscriptions', 'login', sessionId],
    queryFn: async () => (await apiClient.v1AntigravitySubscriptionsPollLoginDetail(sessionId)).data,
    enabled: !!sessionId,
    refetchInterval: sessionId ? 1000 : false,
  })
}
