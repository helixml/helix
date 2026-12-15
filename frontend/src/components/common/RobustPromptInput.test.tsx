import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { act, render, fireEvent, waitFor, screen } from '@testing-library/react'
import { PromptHistoryEntry } from '../../hooks/usePromptHistory'
import RobustPromptInput from './RobustPromptInput'
import { buildWorkspaceReviewComment } from '../workspace-inspector/workspaceReviewComments'
import { QUEUE_DISPATCH_GRACE_MS } from '../../utils/promptQueueVisibility'

const updateDeliveryMode = vi.fn()
const saveToHistory = vi.fn()
const clearDraft = vi.fn()
const setDraft = vi.fn()
let draft = ''

let pendingPrompts: PromptHistoryEntry[] = []

// Org members are read through React Query; this test doesn't exercise them.
vi.mock('../../services/orgService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/orgService')>()),
  useOrganizationMembers: () => ({ data: undefined, isLoading: false }),
}));
vi.mock('../../hooks/usePromptHistory', async () => {
  const actual = await vi.importActual<typeof import('../../hooks/usePromptHistory')>(
    '../../hooks/usePromptHistory'
  )
  return {
    ...actual,
    usePromptHistory: () => ({
      draft,
      setDraft,
      saveToHistory,
      markAsSent: vi.fn(),
      markAsFailed: vi.fn(),
      updateContent: vi.fn(),
      updateDeliveryMode,
      removeFromQueue: vi.fn(),
      reorderQueue: vi.fn(),
      pendingPrompts,
      failedPrompts: [],
      clearDraft,
    }),
  }
})

beforeEach(() => {
  draft = ''
})

vi.mock('./useSandboxComposerSuggestions', () => {
  return {
    useSandboxComposerSuggestions: () => ({ items: [], loading: false, error: false }),
  }
})

const mkEntry = (id: string, ts: number, overrides: Partial<PromptHistoryEntry> = {}): PromptHistoryEntry => ({
  id,
  content: `msg ${id}`,
  timestamp: ts,
  status: 'pending',
  interrupt: false,
  ...overrides,
})

describe('RobustPromptInput responsive actions', () => {
  it('collapses leading actions when the composer is narrow', async () => {
    const bounds = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      width: 320,
      height: 0,
      top: 0,
      right: 320,
      bottom: 0,
      left: 0,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    })

    try {
      render(
        <RobustPromptInput
          sessionId="ses_test"
          onSend={vi.fn()}
          leadingActions={<button type="button">Agent controls</button>}
        />,
      )

      const settings = await screen.findByRole('button', { name: 'Execution settings' })
      expect(screen.queryByRole('button', { name: 'Agent controls' })).not.toBeInTheDocument()

      fireEvent.click(settings)
      expect(screen.getByRole('button', { name: 'Agent controls' })).toBeInTheDocument()
    } finally {
      bounds.mockRestore()
    }
  })
})

describe('RobustPromptInput autofocus', () => {
  it('returns focus to the composer when the selected session changes', async () => {
    const view = render(
      <>
        <button type="button">Outside</button>
        <RobustPromptInput sessionId="ses_one" onSend={vi.fn()} autoFocus />
      </>,
    )

    const composer = view.container.querySelector('textarea')
    expect(composer).toBeTruthy()
    await waitFor(() => expect(composer).toHaveFocus())

    act(() => screen.getByRole('button', { name: 'Outside' }).focus())
    expect(screen.getByRole('button', { name: 'Outside' })).toHaveFocus()

    view.rerender(
      <>
        <button type="button">Outside</button>
        <RobustPromptInput sessionId="ses_two" onSend={vi.fn()} autoFocus />
      </>,
    )

    await waitFor(() => expect(view.container.querySelector('textarea')).toHaveFocus())
  })
})

describe('RobustPromptInput direct send', () => {
  beforeEach(() => {
    clearDraft.mockClear()
    setDraft.mockClear()
  })

  it('clears before the send finishes and restores the draft when it is refused', async () => {
    draft = 'Some really good barbecue chefs'
    let finishSend: (sent: boolean) => void = () => {}
    const onSend = vi.fn(() => new Promise<boolean>((resolve) => {
      finishSend = resolve
    }))
    render(
      <RobustPromptInput
        sessionId="ses_test"
        sendMode="direct"
        onSend={onSend}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))

    expect(onSend).toHaveBeenCalledWith('Some really good barbecue chefs', true, [])
    expect(clearDraft).toHaveBeenCalledTimes(1)
    expect(setDraft).not.toHaveBeenCalled()

    finishSend(false)
    await waitFor(() => expect(setDraft).toHaveBeenCalledWith('Some really good barbecue chefs'))
  })

  it('restores the draft when sending throws', async () => {
    draft = 'Try this again'
    const error = new Error('send failed')
    const errorLog = vi.spyOn(console, 'error').mockImplementation(() => {})
    render(
      <RobustPromptInput
        sessionId="ses_test"
        sendMode="direct"
        onSend={vi.fn().mockRejectedValue(error)}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))

    await waitFor(() => expect(setDraft).toHaveBeenCalledWith('Try this again'))
    expect(errorLog).toHaveBeenCalledWith('Failed to send prompt:', error)
    errorLog.mockRestore()
  })
})

describe('RobustPromptInput empty-Enter escalates the oldest queued message', () => {
  beforeEach(() => {
    updateDeliveryMode.mockClear()
    saveToHistory.mockClear()
    clearDraft.mockClear()
    pendingPrompts = []
  })

  const renderInput = (props: Partial<React.ComponentProps<typeof RobustPromptInput>> = {}) =>
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        {...props}
      />
    )

  const pressEnter = (container: HTMLElement, init: Partial<KeyboardEventInit> = {}) => {
    const textarea = container.querySelector('textarea[data-prompt-input], textarea')
    expect(textarea).toBeTruthy()
    fireEvent.keyDown(textarea!, { key: 'Enter', shiftKey: false, ...init })
  }

  it('escalates the lowest-timestamp (oldest) queue-mode entry to interrupt when the agent cannot steer', () => {
    pendingPrompts = [
      mkEntry('a', 1000),
      mkEntry('b', 3000),
      mkEntry('c', 2000),
    ]
    const { container } = renderInput()
    pressEnter(container)
    expect(updateDeliveryMode).toHaveBeenCalledTimes(1)
    expect(updateDeliveryMode).toHaveBeenCalledWith('a', 'interrupt')
    expect(saveToHistory).not.toHaveBeenCalled()
  })

  it('escalates to steer when the agent can steer, and to interrupt with Ctrl+Enter', () => {
    pendingPrompts = [mkEntry('a', 1000)]
    const backend = { specTaskId: 'task_1', projectId: 'prj_1', apiClient: {} as any, steeringSupported: true }
    const { container, unmount } = renderInput(backend)
    pressEnter(container)
    expect(updateDeliveryMode).toHaveBeenCalledWith('a', 'steer')
    unmount()

    updateDeliveryMode.mockClear()
    const second = renderInput(backend)
    pressEnter(second.container, { ctrlKey: true })
    expect(updateDeliveryMode).toHaveBeenCalledWith('a', 'interrupt')
  })

  it('skips entries already steering or interrupting', () => {
    pendingPrompts = [
      mkEntry('a', 5000, { interrupt: true }),
      mkEntry('s', 500, { steer: true }),
      mkEntry('b', 1000),
    ]
    const { container } = renderInput()
    pressEnter(container)
    expect(updateDeliveryMode).toHaveBeenCalledWith('b', 'interrupt')
  })

  it('skips deleted (tombstoned) entries', () => {
    pendingPrompts = [
      mkEntry('a', 5000, { deleted: true }),
      mkEntry('b', 1000),
    ]
    const { container } = renderInput()
    pressEnter(container)
    expect(updateDeliveryMode).toHaveBeenCalledWith('b', 'interrupt')
  })

  it('is a silent no-op when there are no eligible entries', () => {
    pendingPrompts = [mkEntry('a', 1000, { interrupt: true })]
    const { container } = renderInput()
    pressEnter(container)
    expect(updateDeliveryMode).not.toHaveBeenCalled()
    expect(saveToHistory).not.toHaveBeenCalled()
  })

  it('is a silent no-op when the queue is empty', () => {
    pendingPrompts = []
    const { container } = renderInput()
    pressEnter(container)
    expect(updateDeliveryMode).not.toHaveBeenCalled()
    expect(saveToHistory).not.toHaveBeenCalled()
  })

})

describe('RobustPromptInput keys while the agent is working', () => {
  beforeEach(() => {
    saveToHistory.mockClear()
    pendingPrompts = []
    draft = 'change of plan'
  })

  const backend = { specTaskId: 'task_1', projectId: 'prj_1', apiClient: {} as any }

  const renderBusy = (props: Partial<React.ComponentProps<typeof RobustPromptInput>> = {}) =>
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        isAgentBusy
        onCancel={vi.fn()}
        {...backend}
        {...props}
      />
    )

  const textarea = () => screen.getByPlaceholderText('Send message to agent...')

  it('Enter steers, Tab queues and Ctrl+Enter interrupts when the agent can steer', () => {
    renderBusy({ steeringSupported: true })
    fireEvent.keyDown(textarea(), { key: 'Enter' })
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'steer')
    fireEvent.keyDown(textarea(), { key: 'Tab' })
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'queue')
    fireEvent.keyDown(textarea(), { key: 'Enter', ctrlKey: true })
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'interrupt')
  })

  it('Enter queues when the agent cannot steer, and the hint says so', () => {
    renderBusy({ steeringSupported: false })
    expect(screen.getByTestId('composer-delivery-hint')).toHaveAttribute('aria-label', 'Enter will queue')
    fireEvent.keyDown(textarea(), { key: 'Enter' })
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'queue')
  })

  it('never steers without the backend queue, even if the agent could', () => {
    render(
      <RobustPromptInput sessionId="ses_test" onSend={vi.fn()} isAgentBusy onCancel={vi.fn()} steeringSupported />
    )
    expect(screen.getByTestId('composer-delivery-hint')).toHaveAttribute('aria-label', 'Enter will queue')
    fireEvent.keyDown(textarea(), { key: 'Enter' })
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'queue')
  })

  it('shows what Enter does and keeps a send button beside Stop', () => {
    renderBusy({ steeringSupported: true })
    expect(screen.getByTestId('composer-delivery-hint')).toHaveAttribute('aria-label', 'Enter will steer')
    fireEvent.click(screen.getByRole('button', { name: 'Steer message' }))
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'steer')
    expect(screen.getByRole('button', { name: 'Stop generation' })).toBeInTheDocument()
  })

  it('leaves Tab alone when there is nothing to send', () => {
    draft = ''
    renderBusy({ steeringSupported: true })
    fireEvent.keyDown(textarea(), { key: 'Tab' })
    expect(saveToHistory).not.toHaveBeenCalled()
  })

  it('hides the hint and sends plainly when the agent is idle', () => {
    render(<RobustPromptInput sessionId="ses_test" onSend={vi.fn()} {...backend} steeringSupported />)
    expect(screen.queryByTestId('composer-delivery-hint')).not.toBeInTheDocument()
    fireEvent.keyDown(textarea(), { key: 'Enter' })
    expect(saveToHistory).toHaveBeenLastCalledWith('change of plan', 'queue')
  })
})

// Regression for 53b336e01: the client-side queue pump was deleted, so any
// composer without a spec_task_id (project Project Desktop, org-worker chat)
// silently parked messages as "saved locally" and never dispatched them. The
// pump must run when backend queue processing is NOT enabled, and must stay
// out of the way when it is (spec tasks).
describe('RobustPromptInput client-side queue pump', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    saveToHistory.mockClear()
    pendingPrompts = []
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('dispatches a pending message via onSend when there is no spec task', async () => {
    pendingPrompts = [mkEntry('a', 1000, { content: 'hello worker' })]
    const onSend = vi.fn().mockResolvedValue(undefined)
    render(
      <RobustPromptInput sessionId="ses_test" projectId="prj_1" onSend={onSend} />
    )
    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(onSend).toHaveBeenCalledWith('hello worker', false)
  })

  it('does NOT pump the queue when the backend queue is enabled (spec task)', async () => {
    pendingPrompts = [mkEntry('a', 1000)]
    const onSend = vi.fn().mockResolvedValue(undefined)
    render(
      <RobustPromptInput
        sessionId="ses_test"
        specTaskId="task_1"
        projectId="prj_1"
        apiClient={{} as any}
        onSend={onSend}
      />
    )
    // Run past the pump's 500ms/300ms timers.
    await act(() => vi.advanceTimersByTimeAsync(1000))
    expect(onSend).not.toHaveBeenCalled()
  })
})

describe('RobustPromptInput active-turn controls', () => {
  it('interrupts the current turn from the busy-state control', () => {
    const onCancel = vi.fn()
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        isAgentBusy
        onCancel={onCancel}
      />
    )

    fireEvent.click(screen.getByRole('button', { name: 'Stop generation' }))
    expect(onCancel).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('button', { name: 'Send message' })).not.toBeInTheDocument()
  })

  it('prevents duplicate cancellation while acknowledgement is pending', () => {
    const onCancel = vi.fn()
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        isAgentBusy
        isCancelling
        onCancel={onCancel}
      />
    )

    const button = screen.getByRole('button', { name: 'Stopping generation' })
    expect(button).toBeDisabled()
    fireEvent.click(button)
    expect(onCancel).not.toHaveBeenCalled()
  })

  it('integrates the backend queue without exposing storage implementation text', () => {
    pendingPrompts = [mkEntry('a', 1000)]
    render(
      <RobustPromptInput
        sessionId="ses_test"
        specTaskId="task_1"
        projectId="prj_1"
        apiClient={{} as any}
        onSend={vi.fn()}
      />
    )

    expect(screen.getByText('1 queued')).toBeInTheDocument()
    expect(screen.queryByText(/saved locally/i)).not.toBeInTheDocument()
  })
})

// The queue panel claims a message is waiting. A prompt handed to an idle agent
// is not waiting — the backend dispatches it within milliseconds — so showing
// "1 queued" for it is wrong, even briefly.
describe('RobustPromptInput queue panel only appears for genuinely queued prompts', () => {
  beforeEach(() => {
    pendingPrompts = []
  })

  const renderQueued = (props: Record<string, unknown> = {}) =>
    render(
      <RobustPromptInput
        sessionId="ses_test"
        specTaskId="task_1"
        projectId="prj_1"
        apiClient={{} as any}
        onSend={vi.fn()}
        {...props}
      />
    )

  it('stays hidden for a prompt just submitted to an idle agent', () => {
    pendingPrompts = [mkEntry('a', Date.now())]
    renderQueued()
    expect(screen.queryByText(/queued/)).not.toBeInTheDocument()
  })

  it('shows a prompt submitted while the agent is mid-turn', () => {
    pendingPrompts = [mkEntry('a', Date.now())]
    renderQueued({ isAgentBusy: true })
    expect(screen.getByText('1 queued')).toBeInTheDocument()
  })

  it('shows a backlog even when the agent is idle', () => {
    pendingPrompts = [mkEntry('a', Date.now()), mkEntry('b', Date.now())]
    renderQueued()
    expect(screen.getByText('2 queued')).toBeInTheDocument()
  })

  it('reveals an undispatched prompt once the grace window elapses', () => {
    // A frozen clock: a slow render must not eat into the grace window.
    vi.useFakeTimers()
    try {
      pendingPrompts = [mkEntry('a', Date.now())]
      renderQueued()
      expect(screen.queryByText(/queued/)).not.toBeInTheDocument()
      act(() => {
        vi.advanceTimersByTime(QUEUE_DISPATCH_GRACE_MS + 100)
      })
      expect(screen.getByText('1 queued')).toBeInTheDocument()
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('RobustPromptInput workspace review comments', () => {
  it('shows file comments as chips and serializes them into the queued prompt', () => {
    const comment = buildWorkspaceReviewComment({
      id: 'comment-1',
      filePath: 'demos/jobvacancy.go',
      startLine: 20,
      endLine: 20,
      text: 'Use a clearer name',
      fileContents: Array.from({ length: 20 }, (_, index) => `line ${index + 1}`).join('\n'),
    })
    const onCommentsSent = vi.fn()
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        reviewComments={[comment]}
        onReviewCommentsSent={onCommentsSent}
      />,
    )

    expect(screen.getByText('demos/jobvacancy.go L20')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))

    expect(saveToHistory).toHaveBeenCalledWith(expect.stringContaining(
      '<review_comment sectionId="file:demos/jobvacancy.go"'), 'queue')
    expect(saveToHistory).toHaveBeenCalledWith(expect.stringContaining('```go\nline 20\n```'), 'queue')
    expect(onCommentsSent).toHaveBeenCalledTimes(1)
  })
})

describe('RobustPromptInput rich attachments', () => {
  beforeEach(() => {
    saveToHistory.mockClear()
    clearDraft.mockClear()
    pendingPrompts = []
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      value: vi.fn((file: File) => `blob:${file.name}`),
    })
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      value: vi.fn(),
    })
  })

  it('previews and uploads pasted images and PDFs before sending agent-readable paths', async () => {
    const onFileUpload = vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`)
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        onFileUpload={onFileUpload}
      />,
    )

    const image = new File(['image'], 'diagram.png', { type: 'image/png' })
    const pdf = new File(['pdf'], 'requirements.pdf', { type: 'application/pdf' })
    const textarea = screen.getByPlaceholderText('Send message to agent...')
    fireEvent.paste(textarea, {
      clipboardData: {
        files: [image, pdf],
        items: [],
        getData: () => '',
      },
    })

    expect(await screen.findByRole('button', { name: 'Preview diagram.png' })).toBeInTheDocument()
    expect(screen.getByText('requirements.pdf')).toBeInTheDocument()
    await waitFor(() => expect(onFileUpload).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Send message' })).toBeEnabled())

    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))

    expect(saveToHistory).toHaveBeenCalledWith(
      [
        'Attachments available in the agent workspace:',
        '- Image: "/home/retro/work/incoming/diagram.png"',
        '- File: "/home/retro/work/incoming/requirements.pdf"',
      ].join('\n'),
      'queue',
    )
  })

  it('delivers inline images directly without uploading them to an agent workspace', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(
      <RobustPromptInput
        sessionId="ses_test"
        sendMode="direct"
        inlineImageAttachments
        onSend={onSend}
      />,
    )

    const image = new File(['image'], 'diagram.png', { type: 'image/png' })
    const textarea = screen.getByPlaceholderText('Send message to agent...')
    fireEvent.paste(textarea, {
      clipboardData: {
        files: [image],
        items: [],
        getData: () => '',
      },
    })

    expect(await screen.findByRole('button', { name: 'Preview diagram.png' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))

    await waitFor(() => expect(onSend).toHaveBeenCalledWith('', true, [image]))
    expect(saveToHistory).not.toHaveBeenCalled()
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Preview diagram.png' })).not.toBeInTheDocument())
  })

  it('defers task files and delivers them to the direct submit handler', async () => {
    const onSend = vi.fn().mockResolvedValue(true)
    render(
      <RobustPromptInput
        sessionId="new-task"
        sendMode="direct"
        deferredFileAttachments
        attachmentAccept="application/pdf,.pdf"
        attachmentMaxBytes={100 * 1024 * 1024}
        onSend={onSend}
      />,
    )

    const pdf = new File(['pdf'], 'requirements.pdf', { type: 'application/pdf' })
    const input = document.querySelector<HTMLInputElement>('input[type="file"]')
    expect(input?.accept).toBe('application/pdf,.pdf')
    fireEvent.change(input!, { target: { files: [pdf] } })

    expect(await screen.findByText('requirements.pdf')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Send message' })).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: 'Send message' }))

    await waitFor(() => expect(onSend).toHaveBeenCalledWith('', true, [pdf]))
  })

  it('rejects non-image files in direct model-chat mode', async () => {
    render(
      <RobustPromptInput
        sessionId="ses_test"
        sendMode="direct"
        inlineImageAttachments
        onSend={vi.fn()}
      />,
    )

    const input = document.querySelector<HTMLInputElement>('input[type="file"]')
    expect(input?.accept).toBe('image/*')
    fireEvent.change(input!, {
      target: { files: [new File(['pdf'], 'requirements.pdf', { type: 'application/pdf' })] },
    })

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'requirements.pdf: only images can be attached to model chats',
    )
  })

  it('does not submit a direct message while the current turn is busy', async () => {
    const onSend = vi.fn()
    render(
      <RobustPromptInput
        sessionId="ses_test"
        sendMode="direct"
        inlineImageAttachments
        isAgentBusy
        onSend={onSend}
      />,
    )

    const image = new File(['image'], 'diagram.png', { type: 'image/png' })
    const textarea = screen.getByPlaceholderText('Send message to agent...')
    fireEvent.paste(textarea, {
      clipboardData: {
        files: [image],
        items: [],
        getData: () => '',
      },
    })
    await screen.findByRole('button', { name: 'Preview diagram.png' })

    fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: false })

    expect(onSend).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: 'Preview diagram.png' })).toBeInTheDocument()
  })

  describe('desktop copy placeholder image', () => {
    // A 1x1 PNG header padded to 88 bytes: the placeholder as Chrome on Linux
    // hands it back after re-encoding it through the OS clipboard.
    const pngFile = (width: number, height: number, size: number, name: string) => {
      const bytes = new Uint8Array(size)
      bytes.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13, 0x49, 0x48, 0x44, 0x52])
      const view = new DataView(bytes.buffer)
      view.setUint32(16, width)
      view.setUint32(20, height)
      return new File([bytes], name, { type: 'image/png' })
    }

    let insertText: ReturnType<typeof vi.fn>
    beforeEach(() => {
      insertText = vi.fn(() => true)
      Object.defineProperty(document, 'execCommand', { configurable: true, value: insertText })
    })

    const renderComposer = (onFileUpload: (file: File) => Promise<string>) => {
      render(<RobustPromptInput sessionId="ses_test" onSend={vi.fn()} onFileUpload={onFileUpload} />)
      return screen.getByPlaceholderText('Send message to agent...')
    }

    const paste = (target: HTMLElement, files: File[], text: string) =>
      fireEvent.paste(target, {
        clipboardData: {
          files,
          items: [],
          getData: (type: string) => (type === 'text/plain' ? text : ''),
        },
      })

    it('pastes desktop-copied text as text instead of the placeholder', async () => {
      const onFileUpload = vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`)
      const composer = renderComposer(onFileUpload)

      paste(composer, [pngFile(1, 1, 88, 'image.png')], 'hello from the desktop')

      await waitFor(() => expect(insertText).toHaveBeenCalledWith('insertText', false, 'hello from the desktop'))
      expect(screen.queryByRole('button', { name: 'Preview image.png' })).not.toBeInTheDocument()
      expect(onFileUpload).not.toHaveBeenCalled()
    })

    it('still attaches a real image pasted alongside text', async () => {
      const composer = renderComposer(vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`))

      paste(composer, [pngFile(64, 64, 4096, 'screenshot.png')], 'caption')

      expect(await screen.findByRole('button', { name: 'Preview screenshot.png' })).toBeInTheDocument()
      expect(insertText).not.toHaveBeenCalled()
    })

    it('still inserts the text when the image header cannot be read', async () => {
      const composer = renderComposer(vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`))
      const unreadable = pngFile(1, 1, 88, 'image.png')
      Object.defineProperty(unreadable, 'slice', {
        value: () => ({ arrayBuffer: () => Promise.reject(new Error('NotReadableError')) }),
      })

      paste(composer, [unreadable], 'hello from wispr')

      await waitFor(() => expect(insertText).toHaveBeenCalledWith('insertText', false, 'hello from wispr'))
      expect(screen.queryByRole('button', { name: 'Preview image.png' })).not.toBeInTheDocument()
    })

    it('writes the text into the draft when the browser refuses the insert', async () => {
      insertText.mockReturnValue(false)
      setDraft.mockClear()
      const composer = renderComposer(vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`))

      paste(composer, [pngFile(1, 1, 88, 'image.png')], 'hello from wispr')

      await waitFor(() => expect(setDraft).toHaveBeenCalledWith('hello from wispr'))
    })

    it('leaves large images to the synchronous attach path', async () => {
      const composer = renderComposer(vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`))

      const notPrevented = paste(composer, [pngFile(1, 1, 200 * 1024, 'photo.png')], 'caption')

      expect(notPrevented).toBe(false)
      expect(await screen.findByRole('button', { name: 'Preview photo.png' })).toBeInTheDocument()
      expect(insertText).not.toHaveBeenCalled()
    })

    it('still converts a large desktop text paste into a text attachment', async () => {
      const composer = renderComposer(vi.fn(async (file: File) => `/home/retro/work/incoming/${file.name}`))

      paste(composer, [pngFile(1, 1, 88, 'image.png')], 'x'.repeat(20000))

      expect(await screen.findByText(/pasted-text-.*\.txt/)).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Preview image.png' })).not.toBeInTheDocument()
      expect(insertText).not.toHaveBeenCalled()
    })
  })

  it('keeps a failed upload visible and blocks send until it is retried', async () => {
    const onFileUpload = vi.fn()
      .mockResolvedValueOnce(null)
      .mockResolvedValueOnce('/home/retro/work/incoming/notes.pdf')
    render(
      <RobustPromptInput
        sessionId="ses_test"
        onSend={vi.fn()}
        onFileUpload={onFileUpload}
      />,
    )

    const input = document.querySelector<HTMLInputElement>('input[type="file"]')
    expect(input).toBeTruthy()
    fireEvent.change(input!, {
      target: { files: [new File(['pdf'], 'notes.pdf', { type: 'application/pdf' })] },
    })

    const retry = await screen.findByRole('button', { name: 'Retry upload notes.pdf' })
    expect(screen.getByRole('button', { name: 'Send message' })).toBeDisabled()
    fireEvent.click(retry)

    await waitFor(() => expect(onFileUpload).toHaveBeenCalledTimes(2))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Send message' })).toBeEnabled())
  })
})
