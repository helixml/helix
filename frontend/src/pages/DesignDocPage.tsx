import React, { useState } from 'react'
import { useRoute } from 'react-router5'
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import Tabs from '@mui/material/Tabs';
import Tab from '@mui/material/Tab';
import Paper from '@mui/material/Paper';
import CircularProgress from '@mui/material/CircularProgress';
import Alert from '@mui/material/Alert';
import Container from '@mui/material/Container';
import Divider from '@mui/material/Divider';
import Chip from '@mui/material/Chip';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import CopyIcon from '@mui/icons-material/ContentCopy';
import CheckIcon from '@mui/icons-material/Check';
import BackIcon from '@mui/icons-material/ArrowBack';
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import SyntaxHighlighter from 'react-syntax-highlighter/dist/esm/prism-async-light'
import oneLight from 'react-syntax-highlighter/dist/esm/styles/prism/one-light'
import { useDesignReview } from '../services/designReviewService'
import useAccount from '../hooks/useAccount'
import { copyTextToClipboard } from '../utils/clipboard'
import { normalizeSyntaxLanguage } from '../utils/syntaxLanguage'

type DocumentType = 'requirements' | 'technical_design' | 'implementation_plan'

const DOCUMENT_LABELS: Record<DocumentType, string> = {
  requirements: 'Requirements Specification',
  technical_design: 'Technical Design',
  implementation_plan: 'Implementation Plan',
}

export default function DesignDocPage() {
  const { route } = useRoute()
  const account = useAccount()
  const specTaskId = route.params.specTaskId as string
  const reviewId = route.params.reviewId as string

  const [activeTab, setActiveTab] = useState<DocumentType>('requirements')
  const [copied, setCopied] = useState(false)

  const { data, isLoading, error } = useDesignReview(specTaskId, reviewId)

  const handleCopyLink = async () => {
    try {
      await copyTextToClipboard(window.location.href)
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    } catch {
      setCopied(false)
    }
  }

  const handleGoBack = () => {
    account.orgNavigate('projects')
  }

  const getDocumentContent = (type: DocumentType): string => {
    if (!data?.review) return ''
    switch (type) {
      case 'requirements':
        return data.review.requirements_spec || ''
      case 'technical_design':
        return data.review.technical_design || ''
      case 'implementation_plan':
        return data.review.implementation_plan || ''
      default:
        return ''
    }
  }

  if (isLoading) {
    return (
      <Box sx={{ display: 'flex', justifyContent: 'center', alignItems: 'center', minHeight: '50vh' }}>
        <CircularProgress />
      </Box>
    )
  }

  if (error || !data) {
    return (
      <Container maxWidth="md" sx={{ py: 4 }}>
        <Alert severity="error">
          Failed to load design document. The link may be invalid or expired.
        </Alert>
      </Container>
    )
  }

  const taskName = data.spec_task?.name || 'Design Document'
  const projectName = ''

  return (
    <Container maxWidth="lg" sx={{ py: 4 }}>
      {/* Header */}
      <Paper sx={{ p: 3, mb: 3 }}>
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', mb: 2 }}>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 2 }}>
            <Tooltip title="Go back">
              <IconButton onClick={handleGoBack} size="small">
                <BackIcon />
              </IconButton>
            </Tooltip>
            <Box>
              <Typography variant="h5" component="h1">
                {taskName}
              </Typography>
              {projectName && (
                <Typography variant="body2" color="text.secondary">
                  Project: {projectName}
                </Typography>
              )}
            </Box>
          </Box>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
            <Chip
              label={data.review.status.replace('_', ' ')}
              size="small"
              color={
                data.review.status === 'approved'
                  ? 'success'
                  : data.review.status === 'changes_requested'
                  ? 'warning'
                  : 'default'
              }
            />
            <Tooltip title={copied ? 'Copied!' : 'Copy shareable link'}>
              <IconButton onClick={handleCopyLink} size="small">
                {copied ? <CheckIcon color="success" /> : <CopyIcon />}
              </IconButton>
            </Tooltip>
          </Box>
        </Box>

        <Divider sx={{ my: 2 }} />

        <Box sx={{ display: 'flex', gap: 2, flexWrap: 'wrap' }}>
          <Typography variant="caption" color="text.secondary">
            Created: {new Date(data.review.created_at).toLocaleDateString()}
          </Typography>
          {data.review.git_branch && (
            <Typography variant="caption" color="text.secondary">
              Branch: {data.review.git_branch}
            </Typography>
          )}
          {data.review.git_commit_hash && (
            <Typography variant="caption" color="text.secondary">
              Commit: {data.review.git_commit_hash.substring(0, 7)}
            </Typography>
          )}
        </Box>
      </Paper>

      {/* Document Tabs */}
      <Paper sx={{ mb: 3 }}>
        <Tabs
          value={activeTab}
          onChange={(_, value) => setActiveTab(value)}
          variant="fullWidth"
        >
          <Tab label="Requirements" value="requirements" />
          <Tab label="Technical Design" value="technical_design" />
          <Tab label="Implementation Plan" value="implementation_plan" />
        </Tabs>
      </Paper>

      {/* Document Content */}
      <Paper sx={{ p: 3 }}>
        <Typography variant="h6" sx={{ mb: 2 }}>
          {DOCUMENT_LABELS[activeTab]}
        </Typography>
        <Divider sx={{ mb: 3 }} />

        <Box
          sx={{
            '& h1, & h2, & h3, & h4, & h5, & h6': {
              mt: 3,
              mb: 1.5,
            },
            '& p': {
              mb: 1.5,
              lineHeight: 1.7,
            },
            '& ul, & ol': {
              pl: 3,
              mb: 1.5,
            },
            '& li': {
              mb: 0.5,
            },
            '& code': {
              backgroundColor: 'rgba(0, 0, 0, 0.04)',
              px: 0.5,
              py: 0.25,
              borderRadius: 0.5,
              fontSize: '0.875em',
            },
            '& pre': {
              mb: 2,
            },
            '& blockquote': {
              borderLeft: '4px solid',
              borderColor: 'primary.main',
              pl: 2,
              ml: 0,
              my: 2,
              fontStyle: 'italic',
            },
            '& table': {
              width: '100%',
              borderCollapse: 'collapse',
              mb: 2,
            },
            '& th, & td': {
              border: '1px solid',
              borderColor: 'divider',
              p: 1,
              textAlign: 'left',
            },
            '& th': {
              backgroundColor: 'action.hover',
            },
            '& a': {
              color: '#00d5ff',
              textDecoration: 'none',
              '&:hover': {
                textDecoration: 'underline',
              },
              '&:visited': {
                color: '#00d5ff',
              },
            },
          }}
        >
          <ReactMarkdown
            remarkPlugins={[remarkGfm]}
            components={{
              code({ node, inline, className, children, ...props }: any) {
                const match = /language-(\w+)/.exec(className || '')
                return !inline && match ? (
                  <SyntaxHighlighter
                    style={oneLight}
                    language={normalizeSyntaxLanguage(match[1])}
                    PreTag="div"
                    {...props}
                  >
                    {String(children).replace(/\n$/, '')}
                  </SyntaxHighlighter>
                ) : (
                  <code className={className} {...props}>
                    {children}
                  </code>
                )
              },
            }}
          >
            {getDocumentContent(activeTab) || '*No content available*'}
          </ReactMarkdown>
        </Box>
      </Paper>
    </Container>
  )
}
