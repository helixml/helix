import React, { ReactNode, useState } from "react";
import Box from "@mui/material/Box";
import CircularProgress from "@mui/material/CircularProgress";
import Divider from "@mui/material/Divider";
import IconButton from "@mui/material/IconButton";
import ListItemIcon from "@mui/material/ListItemIcon";
import ListItemText from "@mui/material/ListItemText";
import Menu from "@mui/material/Menu";
import MenuItem from "@mui/material/MenuItem";
import ToggleButton from "@mui/material/ToggleButton";
import ToggleButtonGroup from "@mui/material/ToggleButtonGroup";
import Tooltip from "@mui/material/Tooltip";
import Typography from "@mui/material/Typography";
import {
  BarChart3,
  Bot,
  ChevronDown,
  CloudUpload,
  EllipsisVertical,
  Files,
  FileText,
  Globe2,
  Lock,
  LockOpen,
  LucideIcon,
  MessageSquare,
  MonitorPlay,
  PanelBottom,
  GitCompare,
  Play,
  RotateCw,
  SlidersHorizontal,
  Square,
  X,
} from "lucide-react";
import { useElementWidth } from "../../hooks/useElementWidth";
import useIsPhone from "../../hooks/useIsPhone";
import { TYPOGRAPHY } from "../../styles/typography";
import WorkspaceLayoutMenu, {
  WorkspaceLayout,
  workspaceIconButtonSx,
} from "./WorkspaceLayoutMenu";

export type { WorkspaceLayout } from "./WorkspaceLayoutMenu";

export type TaskView =
  | "chat"
  | "plan"
  | "agents"
  | "desktop"
  | "browser"
  | "changes"
  | "files"
  | "usage"
  | "details";

/**
 * How much room the toolbar has. Derived from the toolbar's own measured width
 * (not the viewport) because in split view the toolbar only occupies the right
 * panel — a wide window can still leave it very narrow.
 *
 * Density never shrinks text or icons: it only decides which secondary
 * controls stay inline and whether task actions keep their captions.
 */
export type ToolbarDensity = "comfortable" | "compact" | "tight";

const COMPACT_BELOW = 900;
const TIGHT_BELOW = 560;

export function toolbarDensityForWidth(width: number): ToolbarDensity {
  // Before the first measurement assume the roomiest layout.
  if (width === 0) return "comfortable";
  if (width < TIGHT_BELOW) return "tight";
  if (width < COMPACT_BELOW) return "compact";
  return "comfortable";
}

/** Labeled view tab: 18px glyph over an 11px caption in a 40px-high button. */
const TAB_WIDTH = 60;
const TAB_HEIGHT = 40;
const TAB_GAP = 2;
const TOOLBAR_PADDING_X = 16;
const CLUSTER_GAP = 8;

/** Shared 30×30 / 18px icon-button geometry for every workspace toolbar. */
export function toolbarIconButtonSx(_density?: ToolbarDensity) {
  return workspaceIconButtonSx;
}

interface ViewTab {
  value: TaskView;
  label: string;
  icon: LucideIcon;
  /** Only meaningful while the task has a session (desktop, diff, files, …). */
  sessionOnly: boolean;
  /** Primary views sit inline; secondary views live under More. */
  primary: boolean;
}

const VIEW_TABS: ViewTab[] = [
  { value: "chat", label: "Chat", icon: MessageSquare, sessionOnly: true, primary: true },
  { value: "plan", label: "Plan", icon: FileText, sessionOnly: true, primary: true },
  { value: "desktop", label: "Desktop", icon: MonitorPlay, sessionOnly: true, primary: true },
  { value: "browser", label: "Browser", icon: Globe2, sessionOnly: true, primary: true },
  { value: "changes", label: "Changes", icon: GitCompare, sessionOnly: true, primary: true },
  { value: "files", label: "Files", icon: Files, sessionOnly: true, primary: false },
  { value: "agents", label: "Agents", icon: Bot, sessionOnly: true, primary: false },
  { value: "usage", label: "Usage", icon: BarChart3, sessionOnly: true, primary: false },
  { value: "details", label: "Details", icon: SlidersHorizontal, sessionOnly: false, primary: false },
];

/**
 * Which primary tabs fit inline. Keeps the order, prefers the active tab and
 * then Chat, and folds the rest into More from the end. `room` of 0 means
 * "not measured yet": everything stays inline for that first frame.
 */
export function fitPrimaryTabs<T extends { value: TaskView }>(
  tabs: T[],
  currentView: TaskView,
  room: number,
): { inline: T[]; folded: T[] } {
  if (room <= 0) return { inline: tabs, folded: [] };
  const capacity = Math.max(1, Math.floor((room + TAB_GAP) / (TAB_WIDTH + TAB_GAP)));
  if (tabs.length <= capacity) return { inline: tabs, folded: [] };
  // Priority: the active view, then Chat, then the rest in order — never more
  // than fit, so the tab group cannot overflow into the trailing cluster.
  const priority = [
    ...tabs.filter((tab) => tab.value === currentView),
    ...tabs.filter((tab) => tab.value === "chat" && tab.value !== currentView),
    ...tabs.filter((tab) => tab.value !== "chat" && tab.value !== currentView),
  ];
  const keep = new Set<TaskView>(priority.slice(0, capacity).map((tab) => tab.value));
  return {
    inline: tabs.filter((tab) => keep.has(tab.value)),
    folded: tabs.filter((tab) => !keep.has(tab.value)),
  };
}

const tabLabelSx = {
  fontSize: TYPOGRAPHY.toolbar.labelFontSize,
  lineHeight: TYPOGRAPHY.toolbar.labelLineHeight,
  fontWeight: 400,
  textTransform: "none",
  whiteSpace: "nowrap",
} as const;

const tabButtonSx = {
  width: TAB_WIDTH,
  minWidth: TAB_WIDTH,
  height: TAB_HEIGHT,
  p: 0,
  border: "none",
  borderRadius: "4px !important",
  textTransform: "none",
  display: "flex",
  flexDirection: "column",
  alignItems: "center",
  justifyContent: "center",
  gap: 0.25,
  color: "text.secondary",
  "& svg": { width: 18, height: 18 },
  "&:hover": { color: "text.primary", backgroundColor: "action.hover" },
  "&.Mui-selected, &.Mui-selected:hover": {
    color: "text.primary",
    backgroundColor: "action.selected",
  },
} as const;

/** A secondary control: an icon button while there is room, a menu item otherwise. */
interface SecondaryControl {
  key: string;
  label: string;
  tooltip?: string;
  icon: ReactNode;
  onClick: () => void;
  disabled?: boolean;
  busy?: boolean;
  pressed?: boolean;
  /** Kept inline at every density — the primary desktop lifecycle action. */
  primary?: boolean;
}

export interface SpecTaskViewToolbarProps {
  currentView: TaskView;
  onViewChange: (view: TaskView | null) => void;
  /** Whether the task has a live session (gates the session-only tabs). */
  hasSession: boolean;
  /** Show the Chat tab (single-column layouts where chat has no panel). */
  showChatTab?: boolean;
  /** Show approved/in-progress planning documents in the task workspace. */
  showPlan?: boolean;
  /** Headless tasks have no stream and cannot be converted to a desktop. */
  showDesktop?: boolean;
  /** Planning has no runnable application preview yet. */
  showBrowser?: boolean;
  /** LLM spend/tokens/latency for the session (org agent workspaces only). */
  showUsage?: boolean;
  /** Status-specific action buttons (Open PR / …). */
  renderActions?: (density: ToolbarDensity) => ReactNode;

  onToggleTerminal?: () => void;
  terminalOpen?: boolean;

  showStart?: boolean;
  onStart?: () => void;
  startBusy?: boolean;

  showStop?: boolean;
  onStop?: () => void;
  stopBusy?: boolean;

  showRestart?: boolean;
  onRestart?: () => void;
  restartBusy?: boolean;

  showKeepAlive?: boolean;
  keepAlive?: boolean;
  onToggleKeepAlive?: () => void;
  keepAliveBusy?: boolean;

  showUpload?: boolean;
  onUpload?: () => void;
  uploadBusy?: boolean;

  workspaceLayout?: WorkspaceLayout;
  onWorkspaceLayoutChange?: (layout: WorkspaceLayout) => void;
  statusIndicator?: ReactNode;

  /** Extra items appended to the overflow menu (Share, Clone, …). */
  renderMenuItems?: (closeMenu: () => void) => ReactNode;

  /**
   * Render only the trailing cluster (status, actions, desktop controls,
   * overflow menu, layout) for a host header, without the view tabs. Used in
   * Chat only, where the workspace pane and its header are hidden.
   */
  headerOnly?: boolean;
  /** Trailing control: close the task view. */
  onClosePanel?: () => void;
  /** Label for the "details" view; org agents call it Settings. */
  detailsLabel?: string;
}

/**
 * The workspace header: view tabs on the left (Plan, Desktop, Browser,
 * Changes, then More for Files, Agents, Usage and Details), global task status,
 * task actions and the layout control on the right. It lives inside the
 * workspace pane only. When the toolbar narrows, tabs and secondary controls
 * fold into menus — text and icons never shrink.
 */
const SpecTaskViewToolbar: React.FC<SpecTaskViewToolbarProps> = ({
  currentView,
  onViewChange,
  hasSession,
  showChatTab = false,
  showPlan = false,
  showDesktop = true,
  showBrowser = true,
  showUsage = false,
  renderActions,
  onToggleTerminal,
  terminalOpen,
  showStart,
  onStart,
  startBusy,
  showStop,
  onStop,
  stopBusy,
  showRestart,
  onRestart,
  restartBusy,
  showKeepAlive,
  keepAlive,
  onToggleKeepAlive,
  keepAliveBusy,
  showUpload,
  onUpload,
  uploadBusy,
  workspaceLayout,
  onWorkspaceLayoutChange,
  statusIndicator,
  renderMenuItems,
  headerOnly = false,
  onClosePanel,
  detailsLabel,
}) => {
  const [menuAnchorEl, setMenuAnchorEl] = useState<null | HTMLElement>(null);
  const [moreAnchorEl, setMoreAnchorEl] = useState<null | HTMLElement>(null);
  const closeMenu = () => setMenuAnchorEl(null);
  const closeMore = () => setMoreAnchorEl(null);

  const isPhone = useIsPhone();
  const [toolbarRef, toolbarWidth] = useElementWidth<HTMLDivElement>();
  const [trailingRef, trailingWidth] = useElementWidth<HTMLDivElement>();
  // A host header gives no width to measure against: keep the primary desktop
  // control inline and fold the rest into the overflow menu.
  const density: ToolbarDensity = headerOnly ? "compact" : toolbarDensityForWidth(toolbarWidth);

  const availableTabs = VIEW_TABS
    .map((t) => (t.value === "details" && detailsLabel ? { ...t, label: detailsLabel } : t))
    .filter(
      (t) => (!t.sessionOnly || hasSession)
        && (t.value !== "chat" || showChatTab)
        && (t.value !== "plan" || showPlan)
        && (t.value !== "desktop" || showDesktop)
        && (t.value !== "browser" || showBrowser)
        && (t.value !== "usage" || showUsage),
    );
  const primaryTabs = availableTabs.filter((t) => t.primary);
  const secondaryTabs = availableTabs.filter((t) => !t.primary);

  const moreWidth = secondaryTabs.length > 0 ? TAB_WIDTH + TAB_GAP : 0;
  const room = toolbarWidth > 0
    ? toolbarWidth - TOOLBAR_PADDING_X - trailingWidth - CLUSTER_GAP - moreWidth
    : 0;
  const { inline: inlineTabs, folded: foldedPrimaryTabs } = fitPrimaryTabs(
    primaryTabs,
    currentView,
    room,
  );
  const moreTabs = [...foldedPrimaryTabs, ...secondaryTabs];
  const activeMoreTab = moreTabs.find((t) => t.value === currentView);

  const controls: SecondaryControl[] = [];
  if (onToggleTerminal) {
    controls.push({
      key: "terminal",
      label: "Terminal",
      tooltip: "Toggle terminal drawer (Ctrl/Cmd+J)",
      icon: <PanelBottom size={18} />,
      onClick: onToggleTerminal,
      pressed: terminalOpen,
    });
  }
  if (showStart && onStart) {
    controls.push({
      key: "start",
      label: "Start desktop",
      icon: <Play size={18} />,
      onClick: onStart,
      disabled: startBusy,
      busy: startBusy,
      primary: true,
    });
  }
  if (showStop && onStop) {
    controls.push({
      key: "stop",
      label: "Stop desktop",
      icon: <Square size={18} fill="currentColor" />,
      onClick: onStop,
      disabled: stopBusy,
      busy: stopBusy,
      primary: true,
    });
  }
  if (showRestart && onRestart) {
    controls.push({
      key: "restart",
      label: "Restart agent session",
      icon: <RotateCw size={18} />,
      onClick: onRestart,
      disabled: restartBusy,
      busy: restartBusy,
    });
  }
  if (showKeepAlive && onToggleKeepAlive) {
    controls.push({
      key: "keep-alive",
      label: keepAlive ? "Keep Alive ON" : "Keep Alive OFF",
      tooltip: keepAlive
        ? "Keep Alive ON — won't auto-sleep"
        : "Keep Alive OFF — will auto-sleep when idle",
      icon: keepAlive ? <Lock size={18} /> : <LockOpen size={18} />,
      onClick: onToggleKeepAlive,
      disabled: keepAliveBusy,
      pressed: keepAlive,
    });
  }
  if (showUpload && onUpload) {
    controls.push({
      key: "upload",
      label: "Upload files to sandbox",
      icon: <CloudUpload size={18} />,
      onClick: onUpload,
      disabled: uploadBusy,
      busy: uploadBusy,
    });
  }

  // Below the roomiest density only the primary lifecycle control stays inline;
  // everything else moves into the vertical-dot menu.
  const keepInline =
    density === "comfortable" ? controls : controls.filter((c) => c.primary);
  const overflow = controls.filter((c) => !keepInline.includes(c));

  const extraMenuItems = renderMenuItems?.(closeMenu);
  const hasMenu = overflow.length > 0 || !!extraMenuItems;
  const ActiveMoreIcon = activeMoreTab?.icon;

  return (
    <Box
      ref={toolbarRef}
      role="toolbar"
      aria-label={headerOnly ? "Task controls" : "Workspace"}
      sx={headerOnly ? {
        display: "flex",
        alignItems: "center",
        flexWrap: "nowrap",
        flexShrink: 0,
      } : {
        display: "flex",
        alignItems: "center",
        justifyContent: "space-between",
        flexWrap: "nowrap",
        minWidth: 0,
        px: 1,
        pt: 1,
        pb: 0.5,
        minHeight: 53,
        flexShrink: 0,
        boxSizing: "border-box",
        borderBottom: "1px solid",
        borderColor: "divider",
        backgroundColor: "background.paper",
        gap: 1,
      }}
    >
      {!headerOnly && (
      <Box sx={{ display: "flex", alignItems: "center", gap: 0.25, minWidth: 0, flexShrink: 1 }}>
        <ToggleButtonGroup
          value={currentView}
          exclusive
          onChange={(_, newView) => onViewChange(newView as TaskView | null)}
          size="small"
          aria-label="Workspace views"
          sx={{ flexShrink: 0, gap: 0.25, "& .MuiToggleButton-root": tabButtonSx }}
        >
          {inlineTabs.map(({ value, label, icon: Icon }) => (
            <ToggleButton key={value} value={value} aria-label={`${label} view`}>
              <Icon size={18} />
              <Typography component="span" sx={tabLabelSx}>{label}</Typography>
            </ToggleButton>
          ))}
        </ToggleButtonGroup>

        {moreTabs.length > 0 && (
          <Tooltip title={activeMoreTab ? `${activeMoreTab.label} (more views)` : "More views"}>
            <ToggleButton
              value="more"
              selected={!!activeMoreTab}
              aria-label={activeMoreTab ? `More views, ${activeMoreTab.label} selected` : "More views"}
              aria-haspopup="menu"
              aria-expanded={Boolean(moreAnchorEl)}
              onChange={(event) => setMoreAnchorEl(event.currentTarget as HTMLElement)}
              size="small"
              sx={{ ...tabButtonSx, flexShrink: 0 }}
            >
              {ActiveMoreIcon ? <ActiveMoreIcon size={18} /> : <ChevronDown size={18} />}
              <Typography component="span" sx={tabLabelSx}>
                {activeMoreTab?.label ?? "More"}
              </Typography>
            </ToggleButton>
          </Tooltip>
        )}
      </Box>
      )}

      <Box
        ref={trailingRef}
        sx={{ display: "flex", alignItems: "center", gap: 1, flexShrink: 0 }}
      >
        {(statusIndicator || renderActions) && (
          <Box sx={{ display: "flex", alignItems: "center", gap: 0.75 }}>
            {statusIndicator}
            {renderActions?.(density)}
          </Box>
        )}

        <Box sx={{ display: "flex", gap: 0.25, alignItems: "center" }}>
          {keepInline.map((control) => (
            <Tooltip key={control.key} title={control.tooltip ?? control.label}>
              <span style={{ display: "inline-flex" }}>
                <IconButton
                  size="small"
                  aria-label={control.label}
                  aria-pressed={control.pressed}
                  onClick={control.onClick}
                  disabled={control.disabled}
                  sx={workspaceIconButtonSx}
                >
                  {control.busy ? <CircularProgress size={18} /> : control.icon}
                </IconButton>
              </span>
            </Tooltip>
          ))}

          {hasMenu && (
            <Tooltip title="More actions">
              <IconButton
                size="small"
                aria-label="More actions"
                aria-haspopup="menu"
                aria-expanded={Boolean(menuAnchorEl)}
                onClick={(event) => setMenuAnchorEl(event.currentTarget)}
                sx={workspaceIconButtonSx}
              >
                <EllipsisVertical size={18} />
              </IconButton>
            </Tooltip>
          )}

          {workspaceLayout && onWorkspaceLayoutChange && (
            <WorkspaceLayoutMenu value={workspaceLayout} onChange={onWorkspaceLayoutChange} />
          )}

          {onClosePanel && !isPhone ? (
            <Tooltip title="Close">
              <IconButton
                size="small"
                aria-label="Close"
                onClick={onClosePanel}
                sx={workspaceIconButtonSx}
              >
                <X size={18} />
              </IconButton>
            </Tooltip>
          ) : null}
        </Box>
      </Box>

      <Menu
        anchorEl={moreAnchorEl}
        open={Boolean(moreAnchorEl)}
        onClose={closeMore}
        MenuListProps={{ "aria-label": "More views" }}
      >
        {moreTabs.map(({ value, label, icon: Icon }, index) => [
          index === foldedPrimaryTabs.length && index > 0 ? (
            <Divider key="more-divider" />
          ) : null,
          <MenuItem
            key={`view-${value}`}
            selected={currentView === value}
            onClick={() => {
              closeMore();
              onViewChange(value);
            }}
          >
            <ListItemIcon>
              <Icon size={18} />
            </ListItemIcon>
            <ListItemText>{label}</ListItemText>
          </MenuItem>,
        ])}
      </Menu>

      <Menu
        anchorEl={menuAnchorEl}
        open={Boolean(menuAnchorEl)}
        onClose={closeMenu}
      >
        {overflow.map((control) => (
          <MenuItem
            key={control.key}
            disabled={control.disabled}
            onClick={() => {
              closeMenu();
              control.onClick();
            }}
          >
            <ListItemIcon>
              {control.busy ? <CircularProgress size={18} /> : control.icon}
            </ListItemIcon>
            <ListItemText>{control.label}</ListItemText>
          </MenuItem>
        ))}
        {extraMenuItems}
      </Menu>
    </Box>
  );
};

export default SpecTaskViewToolbar;
