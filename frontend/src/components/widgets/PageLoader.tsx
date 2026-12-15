import { FC } from 'react'
import Box from '@mui/material/Box'
import CircularProgress, { CircularProgressProps } from '@mui/material/CircularProgress'
import Typography from '@mui/material/Typography'

interface PageLoaderProps {
  message?: string
  // minHeight controls how much vertical space the loader claims. Default is
  // tall enough to feel centered on a typical detail page; pass a smaller value
  // for use inside a tab.
  minHeight?: number | string
  // fill takes the full height of the container (shell/route fallbacks).
  fill?: boolean
  // Use 'inherit' only above ThemeProvider, where 'primary' is MUI's default blue.
  color?: CircularProgressProps['color']
}

// Shared loader for route, page and tab initial loads. Inline/button spinners
// stay as plain CircularProgress.
const PageLoader: FC<PageLoaderProps> = ({ message, minHeight = '60vh', fill = false, color = 'primary' }) => {
  return (
    <Box
      role="status"
      aria-label={message || 'Loading'}
      sx={{
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        justifyContent: 'center',
        gap: 2,
        ...(fill ? { height: '100%', minHeight: '100%', flex: 1 } : { minHeight }),
        width: '100%',
      }}
    >
      <CircularProgress
        size={36}
        thickness={4}
        color={color}
        aria-hidden
        sx={{
          '@media (prefers-reduced-motion: reduce)': {
            animationDuration: '4s',
            '& .MuiCircularProgress-circle': { animation: 'none', strokeDasharray: '80px, 200px' },
          },
        }}
      />
      {message && (
        <Typography variant="body2" color="text.secondary">
          {message}
        </Typography>
      )}
    </Box>
  )
}

export default PageLoader
