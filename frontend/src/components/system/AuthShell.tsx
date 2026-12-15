import { Suspense } from 'react'
import type { IApplicationRoute } from '../../router'
import CssBaseline from '@mui/material/CssBaseline'
import { AccountContextProvider } from '../../contexts/account'
import { LoadingContextProvider } from '../../contexts/loading'
import { RouterContextProvider } from '../../contexts/router'
import { SnackbarContextProvider } from '../../contexts/snackbar'
import { ThemeProviderWrapper } from '../../contexts/theme'
import useLicenseGate from '../../hooks/useLicenseGate'
import { LicenseKeyPrompt } from '../LicenseKeyPrompt'
import GlobalLoading from './GlobalLoading'
import PageLoader from '../widgets/PageLoader'
import Snackbar from './Snackbar'

export default function AuthShell({ appRoute }: { appRoute: IApplicationRoute }) {
  return (
    <RouterContextProvider appRoute={appRoute}>
      <SnackbarContextProvider>
        <LoadingContextProvider>
          <ThemeProviderWrapper>
            <CssBaseline />
            <AccountContextProvider>
              <AuthContent appRoute={appRoute} />
            </AccountContextProvider>
          </ThemeProviderWrapper>
        </LoadingContextProvider>
      </SnackbarContextProvider>
    </RouterContextProvider>
  )
}

function AuthContent({ appRoute }: { appRoute: IApplicationRoute }) {
  const { required: licenseRequired, gracePeriodExpired } = useLicenseGate()

  return (
    <>
      <Suspense fallback={<PageLoader minHeight="100vh" />}>
        {appRoute.render()}
      </Suspense>
      <Snackbar />
      <GlobalLoading />
      {licenseRequired && <LicenseKeyPrompt gracePeriodExpired={gracePeriodExpired} />}
    </>
  )
}
