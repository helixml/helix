import { useState, type FC } from 'react'
import IconButton from '@mui/material/IconButton'
import ListItemIcon from '@mui/material/ListItemIcon'
import ListItemText from '@mui/material/ListItemText'
import Menu from '@mui/material/Menu'
import MenuItem from '@mui/material/MenuItem'
import Tooltip from '@mui/material/Tooltip'
import { FolderGit2, GitBranch, GitPullRequest, Kanban } from 'lucide-react'

import useSnackbar from '../../hooks/useSnackbar'
import { copyTextToClipboard } from '../../utils/clipboard'
import type { TypesGitRepository, TypesRepoPR } from '../../api/api'
import { workspaceIconButtonSx } from './WorkspaceLayoutMenu'

interface TaskChatMetadataProps {
  projectName?: string
  onOpenProject: () => void
  primaryRepository?: TypesGitRepository
  branchName?: string
  pullRequests?: TypesRepoPR[]
}

const secondaryTextProps = {
  noWrap: true,
  sx: { maxWidth: 320 },
} as const

/**
 * Project, repository and branch context for a task, behind one button in the
 * composer's utility row. The information and links are the same as the old
 * footer strip; they just stop costing a permanent row under the composer.
 */
const TaskChatMetadata: FC<TaskChatMetadataProps> = ({
  projectName,
  onOpenProject,
  primaryRepository,
  branchName,
  pullRequests = [],
}) => {
  const snackbar = useSnackbar()
  const [anchorEl, setAnchorEl] = useState<HTMLElement | null>(null)
  const close = () => setAnchorEl(null)

  const openPullRequests = pullRequests.filter(
    (pullRequest) => pullRequest.pr_state?.toLowerCase() === 'open' && pullRequest.pr_number,
  )
  const openPullRequest = openPullRequests.find(
    (pullRequest) => pullRequest.repository_id === primaryRepository?.id,
  ) ?? openPullRequests[0]
  const pullRequestLabel = openPullRequest ? `#${openPullRequest.pr_number}` : ''
  const project = projectName || 'Project'
  const summary = [project, primaryRepository?.name, branchName].filter(Boolean).join(' · ')

  return (
    <>
      <Tooltip title={summary}>
        <IconButton
          size="small"
          aria-label={`Task context: ${summary}`}
          aria-haspopup="menu"
          aria-expanded={Boolean(anchorEl)}
          onClick={(event) => setAnchorEl(event.currentTarget)}
          sx={workspaceIconButtonSx}
        >
          <FolderGit2 size={18} />
        </IconButton>
      </Tooltip>
      <Menu
        anchorEl={anchorEl}
        open={Boolean(anchorEl)}
        onClose={close}
        anchorOrigin={{ vertical: 'top', horizontal: 'left' }}
        transformOrigin={{ vertical: 'bottom', horizontal: 'left' }}
        MenuListProps={{ 'aria-label': 'Task context' }}
      >
        <MenuItem
          aria-label={`Open ${project} specs`}
          onClick={() => {
            close()
            onOpenProject()
          }}
        >
          <ListItemIcon><Kanban size={18} /></ListItemIcon>
          <ListItemText primary={project} secondary="Project" secondaryTypographyProps={secondaryTextProps} />
        </MenuItem>

        {primaryRepository?.name && (primaryRepository.external_url ? (
          <MenuItem
            component="a"
            href={primaryRepository.external_url}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={`Primary repository · ${primaryRepository.external_url}`}
            onClick={close}
          >
            <ListItemIcon><FolderGit2 size={18} /></ListItemIcon>
            <ListItemText
              primary={primaryRepository.name}
              secondary={primaryRepository.external_url}
              secondaryTypographyProps={secondaryTextProps}
            />
          </MenuItem>
        ) : (
          <MenuItem disableRipple aria-label="Primary repository" sx={{ cursor: 'default' }}>
            <ListItemIcon><FolderGit2 size={18} /></ListItemIcon>
            <ListItemText primary={primaryRepository.name} secondary="Primary repository" />
          </MenuItem>
        ))}

        {branchName && (
          <MenuItem
            aria-label={`Copy working branch ${branchName}`}
            onClick={() => {
              close()
              // The shared helper falls back to execCommand outside secure
              // contexts, and reports a real failure instead of staying silent.
              copyTextToClipboard(branchName).then(
                () => snackbar.success('Branch name copied'),
                () => snackbar.error('Could not copy the branch name'),
              )
            }}
          >
            <ListItemIcon><GitBranch size={18} /></ListItemIcon>
            <ListItemText
              primary={branchName}
              secondary="Working branch · click to copy"
              primaryTypographyProps={{ noWrap: true, sx: { maxWidth: 320 } }}
            />
          </MenuItem>
        )}

        {openPullRequest && (openPullRequest.pr_url ? (
          <MenuItem
            component="a"
            href={openPullRequest.pr_url}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={`Open pull request ${pullRequestLabel}${openPullRequest.repository_name ? ` · ${openPullRequest.repository_name}` : ''}`}
            onClick={close}
          >
            <ListItemIcon sx={{ color: 'success.main' }}><GitPullRequest size={18} /></ListItemIcon>
            <ListItemText primary={pullRequestLabel} secondary="Open pull request" />
          </MenuItem>
        ) : (
          <MenuItem disableRipple sx={{ cursor: 'default' }}>
            <ListItemIcon sx={{ color: 'success.main' }}><GitPullRequest size={18} /></ListItemIcon>
            <ListItemText primary={pullRequestLabel} secondary="Open pull request" />
          </MenuItem>
        ))}
      </Menu>
    </>
  )
}

export default TaskChatMetadata
