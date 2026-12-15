import React from 'react'
import Box from '@mui/material/Box'
import { alpha } from '@mui/material/styles'

import { LoadingContext } from '../../contexts/loading'
import PageLoader from '../widgets/PageLoader'

// Blocking overlay for explicit user actions that set LoadingContext.
const GlobalLoading: React.FC<{ title?: string }> = ({ title = 'Loading…' }) => {
  const loadingContext = React.useContext(LoadingContext)

  if (!loadingContext.loading) return null

  return (
    <Box
      aria-busy="true"
      sx={{
        position: 'fixed',
        inset: 0,
        zIndex: 10000,
        display: 'flex',
        backgroundColor: (theme) => alpha(theme.palette.background.default, 0.85),
      }}
    >
      <PageLoader fill message={title} />
    </Box>
  )
}

export default GlobalLoading
