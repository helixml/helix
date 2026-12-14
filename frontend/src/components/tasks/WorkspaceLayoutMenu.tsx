import React, { useState } from "react";
import IconButton from "@mui/material/IconButton";
import ListItemIcon from "@mui/material/ListItemIcon";
import ListItemText from "@mui/material/ListItemText";
import Menu from "@mui/material/Menu";
import MenuItem from "@mui/material/MenuItem";
import Tooltip from "@mui/material/Tooltip";
import { AppWindow, Check, Columns2, LucideIcon, MessageSquare } from "lucide-react";

export type WorkspaceLayout = "chat" | "split" | "task";

export const WORKSPACE_LAYOUT_OPTIONS: ReadonlyArray<{
  value: WorkspaceLayout;
  label: string;
  icon: LucideIcon;
}> = [
  { value: "chat", label: "Chat only", icon: MessageSquare },
  { value: "split", label: "Side-by-side", icon: Columns2 },
  { value: "task", label: "Workspace only", icon: AppWindow },
];

/** 18px glyph in a 30×30 button — the shared toolbar icon-button geometry. */
export const workspaceIconButtonSx = {
  width: 30,
  height: 30,
  minWidth: 30,
  minHeight: 30,
  p: 0.5,
  flexShrink: 0,
  color: "text.secondary",
  "& svg": { width: 18, height: 18 },
  "&:hover": {
    color: "text.primary",
    backgroundColor: "action.hover",
  },
  '&[aria-pressed="true"], &[aria-expanded="true"]': {
    backgroundColor: "action.selected",
  },
} as const;

interface WorkspaceLayoutMenuProps {
  value: WorkspaceLayout;
  onChange: (layout: WorkspaceLayout) => void;
}

/**
 * The one layout control for task and bot workspaces: Chat only, Side-by-side,
 * or Workspace only. Shows the current mode's glyph; the menu names all three.
 */
const WorkspaceLayoutMenu: React.FC<WorkspaceLayoutMenuProps> = ({ value, onChange }) => {
  const [anchorEl, setAnchorEl] = useState<HTMLElement | null>(null);
  const current = WORKSPACE_LAYOUT_OPTIONS.find((option) => option.value === value)
    ?? WORKSPACE_LAYOUT_OPTIONS[1];
  const CurrentIcon = current.icon;
  const open = Boolean(anchorEl);

  return (
    <>
      <Tooltip title={`Layout: ${current.label}`}>
        <IconButton
          size="small"
          aria-label={`Layout: ${current.label}`}
          aria-haspopup="menu"
          aria-expanded={open}
          onClick={(event) => setAnchorEl(event.currentTarget)}
          sx={workspaceIconButtonSx}
        >
          <CurrentIcon size={18} />
        </IconButton>
      </Tooltip>
      <Menu
        anchorEl={anchorEl}
        open={open}
        onClose={() => setAnchorEl(null)}
        anchorOrigin={{ vertical: "bottom", horizontal: "right" }}
        transformOrigin={{ vertical: "top", horizontal: "right" }}
        MenuListProps={{ "aria-label": "Workspace layout" }}
      >
        {WORKSPACE_LAYOUT_OPTIONS.map(({ value: option, label, icon: Icon }) => (
          <MenuItem
            key={option}
            selected={option === value}
            aria-checked={option === value}
            role="menuitemradio"
            onClick={() => {
              setAnchorEl(null);
              if (option !== value) onChange(option);
            }}
          >
            <ListItemIcon>
              <Icon size={18} />
            </ListItemIcon>
            <ListItemText>{label}</ListItemText>
            {option === value && <Check size={18} style={{ marginLeft: 16 }} />}
          </MenuItem>
        ))}
      </Menu>
    </>
  );
};

export default WorkspaceLayoutMenu;
