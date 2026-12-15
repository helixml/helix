import React, { FC, lazy, Suspense, useState } from "react";
import Container from "@mui/material/Container";
import Box from "@mui/material/Box";
import Menu from "@mui/material/Menu";
import MenuItem from "@mui/material/MenuItem";
import CircularProgress from "@mui/material/CircularProgress";
import SettingsIcon from "@mui/icons-material/Settings";
import { useQueryClient } from "@tanstack/react-query";

import Page from "../components/system/Page";
import LazyOverlayFallback from "../components/system/LazyOverlayFallback";
import ProjectsListView from "../components/project/ProjectsListView";
import useAccount from "../hooks/useAccount";
import useRouter from "../hooks/useRouter";
import useSnackbar from "../hooks/useSnackbar";
import { useSettingsDialog } from "../contexts/settingsDialog";
import useApi from "../hooks/useApi";
import useSubscriptionGate from "../hooks/useSubscriptionGate";
import Paywall from "../components/subscription/Paywall";
import HelixOrgTopNav from "../components/helix-org/HelixOrgTopNav";
import { TypesCodeAgentExecutionConfig, TypesGitRepositoryType } from "../api/api";
import {
  useListProjects,
  useListSampleProjects,
  useInstantiateSampleProject,
  TypesProject,
  usePinnedProjectIds,
  usePinProject,
  useUnpinProject,
} from "../services";
import { useGitRepositories } from "../services/gitRepositoryService";
import { matchesAllTokens } from "../utils/searchUtils";
import { useHelixOrgSettings } from "../services/helixOrgService";
import { parseOrgDefaultRuntime } from "./newChatLogic";
import type {
  TypesExternalRepositoryType,
  TypesGitRepository,
  TypesAzureDevOps,
  TypesRepositoryInfo,
} from "../api/api";
import PageLoader from "../components/widgets/PageLoader";
import LoadErrorAlert from "../components/orgs/LoadErrorAlert";

const AgentSelectionModal = lazy(
  () => import("../components/project/AgentSelectionModal"),
);
const BrowseProvidersDialog = lazy(
  () => import("../components/project/BrowseProvidersDialog"),
);
const CreateProjectDialog = lazy(
  () => import("../components/project/CreateProjectDialog"),
);
const CreateRepositoryDialog = lazy(
  () => import("../components/project/CreateRepositoryDialog"),
);
const GuidelinesView = lazy(() => import("../components/project/GuidelinesView"));
const LinkExternalRepositoryDialog = lazy(
  () => import("../components/project/LinkExternalRepositoryDialog"),
);
const RepositoriesListView = lazy(
  () => import("../components/project/RepositoriesListView"),
);
const SampleProjectWizard = lazy(
  () => import("../components/project/SampleProjectWizard"),
);

export function parseCreateProjectConfig(value?: string): TypesCodeAgentExecutionConfig | undefined {
  if (!value) return undefined;
  try {
    const config = JSON.parse(value) as TypesCodeAgentExecutionConfig;
    return config.runtime && config.credential_type && config.model ? config : undefined;
  } catch {
    return undefined;
  }
}

const Projects: FC = () => {
  const account = useAccount();
  const router = useRouter();
  const snackbar = useSnackbar();
  const queryClient = useQueryClient();
  const api = useApi();
  const { paywallActive, navigateToBilling } = useSubscriptionGate();
  const { openDialog } = useSettingsDialog();
  const { data: orgSettings } = useHelixOrgSettings();
  const orgDefaultValue = orgSettings?.specs?.find((spec) => spec.key === "agent.default")?.value;
  const orgDefaultConfig = React.useMemo(
    () => parseOrgDefaultRuntime(orgDefaultValue),
    [orgDefaultValue],
  );

  const isLoggedIn = !!account.user;

  // Single helper to check login and show dialog if needed
  const requireLogin = React.useCallback((): boolean => {
    if (!account.user) {
      account.setShowLoginWindow(true);
      return false;
    }
    return true;
  }, [account]);

  // Show login dialog on mount if not logged in (only after account is initialized)
  React.useEffect(() => {
    if (account.initialized && !isLoggedIn) {
      account.setShowLoginWindow(true);
    }
  }, [account.initialized, isLoggedIn]);

  // On an org route, the org id comes from the signed-in user's own org list
  // and nothing else: projects start as soon as that list resolves the URL
  // org, without waiting for the org's detail or any member roster. Until
  // then nothing is requested — in particular no personal-workspace fallback.
  const isOrgRoute = !!account.organizationTools.orgID;
  const currentOrgId = account.organizationTools.organization?.id || "";
  const isOrgResolved = !isOrgRoute || !!currentOrgId;
  const shouldLoadProjects = isLoggedIn && isOrgResolved;
  const {
    data: projects = [],
    isLoading,
    error,
  } = useListProjects(currentOrgId, {
    enabled: shouldLoadProjects,
  });
  const isProjectsLoading = isLoading || (isLoggedIn && !isOrgResolved);
  const { data: sampleProjects = [] } = useListSampleProjects({
    enabled: isLoggedIn,
  });
  const instantiateSampleMutation = useInstantiateSampleProject();

  // Pinned projects
  const {
    data: pinnedProjectIds = [],
    isLoading: pinnedProjectsLoading,
  } = usePinnedProjectIds(isLoggedIn);
  const pinProjectMutation = usePinProject();
  const unpinProjectMutation = useUnpinProject();

  const handlePinProject = React.useCallback((projectId: string) => {
    pinProjectMutation.mutate(projectId);
  }, [pinProjectMutation]);

  const handleUnpinProject = React.useCallback((projectId: string) => {
    unpinProjectMutation.mutate(projectId);
  }, [unpinProjectMutation]);

  // Get tab from URL query parameter
  const { tab } = router.params;
  const currentView = tab === "repositories" || tab === "guidelines" ? tab : "projects";
  const [anchorEl, setAnchorEl] = useState<null | HTMLElement>(null);
  const [selectedProject, setSelectedProject] = useState<TypesProject | null>(
    null,
  );
  const [createDialogOpen, setCreateDialogOpen] = useState(false);
  const [createDialogVisited, setCreateDialogVisited] = useState(false);
  const [initialCreateConfig, setInitialCreateConfig] = useState<
    TypesCodeAgentExecutionConfig | undefined
  >();
  const [createRepositoryDialogOpen, setCreateRepositoryDialogOpen] =
    useState(false);
  const [createRepositoryDialogVisited, setCreateRepositoryDialogVisited] =
    useState(false);
  const [linkRepositoryDialogOpen, setLinkRepositoryDialogOpen] =
    useState(false);
  const [linkRepositoryDialogVisited, setLinkRepositoryDialogVisited] =
    useState(false);

  React.useEffect(() => {
    if (!router.params.create_project_config) return;
    const config = parseCreateProjectConfig(router.params.create_project_config);
    router.removeParams(['create_project_config']);
    if (config) {
      setInitialCreateConfig(config);
      setCreateDialogOpen(true);
    }
  }, [router.params.create_project_config]);
  const [browseProvidersOpen, setBrowseProvidersOpen] = useState(false);
  const [browseProvidersVisited, setBrowseProvidersVisited] = useState(false);
  const [repositoryCreating, setRepositoryCreating] = useState(false);
  const [repositoryCreateError, setRepositoryCreateError] = useState("");
  const [linkingFromBrowser, setLinkingFromBrowser] = useState(false);

  const currentOrg = account.organizationTools.organization;
  // Repositories are read only by the Repositories tab and the create
  // project dialog (from its first open, so it keeps its data while closing).
  // In an org they are listed by the resolved org id; the personal owner
  // listing is only for routes that have no org at all.
  const needsRepositories =
    isLoggedIn && (currentView === "repositories" || createDialogVisited);
  const { data: repositories = [], isLoading: reposLoading } =
    useGitRepositories(
      isOrgRoute
        ? { organizationId: currentOrgId, enabled: needsRepositories && !!currentOrgId }
        : { ownerId: account.user?.id, enabled: needsRepositories },
    );

  // Agent selection modal state for sample project fork
  const [agentModalOpen, setAgentModalOpen] = useState(false);
  const [agentModalVisited, setAgentModalVisited] = useState(false);
  const [pendingSampleFork, setPendingSampleFork] = useState<{
    sampleId: string;
    sampleName: string;
    sampleProject?: any;
  } | null>(null);

  // GitHub auth wizard for sample projects that require it (e.g., helix-in-helix)
  const [sampleWizardOpen, setSampleWizardOpen] = useState(false);
  const [sampleWizardVisited, setSampleWizardVisited] = useState(false);
  const [sampleWizardProject, setSampleWizardProject] = useState<any>(null);
  const [selectedCodeAgentConfigForWizard, setSelectedCodeAgentConfigForWizard] = useState<
    TypesCodeAgentExecutionConfig | undefined
  >(undefined);

  React.useEffect(() => {
    if (createDialogOpen) setCreateDialogVisited(true);
  }, [createDialogOpen]);
  React.useEffect(() => {
    if (createRepositoryDialogOpen) setCreateRepositoryDialogVisited(true);
  }, [createRepositoryDialogOpen]);
  React.useEffect(() => {
    if (linkRepositoryDialogOpen) setLinkRepositoryDialogVisited(true);
  }, [linkRepositoryDialogOpen]);
  React.useEffect(() => {
    if (browseProvidersOpen) setBrowseProvidersVisited(true);
  }, [browseProvidersOpen]);
  React.useEffect(() => {
    if (agentModalOpen) setAgentModalVisited(true);
  }, [agentModalOpen]);
  React.useEffect(() => {
    if (sampleWizardOpen) setSampleWizardVisited(true);
  }, [sampleWizardOpen]);

  // Pagination for projects
  const [projectsPage, setProjectsPage] = useState(0);
  const projectsPerPage = 24;

  // Search and pagination for repositories
  const [reposSearchQuery, setReposSearchQuery] = useState("");
  const [reposPage, setReposPage] = useState(0);
  const reposPerPage = 10;

  // Paginate projects (exclude pinned projects from the main list)
  const pinnedSet = new Set(pinnedProjectIds);
  const filteredProjects = projects.filter(p => !p.id || !pinnedSet.has(p.id));
  const paginatedProjects = filteredProjects.slice(
    projectsPage * projectsPerPage,
    (projectsPage + 1) * projectsPerPage,
  );
  const projectsTotalPages = Math.ceil(
    filteredProjects.length / projectsPerPage,
  );

  const filteredRepositories = repositories.filter(
    (repo: TypesGitRepository) =>
      matchesAllTokens(reposSearchQuery, repo.name, repo.description),
  );
  const paginatedRepositories = filteredRepositories.slice(
    reposPage * reposPerPage,
    (reposPage + 1) * reposPerPage,
  );
  const reposTotalPages = Math.ceil(filteredRepositories.length / reposPerPage);

  const handleMenuOpen = (
    event: React.MouseEvent<HTMLElement>,
    project: TypesProject,
  ) => {
    setAnchorEl(event.currentTarget);
    setSelectedProject(project);
  };

  const handleMenuClose = () => {
    setAnchorEl(null);
    setSelectedProject(null);
  };

  // Helper to create a new repo for the project dialog
  const handleCreateRepoForProject = async (
    name: string,
    description: string,
  ): Promise<TypesGitRepository | null> => {
    if (!name.trim() || !account.user?.id) return null;

    try {
      const apiClient = api.getApiClient();
      const response = await apiClient.v1GitRepositoriesCreate({
        name,
        description,
        owner_id: account.user.id, // Always use user ID, not org ID
        organization_id: currentOrg?.id,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: "main",
      });

      // Invalidate repo queries (use base key to match all variants)
      await queryClient.invalidateQueries({ queryKey: ["git-repositories"] });

      return response.data;
    } catch (error) {
      console.error("Failed to create repository:", error);
      return null;
    }
  };

  // Helper to link an external repo for the project dialog
  const handleLinkRepoForProject = async (
    url: string,
    name: string,
    type: TypesExternalRepositoryType,
    username?: string,
    password?: string,
    azureDevOps?: TypesAzureDevOps,
    oauthConnectionId?: string,
    gitProviderConnectionId?: string,
  ): Promise<TypesGitRepository | null> => {
    if (!url.trim() || !account.user?.id) return null;

    try {
      const apiClient = api.getApiClient();
      const response = await apiClient.v1GitRepositoriesCreate({
        name,
        description: `External ${type} repository`,
        owner_id: account.user.id, // Always use user ID, not org ID
        organization_id: currentOrg?.id,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: "main",
        external_url: url,
        external_type: type,
        username,
        password,
        azure_devops: azureDevOps,
        oauth_connection_id: oauthConnectionId, // OAuth connection for push access
        git_provider_connection_id: gitProviderConnectionId,
      });

      // Invalidate repo queries (use base key to match all variants)
      await queryClient.invalidateQueries({ queryKey: ["git-repositories"] });

      return response.data;
    } catch (error: any) {
      console.error("Failed to link repository:", error);
      // Re-throw with the actual error message so the dialog can display it
      const message =
        error?.response?.data?.message ||
        error?.response?.data ||
        error?.message ||
        "Failed to link repository";
      throw new Error(
        typeof message === "string" ? message : JSON.stringify(message),
      );
    }
  };

  const handleViewProject = (project: TypesProject) => {
    account.orgNavigate("project-specs", { id: project.id });
  };

  const handleViewRepository = (repo: TypesGitRepository) => {
    account.orgNavigate("git-repo-detail", { repoId: repo.id });
  };

  const handleCreateRepository = async (
    name: string,
    description: string,
    koditIndexing: boolean,
  ) => {
    if (!account.user?.id) return;

    setRepositoryCreating(true);
    setRepositoryCreateError("");
    try {
      await api.getApiClient().v1GitRepositoriesCreate({
        name,
        description,
        owner_id: account.user.id,
        organization_id: currentOrg?.id,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: "main",
        kodit_indexing: koditIndexing,
      });
      await queryClient.invalidateQueries({ queryKey: ["git-repositories"] });
      setCreateRepositoryDialogOpen(false);
      snackbar.success("Repository created successfully");
    } catch (error) {
      const message =
        error instanceof Error ? error.message : "Failed to create repository";
      setRepositoryCreateError(message);
      throw error;
    } finally {
      setRepositoryCreating(false);
    }
  };

  const handleLinkExternalRepository = async (
    url: string,
    name: string,
    type: "github" | "gitlab" | "ado" | "other",
    koditIndexing: boolean,
    username?: string,
    password?: string,
    organizationUrl?: string,
    token?: string,
    gitlabBaseUrl?: string,
  ) => {
    if (!account.user?.id) return;

    const externalType =
      type === "other"
        ? ("bitbucket" as TypesExternalRepositoryType)
        : (type as TypesExternalRepositoryType);
    const repositoryName =
      name.trim() ||
      url.split("/").filter(Boolean).pop()?.replace(/\.git$/, "") ||
      "external-repository";

    setRepositoryCreating(true);
    try {
      await api.getApiClient().v1GitRepositoriesCreate({
        name: repositoryName,
        description: `External ${type} repository`,
        owner_id: account.user.id,
        organization_id: currentOrg?.id,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: "main",
        is_external: true,
        external_url: url,
        external_type: externalType,
        kodit_indexing: koditIndexing,
        username,
        password,
        github:
          type === "github" && token
            ? { personal_access_token: token }
            : undefined,
        gitlab:
          type === "gitlab" && token
            ? { personal_access_token: token, base_url: gitlabBaseUrl }
            : undefined,
        azure_devops:
          type === "ado"
            ? {
                organization_url: organizationUrl || "",
                personal_access_token: token || "",
              }
            : undefined,
        bitbucket:
          type === "other"
            ? { username: username || "", app_password: password || "" }
            : undefined,
      });
      await queryClient.invalidateQueries({ queryKey: ["git-repositories"] });
      setLinkRepositoryDialogOpen(false);
      snackbar.success("Repository linked successfully");
    } catch (error) {
      snackbar.error(
        error instanceof Error ? error.message : "Failed to link repository",
      );
      throw error;
    } finally {
      setRepositoryCreating(false);
    }
  };

  const handleBrowseSelectRepository = async (
    repo: TypesRepositoryInfo,
    providerType: string,
    oauthConnectionId?: string,
    patConnectionId?: string,
  ) => {
    if (!account.user?.id) return;

    setLinkingFromBrowser(true);
    try {
      let actualProviderType = providerType;
      let providerCredentials: {
        type?: string;
        pat?: string;
        username?: string;
        orgUrl?: string;
        gitlabBaseUrl?: string;
        githubBaseUrl?: string;
        bitbucketBaseUrl?: string;
      } | null = null;

      if (providerType.startsWith("{")) {
        providerCredentials = JSON.parse(providerType);
        actualProviderType = providerCredentials?.type || "github";
      }

      const externalTypes: Record<string, TypesExternalRepositoryType> = {
        github: "github" as TypesExternalRepositoryType,
        gitlab: "gitlab" as TypesExternalRepositoryType,
        "azure-devops": "ado" as TypesExternalRepositoryType,
        bitbucket: "bitbucket" as TypesExternalRepositoryType,
      };

      await api.getApiClient().v1GitRepositoriesCreate({
        name: repo.name || "repository",
        description: repo.description || `${actualProviderType} repository`,
        owner_id: account.user.id,
        organization_id: currentOrg?.id,
        repo_type: TypesGitRepositoryType.GitRepositoryTypeCode,
        default_branch: repo.default_branch || "main",
        is_external: true,
        external_url: repo.clone_url || repo.html_url || "",
        external_type:
          externalTypes[actualProviderType] ||
          ("github" as TypesExternalRepositoryType),
        kodit_indexing: true,
        github:
          actualProviderType === "github" && providerCredentials
            ? {
                personal_access_token: providerCredentials.pat,
                base_url: providerCredentials.githubBaseUrl,
              }
            : undefined,
        gitlab:
          actualProviderType === "gitlab" && providerCredentials
            ? {
                personal_access_token: providerCredentials.pat,
                base_url: providerCredentials.gitlabBaseUrl,
              }
            : undefined,
        azure_devops:
          actualProviderType === "azure-devops" && providerCredentials
            ? {
                organization_url: providerCredentials.orgUrl || "",
                personal_access_token: providerCredentials.pat || "",
              }
            : undefined,
        bitbucket:
          actualProviderType === "bitbucket" && providerCredentials
            ? {
                username: providerCredentials.username || "",
                app_password: providerCredentials.pat || "",
                base_url: providerCredentials.bitbucketBaseUrl,
              }
            : undefined,
        oauth_connection_id: oauthConnectionId,
        git_provider_connection_id: patConnectionId,
      });
      await queryClient.invalidateQueries({ queryKey: ["git-repositories"] });
      setBrowseProvidersOpen(false);
      snackbar.success("Repository linked successfully");
    } catch (error) {
      console.error("Failed to link repository from provider:", error);
      snackbar.error("Failed to link repository");
    } finally {
      setLinkingFromBrowser(false);
    }
  };

  const handleProjectSettings = () => {
    if (selectedProject) {
      openDialog('project-settings', { projectId: selectedProject.id });
    }
    handleMenuClose();
  };

  const handleNewProject = () => {
    if (!requireLogin()) return;
    setCreateDialogOpen(true);
  };

  // Step 1: collect the complete task execution defaults for the sample.
  const handleInstantiateSample = async (
    sampleId: string,
    sampleName: string,
  ) => {
    if (!requireLogin()) return;

    // Find the sample project
    const sampleProject = sampleProjects.find((p: any) => p.id === sampleId);

    // Store the sample project for later (GitHub auth happens after config selection).
    setPendingSampleFork({ sampleId, sampleName, sampleProject });
    setAgentModalOpen(true);
  };

  // Step 2: proceed with the selected config or show the GitHub wizard.
  const handleAgentSelected = async (codeAgentConfig: TypesCodeAgentExecutionConfig) => {
    if (!pendingSampleFork) return;

    const { sampleId, sampleName, sampleProject } = pendingSampleFork;
    setPendingSampleFork(null);

    // Check if this sample requires GitHub auth
    if (
      sampleProject?.requires_github_auth ||
      (sampleProject?.required_repositories?.length || 0) > 0
    ) {
      // Store the selected agent and open the GitHub wizard
      setSelectedCodeAgentConfigForWizard(codeAgentConfig);
      setSampleWizardProject(sampleProject);
      setSampleWizardOpen(true);
    } else {
      // Standard flow - create project directly
      try {
        snackbar.info(`Creating ${sampleName}...`);

        const result = await instantiateSampleMutation.mutateAsync({
          sampleId,
          request: {
            project_name: sampleName,
            organization_id: account.organizationTools.organization?.id,
            code_agent_config: codeAgentConfig,
          },
        });

        snackbar.success("Sample project created successfully!");

        if (result && result.project_id) {
          account.orgNavigate("project-specs", { id: result.project_id });
        }
      } catch (err) {
        snackbar.error("Failed to create sample project");
      }
    }
  };

  // The org list failed, so the URL org can't be resolved: say so instead of
  // waiting on a list request that isn't coming.
  if (isOrgRoute && !isOrgResolved && account.organizationTools.listFailed) {
    return (
      <Page breadcrumbTitle="Projects" orgBreadcrumbs={true}>
        <Container maxWidth="lg" sx={{ mt: 4 }}>
          <LoadErrorAlert
            message="Couldn't load your organizations."
            onRetry={() => account.organizationTools.loadOrganizations()}
          />
        </Container>
      </Page>
    );
  }

  if (isProjectsLoading) {
    return (
      <Page breadcrumbTitle="Projects" orgBreadcrumbs={true}>
        <Container maxWidth="lg">
          <PageLoader />
        </Container>
      </Page>
    );
  }

  // Get breadcrumb title based on current view
  const getBreadcrumbTitle = () => {
    switch (currentView) {
      case "repositories":
        return "Repositories";
      case "guidelines":
        return "Guidelines";
      default:
        return "Projects";
    }
  };

  return (
    <Page
      breadcrumbTitle={getBreadcrumbTitle()}
      breadcrumbs={[]}
      orgBreadcrumbs={true}
      globalSearch={true}
      notifications={true}
      organizationId={account.organizationTools.organization?.id}
      topbarContent={<HelixOrgTopNav />}
    >
      <Container maxWidth="lg" sx={{ mt: 4, mb: 4 }}>
        <Paywall active={paywallActive} onBillingClick={navigateToBilling}>
          {/* Projects View */}
          {currentView === "projects" && (
            <ProjectsListView
              projects={projects}
              error={isLoggedIn ? error : null}
              isLoading={isProjectsLoading || pinnedProjectsLoading}
              page={projectsPage}
              onPageChange={setProjectsPage}
              filteredProjects={filteredProjects}
              paginatedProjects={paginatedProjects}
              totalPages={projectsTotalPages}
              onViewProject={handleViewProject}
              onMenuOpen={handleMenuOpen}
              onNavigateToSettings={(id) =>
                openDialog('project-settings', { projectId: id })
              }
              onCreateEmpty={handleNewProject}
              onCreateFromSample={handleInstantiateSample}
              sampleProjects={sampleProjects}
              isCreating={instantiateSampleMutation.isPending}
              pinnedProjectIds={pinnedProjectIds}
              onPinProject={handlePinProject}
              onUnpinProject={handleUnpinProject}
            />
          )}

          {/* Repositories View */}
          {currentView === "repositories" && (
            <Suspense fallback={<CircularProgress size={24} />}>
              <RepositoriesListView
                repositories={repositories}
                loading={reposLoading}
                searchQuery={reposSearchQuery}
                onSearchChange={setReposSearchQuery}
                page={reposPage}
                onPageChange={setReposPage}
                filteredRepositories={filteredRepositories}
                paginatedRepositories={paginatedRepositories}
                totalPages={reposTotalPages}
                onViewRepository={handleViewRepository}
                onBrowseProviders={() => {
                  if (requireLogin()) setBrowseProvidersOpen(true);
                }}
                onLinkExternalRepo={() => {
                  if (requireLogin()) setLinkRepositoryDialogOpen(true);
                }}
                onCreateRepo={() => {
                  if (requireLogin()) setCreateRepositoryDialogOpen(true);
                }}
              />
            </Suspense>
          )}

          {/* Guidelines View */}
          {currentView === "guidelines" && (
            <Suspense fallback={<CircularProgress size={24} />}>
              <GuidelinesView
                organization={currentOrg}
                isPersonalWorkspace={!currentOrg}
              />
            </Suspense>
          )}

        </Paywall>
      </Container>

      {/* Project Menu */}
      <Menu
        anchorEl={anchorEl}
        open={Boolean(anchorEl)}
        onClose={handleMenuClose}
      >
        <MenuItem onClick={handleProjectSettings}>
          <SettingsIcon sx={{ mr: 1 }} fontSize="small" />
          Settings
        </MenuItem>
      </Menu>

      <Suspense fallback={<LazyOverlayFallback label="Loading project tools..." />}>
        {createDialogVisited && (
          <CreateProjectDialog
            open={createDialogOpen}
            onClose={() => {
              setCreateDialogOpen(false)
              setInitialCreateConfig(undefined)
            }}
            initialCodeAgentConfig={initialCreateConfig || orgDefaultConfig}
            repositories={repositories}
            reposLoading={reposLoading}
            onCreateRepo={handleCreateRepoForProject}
            onLinkRepo={handleLinkRepoForProject}
          />
        )}
        {createRepositoryDialogVisited && (
          <CreateRepositoryDialog
            open={createRepositoryDialogOpen}
            onClose={() => {
              setCreateRepositoryDialogOpen(false);
              setRepositoryCreateError("");
            }}
            onSubmit={handleCreateRepository}
            isCreating={repositoryCreating}
            error={repositoryCreateError}
          />
        )}
        {linkRepositoryDialogVisited && (
          <LinkExternalRepositoryDialog
            open={linkRepositoryDialogOpen}
            onClose={() => setLinkRepositoryDialogOpen(false)}
            onSubmit={handleLinkExternalRepository}
            isCreating={repositoryCreating}
          />
        )}
        {browseProvidersVisited && (
          <BrowseProvidersDialog
            open={browseProvidersOpen}
            onClose={() => setBrowseProvidersOpen(false)}
            onSelectRepository={handleBrowseSelectRepository}
            isLinking={linkingFromBrowser}
          />
        )}
        {agentModalVisited && (
          <AgentSelectionModal
            open={agentModalOpen}
            onClose={() => {
              setAgentModalOpen(false);
              setPendingSampleFork(null);
            }}
            onSelect={handleAgentSelected}
            title="Select Task Defaults"
            description="Choose the coding runtime, credentials, provider, and model for tasks in this project."
          />
        )}
        {sampleWizardVisited && (
          <SampleProjectWizard
            open={sampleWizardOpen}
            onClose={() => {
              setSampleWizardOpen(false);
              setSampleWizardProject(null);
            }}
            onComplete={(projectId) => {
              setSampleWizardOpen(false);
              setSampleWizardProject(null);
              snackbar.success("Project created successfully!");
              account.orgNavigate("project-specs", { id: projectId });
            }}
            sampleProject={sampleWizardProject}
            organizationId={account.organizationTools.organization?.id}
            codeAgentConfig={selectedCodeAgentConfigForWizard}
          />
        )}
      </Suspense>

    </Page>
  );
};

export default Projects;
