import { Suspense } from 'react'
import Box from '@mui/material/Box'
import CircularProgress from '@mui/material/CircularProgress'

import type { IApplicationRoute } from '../../router'
import AllContextProvider from '../../contexts/all'
import Layout from '../../pages/Layout'

export default function AppShell({ appRoute }: { appRoute: IApplicationRoute }) {
  return (
    <AllContextProvider appRoute={appRoute}>
      <Layout>
        <Suspense fallback={<PageLoading />}>
          {appRoute.render()}
        </Suspense>
      </Layout>
    </AllContextProvider>
  )
}

function PageLoading() {
  return (
    <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'center', height: '100%' }}>
      <CircularProgress size={28} />
    </Box>
  )
}
