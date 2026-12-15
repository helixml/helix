import React, { Suspense } from 'react'
import CircularProgress from '@mui/material/CircularProgress'
import { RouterProvider } from 'react-router5'
import router, { useApplicationRoute } from './router'
import {
  QueryClient,
  QueryClientProvider,
} from '@tanstack/react-query'
import AuthShell from './components/system/AuthShell'
import useAnalyticsInit from './hooks/useAnalyticsInit'
import { startOrgBotChatStartupReads } from './utils/orgBotStartup'

const loadAppShell = () => import('./components/system/AppShell')
const AppShell = React.lazy(loadAppShell)

// A cold Org Bot chat link starts its identity and bot reads, and fetches the
// chunks the chat needs, before React mounts anything.
startOrgBotChatStartupReads(window.location.pathname, () => {
  void loadAppShell()
  void import('./pages/OrgBotSessionResolver')
  void import('./pages/Session')
})

// Create a client
const queryClient = new QueryClient()

function AppInner() {
  useAnalyticsInit()
  return (
    <RouterProvider router={router}>
      <ApplicationRoute />
    </RouterProvider>
  )
}

function ApplicationRoute() {
  const appRoute = useApplicationRoute()

  return (
    <Suspense fallback={<RouteLoading />}>
      {appRoute.meta.auth
        ? <AuthShell appRoute={appRoute} />
        : <AppShell appRoute={appRoute} />}
    </Suspense>
  )
}

function RouteLoading() {
  return (
    <div
      role="status"
      aria-label="Loading"
      style={{
        position: 'fixed',
        inset: 0,
        background: 'inherit',
        color: 'inherit',
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'center',
      }}
    >
      <CircularProgress color="inherit" size={28} />
    </div>
  )
}

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <AppInner />
    </QueryClientProvider>
  )
}
