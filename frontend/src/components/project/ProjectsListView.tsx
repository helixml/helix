import React, { FC, useMemo } from 'react'
import Box from '@mui/material/Box';
import Card from '@mui/material/Card';
import CardContent from '@mui/material/CardContent';
import Grid from '@mui/material/Grid';
import Typography from '@mui/material/Typography';
import IconButton from '@mui/material/IconButton';
import Alert from '@mui/material/Alert';
import Pagination from '@mui/material/Pagination';
import Skeleton from '@mui/material/Skeleton';
import Tooltip from '@mui/material/Tooltip';
import MoreVertIcon from '@mui/icons-material/MoreVert'
import TrendingUpIcon from '@mui/icons-material/TrendingUp'
import TrendingDownIcon from '@mui/icons-material/TrendingDown'
import PushPinIcon from '@mui/icons-material/PushPin'
import PushPinOutlinedIcon from '@mui/icons-material/PushPinOutlined'
import { Kanban } from 'lucide-react'

import useLightTheme from '../../hooks/useLightTheme'
import CreateProjectButton from './CreateProjectButton'
import { TypesProject } from '../../services'
import type { ServerSimpleSampleProject } from '../../api/api'
import { useGetProjectUsage } from '../../services/projectService'
import UsageSparkline, { formatNumber } from '../usage/UsageSparkline'
import PageSectionHeader from '../system/PageSectionHeader'
import useElementVisibility from '../../hooks/useElementVisibility'

interface ProjectsListViewProps {
  projects: TypesProject[]
  error: Error | null
  isLoading: boolean
  page: number
  onPageChange: (page: number) => void
  filteredProjects: TypesProject[]
  paginatedProjects: TypesProject[]
  totalPages: number
  onViewProject: (project: TypesProject) => void
  onMenuOpen: (event: React.MouseEvent<HTMLElement>, project: TypesProject) => void
  onNavigateToSettings: (projectId: string) => void
  onCreateEmpty: () => void
  onCreateFromSample: (sampleId: string, sampleName: string) => Promise<void>
  sampleProjects: ServerSimpleSampleProject[]
  isCreating: boolean
  pinnedProjectIds?: string[]
  onPinProject?: (projectId: string) => void
  onUnpinProject?: (projectId: string) => void
}

const StatRow: FC<{
  label: string
  value: string | number
}> = ({ label, value }) => (
  <Box sx={{
    display: 'flex',
    flexDirection: 'column',
    alignItems: 'flex-start',
    gap: 0.25,
    minWidth: 0,
  }}>
    <Typography variant="caption" sx={{
      color: 'text.secondary',
      fontSize: '0.65rem',
      whiteSpace: 'nowrap',
      overflow: 'hidden',
      textOverflow: 'ellipsis',
      width: '100%',
    }}>
      {label}
    </Typography>
    <Typography variant="body2" sx={{
      fontWeight: 600,
      color: 'text.primary',
      fontSize: '0.8rem',
      fontFamily: 'monospace',
    }}>
      {value}
    </Typography>
  </Box>
)

const formatDuration = (hours: number): string => {
  if (hours === 0) return '-'
  if (hours < 1) return `${Math.round(hours * 60)}m`
  if (hours < 24) return `${hours.toFixed(1)}h`
  return `${(hours / 24).toFixed(1)}d`
}

const ProjectCard: FC<{
  project: TypesProject
  onViewProject: (project: TypesProject) => void
  onMenuOpen: (event: React.MouseEvent<HTMLElement>, project: TypesProject) => void
  isPinned?: boolean
  onPin?: (projectId: string) => void
  onUnpin?: (projectId: string) => void
}> = ({ project, onViewProject, onMenuOpen, isPinned, onPin, onUnpin }) => {
  const lightTheme = useLightTheme()
  const { elementRef, isVisible } = useElementVisibility<HTMLDivElement>()
  const sevenDaysAgo = useMemo(() => {
    const date = new Date()
    date.setDate(date.getDate() - 7)
    return date.toISOString()
  }, [])

  const { data: usageData, isLoading: usageLoading, isError: usageError } = useGetProjectUsage(project.id || '', {
    enabled: !!project.id && isVisible,
    aggregationLevel: 'daily',
    from: sevenDaysAgo,
  })

  const { totalTokens, trend } = useMemo(() => {
    if (!usageData || usageData.length === 0) {
      return { totalTokens: 0, trend: 0 }
    }

    const total = usageData.reduce((sum, m) => sum + (m.total_tokens || 0), 0)
    const data = usageData.map(m => m.total_tokens || 0)

    const halfLen = Math.floor(data.length / 2)
    const firstHalf = data.slice(0, halfLen).reduce((a, b) => a + b, 0)
    const secondHalf = data.slice(halfLen).reduce((a, b) => a + b, 0)
    const trendValue = firstHalf > 0 ? ((secondHalf - firstHalf) / firstHalf) * 100 : 0

    return { totalTokens: total, trend: trendValue }
  }, [usageData])

  const stats = project.stats || {
    total_tasks: 0,
    backlog_tasks: 0,
    pending_review_tasks: 0,
    in_progress_tasks: 0,
    planning_tasks: 0,
    active_agent_sessions: 0,
    average_task_completion_hours: 0,
  }

  const handlePinClick = (e: React.MouseEvent) => {
    e.stopPropagation()
    if (isPinned) {
      onUnpin?.(project.id || '')
    } else {
      onPin?.(project.id || '')
    }
  }

  return (
    <Card
      ref={elementRef}
      data-project-id={project.id}
      sx={{
        height: '100%',
        display: 'flex',
        flexDirection: 'column',
        backgroundColor: 'background.paper',
        border: '1px solid',
        borderColor: isPinned ? 'rgba(167, 139, 250, 0.3)' : 'rgba(0, 0, 0, 0.08)',
        borderLeft: isPinned ? '3px solid #a78bfa' : '1px solid',
        borderLeftColor: isPinned
          ? '#a78bfa'
          : lightTheme.isLight
            ? 'rgba(0, 0, 0, 0.08)'
            : 'rgba(255, 255, 255, 0.08)',
        borderRadius: 1,
        boxShadow: 'none',
        transition: 'all 0.15s ease-in-out',
        '&:hover': {
          borderColor: isPinned ? 'rgba(167, 139, 250, 0.4)' : 'rgba(0, 0, 0, 0.12)',
          borderLeftColor: isPinned ? '#a78bfa' : 'secondary.main',
          backgroundColor: 'rgba(0, 0, 0, 0.01)',
        },
      }}
    >
      <CardContent
        sx={{
          flexGrow: 1,
          cursor: 'pointer',
          p: 2,
          '&:last-child': { pb: 2 },
          display: 'flex',
          flexDirection: 'column',
        }}
        onClick={() => onViewProject(project)}
      >
        <Box sx={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-start', mb: 1.5 }}>
          <Box sx={{ flex: 1, minWidth: 0 }}>
            <Typography
              variant="body2"
              sx={{
                fontWeight: 500,
                lineHeight: 1.4,
                color: 'text.primary',
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
              }}
            >
              {project.name}
            </Typography>
            {project.description && (
              <Typography
                variant="caption"
                sx={{
                  color: 'text.secondary',
                  fontSize: '0.7rem',
                  display: 'block',
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
              >
                {project.description}
              </Typography>
            )}
          </Box>
          <Box sx={{ display: 'flex', alignItems: 'center', ml: 0.5, flexShrink: 0 }}>
            {(onPin || onUnpin) && (
              <Tooltip title={isPinned ? 'Unpin project' : 'Pin project'}>
                <IconButton
                  size="small"
                  onClick={handlePinClick}
                  sx={{
                    width: 24,
                    height: 24,
                    color: isPinned ? '#a78bfa' : 'text.secondary',
                    '&:hover': {
                      color: isPinned ? '#c4b5fd' : '#a78bfa',
                      backgroundColor: 'rgba(167, 139, 250, 0.1)',
                    },
                  }}
                >
                  {isPinned ? (
                    <PushPinIcon sx={{ fontSize: 14 }} />
                  ) : (
                    <PushPinOutlinedIcon sx={{ fontSize: 14 }} />
                  )}
                </IconButton>
              </Tooltip>
            )}
            <IconButton
              size="small"
              onClick={(e) => {
                e.stopPropagation()
                onMenuOpen(e, project)
              }}
              sx={{
                width: 24,
                height: 24,
                color: 'text.secondary',
                '&:hover': {
                  color: 'text.primary',
                  backgroundColor: 'rgba(0, 0, 0, 0.04)',
                },
              }}
            >
              <MoreVertIcon sx={{ fontSize: 16 }} />
            </IconButton>
          </Box>
        </Box>

        <Box sx={{
          background: `linear-gradient(145deg, ${lightTheme.isLight ? 'rgba(0,0,0,0.02)' : 'rgba(255,255,255,0.03)'} 0%, ${lightTheme.isLight ? 'rgba(0,0,0,0.01)' : 'rgba(255,255,255,0.01)'} 100%)`,
          borderRadius: 2,
          border: `1px solid ${lightTheme.isLight ? 'rgba(0,0,0,0.1)' : 'rgba(255,255,255,0.06)'}`,
          p: 1.5,
          mb: 1.5,
        }}>
          <Box sx={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', mb: 0.75 }}>
            <Typography variant="caption" sx={{
              color: 'text.secondary',
              fontSize: '0.65rem',
            }}>
              Token Usage (7d)
            </Typography>
            {trend !== 0 && (
              <Box sx={{ display: 'flex', alignItems: 'center', gap: 0.5 }}>
                {trend > 0 ? (
                  <TrendingUpIcon sx={{ fontSize: 12, color: '#10b981' }} />
                ) : (
                  <TrendingDownIcon sx={{ fontSize: 12, color: '#ef4444' }} />
                )}
                <Typography variant="caption" sx={{
                  color: trend > 0 ? '#10b981' : '#ef4444',
                  fontWeight: 600,
                  fontSize: '0.65rem',
                }}>
                  {Math.abs(trend).toFixed(0)}%
                </Typography>
              </Box>
            )}
          </Box>

          {usageError && usageData === undefined ? (
            <Typography variant="caption" sx={{ color: 'text.secondary' }}>
              Usage unavailable
            </Typography>
          ) : usageLoading || usageData === undefined ? (
            <Skeleton variant="rectangular" height={58} sx={{ bgcolor: lightTheme.isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.05)', borderRadius: 1 }} />
          ) : (
            <>
              <UsageSparkline data={usageData} color="#10b981" />
              <Box sx={{ display: 'flex', alignItems: 'baseline', flexWrap: 'wrap', gap: 0.5, mt: 0.75 }}>
                <Typography sx={{
                  fontWeight: 600,
                  color: 'text.primary',
                  fontFamily: 'monospace',
                  fontSize: '1rem',
                }}>
                  {formatNumber(totalTokens)}
                </Typography>
                <Typography variant="caption" sx={{
                  color: 'text.secondary',
                  fontWeight: 400,
                  fontFamily: 'monospace',
                  fontSize: '0.7rem',
                }}>
                  tokens
                </Typography>
              </Box>
            </>
          )}
        </Box>

        <Box sx={{
          pt: 1,
          borderTop: '1px solid rgba(0, 0, 0, 0.06)',
        }}>
          <Box sx={{
            display: 'grid',
            gridTemplateColumns: 'repeat(3, 1fr)',
            gap: 1,
          }}>
            <StatRow label="Backlog" value={stats.backlog_tasks || 0} />
            <StatRow label="Review" value={stats.pending_review_tasks || 0} />
            <StatRow label="Desktops" value={stats.active_agent_sessions || 0} />
            <StatRow label="In Progress" value={(stats.in_progress_tasks || 0) + (stats.planning_tasks || 0)} />
            <StatRow label="Total" value={stats.total_tasks || 0} />
            <StatRow label="Avg Time" value={formatDuration(stats.average_task_completion_hours || 0)} />
          </Box>
        </Box>
      </CardContent>
    </Card>
  )
}

const ProjectsListView: FC<ProjectsListViewProps> = ({
  projects,
  error,
  isLoading,
  page,
  onPageChange,
  filteredProjects,
  paginatedProjects,
  totalPages,
  onViewProject,
  onMenuOpen,
  onCreateEmpty,
  onCreateFromSample,
  sampleProjects,
  isCreating,
  pinnedProjectIds = [],
  onPinProject,
  onUnpinProject,
}) => {
  const lightTheme = useLightTheme()
  const pinnedSet = useMemo(() => new Set(pinnedProjectIds), [pinnedProjectIds])

  const pinnedProjects = useMemo(
    () => projects.filter(p => p.id && pinnedSet.has(p.id)),
    [projects, pinnedSet]
  )

  return (
    <Box sx={{
      minHeight: '100%',
      pb: 4,
    }}>
      {error && (
        <Alert severity="error" sx={{ mb: 2 }}>
          {error instanceof Error ? error.message : 'Failed to load projects'}
        </Alert>
      )}

      <PageSectionHeader
        title="Projects"
        description="Each Project has a Team of Agents working in parallel to perform tasks, collaborate, or build software."
        action={
          <CreateProjectButton
            onCreateEmpty={onCreateEmpty}
            onCreateFromSample={onCreateFromSample}
            sampleProjects={sampleProjects}
            isCreating={isCreating}
            variant="contained"
            color="secondary"
            size="small"
          />
        }
      />

      {isLoading ? (
        <Grid container spacing={{ xs: 2, sm: 3 }} aria-label="Loading projects">
          {[0, 1, 2].map((index) => (
            <Grid item xs={12} sm={6} lg={4} key={index}>
              <Skeleton variant="rounded" height={280} />
            </Grid>
          ))}
        </Grid>
      ) : projects.length === 0 ? (
        <Box sx={{ textAlign: 'center', py: 8 }}>
          <Box sx={{ color: lightTheme.isLight ? 'rgba(0,0,0,0.2)' : 'rgba(255,255,255,0.2)', mb: 2 }}>
            <Kanban size={80} />
          </Box>
          <Typography variant="h6" sx={{ color: lightTheme.isLight ? 'rgba(0,0,0,0.54)' : 'rgba(255,255,255,0.6)' }} gutterBottom>
            No projects yet
          </Typography>
          <Typography variant="body2" sx={{ color: lightTheme.isLight ? 'rgba(0,0,0,0.38)' : 'rgba(255,255,255,0.4)', mb: 3 }}>
            Project has a Team of Agents working in parallel to perform tasks, collaborate, or build software.

          </Typography>
        </Box>
      ) : (
        <>
          {pinnedProjects.length > 0 && (
            <Box sx={{ mb: 4 }}>
              <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, mb: 2 }}>
                <PushPinIcon sx={{ fontSize: 16, color: '#a78bfa' }} />
                <Typography variant="body2" sx={{
                  color: '#a78bfa',
                  fontWeight: 600,
                  fontSize: '0.75rem',
                  textTransform: 'uppercase',
                  letterSpacing: '0.08em',
                }}>
                  Pinned
                </Typography>
              </Box>
              <Grid container spacing={{ xs: 2, sm: 3 }}>
                {pinnedProjects.map((project) => (
                  <Grid item xs={12} sm={6} lg={4} key={project.id}>
                    <ProjectCard
                      project={project}
                      onViewProject={onViewProject}
                      onMenuOpen={onMenuOpen}
                      isPinned={true}
                      onPin={onPinProject}
                      onUnpin={onUnpinProject}
                    />
                  </Grid>
                ))}
              </Grid>
            </Box>
          )}

          <Grid container spacing={{ xs: 2, sm: 3 }}>
            {paginatedProjects.map((project) => (
              <Grid item xs={12} sm={6} lg={4} key={project.id}>
                <ProjectCard
                  project={project}
                  onViewProject={onViewProject}
                  onMenuOpen={onMenuOpen}
                  isPinned={project.id ? pinnedSet.has(project.id) : false}
                  onPin={onPinProject}
                  onUnpin={onUnpinProject}
                />
              </Grid>
            ))}
          </Grid>

          {totalPages > 1 && (
            <Box sx={{ display: 'flex', justifyContent: 'center', mt: 4, mb: 4 }}>
              <Pagination
                count={totalPages}
                page={page + 1}
                onChange={(_, newPage) => onPageChange(newPage - 1)}
                sx={{
                  '& .MuiPaginationItem-root': {
                    color: lightTheme.isLight ? 'rgba(0,0,0,0.6)' : 'rgba(255,255,255,0.7)',
                    borderColor: lightTheme.isLight ? 'rgba(0,0,0,0.12)' : 'rgba(255,255,255,0.1)',
                    '&:hover': {
                      background: lightTheme.isLight ? 'rgba(0,0,0,0.04)' : 'rgba(255,255,255,0.05)',
                    },
                    '&.Mui-selected': {
                      background: 'rgba(167, 139, 250, 0.2)',
                      color: '#a78bfa',
                      '&:hover': {
                        background: 'rgba(167, 139, 250, 0.3)',
                      },
                    },
                  },
                }}
                showFirstButton
                showLastButton
              />
            </Box>
          )}
        </>
      )}
    </Box>
  )
}

export default ProjectsListView
