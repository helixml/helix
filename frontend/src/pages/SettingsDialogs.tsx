import React, { FC, lazy, useState } from "react";
import Box from "@mui/material/Box";
import DialogContent from "@mui/material/DialogContent";
import IconButton from "@mui/material/IconButton";
import Typography from "@mui/material/Typography";
import CloseIcon from "@mui/icons-material/Close";

import DarkDialog from "../components/dialog/DarkDialog";
import FullScreenDialog from "../components/dialog/FullScreenDialog";
import {
  SettingsDialogName,
  useSettingsDialog,
} from "../contexts/settingsDialog";

const AccountDialog = lazy(() => import("../components/account/AccountDialog"));
const AdminPanelLayout = lazy(() => import("../components/admin/AdminPanelLayout"));
const OAuthConnections = lazy(() => import("../components/account/OAuthConnections"));
const ProjectSettingsSidebar = lazy(
  () => import("../components/project/ProjectSettingsSidebar"),
);
const Dashboard = lazy(() => import("./Dashboard"));
const ProjectSettings = lazy(() => import("./ProjectSettings"));

const SettingsDialogs: FC = () => {
  const { activeDialog, dialogOptions, closeDialog } = useSettingsDialog();
  const [adminTab, setAdminTab] = useState("llm_calls");
  const [adminProviderId, setAdminProviderId] = useState<string | undefined>();
  const [projectSettingsTab, setProjectSettingsTab] = useState("general");
  const [loadedDialogs, setLoadedDialogs] = useState<SettingsDialogName[]>(
    activeDialog ? [activeDialog] : [],
  );

  React.useEffect(() => {
    if (activeDialog) {
      setLoadedDialogs((current) =>
        current.includes(activeDialog) ? current : [...current, activeDialog],
      );
    }
  }, [activeDialog]);

  React.useEffect(() => {
    if (activeDialog === "admin" && dialogOptions.tab) {
      setAdminTab(dialogOptions.tab);
      setAdminProviderId(
        dialogOptions.tab === "providers" ? dialogOptions.providerId : undefined,
      );
    }
  }, [activeDialog, dialogOptions.providerId, dialogOptions.tab]);

  React.useEffect(() => {
    if (activeDialog === "project-settings" && dialogOptions.tab) {
      setProjectSettingsTab(dialogOptions.tab);
    }
  }, [activeDialog, dialogOptions.tab]);

  React.useEffect(() => {
    if (!activeDialog) {
      setAdminTab("llm_calls");
      setAdminProviderId(undefined);
      setProjectSettingsTab("general");
    }
  }, [activeDialog]);

  const handleAdminTabChange = React.useCallback((tab: string) => {
    setAdminTab(tab);
    if (tab !== "providers") {
      setAdminProviderId(undefined);
    }
    const url = new URL(window.location.href);
    url.searchParams.set("dialog_tab", tab);
    if (tab !== "providers") {
      url.searchParams.delete("dialog_provider_id");
      url.searchParams.delete("dialog_provider_from");
      url.searchParams.delete("dialog_provider_to");
    }
    window.history.replaceState({}, "", url.toString());
  }, []);

  const handleAdminProviderChange = React.useCallback((providerId?: string) => {
    setAdminProviderId(providerId);
    const url = new URL(window.location.href);
    if (providerId) {
      url.searchParams.set("dialog_provider_id", providerId);
    } else {
      url.searchParams.delete("dialog_provider_id");
      url.searchParams.delete("dialog_provider_from");
      url.searchParams.delete("dialog_provider_to");
    }
    window.history.replaceState({}, "", url.toString());
  }, []);

  const handleAccountTabChange = React.useCallback((tab: string) => {
    const url = new URL(window.location.href);
    url.searchParams.set("dialog_tab", tab);
    window.history.replaceState({}, "", url.toString());
  }, []);

  const handleProjectSettingsTabChange = React.useCallback((tab: string) => {
    setProjectSettingsTab(tab);
    const url = new URL(window.location.href);
    url.searchParams.set("dialog_tab", tab);
    window.history.replaceState({}, "", url.toString());
  }, []);

  return (
    <>
      {loadedDialogs.includes("admin") && (
        <FullScreenDialog
          open={activeDialog === "admin"}
          onClose={closeDialog}
          title="Admin Panel"
        >
          <AdminPanelLayout activeTab={adminTab} onTabChange={handleAdminTabChange}>
            <Dashboard
              tab={adminTab}
              initialSessionFilter={dialogOptions.sessionFilter}
              providerId={adminProviderId}
              onProviderChange={handleAdminProviderChange}
            />
          </AdminPanelLayout>
        </FullScreenDialog>
      )}
      {loadedDialogs.includes("connected-services") && (
        <FullScreenDialog
          open={activeDialog === "connected-services"}
          onClose={closeDialog}
          title="Connected Services"
        >
          <Box sx={{ p: 3 }}>
            <OAuthConnections />
          </Box>
        </FullScreenDialog>
      )}
      {loadedDialogs.includes("account") && (
        <AccountDialog
          open={activeDialog === "account"}
          onClose={closeDialog}
          initialTab={dialogOptions.tab}
          onTabChange={handleAccountTabChange}
        />
      )}
      {loadedDialogs.includes("project-settings") && (
        <DarkDialog
          open={activeDialog === "project-settings"}
          onClose={closeDialog}
          maxWidth="xl"
          fullWidth
          PaperProps={{
            sx: {
              height: "90vh",
              maxHeight: "90vh",
            },
          }}
        >
          <Box
            sx={{
              display: "flex",
              alignItems: "center",
              justifyContent: "space-between",
              px: 3,
              py: 1.5,
              flexShrink: 0,
            }}
          >
            <Typography variant="h6" sx={{ fontWeight: 600 }}>
              Project Settings
            </Typography>
            <IconButton
              aria-label="Close project settings"
              onClick={closeDialog}
              sx={{
                color: "#A0AEC0",
                "&:hover": {
                  color: "#F1F1F1",
                  backgroundColor: "rgba(255, 255, 255, 0.08)",
                },
              }}
            >
              <CloseIcon />
            </IconButton>
          </Box>
          <DialogContent sx={{ p: 0, display: "flex", overflow: "hidden" }}>
            <Box sx={{ display: "flex", height: "100%", width: "100%" }}>
              <Box
                sx={{
                  width: 240,
                  flexShrink: 0,
                  borderRight: "1px solid rgba(255, 255, 255, 0.1)",
                  overflowY: "auto",
                  pr: 1,
                }}
              >
                <ProjectSettingsSidebar
                  activeTab={projectSettingsTab as any}
                  onTabChange={handleProjectSettingsTabChange as any}
                />
              </Box>
              <Box sx={{ flex: 1, overflow: "auto" }}>
                {dialogOptions.projectId && (
                  <ProjectSettings
                    projectId={dialogOptions.projectId}
                    tab={projectSettingsTab}
                  />
                )}
              </Box>
            </Box>
          </DialogContent>
        </DarkDialog>
      )}
    </>
  );
};

export default SettingsDialogs;
