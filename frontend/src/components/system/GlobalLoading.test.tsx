import { render, screen } from '@testing-library/react'
import { ThemeProvider, createTheme } from '@mui/material/styles'
import { describe, expect, it } from 'vitest'

import { LoadingContext } from '../../contexts/loading'
import GlobalLoading from './GlobalLoading'

const renderOverlay = (loading: boolean) => render(
  <ThemeProvider theme={createTheme({ palette: { mode: 'dark', background: { default: '#121214' } } })}>
    <LoadingContext.Provider value={{ loading, setLoading: () => {} }}>
      <GlobalLoading />
    </LoadingContext.Provider>
  </ThemeProvider>,
)

describe('GlobalLoading', () => {
  it('renders nothing when idle', () => {
    renderOverlay(false)
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })

  it('shows a single status over a theme-coloured backdrop', () => {
    renderOverlay(true)

    const status = screen.getByRole('status', { name: 'Loading…' })
    expect(screen.getAllByRole('status')).toHaveLength(1)
    expect(screen.getByText('Loading…')).toBeVisible()

    const backdrop = status.parentElement as HTMLElement
    const background = getComputedStyle(backdrop).backgroundColor
    expect(background).not.toMatch(/255,\s*255,\s*255/)
    expect(background).toMatch(/18,\s*18,\s*20/)
  })
})
