import { render, screen, waitFor } from '@testing-library/react'
import type { ReactElement, ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

const state = vi.hoisted(() => ({
  route: {
    meta: { auth: true },
    render: () => <div>Login page</div>,
  } as { meta: Record<string, unknown>, render: () => ReactElement },
}))

vi.mock('react-router5', () => ({
  RouterProvider: ({ children }: { children: ReactNode }) => children,
}))

vi.mock('./router', () => ({
  default: {},
  useApplicationRoute: () => state.route,
}))

vi.mock('./hooks/useAnalyticsInit', () => ({ default: vi.fn() }))

vi.mock('./components/system/AuthShell', () => ({
  default: ({ appRoute }: { appRoute: typeof state.route }) => (
    <div data-testid="auth-shell">{appRoute.render()}</div>
  ),
}))

vi.mock('./components/system/AppShell', () => ({
  default: ({ appRoute }: { appRoute: typeof state.route }) => (
    <div data-testid="app-shell">{appRoute.render()}</div>
  ),
}))

import App from './App'

describe('App route shells', () => {
  beforeEach(() => {
    state.route = {
      meta: { auth: true },
      render: () => <div>Login page</div>,
    }
  })

  it('shows visible progress while the application shell loads', async () => {
    state.route = {
      meta: {},
      render: () => <div>Application page</div>,
    }

    render(<App />)

    const loading = screen.getByRole('status', { name: 'Loading' })
    expect(loading).toBeVisible()
    expect(screen.getByRole('progressbar')).toBeVisible()
    expect(await screen.findByTestId('app-shell')).toBeInTheDocument()
  })

  it('keeps auth routes out of the application shell', async () => {
    render(<App />)

    expect(await screen.findByTestId('auth-shell')).toHaveTextContent('Login page')
    expect(screen.queryByTestId('app-shell')).not.toBeInTheDocument()
  })

  it('keeps auth route transitions in the auth shell', async () => {
    const result = render(<App />)
    await screen.findByText('Login page')

    state.route = {
      meta: { auth: true },
      render: () => <div>Password reset page</div>,
    }
    result.rerender(<App />)

    expect(await screen.findByTestId('auth-shell')).toHaveTextContent('Password reset page')
    expect(screen.queryByTestId('app-shell')).not.toBeInTheDocument()
  })

  it('switches from the auth shell to the application shell', async () => {
    const result = render(<App />)
    await screen.findByTestId('auth-shell')

    state.route = {
      meta: {},
      render: () => <div>Application page</div>,
    }
    result.rerender(<App />)

    await waitFor(() => {
      expect(screen.getByTestId('app-shell')).toHaveTextContent('Application page')
    })
    expect(screen.queryByTestId('auth-shell')).not.toBeInTheDocument()
  })
})
