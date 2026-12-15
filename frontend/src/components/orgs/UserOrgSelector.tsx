import React, { FC, useEffect, useMemo, useState } from 'react'
import Box from '@mui/material/Box'
import Divider from '@mui/material/Divider'
import Tooltip from '@mui/material/Tooltip'
import IconButton from '@mui/material/IconButton'
import Typography from '@mui/material/Typography'
import Popover from '@mui/material/Popover'
import Portal from '@mui/material/Portal'
import DialogContent from '@mui/material/DialogContent'
import Button from '@mui/material/Button'

import {
  Bot,
  Clock,
  Settings,
  ChevronsUp,
  ChevronsDown,
  UserCircle,
  Link,
  Code,
  LogOut,
  LogIn,
  FileText,
  HelpCircle,
  MessageCircle,
  Kanban,
} from 'lucide-react'
import SettingsIcon from '@mui/icons-material/Settings'


import useAccount from '../../hooks/useAccount'
import useRouter from '../../hooks/useRouter'
import useLightTheme from '../../hooks/useLightTheme'
import useThemeConfig from '../../hooks/useThemeConfig'
import useIsBigScreen from '../../hooks/useIsBigScreen'
import useIsPhone from '../../hooks/useIsPhone'
import TokenUsageDisplay from '../system/TokenUsageDisplay'
import LowCreditsDisplay from '../system/LowCreditsDisplay'
import SubscriptionStatusBanner from '../subscription/SubscriptionStatusBanner'
import { useGetConfig } from '../../services/userService'
import { styled, keyframes } from '@mui/material/styles'
import LoginRegisterDialog from './LoginRegisterDialog'
import SimpleConfirmWindow from '../widgets/SimpleConfirmWindow'
import { TypesAuthProvider } from '../../api/api'
import { SELECTED_ORG_STORAGE_KEY } from '../../utils/localStorage'
import { CHIEF_OF_STAFF_BOT_ID, orgLandingParams, orgLandingRoute } from '../../utils/organizations'
import { useSettingsDialog } from '../../contexts/settingsDialog'
import { LIGHT_SIDEBAR_COLORS } from '../../styles/themeTokens'
import {
  isNavigationRouteActive,
  isOrgProjectSettingsRoute,
} from './UserOrgSelector.logic'
import helixLogo from '../../assets/helix-logo.webp'

// Shimmer animation for login button
const shimmer = keyframes`
  0% {
    background-position: -200% center;
  }
  100% {
    background-position: 200% center;
  }
`

const pulse = keyframes`
  0%, 100% {
    transform: scale(1);
  }
  50% {
    transform: scale(1.02);
  }
`

const ShimmerButton = styled(Button)(({ theme }) => ({
  background: `linear-gradient(90deg, ${theme.palette.secondary.dark} 0%, ${theme.palette.secondary.main} 20%, ${theme.palette.secondary.light} 50%, ${theme.palette.secondary.main} 80%, ${theme.palette.secondary.dark} 100%)`,
  backgroundSize: '200% auto',
  animation: `${shimmer} 2s linear infinite, ${pulse} 3s ease-in-out infinite`,
  animationPlayState: 'paused',
  transition: 'all 0.3s ease-in-out',
  boxShadow: '0 0 15px rgba(0, 229, 255, 0.3)',
  fontWeight: 'bold',
  letterSpacing: '0.5px',
  padding: '6px 16px',
  fontSize: '0.875rem',
  '&:hover': {
    transform: 'scale(1.05)',
    boxShadow: '0 0 25px rgba(0, 229, 255, 0.6)',
    backgroundSize: '200% auto',
    animationPlayState: 'paused',
  },
}))

interface UserOrgSelectorProps {
  sidebarVisible?: boolean
  // Any additional props can be added here
}

const AVATAR_SIZE = 40
const TILE_SIZE = 40
const NAV_BUTTON_SIZE = 20

// Reusable navigation button component
interface NavButtonProps {
  icon: React.ReactNode
  tooltip: string
  isActive: boolean
  onClick: () => void
  label: string
}

const NavButton: FC<NavButtonProps> = ({ icon, tooltip, isActive, onClick, label }) => {
  const lightTheme = useLightTheme()
  const isLight = lightTheme.isLight
  const activeText = isLight ? LIGHT_SIDEBAR_COLORS.foreground : '#E2E8F0'
  const inactiveText = isLight ? LIGHT_SIDEBAR_COLORS.icon : '#A0AEC0'
  const activeBg = isLight ? LIGHT_SIDEBAR_COLORS.rowSelected : 'rgba(226, 232, 240, 0.15)'
  const activeBorder = isLight ? LIGHT_SIDEBAR_COLORS.border : 'rgba(226, 232, 240, 0.3)'
  const hoverBg = isLight
    ? (isActive ? LIGHT_SIDEBAR_COLORS.rowSelected : LIGHT_SIDEBAR_COLORS.rowHover)
    : (isActive ? 'rgba(226, 232, 240, 0.2)' : 'rgba(226, 232, 240, 0.1)')
  const labelInactive = isLight ? LIGHT_SIDEBAR_COLORS.mutedForeground : '#6B7280'
  return (
    <Tooltip title={tooltip} placement="right">
      <Box
        onClick={onClick}
        data-compact-nav-item={label}
        aria-current={isActive ? 'page' : undefined}
        sx={{
          mt: 1,
          width: 52,
          height: 56,
          px: 0.5,
          py: 0.5,
          boxSizing: 'border-box',
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          justifyContent: 'center',
          cursor: 'pointer',
          color: isActive ? activeText : inactiveText,
          backgroundColor: isActive ? activeBg : 'transparent',
          borderRadius: 1,
          border: isActive ? `1px solid ${activeBorder}` : '1px solid transparent',
          '&:hover': {
            color: activeText,
            backgroundColor: hoverBg,
          },
          transition: 'color 150ms ease, background-color 150ms ease, border-color 150ms ease',
        }}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'center' }}>
          {icon}
        </Box>
        <Typography
          variant="caption"
          data-compact-nav-label={label}
          sx={{
            fontSize: '0.65rem',
            color: isActive ? activeText : labelInactive,
            textAlign: 'center',
            lineHeight: 1.05,
            mt: 0.75,
            fontWeight: isLight ? 500 : (isActive ? 600 : 400),
            width: '100%',
            whiteSpace: 'normal',
            overflowWrap: 'normal',
            wordBreak: 'normal',
          }}
        >
          {label}
        </Typography>
      </Box>
    </Tooltip>
  )
}

const UserOrgSelector: FC<UserOrgSelectorProps> = ({ sidebarVisible = false }) => {
  const account = useAccount()
  const router = useRouter()
  const lightTheme = useLightTheme()
  const themeConfig = useThemeConfig()
  const isBigScreen = useIsBigScreen()
  const isPhone = useIsPhone()
  const settingsDialog = useSettingsDialog()
  const [dialogOpen, setDialogOpen] = useState(false)
  const [loginDialogOpen, setLoginDialogOpen] = useState(false)
  const [logoutConfirmationOpen, setLogoutConfirmationOpen] = useState(false)
  const [anchorEl, setAnchorEl] = useState<HTMLElement | null>(null)
  const [compactExpanded, setCompactExpanded] = useState(false)
  const [menuItemsExpanded, setMenuItemsExpanded] = useState(false)

  const { data: config } = useGetConfig()

  // Use consistent width for user menu - always use the sidebar width (wider option)
  const menuWidth = isBigScreen ? themeConfig.drawerWidth : themeConfig.smallDrawerWidth

  // Handle click outside and escape key to close expanded menus
  useEffect(() => {
    const handleClickOutside = (event: MouseEvent) => {
      const target = event.target as Element
      if (!target.closest('[data-compact-user-menu]')) {
        if (compactExpanded) {
          setCompactExpanded(false)
        }
        if (menuItemsExpanded) {
          setMenuItemsExpanded(false)
        }
      }
    }

    const handleEscapeKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        if (compactExpanded) {
          setCompactExpanded(false)
        }
        if (menuItemsExpanded) {
          setMenuItemsExpanded(false)
        }
      }
    }

    if (compactExpanded || menuItemsExpanded) {
      document.addEventListener('mousedown', handleClickOutside)
      document.addEventListener('keydown', handleEscapeKey)
      return () => {
        document.removeEventListener('mousedown', handleClickOutside)
        document.removeEventListener('keydown', handleEscapeKey)
      }
    }
  }, [compactExpanded, menuItemsExpanded, sidebarVisible])

  // Close compact menu when sidebar becomes visible, and reset menu items state when sidebar becomes hidden
  useEffect(() => {
    if (sidebarVisible && compactExpanded) {
      setCompactExpanded(false)
    }
    if (!sidebarVisible && menuItemsExpanded) {
      setMenuItemsExpanded(false)
    }
  }, [sidebarVisible, compactExpanded, menuItemsExpanded])



  // Get the current organization from the URL or context
  const currentOrg = account.organizationTools.organization
  const organizations = account.organizationTools.organizations
  const isAuthenticated = !!account.user

  const listOrgs = useMemo(() => {
    if (!isAuthenticated) return []
    const loadedOrgs = organizations.map((org) => ({
      id: org.id,
      name: org.name,
      display_name: org.display_name,
      member: org.member,
    }))
    return loadedOrgs.sort((a, b) => Number(a.member === false) - Number(b.member === false))
  }, [organizations, isAuthenticated])
  const listOrgsKey = listOrgs
    .map((org) => `${org.id || ''}:${org.name || ''}:${org.member === false ? '0' : '1'}`)
    .join('|')
  const routedOrgRef = router.params.org_id || ''

  // Fall back to localStorage or first accessible org when no org is selected via URL (e.g. /orgs page)
  const currentOrgSlug = useMemo(() => {
    if (currentOrg?.name) return currentOrg.name
    const stored = localStorage.getItem(SELECTED_ORG_STORAGE_KEY)
    if (stored && listOrgs.some(org => org.name === stored)) return stored
    const firstAccessible = listOrgs.find(org => org.member !== false)
    return firstAccessible?.name
  }, [currentOrg?.name, listOrgs])

  // Add a minimum loading time to prevent flickering
  const [minLoadingComplete, setMinLoadingComplete] = useState(false)
  useEffect(() => {
    const timer = setTimeout(() => {
      setMinLoadingComplete(true)
    }, 300)
    return () => clearTimeout(timer)
  }, [])

  const isActive = (path: string | string[]) => {
    return isNavigationRouteActive(router.name, path)
  }
  const isOrgProjectSettings = isOrgProjectSettingsRoute(router.name, router.params.tab)


  // Auto-select first org when no org is saved in localStorage
  useEffect(() => {
    if (!isAuthenticated) return
    if (listOrgs.length === 0) return
    if (routedOrgRef) {
      const routedOrg = listOrgs.find((org) => org.id === routedOrgRef || org.name === routedOrgRef)
      if (routedOrg?.name) {
        localStorage.setItem(SELECTED_ORG_STORAGE_KEY, routedOrg.name)
      }
      return
    }
    const storedOrg = localStorage.getItem(SELECTED_ORG_STORAGE_KEY)
    if (storedOrg) return
    const firstAccessibleOrg = listOrgs.find((org) => org.member !== false)
    if (!firstAccessibleOrg) return
    const firstOrgSlug = firstAccessibleOrg.name
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, firstOrgSlug)
    router.navigate(orgLandingRoute(), orgLandingParams(firstOrgSlug))
  }, [listOrgsKey, isAuthenticated, routedOrgRef])

  // Handle org select, also remember the last org user has been in
  const handleOrgSelect = (orgSlug: string) => {
    localStorage.setItem(SELECTED_ORG_STORAGE_KEY, orgSlug)
    router.navigate(orgLandingRoute(), orgLandingParams(orgSlug))
    setDialogOpen(false)
  }

  const handleAddOrg = () => {
    // Navigate to orgs page to add a new org
    router.navigate('orgs')
    setDialogOpen(false)
  }

  const openDocumentation = () => {
    window.open("https://helix.ml/docs", "_blank")
  }

  const openHelp = () => {
    // First ensure the chat is visible, then open it with a small delay
    (window as any)['$crisp'].push(['do', 'chat:show'])
    // Small delay to ensure the chat is shown before trying to open it
    setTimeout(() => {
      (window as any)['$crisp'].push(['do', 'chat:open'])
    }, 100)
  }

  const handleDialogClose = () => {
    setDialogOpen(false)
  }

  const handleIconClick = (event: React.MouseEvent<HTMLElement>) => {
    setAnchorEl(event.currentTarget)
    setDialogOpen(true)
  }

  const handleProjectsClick = () => {
    if (currentOrgSlug) {
      router.navigate('org_projects', { org_id: currentOrgSlug })
    }
  }

  const postNavigateTo = () => {
    account.setMobileMenuOpen(false)
  }

  const chatRoutes = ['project-new', 'chat-task', 'session', 'bot_session']

  const handleChatClick = () => {
    if (isPhone && isActive(chatRoutes)) {
      account.setMobileMenuOpen(true)
      return
    }
    account.orgNavigate('bot_session', { bot_id: CHIEF_OF_STAFF_BOT_ID, intro: '1' })
  }

  const orgNavigateTo = (path: string, params: Record<string, any> = {}) => {
    // Check if this is navigation to an org page
    if (path.startsWith('org_') || (params && params.org_id)) {
      // If moving from a non-org page to an org page
      if (router.meta.menu !== 'orgs') {
        const currentResourceType = router.params.resource_type || 'chat'

        // Store pending animation to be picked up by the orgs menu when it mounts
        localStorage.setItem('pending_animation', JSON.stringify({
          from: currentResourceType,
          to: 'orgs',
          direction: 'right',
          isOrgSwitch: true
        }))

        // Navigate immediately without waiting
        account.orgNavigate(path, params)
        postNavigateTo()
        return
      }
    } else {
      // If moving from an org page to a non-org page
      if (router.meta.menu === 'orgs') {
        const currentResourceType = router.params.resource_type || 'chat'

        // Store pending animation to be picked up when the destination menu mounts
        localStorage.setItem('pending_animation', JSON.stringify({
          from: 'orgs',
          to: currentResourceType,
          direction: 'left',
          isOrgSwitch: true
        }))

        // Navigate immediately without waiting
        account.orgNavigate(path, params)
        postNavigateTo()
        return
      }
    }

    // Otherwise, navigate normally without animation
    account.orgNavigate(path, params)
    postNavigateTo()
  }

  // Navigation buttons configuration
  const navigationButtons = useMemo(() => {
    const baseButtons = [
      {
        icon: <MessageCircle size={NAV_BUTTON_SIZE} />,
        tooltip: "AI chat assistant",
        isActive: isActive(chatRoutes),
        onClick: handleChatClick,
        label: "Chat",
      },
      {
        icon: <Kanban size={NAV_BUTTON_SIZE} />,
        tooltip: "View projects",
        isActive: !isOrgProjectSettings && isActive(['spec-tasks', 'projects', 'project']),
        onClick: handleProjectsClick,
        label: "Projects",
      },
      {
        icon: <Bot size={NAV_BUTTON_SIZE} />,
        tooltip: "View agents",
        isActive: isActive(['agents', 'agent']),
        onClick: () => orgNavigateTo('agents'),
        label: "Agents",
      },
      // Q&A now lives in the org Settings sub-nav (OrgSidebar -> Agent Q&A);
      // no longer a top-level rail entry.
      {
        icon: <Clock size={NAV_BUTTON_SIZE} />,
        tooltip: "View tasks",
        isActive: isActive('tasks'),
        onClick: () => orgNavigateTo('tasks'),
        label: "Tasks",
      },
      // TODO: re-enable once we have the files editor working
      // {
      //   icon: <FileText size={NAV_BUTTON_SIZE} />,
      //   tooltip: "View files",
      //   isActive: isActive('files'),
      //   onClick: () => orgNavigateTo('files'),
      //   label: "Files",
      // },
    ]

    // Providers, Org Chart, Sandboxes and Search are intentionally omitted from
    // the rail: they are reachable from Settings (OrgSidebar -> org_providers,
    // helix_org_chart, org_sandboxes, org_websearch).

    // Add org settings button when we have an org context.
    // Highlights for any of the grouped admin pages (general, members,
    // cost, access), and lands on General by default since that's the
    // canonical "settings" leaf.
    if (currentOrgSlug) {
      baseButtons.push(
        {
          icon: <Settings size={NAV_BUTTON_SIZE} />,
          tooltip: "Organization settings",
          isActive: isOrgProjectSettings || isActive([
            'org_general',
            'org_settings',
            'org_people',
            'org_teams',
            'org_billing',
            'org_usage',
            'org_usage_section',
            'org_api_keys',
            'org_providers',
            'org_provider_detail',
            'org_sandboxes',
            'org_sandbox_detail',
            'org_websearch',
            'helix_org_chart',
          ]),
          onClick: () => orgNavigateTo('org_general', { org_id: currentOrgSlug }),
          label: "Settings",
        }
      )
    }

    return baseButtons
  }, [isActive, isOrgProjectSettings, currentOrgSlug, router.name, isPhone])

  const isAccountSettingsActive = settingsDialog.activeDialog === 'account'

  // Create the collapsed icon with multiple tiles
  const renderCollapsedIcon = () => {
    const tiles = []

    const orgIDFromUrl = account.organizationTools.orgID
    const isOrgLoading = orgIDFromUrl && !currentOrg

    // Wait for auth context to initialize before showing user-specific content
    // This prevents "?" flash during hot reload while auth state is loading
    // Also wait if we're on an org route but the org data hasn't loaded yet
    if (!account.initialized || isOrgLoading) {
      return (
        <Box
          sx={{
            position: 'relative',
            width: AVATAR_SIZE,
            height: AVATAR_SIZE,
            cursor: 'pointer',
          }}
        >
          <Box
            sx={{
              position: 'absolute',
              width: TILE_SIZE,
              height: TILE_SIZE,
              bgcolor: 'grey.800',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              borderRadius: 1,
              border: '2px solid #4A5568',
            }}
          />
        </Box>
      )
    }

    // Show the current organization tile prominently
    const currentOrgData = listOrgs.find(org => org.name === currentOrgSlug)

    if (currentOrgData) {
      tiles.push(
        <Box
          key={currentOrgData.id}
          sx={{
            position: 'absolute',
            width: TILE_SIZE,
            height: TILE_SIZE,
            bgcolor: 'primary.main',
            color: '#fff',
            fontWeight: 'bold',
            fontSize: '0.8rem',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
            borderRadius: 1,
            border: '2px solid #00E5FF',
            zIndex: 4,
            top: 0,
            left: 0,
          }}
        >
          {(currentOrgData.display_name || currentOrgData.name || '?').charAt(0).toUpperCase()}
        </Box>
      )

      // Show other org tiles in background (exclude current org)
      const otherOrgs = listOrgs.filter(org => org.name !== currentOrgSlug)
      for (let i = 0; i < Math.min(otherOrgs.length, 2); i++) {
        const org = otherOrgs[i]
        tiles.push(
          <Box
            key={org.id}
            sx={{
              position: 'absolute',
              width: TILE_SIZE,
              height: TILE_SIZE,
              bgcolor: 'grey.600',
              color: '#ccc',
              fontWeight: 'bold',
              fontSize: '0.8rem',
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'center',
              borderRadius: 1,
              border: '2px solid #4A5568',
              top: (i + 1) * 3,
              left: (i + 1) * 3,
              zIndex: 3 - i,
              opacity: 0.4,
            }}
          >
            {(org.display_name || org.name || '?').charAt(0).toUpperCase()}
          </Box>
        )
      }
    }

    return (
      <Box
        sx={{
          position: 'relative',
          width: AVATAR_SIZE,
          height: AVATAR_SIZE,
          cursor: 'pointer',
          '&:hover': {
            '& > *': {
              border: '1px solid #00E5FF',
              boxShadow: '0 0 4px #00E5FF',
            },
          },
        }}
        onClick={handleIconClick}
      >
        {tiles}
      </Box>
    )
  }

  // Render the clickable avatar/icon - only in compact mode
  const renderAvatar = () => {
    const isCompact = !sidebarVisible

    // Only render avatar when in compact mode
    if (!isCompact) return null

    return (
      <Box
        data-compact-user-menu
        onClick={(e) => {
          e.stopPropagation()
          // In compact mode: toggle the entire floating menu
          setCompactExpanded(!compactExpanded)
        }}
        sx={{
          width: 48,
          height: 48,
          bgcolor: compactExpanded ? 'primary.dark' : 'transparent',
          color: '#fff',
          fontWeight: 'bold',
          fontSize: '1.5rem',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          borderRadius: 1,
          cursor: 'pointer',
          transition: 'all 0.2s ease-in-out',
          border: compactExpanded ? '2px solid #00E5FF' : 'none',
          '&:hover': {
            transform: 'scale(1.05)',
          },
        }}
      >
        <img
          src={helixLogo}
          alt="Helix"
          loading="eager"
          style={{
            width: '28px',
            height: '28px',
            objectFit: 'contain',
            display: 'block'
          }}
        />
      </Box>
    )
  }

  // Render menu items (Documentation, Help, Account Settings, etc.)
  const renderMenuItems = () => {
    const menuItems = [
      {
        icon: <FileText size={16} style={{ marginRight: '10px', color: lightTheme.textColorFaded }} />,
        label: 'Documentation',
        onClick: openDocumentation,
      },
      {
        icon: <HelpCircle size={16} style={{ marginRight: '10px', color: lightTheme.textColorFaded }} />,
        label: 'Help & Support',
        onClick: openHelp,
      },

             {
         icon: <Code size={16} style={{ marginRight: '10px', color: lightTheme.textColorFaded }} />,
         label: 'API Reference',
         onClick: () => {
           window.open('/api-reference', '_blank')
           // Close the appropriate menu state
           if (sidebarVisible) {
             setMenuItemsExpanded(false)
           } else {
             setCompactExpanded(false)
           }
         },
       },
    ]

    return (
      <Box sx={{ px: 1, py: 1.5 }}>
        {menuItems.map((item, index) => (
          <Box
            key={index}
            onClick={item.onClick}
            sx={{
              display: 'flex',
              alignItems: 'center',
              px: 2.5, // Increased from 1.5 to 2.5 for more spacing from left margin
              py: 0.75,
              cursor: 'pointer',
              borderRadius: 0.5,
              '&:hover': {
                backgroundColor: 'rgba(255, 255, 255, 0.08)',
              },
            }}
          >
            {item.icon}
            <Typography
              variant="body2"
              sx={{
                color: lightTheme.textColor,
                fontSize: '0.875rem',
                fontWeight: 400,
                lineHeight: 1.2,
              }}
            >
              {item.label}
            </Typography>
          </Box>
        ))}
      </Box>
    )
  }

  // Render the floating menu container
  const renderFloatingMenu = () => {
    return (
      <Box
        data-compact-user-menu
        // The element `useUserMenuHeight` measures, so the sidebar's scroll
        // column stops exactly where this menu starts. Marked explicitly rather
        // than found by walking ancestors — see that hook. It is this box and
        // not the wrapper above it, because in the expanded (non-compact) mode
        // the wrapper is static and an absolutely-positioned child contributes
        // nothing to its height.
        data-user-menu-overlay
        sx={{
          position: 'absolute',
          left: 0,
          bottom: 0,
          width: menuWidth,
          bgcolor: lightTheme.backgroundColor,
          borderTop: lightTheme.border,
          borderRight: lightTheme.border,
          zIndex: 9999,
        }}
      >
        {/* Token Usage Display */}
        {account.user && <TokenUsageDisplay />}
        {/* Subscription status banner */}
        {account.user && <SubscriptionStatusBanner />}
        {/* Low balance display */}
        {account.user && <LowCreditsDisplay />}

        {/* Always visible menu items - only show if there are items to display */}
        {(account.admin || account.user) && (
          <Box sx={{ px: 1, py: 1 }}>
            {/* Admin Panel - always visible for admin users */}
            {account.admin && (
            <Box
              onClick={(e) => {
                e.stopPropagation()
                settingsDialog.openDialog('admin')
                // Close the appropriate menu state
                if (sidebarVisible && menuItemsExpanded) {
                  setMenuItemsExpanded(false)
                }
                if (!sidebarVisible && compactExpanded) {
                  setCompactExpanded(false)
                }
              }}
              sx={{
                display: 'flex',
                alignItems: 'center',
                px: 2,
                py: 1,
                borderRadius: 1,
                cursor: 'pointer',
                transition: 'all 0.2s ease-in-out',
                backgroundColor: isActive('dashboard') ? 'rgba(255, 255, 255, 0.08)' : 'transparent',
                border: isActive('dashboard') ? '1px solid rgba(255, 255, 255, 0.2)' : '1px solid transparent',
                '&:hover': {
                  backgroundColor: isActive('dashboard') ? 'rgba(255, 255, 255, 0.12)' : 'rgba(255, 255, 255, 0.05)',
                },
              }}
            >
              <SettingsIcon
                sx={{
                  fontSize: '16px',
                  marginRight: '10px',
                  color: isActive('dashboard') ? lightTheme.textColor : lightTheme.textColorFaded
                }}
              />
              <Typography
                variant="body2"
                sx={{
                  color: isActive('dashboard') ? lightTheme.textColor : lightTheme.textColor,
                  fontSize: '0.875rem',
                  fontWeight: isActive('dashboard') ? 600 : 400,
                  lineHeight: 1.2,
                }}
              >
                Admin Panel
              </Typography>
            </Box>
          )}

          {/* Account Settings - only visible when logged in */}
          {account.user && (
            <Box
              onClick={(e) => {
                e.stopPropagation()
                settingsDialog.openDialog('account')
                // Close the appropriate menu state
                if (sidebarVisible && menuItemsExpanded) {
                  setMenuItemsExpanded(false)
                }
                if (!sidebarVisible && compactExpanded) {
                  setCompactExpanded(false)
                }
              }}
              sx={{
                display: 'flex',
                alignItems: 'center',
                px: 2,
                py: 1,
                borderRadius: 1,
                cursor: 'pointer',
                transition: 'all 0.2s ease-in-out',
                backgroundColor: isAccountSettingsActive ? 'rgba(255, 255, 255, 0.08)' : 'transparent',
                border: isAccountSettingsActive ? '1px solid rgba(255, 255, 255, 0.2)' : '1px solid transparent',
                '&:hover': {
                  backgroundColor: isAccountSettingsActive ? 'rgba(255, 255, 255, 0.12)' : 'rgba(255, 255, 255, 0.05)',
                },
              }}
            >
              <UserCircle
                size={16}
                style={{
                  marginRight: '10px',
                  color: isAccountSettingsActive ? lightTheme.textColor : lightTheme.textColorFaded
                }}
              />
              <Typography
                variant="body2"
                sx={{
                  color: isAccountSettingsActive ? lightTheme.textColor : lightTheme.textColor,
                  fontSize: '0.875rem',
                  fontWeight: isAccountSettingsActive ? 600 : 400,
                  lineHeight: 1.2,
                }}
              >
                Account Settings
              </Typography>
            </Box>
          )}

          {/* Connected Services - only visible when logged in */}
          {account.user && (
            <Box
              onClick={(e) => {
                e.stopPropagation()
                settingsDialog.openDialog('connected-services')
                // Close the appropriate menu state
                if (sidebarVisible && menuItemsExpanded) {
                  setMenuItemsExpanded(false)
                }
                if (!sidebarVisible && compactExpanded) {
                  setCompactExpanded(false)
                }
              }}
              sx={{
                display: 'flex',
                alignItems: 'center',
                px: 2,
                py: 1,
                borderRadius: 1,
                cursor: 'pointer',
                transition: 'all 0.2s ease-in-out',
                backgroundColor: isActive('oauth-connections') ? 'rgba(255, 255, 255, 0.08)' : 'transparent',
                border: isActive('oauth-connections') ? '1px solid rgba(255, 255, 255, 0.2)' : '1px solid transparent',
                '&:hover': {
                  backgroundColor: isActive('oauth-connections') ? 'rgba(255, 255, 255, 0.12)' : 'rgba(255, 255, 255, 0.05)',
                },
              }}
            >
              <Link
                size={16}
                style={{
                  marginRight: '10px',
                  color: isActive('oauth-connections') ? lightTheme.textColor : lightTheme.textColorFaded
                }}
              />
              <Typography
                variant="body2"
                sx={{
                  color: isActive('oauth-connections') ? lightTheme.textColor : lightTheme.textColor,
                  fontSize: '0.875rem',
                  fontWeight: isActive('oauth-connections') ? 600 : 400,
                  lineHeight: 1.2,
                }}
              >
                Connected Services
              </Typography>
            </Box>
          )}
        </Box>
        )}

        {/* Menu Items - show based on mode */}
        {(sidebarVisible ? menuItemsExpanded : compactExpanded) && (
          <>
            {account.user && <Box sx={{ borderTop: lightTheme.border, mx: 2, my: 0.5 }} />}
            {renderMenuItems()}
          </>
        )}

        {/* User Info Section - keep only this one with Helix logo */}
        <Box
          data-compact-user-menu={sidebarVisible ? true : undefined}
          onClick={sidebarVisible ? (e) => {
            e.stopPropagation()
            setMenuItemsExpanded(!menuItemsExpanded)
          } : undefined}
          sx={{
            display: 'flex',
            alignItems: 'center',
            px: 2,
            py: 1.5,
            ...(account.user ? { borderTop: lightTheme.border } : {}),
            gap: 1.5,
            cursor: sidebarVisible ? 'pointer' : 'default',
            ...(!sidebarVisible && {
              px: 2,
              py: 2,
            }),
            ...(sidebarVisible && {
              '&:hover': {
                backgroundColor: 'rgba(255, 255, 255, 0.05)',
              },
            }),
          }}
        >
          <Box
            onClick={!sidebarVisible ? (e) => {
              e.stopPropagation()
              setCompactExpanded(false)
            } : undefined}
            sx={{
              cursor: !sidebarVisible ? 'pointer' : 'default',
              '&:hover': !sidebarVisible ? {
                opacity: 0.8,
              } : {},
            }}
          >
            <Box sx={{
              display: 'flex',
              flexDirection: 'row',
              alignItems: 'center',
            }}>
              <Box
                component="img"
                src={helixLogo}
                alt="Helix"
                loading="eager"
                sx={{
                  height: 30,
                  mx: 1,
                }}
              />
            </Box>
          </Box>
          {account.user ? (
            <Box sx={{ flex: 1, minHeight: 36 }}>
              {minLoadingComplete ? (
                <>
                  <Typography variant="body2" sx={{ fontWeight: 'bold' }}>
                    {account.user.name}
                  </Typography>
                  <Typography variant="caption" sx={{ color: lightTheme.textColorFaded }}>
                    {account.user.email}
                  </Typography>
                </>
              ) : null}
            </Box>
          ) : (
            <ShimmerButton
              id='login-button'
              variant="contained"
              color="secondary"
              endIcon={<LogIn size={20} />}
              onClick={(e) => {
                e.stopPropagation()
                if (config?.auth_provider === TypesAuthProvider.AuthProviderRegular) {
                  setLoginDialogOpen(true)
                } else {
                  account.onLogin()
                }
              }}
            >
              Login / Register
            </ShimmerButton>
          )}

          {/* Expand/collapse indicator - show when sidebar is visible regardless of login status */}
          {sidebarVisible && (
            <Box sx={{ ml: !account.user ? 3 : 0 }}>
              {menuItemsExpanded ? (
                <ChevronsDown
                  size={18}
                  style={{
                    color: lightTheme.textColorFaded,
                    transition: 'opacity 0.2s ease-in-out',
                    opacity: 0.7,
                  }}
                />
              ) : (
                <ChevronsUp
                  size={18}
                  style={{
                    color: lightTheme.textColorFaded,
                    transition: 'opacity 0.2s ease-in-out',
                    opacity: 0.7,
                  }}
                />
              )}
            </Box>
          )}

          {/* Logout icon - only show when user is logged in */}
          {account.user && (
            <Tooltip title="Log out of your account" placement="top">
              <IconButton
                aria-label="Log out"
                onClick={(e) => {
                  e.stopPropagation()
                  setLogoutConfirmationOpen(true)
                }}
                sx={{
                  cursor: 'pointer',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  width: 28,
                  height: 28,
                  borderRadius: 1,
                  transition: 'all 0.2s ease-in-out',
                  '&:hover': {
                    backgroundColor: 'rgba(255, 255, 255, 0.1)',
                    '& svg': {
                      color: '#ff4444 !important',
                    },
                  },
                }}
              >
                <LogOut
                  size={16}
                  style={{
                    color: lightTheme.textColorFaded,
                    transition: 'color 0.2s ease-in-out',
                  }}
                />
              </IconButton>
            </Tooltip>
          )}
        </Box>
      </Box>
    )
  }

  // Main render function - now much simpler
  const renderUserSection = () => {
    const isCompact = !sidebarVisible
    // Show floating menu: always when sidebar open, or when toggled in compact mode
    const showFloatingMenu = !isCompact || compactExpanded

    // In compact mode, we need to use a Portal to escape the overflow-hidden drawer
    // This is necessary because:
    // 1. MUI Drawer uses CSS transforms (breaks position: fixed in Safari)
    // 2. The drawer has overflowX: hidden which clips position: absolute elements
    // 3. Portal renders the menu at document.body level, escaping both constraints
    const floatingMenuContent = (
      <Box sx={{
        opacity: showFloatingMenu ? 1 : 0,
        pointerEvents: showFloatingMenu ? 'auto' : 'none',
        // In compact mode with Portal, use fixed positioning since we're outside the drawer
        ...(isCompact && {
          position: 'fixed',
          left: 0,
          bottom: 0,
          zIndex: 9999,
        }),
      }}>
        {renderFloatingMenu()}
      </Box>
    )

    return (
      <>
        {renderAvatar()}
        {/* In compact mode, use Portal to escape overflow-hidden drawer container */}
        {isCompact ? (
          <Portal>
            {floatingMenuContent}
          </Portal>
        ) : (
          floatingMenuContent
        )}
      </>
    )
  }

  return (
    <>
      <Box
        sx={{
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          justifyContent: 'space-between',
          height: '100%',
          position: 'relative',
        }}
      >
        {/* Top section with org switcher and navigation */}
        <Box
          sx={{
            display: 'flex',
            flexDirection: 'column',
            alignItems: 'center',
            gap: 1.5,
            py: 2,
            mt: 0.5,
          }}
        >
          <Tooltip title="Switch organization" placement="right">
            {renderCollapsedIcon()}
          </Tooltip>

          {/* Render navigation buttons */}
          {navigationButtons.map((button, index) => (
            <NavButton
              key={index}
              icon={button.icon}
              tooltip={button.tooltip}
              isActive={button.isActive}
              onClick={button.onClick}
              label={button.label}
            />
          ))}
        </Box>

        {/* Bottom section with user info */}
        <Box
          sx={{
            position: 'relative',
            width: '100%',
            mt: 'auto', // Push to bottom
            pb: 1,
          }}
        >
          {renderUserSection()}
        </Box>
      </Box>

      <Popover
        open={dialogOpen}
        anchorEl={anchorEl}
        onClose={handleDialogClose}
        anchorOrigin={{
          vertical: 'bottom',
          horizontal: 'left',
        }}
        transformOrigin={{
          vertical: 'top',
          horizontal: 'left',
        }}
        PaperProps={{
          sx: {
            maxHeight: '400px',
            minWidth: '300px',
            background: lightTheme.panelColor,
            color: lightTheme.textColor,
            borderRadius: 2,
            boxShadow: lightTheme.isLight ? '0 8px 32px rgba(0,0,0,0.15)' : '0 8px 32px rgba(0,0,0,0.5)',
            mt: 1,
          },
        }}
        sx={{
          '& .MuiBackdrop-root': {
            backgroundColor: 'transparent',
          },
        }}
      >
        <DialogContent sx={{ p: 0 }}>
          {/* Organizations */}
          {listOrgs.map((org) => (
            <Box
              key={org.id}
              onClick={() => handleOrgSelect(org.name)}
              sx={{
                p: 3,
                cursor: 'pointer',
                display: 'flex',
                alignItems: 'center',
                gap: 2,
                opacity: org.member === false ? 0.55 : 1,
                backgroundColor:
                  currentOrgSlug === org.name && org.member !== false
                    ? 'rgba(0, 229, 255, 0.1)'
                    : 'transparent',
                '&:hover': {
                  backgroundColor:
                    org.member === false
                      ? 'transparent'
                      : currentOrgSlug === org.name
                        ? 'rgba(0, 229, 255, 0.15)'
                        : 'rgba(0, 229, 255, 0.08)',
                },
              }}
            >
              <Box
                sx={{
                  width: 40,
                  height: 40,
                  bgcolor:
                    org.member === false
                      ? 'grey.800'
                      : currentOrgSlug === org.name
                        ? 'primary.main'
                        : 'grey.600',
                  color:
                    org.member === false
                      ? '#94A3B8'
                      : currentOrgSlug === org.name
                        ? '#fff'
                        : '#ccc',
                  fontWeight: 'bold',
                  fontSize: '1.2rem',
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'center',
                  borderRadius: 1,
                  border:
                    currentOrgSlug === org.name && org.member !== false
                      ? '2px solid #00E5FF'
                      : '2px solid transparent',
                }}
              >
                {(org.display_name || org.name || '?').charAt(0).toUpperCase()}
              </Box>
              <Box sx={{ flex: 1 }}>
                <Typography
                  variant="body1"
                  sx={{ color: org.member === false ? lightTheme.textColorFaded : lightTheme.textColor, fontWeight: 500 }}
                >
                  {org.display_name || org.name}
                </Typography>
                <Typography variant="body2" sx={{ color: lightTheme.textColorFaded }}>
                  {org.member === false ? 'Not a member' : 'Organization workspace'}
                </Typography>
              </Box>
            </Box>
          ))}

          {/* <Divider sx={{ bgcolor: '#2D3748' }} /> */}

          {/* Create Organization Button */}
          <Box sx={{ p: 3 }}>
            <Button
              onClick={handleAddOrg}
              variant="outlined"
              color="primary"
              fullWidth
              startIcon={<SettingsIcon sx={{ fontSize: '20px' }} />}
              sx={{
                borderColor: '#00E5FF',
                color: '#00E5FF',
                '&:hover': {
                  borderColor: '#00B8CC',
                  backgroundColor: 'rgba(0, 229, 255, 0.1)',
                },
              }}
            >
              Manage organizations
            </Button>
          </Box>
        </DialogContent>
      </Popover>

      <LoginRegisterDialog
        open={loginDialogOpen}
        onClose={() => setLoginDialogOpen(false)}
      />
      {logoutConfirmationOpen && (
        <SimpleConfirmWindow
          title="Sign out"
          message="Sign out of Helix?"
          confirmTitle="Sign out"
          onCancel={() => setLogoutConfirmationOpen(false)}
          onSubmit={() => account.onLogout()}
        />
      )}
    </>
  )
}

export default UserOrgSelector
