import { Suspense } from 'react'

import type { IApplicationRoute } from '../../router'
import AllContextProvider from '../../contexts/all'
import useAccount from '../../hooks/useAccount'
import Layout from '../../pages/Layout'
import PageLoader from '../widgets/PageLoader'

export default function AppShell({ appRoute }: { appRoute: IApplicationRoute }) {
  return (
    <AllContextProvider appRoute={appRoute}>
      <Layout>
        <RouteContent appRoute={appRoute} />
      </Layout>
    </AllContextProvider>
  )
}

// Hold the route until the account check finishes so pages don't render a
// signed-out or empty state first, and only one loader is shown.
function RouteContent({ appRoute }: { appRoute: IApplicationRoute }) {
  const account = useAccount()
  if (!account.initialized) return <PageLoader fill />
  return (
    <Suspense fallback={<PageLoader fill />}>
      {appRoute.render()}
    </Suspense>
  )
}
