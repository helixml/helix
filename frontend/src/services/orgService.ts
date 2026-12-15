import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import useApi from '../hooks/useApi';
import type { TypesOrganization, TypesOrganizationMembership, TypesRole, TypesTeam, TypesUser } from '../api/api';

// The signed-in user's org list (GET /organizations). Scoped by user id so a
// sign-out/sign-in on the same tab can never serve the previous user's list.
export const organizationsQueryKeyRoot = ["organizations"];
export const organizationsQueryKey = (userId: string) => ["organizations", userId];

// The selected org's own row (GET /organizations/{id}). Scoped by user id for
// the same reason; used to notice a membership revoked since the list loaded.
export const organizationDetailQueryKey = (userId: string, orgId: string) => [
  "organizations",
  userId,
  "detail",
  orgId,
];

export const orgQueryNameKey = (name: string) => [
  "org",
  name
];

export const orgUsageQueryKey = (
  id: string,
  from?: string,
  to?: string,
  filters?: {
    userId?: string
    projectId?: string
    taskId?: string
    appId?: string
    sessionId?: string
    provider?: string
    model?: string
  },
  userSearch?: string,
  userLimit?: number,
  userOffset?: number,
  projectLimit?: number,
  projectOffset?: number,
  taskLimit?: number,
  taskOffset?: number,
  sessionLimit?: number,
  sessionOffset?: number,
) => [
  "org",
  id,
  "usage",
  from,
  to,
  filters?.userId,
  filters?.projectId,
  filters?.taskId,
  filters?.appId,
  filters?.sessionId,
  filters?.provider,
  filters?.model,
  userSearch,
  userLimit,
  userOffset,
  projectLimit,
  projectOffset,
  taskLimit,
  taskOffset,
  sessionLimit,
  sessionOffset,
];

// Org roster queries. Roster keys hold only org-wide data and are only ever
// enabled for an org id taken from the signed-in user's own org list, so a
// different user can't read another user's cached roster through them.
export const orgMembersQueryKey = (id: string) => ["org", id, "members"];
export const orgRolesQueryKey = (id: string) => ["org", id, "roles"];
export const orgTeamsQueryKey = (id: string) => ["org", id, "teams"];

// Stable empty roster, so `data = NO_MEMBERS` defaults don't change identity
// on every render while the members are still loading.
export const NO_MEMBERS: TypesOrganizationMembership[] = [];

const memberSortName = (member: { user?: TypesUser }) =>
  (member.user?.full_name || member.user?.email || '').toLowerCase();

export const sortMembersByName = <T extends { user?: TypesUser }>(members: T[]): T[] =>
  [...members].sort((a, b) => memberSortName(a).localeCompare(memberSortName(b)));

// Members of one org, sorted by name, with presence (`online`). Loaded only
// by surfaces that show or pick people; nothing at app start depends on it.
export function useOrganizationMembers(
  id: string,
  options?: { enabled?: boolean; refetchInterval?: number | false },
) {
  const api = useApi();
  return useQuery({
    queryKey: orgMembersQueryKey(id),
    queryFn: async () => {
      const result = await api.getApiClient().v1OrganizationsMembersDetail(id);
      return sortMembersByName((result.data ?? []) as TypesOrganizationMembership[]);
    },
    enabled: !!id && (options?.enabled ?? true),
    refetchInterval: options?.refetchInterval,
  });
}

export function useOrganizationRoles(id: string, options?: { enabled?: boolean }) {
  const api = useApi();
  return useQuery({
    queryKey: orgRolesQueryKey(id),
    queryFn: async () => {
      const result = await api.getApiClient().v1OrganizationsRolesDetail(id);
      return (result.data ?? []) as TypesRole[];
    },
    enabled: !!id && (options?.enabled ?? true),
  });
}

// Teams of one org, each with its sorted members. A team whose member read
// fails still renders, with no members, rather than hiding every team.
export function useOrganizationTeams(id: string, options?: { enabled?: boolean }) {
  const api = useApi();
  return useQuery({
    queryKey: orgTeamsQueryKey(id),
    queryFn: async (): Promise<TypesTeam[]> => {
      const client = api.getApiClient();
      const teams = (await client.v1OrganizationsTeamsDetail(id)).data ?? [];
      return Promise.all(teams.map(async (team) => {
        if (!team.id) return { ...team, memberships: [] };
        try {
          const members = (await client.v1OrganizationsTeamsMembersDetail(id, team.id)).data ?? [];
          return { ...team, memberships: sortMembersByName(members) };
        } catch (error) {
          console.error(`Error loading members for team ${team.id}:`, error);
          return { ...team, memberships: [] };
        }
      }));
    },
    enabled: !!id && (options?.enabled ?? true),
  });
}

export function getOrgByIdQueryKey(id: string) {
  return [
    "org",
    id
  ];
}

export function useGetOrgById(id: string, enabled?: boolean) {
  const api = useApi()
  const apiClient = api.getApiClient()
  return useQuery({
    queryKey: getOrgByIdQueryKey(id),
    queryFn: async () => {
      const response = await apiClient.v1OrganizationsDetail(id)
      return response.data
    },
    enabled: enabled,
  })
}

export function useGetOrgByName(name: string, enabled?: boolean) {
  const api = useApi()
  const apiClient = api.getApiClient()  

  return useQuery({
    queryKey: orgQueryNameKey(name),
    queryFn: async () => {
      const response = await apiClient.v1OrganizationsDetail(name)
      return response.data
    },    
    enabled: enabled,
  })
}

export function useCreateOrg() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (org: TypesOrganization) => {
      const response = await apiClient.v1OrganizationsCreate(org)
      return response.data
    },
    onSuccess: (data) => {
      queryClient.invalidateQueries({ queryKey: organizationsQueryKeyRoot })
      if (data.id) {
        queryClient.invalidateQueries({ queryKey: getOrgByIdQueryKey(data.id) })
      }
      if (data.name) {
        queryClient.invalidateQueries({ queryKey: orgQueryNameKey(data.name) })
      }
    },
  })
}

export function useDeleteOrg() {
  const api = useApi()
  const apiClient = api.getApiClient()
  const queryClient = useQueryClient()

  return useMutation({
    mutationFn: async (id: string) => {
      const response = await apiClient.v1OrganizationsDelete(id)
      return response.data
    },
    onSuccess: (_, id) => {
      queryClient.invalidateQueries({ queryKey: organizationsQueryKeyRoot })
      queryClient.removeQueries({ queryKey: getOrgByIdQueryKey(id) })
    },
  })
}

export function useGetOrgUsage(
  id: string,
  options?: {
    from?: string
    to?: string
    userId?: string
    projectId?: string
    taskId?: string
    appId?: string
    sessionId?: string
    provider?: string
    model?: string
    userSearch?: string
    userLimit?: number
    userOffset?: number
    projectLimit?: number
    projectOffset?: number
    taskLimit?: number
    taskOffset?: number
    sessionLimit?: number
    sessionOffset?: number
    enabled?: boolean
  },
) {
  const api = useApi()
  const apiClient = api.getApiClient()  

  return useQuery({
    queryKey: orgUsageQueryKey(
      id,
      options?.from,
      options?.to,
      {
        userId: options?.userId,
        projectId: options?.projectId,
        taskId: options?.taskId,
        appId: options?.appId,
        sessionId: options?.sessionId,
        provider: options?.provider,
        model: options?.model,
      },
      options?.userSearch,
      options?.userLimit,
      options?.userOffset,
      options?.projectLimit,
      options?.projectOffset,
      options?.taskLimit,
      options?.taskOffset,
      options?.sessionLimit,
      options?.sessionOffset,
    ),
    queryFn: async () => {
      const response = await apiClient.v1UsageOrgSummaryList({
        org_id: id,
        from: options?.from,
        to: options?.to,
        user_id: options?.userId,
        project_id: options?.projectId,
        task_id: options?.taskId,
        app_id: options?.appId,
        session_id: options?.sessionId,
        provider: options?.provider,
        model: options?.model,
        user_search: options?.userSearch,
        user_limit: options?.userLimit,
        user_offset: options?.userOffset,
        project_limit: options?.projectLimit,
        project_offset: options?.projectOffset,
        task_limit: options?.taskLimit,
        task_offset: options?.taskOffset,
        session_limit: options?.sessionLimit,
        session_offset: options?.sessionOffset,
      })
      return response.data
    },
    placeholderData: (previousData) => previousData,
    enabled: options?.enabled ?? true,
  })
}
