import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import useApi from '../hooks/useApi';
import { extractErrorMessage } from '../hooks/useErrorCallback'
import { TypesAccountUpdateRequest, TypesUserChatSettings } from '../api/api';

export const userChatSettingsQueryKey = () => ["user", "chat-settings"];
export const currentUserQueryKey = () => ["user", "current"];

export const userQueryKey = (id: string) => [
  "user",
  id
];

export const userUsageQueryKey = (id: string) => [
  "user",
  id,
  "usage"
];

export const getUserByIdQueryKey = (id: string) => [
  "user",
  "details",
  id
];


export function getUserById(id: string, enabled?: boolean) {
  const api = useApi()
  const apiClient = api.getApiClient()
  return useQuery({
    queryKey: getUserByIdQueryKey(id),
    queryFn: async () => {
      const response = await apiClient.v1UsersDetail(id)
      return response.data
    },
    enabled: enabled,
  })
}

export function useGetConfig() {
  const api = useApi()
  const apiClient = api.getApiClient()
  return useQuery({
    queryKey: ["config"],
    queryFn: async () => {
      const response = await apiClient.v1ConfigList()
      return response.data
    },
  })
}

export function useGetCurrentUser() {
  const api = useApi()
  const apiClient = api.getApiClient()
  return useQuery({
    queryKey: currentUserQueryKey(),
    queryFn: async () => {
      const response = await apiClient.v1AuthUserList()
      return response.data
    },
  })
}

export function getUserTokenUsageQueryKey() {
  return [
    "user",
    "token-usage"
  ];
}

export function useGetUserTokenUsage() {
  const api = useApi()
  const apiClient = api.getApiClient()  

  return useQuery({
    queryKey: getUserTokenUsageQueryKey(),
    queryFn: async () => {
      const response = await apiClient.v1UsersTokenUsageList()
      return response.data
    },
    refetchInterval: 30000, // 30 seconds
  })
}

export function useGetUserUsage(enabled?: boolean) {
  const api = useApi()
  const apiClient = api.getApiClient()  

  return useQuery({
    queryKey: userUsageQueryKey("current"),
    queryFn: async () => {
      const response = await apiClient.v1UsageList()
      return response.data
    },
    refetchInterval: 30000, // 30 seconds
    enabled: enabled ?? true,
  })
}

export function useGetUserAPIKeys() {
  const api = useApi()
  const apiClient = api.getApiClient()

  return useQuery({
    queryKey: userQueryKey("api-keys"),
    queryFn: async () => {
      const response = await apiClient.v1ApiKeysList()
      return response.data
    },
  })
}

export function useCreateUserAPIKey() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (data: any) => {
      const response = await apiClient.v1ApiKeysCreate(data)
      return response.data
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: userQueryKey("api-keys") })
    },
  })
}

export function useDeleteUserAPIKey() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (data: any) => {
      const response = await apiClient.v1ApiKeysDelete(data)
      return response.data
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: userQueryKey("api-keys") })
    },
  })
}

export function useRegenerateUserAPIKey() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (keyToRegenerate: string) => {
      // Create first so a failure never leaves the user without a key.
      const response = await apiClient.v1ApiKeysCreate({
        name: 'API Key',
        type: 'api',
        app_id: '',
      })
      const newKey = response.data
      try {
        await apiClient.v1ApiKeysDelete({ key: keyToRegenerate })
      } catch (deleteError) {
        // Roll back so a failed regenerate doesn't leave an extra live key.
        try {
          await apiClient.v1ApiKeysDelete({ key: newKey })
        } catch (rollbackError) {
          throw new Error(
            `${extractErrorMessage(deleteError)}; the new key could not be removed either ` +
            `(${extractErrorMessage(rollbackError)}), so both keys are still active`,
          )
        }
        throw deleteError
      }
      return newKey
    },
    // Refresh after failures too: a partial regenerate may have changed the keys.
    onSettled: () => {
      queryClient.invalidateQueries({ queryKey: userQueryKey("api-keys") })
    },
  })
}

export function useUpdatePassword() {
  const api = useApi()
  const apiClient = api.getApiClient()
  return useMutation({
    mutationFn: async (newPassword: string) => {
      await apiClient.v1AuthPasswordUpdateCreate({ new_password: newPassword })
      return newPassword
    },
  })
}

export function useGetUserChatSettings() {
  const api = useApi()
  const apiClient = api.getApiClient()
  return useQuery({
    queryKey: userChatSettingsQueryKey(),
    queryFn: async () => {
      const response = await apiClient.v1UsersMeChatSettingsList()
      return response.data
    },
  })
}

export function useUpdateUserChatSettings() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (data: TypesUserChatSettings) => {
      const response = await apiClient.v1UsersMeChatSettingsUpdate(data)
      return response.data
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: userChatSettingsQueryKey() })
    },
  })
}

export function useUpdateAccount() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (data: TypesAccountUpdateRequest) => {
      const response = await apiClient.v1AuthUpdateCreate(data)
      return response.data
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["user"] })
    },
  })
}
