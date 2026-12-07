import React, { FC, useCallback, useEffect, useState } from "react";
import { useRoute } from "react-router5";
import Box from "@mui/material/Box";
import IconButton from "@mui/material/IconButton";
import Tooltip from "@mui/material/Tooltip";
import CircularProgress from "@mui/material/CircularProgress";
import Stack from "@mui/material/Stack";
import TiledIcon from "@mui/icons-material/ViewModule";
import AddIcon from "@mui/icons-material/Add";
import NewSpecTaskForm from "../components/tasks/NewSpecTaskForm";
import { TypesSpecTask } from "../api/api";

import Page from "../components/system/Page";
import SpecTaskDetailContent from "../components/tasks/SpecTaskDetailContent";
import { chatRouteAfterLeavingItem } from "../components/session/ProjectChatSidebar.logic";
import { useSpecTask } from "../services/specTaskService";
import { useGetProject } from "../services";
import useAccount from "../hooks/useAccount";
import { cacheTaskName } from "../lib/navHistory";
import NotFound from "./NotFound";
import ProjectTaskLaunchAccessAlert from "../components/tasks/ProjectTaskLaunchAccessAlert";

/**
 * SpecTaskDetailPage - Standalone page for viewing spec task details
 *
 * This page wraps SpecTaskDetailContent (the same component used in TabsView)
 * providing proper browser navigation (back button, bookmarkable URLs).
 *
 * Route: /projects/:id/tasks/:taskId
 */
const SpecTaskDetailPage: FC = () => {
  const { route } = useRoute();
  const account = useAccount();

  const projectId = route.params.id as string;
  const taskId = route.params.taskId as string;
  const isChatView = route.name === "org_chat-task";

  const [createDialogOpen, setCreateDialogOpen] = useState(false);

  const { data: task, isLoading: taskLoading } = useSpecTask(taskId, {
    enabled: !!taskId,
  });

  useEffect(() => {
    if (taskId && task?.name && task.project_id === projectId) {
      cacheTaskName(taskId, task.name);
    }
  }, [projectId, taskId, task?.name, task?.project_id]);

  const { data: project, isLoading: projectLoading } = useGetProject(
    projectId,
    !!projectId,
  );

  const handleBack = () => {
    account.orgNavigate("project-specs", { id: projectId });
  };

  // Archiving from the chat view keeps you in chat rather than dropping you
  // onto the project board.
  const handleTaskArchived = () => {
    const target = chatRouteAfterLeavingItem(projectId);
    account.orgNavigate(target.name, target.params);
  };

  const handleOpenInWorkspace = () => {
    account.orgNavigate("project-specs", {
      id: projectId,
      tab: "workspace",
      openTask: taskId,
    });
  };

  const handleTaskCreated = useCallback((_task: TypesSpecTask) => {
    setCreateDialogOpen(false);
  }, []);

  // Escape closes the task panel. Opening it is deliberately an explicit
  // action: a global bare-Enter shortcut conflicts with editors and custom
  // elements whose editable target may be hidden behind shadow DOM.
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape" && createDialogOpen) {
        e.preventDefault();
        setCreateDialogOpen(false);
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [createDialogOpen]);

  if (task && task.project_id !== projectId) {
    return <NotFound />;
  }

  if (taskLoading || projectLoading) {
    return (
      <Page>
        <Box
          sx={{
            display: "flex",
            justifyContent: "center",
            alignItems: "center",
            minHeight: "50vh",
          }}
        >
          <CircularProgress />
        </Box>
      </Page>
    );
  }

  return (
    <Page
      breadcrumbs={[
        {
          title: "Projects",
          routeName: "projects",
        },
        {
          title: project?.name || "Project",
          routeName: "project-specs",
          params: { id: projectId },
        },
        {
          title: task?.name || "Task",
          tooltip: task?.original_prompt || task?.description || task?.name,
        },
      ]}
      orgBreadcrumbs={true}
      showDrawerButton={true}
      topbarContent={!isChatView && (
        <Stack
          direction="row"
          spacing={2}
          sx={{
            justifyContent: "flex-end",
            width: "100%",
            alignItems: "center",
          }}
        >
          <Tooltip title="Create New Task">
            <IconButton
              aria-label="Create New Task"
              onClick={() => setCreateDialogOpen((prev) => !prev)}
              size="small"
            >
              <AddIcon />
            </IconButton>
          </Tooltip>
          <Tooltip title="Open in Split Screen">
            <IconButton aria-label="Open in Split Screen" onClick={handleOpenInWorkspace} size="small">
              <TiledIcon />
            </IconButton>
          </Tooltip>
        </Stack>
      )}
    >
      <ProjectTaskLaunchAccessAlert
        projectId={projectId}
        canLaunchTasks={project?.can_launch_tasks}
        sx={{ mx: 3, mt: 2, flexShrink: 0 }}
      />
      <Box sx={{ display: "flex", flex: 1, overflow: "hidden", height: "calc(100vh - 120px)" }}>
        <Box
          sx={{
            flex: 1,
            overflow: "auto",
          }}
        >
          <SpecTaskDetailContent
            taskId={taskId}
            onClose={handleBack}
            onTaskArchived={isChatView ? handleTaskArchived : undefined}
            allowContentCollapse={isChatView}
            padContent
          />
        </Box>

        {/* Slide-in new spec task panel */}
        <Box
          sx={{
            width: createDialogOpen
              ? { xs: "100%", sm: "450px", md: "500px" }
              : 0,
            flexShrink: 0,
            overflow: "hidden",
            transition: "width 0.3s ease-in-out",
            borderLeft: createDialogOpen ? 1 : 0,
            borderColor: "divider",
            display: "flex",
            flexDirection: "column",
            backgroundColor: "background.paper",
            position: { xs: "fixed", md: "relative" },
            top: { xs: 0, md: "auto" },
            left: { xs: 0, md: "auto" },
            right: { xs: 0, md: "auto" },
            bottom: { xs: 0, md: "auto" },
            zIndex: { xs: 1200, md: "auto" },
          }}
        >
          {createDialogOpen && projectId && (
            <NewSpecTaskForm
              projectId={projectId}
              onTaskCreated={handleTaskCreated}
              onClose={() => setCreateDialogOpen(false)}
              showHeader={true}
              embedded={false}
            />
          )}
        </Box>
      </Box>
    </Page>
  );
};

export default SpecTaskDetailPage;
