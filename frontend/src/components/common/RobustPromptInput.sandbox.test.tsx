import { useState } from 'react'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import RobustPromptInput from './RobustPromptInput'

// Org members are read through React Query; this test doesn't exercise them.
vi.mock('../../services/orgService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/orgService')>()),
  useOrganizationMembers: () => ({ data: undefined, isLoading: false }),
}));
vi.mock('../../hooks/usePromptHistory', () => ({
  usePromptHistory: () => {
    const [draft, setDraft] = useState('')
    return {
      draft,
      setDraft,
      saveToHistory: vi.fn(),
      markAsSent: vi.fn(),
      markAsFailed: vi.fn(),
      updateContent: vi.fn(),
      updateDeliveryMode: vi.fn(),
      removeFromQueue: vi.fn(),
      reorderQueue: vi.fn(),
      pendingPrompts: [],
      failedPrompts: [],
      clearDraft: vi.fn(),
    }
  },
}))

vi.mock('./useSandboxComposerSuggestions', () => ({
  useSandboxComposerSuggestions: () => ({
    items: [{
      id: 'file:file:.test/e2e-k3s.sh',
      kind: 'file',
      entry: { path: '.test/e2e-k3s.sh', kind: 'file' },
    }],
    loading: false,
    error: false,
  }),
}))

describe('RobustPromptInput sandbox file tokens', () => {
  it('turns an @ file selection into a rich token on Enter', async () => {
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        enableSandboxCompletions
      />,
    )
    const editor = screen.getByRole('textbox')
    editor.textContent = '@e2e-k3'
    const selection = window.getSelection()!
    const range = document.createRange()
    range.selectNodeContents(editor)
    range.collapse(false)
    selection.removeAllRanges()
    selection.addRange(range)
    fireEvent.focus(editor)
    fireEvent.input(editor)

    expect(await screen.findByRole('option', { name: /e2e-k3s\.sh/ })).toBeInTheDocument()
    fireEvent.keyDown(editor, { key: 'Enter' })

    await waitFor(() => {
      expect(editor.querySelector('[data-workspace-file-source]')).toHaveAttribute(
        'data-workspace-file-source',
        '[e2e-k3s.sh](.test/e2e-k3s.sh)',
      )
    })
    expect(editor).toHaveTextContent('e2e-k3s.sh')
    expect(editor).not.toHaveTextContent('[e2e-k3s.sh]')
  })
})

describe('RobustPromptInput composer height', () => {
  it('starts short and grows with the draft up to its cap', async () => {
    render(<RobustPromptInput sessionId="ses_grow" onSend={vi.fn()} enableSandboxCompletions />)
    const editor = screen.getByRole('textbox')

    // Two lines by default rather than a tall empty box.
    expect(getComputedStyle(editor).minHeight).toBe('44px')

    let scrollHeight = 96
    Object.defineProperty(editor, 'scrollHeight', { configurable: true, get: () => scrollHeight })
    editor.textContent = 'line one\nline two\nline three\nline four'
    fireEvent.input(editor)
    await waitFor(() => expect(editor.style.height).toBe('96px'))

    scrollHeight = 900
    editor.textContent += '\nmore'
    fireEvent.input(editor)
    await waitFor(() => expect(editor.style.height).toBe('200px'))
  })
})
