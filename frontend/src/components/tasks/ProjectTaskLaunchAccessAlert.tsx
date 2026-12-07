import { FC } from "react";
import Alert from "@mui/material/Alert";
import Button from "@mui/material/Button";
import Typography from "@mui/material/Typography";
import { SxProps, Theme } from "@mui/material/styles";

import { useAccount } from "../../contexts/account";
import { extractErrorMessage } from "../../hooks/useErrorCallback";
import { useCreateProjectAccessGrant } from "../../services/projectAccessGrantService";

interface ProjectTaskLaunchAccessAlertProps {
  projectId: string;
  canLaunchTasks?: boolean;
  sx?: SxProps<Theme>;
}

const ProjectTaskLaunchAccessAlert: FC<ProjectTaskLaunchAccessAlertProps> = ({
  projectId,
  canLaunchTasks,
  sx,
}) => {
  const account = useAccount();

  if (!account.user?.admin || canLaunchTasks !== false) return null;

  return (
    <ProjectTaskLaunchAccessAction
      key={projectId}
      projectId={projectId}
      userId={account.user.id}
      sx={sx}
    />
  );
};

interface ProjectTaskLaunchAccessActionProps {
  projectId: string;
  userId: string;
  sx?: SxProps<Theme>;
}

const ProjectTaskLaunchAccessAction: FC<ProjectTaskLaunchAccessActionProps> = ({
  projectId,
  userId,
  sx,
}) => {
  const createAccessGrant = useCreateProjectAccessGrant(projectId);

  const handleAddMyself = () => {
    createAccessGrant.reset();
    createAccessGrant.mutate({
      user_reference: userId,
      roles: ["write"],
    });
  };

  return (
    <Alert
      severity="warning"
      sx={sx}
      action={
        <Button
          color="inherit"
          size="small"
          variant="outlined"
          disabled={createAccessGrant.isPending || createAccessGrant.isSuccess}
          onClick={handleAddMyself}
        >
          {createAccessGrant.isPending
            ? "Adding..."
            : createAccessGrant.isSuccess
              ? "Access added"
              : "Add myself with Write access"}
        </Button>
      }
    >
      Add yourself to this project with Write access to launch this task.
      {createAccessGrant.isError && (
        <Typography component="div" variant="body2" color="error">
          Failed to add Write access:{" "}
          {extractErrorMessage(createAccessGrant.error)}
        </Typography>
      )}
    </Alert>
  );
};

export default ProjectTaskLaunchAccessAlert;
