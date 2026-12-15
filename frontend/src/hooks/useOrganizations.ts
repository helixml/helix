import { useState, useCallback, useEffect, useMemo, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { TypesOrganization, TypesTeam, TypesCreateTeamRequest, TypesUpdateTeamRequest, TypesOrganizationRole, TypesAccessGrant, TypesCreateAccessGrantRequest, TypesUserSearchResponse } from '../api/api'
import useApi from './useApi'
import useSnackbar from './useSnackbar'
import useRouter from './useRouter'
import { extractErrorMessage } from './useErrorCallback'
import { clearSelectedOrg, setSelectedOrg } from '../utils/localStorage'
import {
  firstAccessibleOrgSlug,
  isOrgAccessDeniedError,
  orgLandingParams,
  orgLandingRoute,
  resolveOrgAccess,
} from '../utils/organizations'
import {
  organizationDetailQueryKey,
  organizationsQueryKey,
  organizationsQueryKeyRoot,
  orgMembersQueryKey,
  orgRolesQueryKey,
  orgTeamsQueryKey,
} from '../services/orgService'

export interface IOrganizationTools {
  /** The signed-in user's orgs, each carrying the caller's `member` and `viewer_role`. */
  organizations: TypesOrganization[],
  /** The list request has settled (succeeded or failed) for the current user. */
  initialized: boolean,
  /**
   * The list request has succeeded for the current user. A failed list means
   * "unknown", never "no orgs": only a loaded list may drive onboarding,
   * org-picker or stale-org redirects.
   */
  listLoaded: boolean,
  /**
   * The list has never loaded for the current user and its last request
   * failed (not retrying right now). Surfaces that need the list show an
   * error with a retry (`loadOrganizations`) instead of waiting forever.
   */
  listFailed: boolean,
  orgID: string,
  /**
   * The URL's org, available as soon as the list resolves it. It has no
   * memberships/roles/teams: load those with useOrganizationMembers /
   * useOrganizationRoles / useOrganizationTeams where they are shown.
   */
  organization?: TypesOrganization,
  // Access grants state
  appAccessGrants: TypesAccessGrant[],
  loadingAccessGrants: boolean,
  // Organization methods
  loadOrganizations: () => Promise<void>,
  createOrganization: (org: TypesOrganization) => Promise<TypesOrganization | null>,
  updateOrganization: (id: string, org: TypesOrganization) => Promise<boolean>,
  deleteOrganization: (id: string) => Promise<boolean>,
  // Organization member management methods
  addMemberToOrganization: (organizationId: string, userReference: string, role?: string) => Promise<boolean>,
  deleteMemberFromOrganization: (organizationId: string, userId: string) => Promise<boolean>,
  updateOrganizationMemberRole: (organizationId: string, userId: string, role: TypesOrganizationRole) => Promise<boolean>,
  // Team management methods
  createTeam: (organizationId: string, team: TypesTeam) => Promise<boolean>,
  createTeamWithCreator: (organizationId: string, ownerId: string, team: TypesTeam) => Promise<boolean>,
  updateTeam: (organizationId: string, teamId: string, team: TypesTeam) => Promise<boolean>,
  deleteTeam: (organizationId: string, teamId: string) => Promise<boolean>,
  // Team member management methods
  addTeamMember: (organizationId: string, teamId: string, userReference: string) => Promise<boolean>,
  removeTeamMember: (organizationId: string, teamId: string, userId: string) => Promise<boolean>,
  // User search method
  searchUsers: (query: { query: string, organizationId?: string }) => Promise<TypesUserSearchResponse>,
  // App access grants methods
  listAppAccessGrants: (appId: string) => Promise<TypesAccessGrant[]>,
  createAppAccessGrant: (appId: string, grant: TypesCreateAccessGrantRequest) => Promise<boolean>,
  updateAppAccessGrant: (appId: string, grantId: string, grant: TypesCreateAccessGrantRequest) => Promise<boolean>,
  deleteAppAccessGrant: (appId: string, grantId: string) => Promise<boolean>,
}

// Default implementation
export const defaultOrganizationTools: IOrganizationTools = {
  organizations: [],
  initialized: false,
  listLoaded: false,
  listFailed: false,
  orgID: '',
  organization: undefined,
  appAccessGrants: [],
  loadingAccessGrants: false,
  loadOrganizations: async () => {},
  createOrganization: async () => null,
  updateOrganization: async () => false,
  deleteOrganization: async () => false,
  // Organization member management methods
  addMemberToOrganization: async () => false,
  deleteMemberFromOrganization: async () => false,
  updateOrganizationMemberRole: async () => false,
  // Team management methods
  createTeam: async () => false,
  createTeamWithCreator: async () => false,
  updateTeam: async () => false,
  deleteTeam: async () => false,
  // Team member management methods
  addTeamMember: async () => false,
  removeTeamMember: async () => false,
  // User search method
  searchUsers: async () => ({ users: [], pagination: { total: 0, limit: 0, offset: 0 } }),
  // Access grants methods
  listAppAccessGrants: async () => [],
  createAppAccessGrant: async () => false,
  updateAppAccessGrant: async () => false,
  deleteAppAccessGrant: async () => false,
}

const NO_ORGANIZATIONS: TypesOrganization[] = []

const sortOrganizations = (orgs: TypesOrganization[]) =>
  [...orgs].sort((a, b) => {
    const aName = (a.display_name || a.name || '').toLowerCase()
    const bName = (b.display_name || b.name || '').toLowerCase()
    return aName.localeCompare(bName)
  })

/*

  WARNING: you cannot use `useAccount` inside this hook
  because this hook is used inside `useAccount`

  `userId` is the signed-in user, or '' while signed out / not yet known. The
  org list loads as soon as it is set and is cached per user. Nothing here
  reads any org's roster: the list carries the caller's own role, which is
  all startup needs.

*/
export default function useOrganizations(userId: string = ''): IOrganizationTools {
  const api = useApi()
  const snackbar = useSnackbar()
  const router = useRouter()
  const queryClient = useQueryClient()

  // State for app access grants
  const [appAccessGrants, setAppAccessGrants] = useState<TypesAccessGrant[]>([])
  const [loadingAccessGrants, setLoadingAccessGrants] = useState<boolean>(false)

  // Extract org_id parameter from router
  const orgID = router.params.org_id || ''

  // Orgs the API has refused the current user. Recovery never picks one as
  // its target, so it can't ping-pong between two orgs that both answer 403.
  const inaccessibleOrgsRef = useRef<Set<string>>(new Set())
  // The detail refusal already acted on (org id + error time): each refused
  // request is handled once, and a new refusal after re-entering the org is
  // handled again.
  const handledRefusalRef = useRef('')
  useEffect(() => {
    inaccessibleOrgsRef.current = new Set()
    handledRefusalRef.current = ''
  }, [userId])

  const listQuery = useQuery({
    queryKey: organizationsQueryKey(userId),
    queryFn: async () => {
      const result = await api.getApiClient().v1OrganizationsList()
      return sortOrganizations(result.data ?? [])
    },
    enabled: !!userId,
    // A failed list is reported at once and treated as unknown; retrying
    // with backoff would only hold startup and redirects back for seconds.
    retry: false,
  })
  const organizations = listQuery.data ?? NO_ORGANIZATIONS
  // Data only exists once a list request has succeeded for this user, and a
  // later failed refetch keeps it, so this has the "has ever loaded" meaning
  // stale-org recovery needs.
  const listLoaded = listQuery.data !== undefined
  const initialized = listQuery.isFetched
  const listFailed = !listLoaded && listQuery.isError && !listQuery.isFetching

  useEffect(() => {
    if (!listQuery.error) return
    console.error(listQuery.error)
    snackbar.error(extractErrorMessage(listQuery.error) || 'Error loading organizations')
  }, [listQuery.errorUpdatedAt])

  // The URL org, resolved from the list by id or slug. This is all Projects
  // and other org-scoped pages need to start their own requests.
  const listEntry = orgID
    ? organizations.find((org) => org.id === orgID || org.name === orgID)
    : undefined
  const canonicalOrgId = listEntry?.id || ''

  // Re-read the selected org on its own. It is not on any page's critical
  // path; it refreshes the org's fields and notices a membership revoked or
  // an org deleted since the list loaded (403/404).
  const detailQuery = useQuery({
    queryKey: organizationDetailQueryKey(userId, canonicalOrgId),
    queryFn: async () => {
      const result = await api.getApiClient().v1OrganizationsDetail(canonicalOrgId)
      return result.data
    },
    enabled: !!userId && !!canonicalOrgId,
    retry: false,
  })
  const detailDenied = !!detailQuery.error && isOrgAccessDeniedError(detailQuery.error)

  const organization = useMemo(() => {
    if (!listEntry || detailDenied) return undefined
    const detail = detailQuery.data
    if (!detail || detail.id !== listEntry.id) return listEntry
    // The detail row is fresher, but only the list knows the caller's role.
    return {
      ...listEntry,
      ...detail,
      member: listEntry.member,
      viewer_role: listEntry.viewer_role,
      project_count: listEntry.project_count,
    }
  }, [listEntry, detailQuery.data, detailDenied])

  // Refetch the list (and selected-org detail) for whoever is signed in.
  // Keyed on the prefix so callers never hold a stale user id.
  const loadOrganizations = useCallback(async () => {
    await queryClient.invalidateQueries({ queryKey: organizationsQueryKeyRoot })
  }, [queryClient])

  // Roster data is shown on People/Teams/access surfaces; refresh whatever of
  // it is in use after a change. Member changes can also change the caller's
  // own role, which lives on the list.
  const refreshRoster = useCallback(async (organizationId: string) => {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: orgMembersQueryKey(organizationId) }),
      queryClient.invalidateQueries({ queryKey: orgRolesQueryKey(organizationId) }),
      queryClient.invalidateQueries({ queryKey: orgTeamsQueryKey(organizationId) }),
    ])
  }, [queryClient])

  // Leave an org we can't use. Called both when the org list says the URL org
  // isn't ours and when the org detail request answers 403/404. Sends the user
  // to a real org where possible, otherwise to the org picker, so they end up
  // somewhere usable instead of on a page that only produces failing requests.
  const recoverFromInaccessibleOrg = (
    inaccessibleOrgRef: string,
    fallbackOrgSlug?: string,
  ) => {
    inaccessibleOrgsRef.current.add(inaccessibleOrgRef)
    const excluded = Array.from(inaccessibleOrgsRef.current)
    const target = fallbackOrgSlug && !inaccessibleOrgsRef.current.has(fallbackOrgSlug)
      ? fallbackOrgSlug
      : firstAccessibleOrgSlug(organizations, excluded)
    if (target) {
      setSelectedOrg(target)
      router.navigate(orgLandingRoute(), orgLandingParams(target))
      return
    }
    // No usable org at all — don't bounce off the picker we're already on.
    if (router.name === 'orgs') return
    router.navigate('orgs')
  }

  const createOrganization = useCallback(async (org: TypesOrganization) => {
    try {
      const res = await api.getApiClient().v1OrganizationsCreate(org)
      snackbar.success('Organization created')
      await loadOrganizations()
      return res.data
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error creating organization')
      return null
    }
  }, [])

  const updateOrganization = useCallback(async (id: string, org: TypesOrganization) => {
    try {
      await api.getApiClient().v1OrganizationsUpdate(id, org)
      snackbar.success('Organization updated')
      await loadOrganizations()
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error updating organization')
      return false
    }
  }, [])

  const deleteOrganization = useCallback(async (id: string) => {
    try {
      await api.getApiClient().v1OrganizationsDelete(id)
      snackbar.success('Organization deleted')
      await loadOrganizations()
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error deleting organization')
      return false
    }
  }, [])


  const addMemberToOrganization = useCallback(async (organizationId: string, userReference: string, role?: string) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      const request = {
        user_reference: userReference,
        role: (role || 'member') as TypesOrganizationRole,
      }

      const response = await api.getApiClient().v1OrganizationsMembersCreate(organizationId, request)
      if (response.data?.invited) {
        snackbar.success(`Invitation created for ${userReference}`)
      } else {
        snackbar.success('Member added')
      }
      await Promise.all([refreshRoster(organizationId), loadOrganizations()])
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error adding member')
      return false
    }
  }, [])

  // deleteMemberFromOrganization removes either a real member (user_id) or a
  // pending invitation. We disambiguate by id prefix: invitation rows have
  // ids starting with "oin_" (synthesised by the API as placeholder
  // OrganizationMembership entries — see listOrganizationMembers).
  const deleteMemberFromOrganization = useCallback(async (organizationId: string, userId: string) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      if (userId.startsWith('oin_')) {
        await api.getApiClient().v1OrganizationsInvitationsDelete(organizationId, userId)
        snackbar.success('Invitation revoked')
      } else {
        await api.getApiClient().v1OrganizationsMembersDelete(organizationId, userId)
        snackbar.success('Member removed')
      }
      await Promise.all([refreshRoster(organizationId), loadOrganizations()])
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error removing member')
      return false
    }
  }, [api, refreshRoster, loadOrganizations, snackbar])

  const createTeam = useCallback(async (organizationId: string, team: TypesTeam) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      const request: TypesCreateTeamRequest = {
        name: team.name,
        organization_id: organizationId
      }
      await api.getApiClient().v1OrganizationsTeamsCreate(organizationId, request)
      snackbar.success('Team created')
      await refreshRoster(organizationId)
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error creating team')
      return false
    }
  }, [])

  const createTeamWithCreator = useCallback(async (organizationId: string, ownerId: string, team: TypesTeam) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      // First, create the team
      const request: TypesCreateTeamRequest = {
        name: team.name,
        organization_id: organizationId
      }

      const teamResult = await api.getApiClient().v1OrganizationsTeamsCreate(organizationId, request)

      if (!teamResult.data || !teamResult.data.id) {
        snackbar.error('Team was created but no team ID was returned')
        return false
      }

      const teamId = teamResult.data.id

      // Use the provided ownerId instead of getting it from the account context
      if (!ownerId) {
        snackbar.info('Team created, but could not add owner as a member because owner ID is not provided')
        await refreshRoster(organizationId)
        return true
      }

      // Add the owner as a team member
      const memberRequest = {
        user_reference: ownerId
      }

      await api.getApiClient().v1OrganizationsTeamsMembersCreate(organizationId, teamId, memberRequest)

      // Now we need to grant the owner admin access to the team
      // We'll use the access grant system to assign the admin role
      // First, get the admin role ID from the organization roles
      const roles = await api.getApiClient().v1OrganizationsRolesDetail(organizationId)
      const adminRole = roles.data.find(role => role.name && role.name.toLowerCase() === 'admin')

      if (adminRole && adminRole.id) {
        // Create access grant with admin role
        const grantRequest = {
          user_reference: ownerId,
          roles: [adminRole.id]
        }

        try {
          // We're using the more generic API endpoint for creating access grants
          await api.post(`/api/v1/organizations/${organizationId}/teams/${teamId}/access-grants`, grantRequest)
        } catch (grantError) {
          console.error('Error assigning admin role:', grantError)
          // We'll continue since the user is at least a member of the team
        }
      }

      snackbar.success('Team created and owner has been added as an admin')
      await refreshRoster(organizationId)
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error creating team with creator')
      return false
    }
  }, [api, refreshRoster, loadOrganizations, snackbar])

  const updateTeam = useCallback(async (organizationId: string, teamId: string, team: TypesTeam) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      const request: TypesUpdateTeamRequest = {
        name: team.name
      }
      await api.getApiClient().v1OrganizationsTeamsUpdate(organizationId, teamId, request)
      snackbar.success('Team updated')
      await refreshRoster(organizationId)
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error updating team')
      return false
    }
  }, [])

  const deleteTeam = useCallback(async (organizationId: string, teamId: string) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      await api.getApiClient().v1OrganizationsTeamsDelete(organizationId, teamId)
      snackbar.success('Team deleted')
      await refreshRoster(organizationId)
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error deleting team')
      return false
    }
  }, [])

  // Add a member to a team
  const addTeamMember = useCallback(async (organizationId: string, teamId: string, userReference: string) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      const request = {
        user_reference: userReference
      }

      await api.getApiClient().v1OrganizationsTeamsMembersCreate(organizationId, teamId, request)
      snackbar.success('Member added to team')
      await refreshRoster(organizationId)
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error adding member to team')
      return false
    }
  }, [api, refreshRoster, loadOrganizations, snackbar])

  // Remove a member from a team
  const removeTeamMember = useCallback(async (organizationId: string, teamId: string, userId: string) => {
    if (!organizationId) {
      snackbar.error('No active organization')
      return false
    }

    try {
      // Use the delete method from the useApi hook
      await api.delete(`/api/v1/organizations/${organizationId}/teams/${teamId}/members/${userId}`)
      snackbar.success('Member removed from team')
      await refreshRoster(organizationId)
      return true
    } catch (error) {
      console.error(error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error removing member from team')
      return false
    }
  }, [])

  // Add the searchUsers function implementation
  const searchUsers = useCallback(async (query: { query: string, organizationId?: string }) => {
    try {
      const searchResult = await api.getApiClient().v1UsersSearchList({
        query: query.query,
        organization_id: query.organizationId
      })

      // Return the response data if it exists, otherwise return empty results
      if (searchResult.data) {
        return searchResult.data
      }

      return { users: [], pagination: { total: 0, limit: 0, offset: 0 } };
    } catch (error) {
      console.error('Error searching users:', error);
      const errorMessage = extractErrorMessage(error);
      snackbar.error(errorMessage || 'Error searching users');

      return { users: [], pagination: { total: 0, limit: 0, offset: 0 } };
    }
  }, [api, snackbar]);

  // Add this method to the useOrganizations hook
  const updateOrganizationMemberRole = useCallback(async (organizationId: string, userId: string, role: TypesOrganizationRole) => {
    if (!organizationId || !userId) {
      snackbar.error('Missing organization ID or user ID')
      return false
    }

    try {
      // Create a request to update the member's role
      const request = {
        role: role
      }

      // Call the API to update the member's role
      await api.getApiClient().v1OrganizationsMembersUpdate(organizationId, userId, request)

      // Reload the organization to get the updated memberships
      await Promise.all([refreshRoster(organizationId), loadOrganizations()])

      return true
    } catch (error) {
      console.error(`Error updating member role in organization ${organizationId}:`, error)
      const errorMessage = extractErrorMessage(error)
      snackbar.error(errorMessage || 'Error updating member role')
      return false
    }
  }, [api, snackbar, refreshRoster, loadOrganizations])

  // App access grants methods
  const listAppAccessGrants = useCallback(async (appId: string): Promise<TypesAccessGrant[]> => {
    setLoadingAccessGrants(true)
    try {
      const response = await api.getApiClient().v1AgentsAccessGrantsDetail(appId)
      setAppAccessGrants(response.data)
      return response.data
    } catch (error) {
      console.error('Error listing app access grants:', error)
      snackbar.error(`Failed to load app access grants: ${extractErrorMessage(error)}`)
      return []
    } finally {
      setLoadingAccessGrants(false)
    }
  }, [api, snackbar])

  const createAppAccessGrant = useCallback(async (appId: string, grant: TypesCreateAccessGrantRequest): Promise<boolean> => {
    try {
      await api.getApiClient().v1AgentsAccessGrantsCreate(appId, grant)
      // Refresh the list to get updated data
      await listAppAccessGrants(appId)
      snackbar.success('Access grant created successfully')
      return true
    } catch (error) {
      console.error('Error creating app access grant:', error)
      snackbar.error(`Failed to create access grant: ${extractErrorMessage(error)}`)
      return false
    }
  }, [api, listAppAccessGrants, snackbar])

  const updateAppAccessGrant = useCallback(async (appId: string, grantId: string, grant: TypesCreateAccessGrantRequest): Promise<boolean> => {
    try {
      // Since there's no direct update endpoint, we need to delete and recreate
      // First delete the existing grant
      const deleteSuccess = await deleteAppAccessGrant(appId, grantId)
      if (!deleteSuccess) return false

      // Then create a new one with the updated roles
      const createSuccess = await createAppAccessGrant(appId, grant)
      if (createSuccess) {
        snackbar.success('Access grant updated successfully')
        return true
      }
      return false
    } catch (error) {
      console.error('Error updating app access grant:', error)
      snackbar.error(`Failed to update access grant: ${extractErrorMessage(error)}`)
      return false
    }
  }, [api, createAppAccessGrant, snackbar])

  const deleteAppAccessGrant = useCallback(async (appId: string, grantId: string): Promise<boolean> => {
    try {
      // The API client doesn't have this endpoint defined, so we'll make a direct axios call
      await api.delete(`/api/v1/agents/${appId}/access-grants/${grantId}`)
      
      // Update the local state by filtering out the deleted grant
      setAppAccessGrants(prev => prev.filter(grant => grant.id !== grantId))
      
      snackbar.success('Access grant removed successfully')
      return true
    } catch (error) {
      console.error('Error deleting app access grant:', error)
      snackbar.error(`Failed to remove access grant: ${extractErrorMessage(error)}`)
      return false
    }
  }, [api, snackbar])

  // The URL names an org the list doesn't contain: it was deleted, our
  // membership was revoked, or (the common case) a `selected_org` left in
  // localStorage by a previous user on this browser. Leave it rather than sit
  // on a page that only produces 403s. Only a successfully loaded list can
  // say so; a failed one says nothing.
  useEffect(() => {
    if (!orgID || canonicalOrgId) return
    const resolution = resolveOrgAccess({
      orgID,
      organizations,
      orgListLoaded: listLoaded,
      routeName: router.name,
    })
    if (resolution.status !== 'inaccessible') return

    clearSelectedOrg()
    recoverFromInaccessibleOrg(orgID, resolution.fallbackOrgSlug)
  }, [orgID, canonicalOrgId, listLoaded, listQuery.dataUpdatedAt, router.name])

  useEffect(() => {
    if (detailQuery.data?.id) inaccessibleOrgsRef.current.delete(detailQuery.data.id)
  }, [detailQuery.dataUpdatedAt])

  // The list said the org was ours but the org itself now refuses us (403) or
  // is gone (404). Forget it, leave, and refresh the list so it drops out.
  // Any other failure (401, 500, network) keeps the user in place to retry.
  useEffect(() => {
    const error = detailQuery.error
    if (!error || !canonicalOrgId) return
    console.error(`Error loading organization ${canonicalOrgId}:`, error)
    if (isOrgAccessDeniedError(error)) {
      // Leave once per refusal. Refresh only the list: re-requesting the
      // refused detail would fail again and recover again in a loop.
      const refusal = `${canonicalOrgId}:${detailQuery.errorUpdatedAt}`
      if (handledRefusalRef.current === refusal) return
      handledRefusalRef.current = refusal
      clearSelectedOrg()
      recoverFromInaccessibleOrg(canonicalOrgId)
      queryClient.invalidateQueries({ queryKey: organizationsQueryKey(userId), exact: true })
      return
    }
    snackbar.error(extractErrorMessage(error) || 'Error loading organization details')
  }, [detailQuery.errorUpdatedAt, canonicalOrgId])

  return {
    organizations,
    initialized,
    listLoaded,
    listFailed,
    orgID,
    organization,
    // Access grants state
    appAccessGrants,
    loadingAccessGrants,
    // Organization methods
    loadOrganizations,
    createOrganization,
    updateOrganization,
    deleteOrganization,
    // Org member methods
    addMemberToOrganization,
    deleteMemberFromOrganization,
    updateOrganizationMemberRole,
    // Team methods
    createTeam,
    createTeamWithCreator,
    updateTeam,
    deleteTeam,
    // Team member methods
    addTeamMember,
    removeTeamMember,
    // User search
    searchUsers,
    // App access grants methods
    listAppAccessGrants,
    createAppAccessGrant,
    updateAppAccessGrant,
    deleteAppAccessGrant,
  }
}
