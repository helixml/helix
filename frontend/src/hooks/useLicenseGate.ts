import { useEffect, useState } from 'react'

import useAccount from './useAccount'

export default function useLicenseGate() {
  const account = useAccount()
  const [gracePeriodExpired, setGracePeriodExpired] = useState(false)
  const required = account.serverConfig?.edition !== 'mac-desktop'
    && Boolean((account.license && !account.license.valid)
      || account.serverConfig?.deployment_id === 'unknown')
  const signedIn = Boolean(account.user)

  useEffect(() => {
    if (!required) {
      setGracePeriodExpired(false)
      return
    }
    if (!signedIn || gracePeriodExpired) return

    const timer = setTimeout(() => setGracePeriodExpired(true), 5 * 1000)
    return () => clearTimeout(timer)
  }, [required, signedIn, gracePeriodExpired])

  return { required, gracePeriodExpired }
}
