import React, { useContext, useEffect } from 'react'
import {
  AppsContext,
  IAppsContext,
} from '../contexts/apps'

// Simple hook that returns the apps context value
export const useApps = (): IAppsContext => {
  const apps = useContext(AppsContext)
  const loadScope = apps.loadScope

  useEffect(() => {
    if (!loadScope) return
    void apps.ensureAppsLoaded()
  }, [loadScope])

  return apps
}

export default useApps
