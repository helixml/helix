import { lazy } from 'react'
import type { ComponentType, ReactNode } from 'react'
import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { IApplicationRoute } from '../../router'

const account = vi.hoisted(() => ({ initialized: true }))

vi.mock('../../contexts/all', () => ({
  default: ({ children }: { children: ReactNode }) => children,
}))

vi.mock('../../hooks/useAccount', () => ({
  default: () => account,
}))

vi.mock('../../pages/Layout', () => ({
  default: ({ children }: { children: ReactNode }) => (
    <div data-testid="layout">Application navigation{children}</div>
  ),
}))

import AppShell from './AppShell'

const routeRendering = (render: () => ReactNode) => ({
  render,
  meta: {},
  name: 'test',
  path: '/test',
}) as IApplicationRoute

describe('AppShell', () => {
  beforeEach(() => {
    account.initialized = true
  })

  it('keeps the layout mounted while a lazy page loads', async () => {
    let showPage: (module: { default: ComponentType }) => void = () => {}
    const Page = lazy(() => new Promise<{ default: ComponentType }>((resolve) => {
      showPage = resolve
    }))

    render(<AppShell appRoute={routeRendering(() => <Page />)} />)

    expect(screen.getByTestId('layout')).toHaveTextContent('Application navigation')
    expect(screen.getAllByRole('status')).toHaveLength(1)

    showPage({ default: () => <div>Loaded page</div> })

    expect(await screen.findByText('Loaded page')).toBeInTheDocument()
    expect(screen.getByTestId('layout')).toHaveTextContent('Application navigation')
  })

  it('shows one loader and holds the page until the account check finishes', () => {
    account.initialized = false

    const { rerender } = render(<AppShell appRoute={routeRendering(() => <div>No projects yet</div>)} />)

    expect(screen.getAllByRole('status')).toHaveLength(1)
    expect(screen.queryByText('No projects yet')).not.toBeInTheDocument()

    account.initialized = true
    rerender(<AppShell appRoute={routeRendering(() => <div>No projects yet</div>)} />)

    expect(screen.getByText('No projects yet')).toBeInTheDocument()
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })
})
