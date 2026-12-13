import { lazy } from 'react'
import type { ComponentType, ReactNode } from 'react'
import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import type { IApplicationRoute } from '../../router'

vi.mock('../../contexts/all', () => ({
  default: ({ children }: { children: ReactNode }) => children,
}))

vi.mock('../../pages/Layout', () => ({
  default: ({ children }: { children: ReactNode }) => (
    <div data-testid="layout">Application navigation{children}</div>
  ),
}))

import AppShell from './AppShell'

describe('AppShell', () => {
  it('keeps the layout mounted while a lazy page loads', async () => {
    let showPage: (module: { default: ComponentType }) => void = () => {}
    const Page = lazy(() => new Promise<{ default: ComponentType }>((resolve) => {
      showPage = resolve
    }))
    const appRoute = {
      render: () => <Page />,
      meta: {},
      name: 'test',
      path: '/test',
    } as IApplicationRoute

    render(<AppShell appRoute={appRoute} />)

    expect(screen.getByTestId('layout')).toHaveTextContent('Application navigation')
    expect(screen.getByRole('progressbar')).toBeInTheDocument()

    showPage({ default: () => <div>Loaded page</div> })

    expect(await screen.findByText('Loaded page')).toBeInTheDocument()
    expect(screen.getByTestId('layout')).toHaveTextContent('Application navigation')
  })
})
