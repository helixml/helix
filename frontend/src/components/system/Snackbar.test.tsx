import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { createTheme, ThemeProvider } from '@mui/material/styles'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { ISnackbarData, SnackbarContext } from '../../contexts/snackbar'
import Snackbar from './Snackbar'

const notifications: ISnackbarData[] = [
  { id: 'older', message: 'Upload started', severity: 'info' },
  { id: 'newest', message: 'Settings saved', severity: 'success' },
]

function snackbarTree(items: ISnackbarData[], dismissSnackbar: (id: string) => void) {
  return (
    <ThemeProvider theme={createTheme({ palette: { mode: 'dark' } })}>
      <SnackbarContext.Provider
        value={{
          snackbars: items,
          setSnackbar: vi.fn(),
          dismissSnackbar,
        }}
      >
        <Snackbar />
      </SnackbarContext.Provider>
    </ThemeProvider>
  )
}

function renderSnackbar(items = notifications) {
  const dismissSnackbar = vi.fn()
  const result = render(snackbarTree(items, dismissSnackbar))
  return Object.assign(dismissSnackbar, {
    rerenderWith: (next: ISnackbarData[]) => result.rerender(snackbarTree(next, dismissSnackbar)),
  })
}

afterEach(() => {
  vi.useRealTimers()
})

describe('Snackbar', () => {
  it('layers notifications in the bottom-left with the newest on top', () => {
    renderSnackbar()

    const region = screen.getByLabelText('Notifications')
    const cards = within(region).getAllByRole('status')
    expect(region).toHaveAttribute('data-expanded', 'false')
    expect(cards[0]).toHaveAttribute('data-notification-id', 'older')
    expect(cards[1]).toHaveAttribute('data-notification-id', 'newest')
    expect(cards[1]).toHaveAttribute('data-stack-index', '1')
  })

  it('renders on <body>, outside the fixed #root shell, so dialogs cannot cover it', () => {
    renderSnackbar()

    expect(screen.getByLabelText('Notifications').parentElement).toBe(document.body)
  })

  it('expands the stack for inspection on hover', () => {
    renderSnackbar()

    const region = screen.getByLabelText('Notifications')
    fireEvent.mouseEnter(region)

    expect(region).toHaveAttribute('data-expanded', 'true')
    expect(screen.getByText('Upload started')).toBeVisible()
    expect(screen.getByText('Settings saved')).toBeVisible()
  })

  it('dismisses an individual notification', () => {
    const dismissSnackbar = renderSnackbar()

    fireEvent.click(screen.getByRole('button', {
      name: 'Dismiss notification: Upload started',
    }))

    expect(dismissSnackbar).toHaveBeenCalledWith('older')
  })

  it('uses an alert role for urgent notifications', () => {
    renderSnackbar([
      { id: 'error', message: 'Save failed', severity: 'error' },
    ])

    expect(screen.getByRole('alert')).toHaveTextContent('Save failed')
  })

  it('auto-hides non-error notifications', () => {
    vi.useFakeTimers()
    const dismissSnackbar = renderSnackbar([
      { id: 'success', message: 'Task marked done', severity: 'success' },
      { id: 'info', message: 'Upload started', severity: 'info' },
      { id: 'warning', message: 'Disk nearly full', severity: 'warning' },
    ])

    act(() => { vi.advanceTimersByTime(10000) })

    expect(dismissSnackbar).toHaveBeenCalledWith('success')
    expect(dismissSnackbar).toHaveBeenCalledWith('info')
    expect(dismissSnackbar).toHaveBeenCalledWith('warning')
  })

  it('keeps error notifications until dismissed', () => {
    vi.useFakeTimers()
    const dismissSnackbar = renderSnackbar([
      { id: 'error', message: 'Save failed', severity: 'error' },
    ])

    act(() => { vi.advanceTimersByTime(60000) })

    expect(dismissSnackbar).not.toHaveBeenCalled()
    expect(screen.getByRole('alert')).toHaveTextContent('Save failed')
  })

  it('resumes auto-hide for new notifications after the stack empties while hovered', () => {
    vi.useFakeTimers()
    const dismissSnackbar = renderSnackbar([
      { id: 'first', message: 'First', severity: 'success' },
    ])

    // Hover, then the stack empties under the pointer: no mouseleave fires.
    fireEvent.mouseEnter(screen.getByLabelText('Notifications'))
    dismissSnackbar.rerenderWith([])
    dismissSnackbar.rerenderWith([
      { id: 'second', message: 'Task marked done', severity: 'success' },
    ])

    expect(screen.getByLabelText('Notifications')).toHaveAttribute('data-expanded', 'false')
    act(() => { vi.advanceTimersByTime(10000) })
    expect(dismissSnackbar).toHaveBeenCalledWith('second')
  })
})
