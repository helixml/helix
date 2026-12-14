import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { ReactElement } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import {
  TypesCodeAgentCredentialType,
  TypesCodeAgentRuntime,
  TypesSandboxRuntime,
} from '../../api/api'
import CodeAgentExecutionControls from './CodeAgentExecutionControls'

const availability = vi.hoisted(() => ({ hasAny: true, loading: false }))
const pickerProps = vi.hoisted(() => ({ current: {} as Record<string, unknown> }))

vi.mock('../../hooks/useDefaultSandboxPreset', () => ({
  useDefaultSandboxPreset: () => ({ vcpus: 4, memory_mb: 8192, description: '8 GB' }),
}))
vi.mock('../../hooks/useNativeDisplay', () => ({ useNativeDisplay: () => undefined }))
vi.mock('../../hooks/useSnackbar', () => ({
  default: () => ({ success: vi.fn(), error: vi.fn() }),
}))
// Reasoning efforts come from the provider list; never request it from jsdom.
vi.mock('../../services/providersService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/providersService')>()),
  useListProviders: () => ({ data: [] }),
}))
vi.mock('../../services/codeAgentHarnessesService', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../services/codeAgentHarnessesService')>()),
  useHasEnabledCodeAgentHarnesses: () => availability,
}))
// The picker has its own suite; here it only needs to render something
// identifiable so these assertions are about the surrounding controls.
vi.mock('./CodeAgentConfigPicker', () => ({
  default: (props: { onChange: (value: unknown, source: string) => void }) => {
    pickerProps.current = props
    return <button type="button" onClick={() => props.onChange(PICKED, 'user')}>agent-picker</button>
  },
}))
const PICKED = vi.hoisted(() => ({
  runtime: 'claude_code',
  credential_type: 'subscription',
  model: 'claude-opus-5',
}))

const CONFIGURED = {
  runtime: TypesCodeAgentRuntime.CodeAgentRuntimeOpenCode,
  credential_type: TypesCodeAgentCredentialType.CodeAgentCredentialTypeAPIKey,
  provider_ref: 'provider-1',
  model: 'api-model',
}

function renderControls(ui: ReactElement) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>)
}

describe('CodeAgentExecutionControls', () => {
  beforeEach(() => {
    availability.hasAny = true
    availability.loading = false
    pickerProps.current = {}
  })

  it('saves a task-level harness and model choice', async () => {
    const onChange = vi.fn()
    renderControls(<CodeAgentExecutionControls value={CONFIGURED} onChange={onChange} />)

    fireEvent.click(screen.getByRole('button', { name: 'agent-picker' }))

    await waitFor(() => expect(onChange).toHaveBeenCalledWith(PICKED, 'user'))
  })

  it('reports a rejected task-level choice without retrying it', async () => {
    const onChange = vi.fn().mockRejectedValue(new Error('nope'))
    renderControls(<CodeAgentExecutionControls value={CONFIGURED} onChange={onChange} />)

    fireEvent.click(screen.getByRole('button', { name: 'agent-picker' }))

    await waitFor(() => expect(onChange).toHaveBeenCalled())
    expect(onChange).toHaveBeenCalledTimes(1)
  })

  it('offers reasoning settings once a harness is configured', () => {
    renderControls(<CodeAgentExecutionControls value={CONFIGURED} onChange={vi.fn()} />)
    expect(screen.getByRole('button', { name: /reasoning/i })).toBeInTheDocument()
  })

  it('hides reasoning settings when no harness is runnable', () => {
    // Reasoning depth is a setting *of* a harness, so with none available there
    // is nothing for it to apply to — even though a stale config is still
    // stored on this surface.
    availability.hasAny = false
    renderControls(<CodeAgentExecutionControls value={CONFIGURED} onChange={vi.fn()} />)
    expect(screen.queryByRole('button', { name: /reasoning/i })).not.toBeInTheDocument()
  })

  it('hides reasoning settings when nothing has been chosen yet', () => {
    renderControls(<CodeAgentExecutionControls onChange={vi.fn()} />)
    expect(screen.queryByRole('button', { name: /reasoning/i })).not.toBeInTheDocument()
  })

  it('passes interactive embed capability to the picker and hides reasoning', () => {
    renderControls(
      <CodeAgentExecutionControls
        value={CONFIGURED}
        onChange={vi.fn()}
        interactiveEmbedTaskId="task-1"
      />,
    )

    expect(pickerProps.current.interactiveEmbedTaskId).toBe('task-1')
    expect(screen.queryByRole('button', { name: /reasoning/i })).not.toBeInTheDocument()
  })

  it('keeps reasoning hidden while availability is still loading', () => {
    // A surface must not flash the control and then remove it.
    availability.hasAny = false
    availability.loading = true
    renderControls(<CodeAgentExecutionControls onChange={vi.fn()} />)
    expect(screen.queryByRole('button', { name: /reasoning/i })).not.toBeInTheDocument()
  })

  describe('composer Agent settings', () => {
    const composer = (props: Partial<Parameters<typeof CodeAgentExecutionControls>[0]> = {}) =>
      renderControls(
        <CodeAgentExecutionControls
          value={{ ...CONFIGURED, runtime: TypesCodeAgentRuntime.CodeAgentRuntimeCodexCLI, reasoning_effort: 'high' }}
          onChange={vi.fn()}
          sandboxResourceOverrides={{ vcpus: 4, memory_mb: 8192 }}
          sandboxRuntime={TypesSandboxRuntime.SandboxRuntimeUbuntuDesktop}
          sandboxDisplay={{}}
          onSandboxResourceOverridesChange={vi.fn()}
          onSandboxDisplayChange={vi.fn()}
          compact
          {...props}
        />,
      )

    it('keeps the model visible and groups every other setting under one menu', () => {
      composer()

      expect(screen.getByRole('button', { name: 'agent-picker' })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: /reasoning and service tier/i })).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Change sandbox size' })).not.toBeInTheDocument()

      fireEvent.click(screen.getByRole('button', { name: /^Agent settings/ }))
      const menu = screen.getByRole('menu', { name: 'Agent settings' })
      const headings = Array.from(menu.querySelectorAll('.MuiListSubheader-root')).map((el) => el.textContent)
      expect(headings).toEqual([
        'Reasoning',
        'Service tier',
        'Sandbox size',
        'Sandbox runtime',
        'Display resolution',
      ])
    })

    it('saves each setting through its existing handler and keeps other values', async () => {
      const onChange = vi.fn()
      const onSandboxResourceOverridesChange = vi.fn()
      composer({ onChange, onSandboxResourceOverridesChange })

      fireEvent.click(screen.getByRole('button', { name: /^Agent settings/ }))
      fireEvent.click(screen.getByRole('menuitem', { name: 'Fast' }))
      await waitFor(() => expect(onChange).toHaveBeenCalledWith(
        expect.objectContaining({ model: 'api-model', reasoning_effort: 'high', service_tier: 'fast' }),
        'user',
      ))

      fireEvent.click(screen.getByRole('button', { name: /^Agent settings/ }))
      fireEvent.click(screen.getByRole('menuitem', { name: /^8 vCPU/ }))
      expect(onSandboxResourceOverridesChange).toHaveBeenCalledWith(expect.objectContaining({ vcpus: 8 }))
    })

    it('keeps the runtime locked when the caller cannot change it', () => {
      composer()
      fireEvent.click(screen.getByRole('button', { name: /^Agent settings/ }))
      expect(screen.getByRole('menuitem', { name: 'Headless' })).toHaveAttribute('aria-disabled', 'true')
    })

    it('omits reasoning for an interactive embed but keeps compute', () => {
      composer({ interactiveEmbedTaskId: 'task-1' })
      fireEvent.click(screen.getByRole('button', { name: /^Agent settings/ }))
      expect(screen.queryByRole('menuitem', { name: 'Fast' })).not.toBeInTheDocument()
      expect(screen.getByRole('menuitem', { name: /^8 vCPU/ })).toBeInTheDocument()
    })

    it('leaves compute-only and grouped callers on their own controls', () => {
      const { unmount } = composer({ computeOnly: true, compact: false })
      expect(screen.queryByRole('button', { name: /^Agent settings/ })).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Change sandbox size' })).toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'agent-picker' })).not.toBeInTheDocument()
      unmount()

      composer({ grouped: true })
      expect(screen.queryByRole('button', { name: /^Agent settings/ })).not.toBeInTheDocument()
      expect(screen.getByRole('button', { name: /reasoning and service tier/i })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: 'Change sandbox size' })).toBeInTheDocument()
    })
  })
})
