import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import {
  ContentType,
  TypesCompleteAntigravityLoginRequest,
  TypesStartAntigravityLoginRequest,
} from '../api/api'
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
      await apiClient.v1AntigravitySubscriptionsOauthStartCreate(body, { type: ContentType.Json })
    ).data,
  })
}

export function useCompleteAntigravityLogin() {
  const apiClient = useApi().getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (body: TypesCompleteAntigravityLoginRequest) => (
      await apiClient.v1AntigravitySubscriptionsOauthCompleteCreate(body, { type: ContentType.Json })
    ).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: antigravitySubscriptionsQueryKey }),
  })
}
