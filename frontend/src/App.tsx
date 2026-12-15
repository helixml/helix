import React, { Suspense } from 'react'
import { RouterProvider } from 'react-router5'
import router, { useApplicationRoute } from './router'
import {
  QueryClient,
  QueryClientProvider,
} from '@tanstack/react-query'
import AuthShell from './components/system/AuthShell'
import PageLoader from './components/widgets/PageLoader'
import useAnalyticsInit from './hooks/useAnalyticsInit'
import { startOrgBotChatStartupReads } from './utils/orgBotStartup'

const AppShell = React.lazy(() => import('./components/system/AppShell'))

// A cold Org Bot chat link starts its identity and bot reads before React
// mounts anything.
startOrgBotChatStartupReads(window.location.pathname)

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
    <Suspense fallback={<PageLoader minHeight="100vh" color="inherit" />}>
      {appRoute.meta.auth
        ? <AuthShell appRoute={appRoute} />
        : <AppShell appRoute={appRoute} />}
    </Suspense>
  )
}

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <AppInner />
    </QueryClientProvider>
  )
}
