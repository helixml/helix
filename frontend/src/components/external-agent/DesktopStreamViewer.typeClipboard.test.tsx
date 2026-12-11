import { act, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import DesktopStreamViewer, { TYPE_CLIPBOARD_MAX_CHARS } from './DesktopStreamViewer'

const streamState = vi.hoisted(() => {
  const calls: string[] = []
  const input: any = {
    calls,
    releaseAllKeys: vi.fn(() => calls.push('releaseAllKeys')),
    sendTextAsKeysyms: vi.fn((text: string) => calls.push(`type:${text}`)),
    onKeyDown: vi.fn(),
    onKeyUp: vi.fn(),
  }
  return {
    instances: [] as any[],
    input: new Proxy(input, { get: (t, p) => (p in t ? t[p] : (t[p] = vi.fn())) }),
    clipboardCreate: vi.fn().mockResolvedValue({}),
  }
})

vi.mock('../../lib/helix-stream/stream/websocket-stream', () => {
  class WebSocketStream {
    listener?: (event: any) => void
    input = streamState.input

    constructor() {
      streamState.instances.push(this)
    }
    addInfoListener(listener: (event: any) => void) {
      this.listener = listener
    }
    emit(detail: any) {
      this.listener?.({ detail })
    }
    setCanvas() {}
    setVideoEnabled() {}
    setAudioEnabled() {}
    setThrottleRatio() {}
    close() {}
    getInput() {
      return this.input
    }
  }
  return { WebSocketStream }
})

vi.mock('../../lib/helix-stream/stream/video', () => ({
  getWebCodecsSupportedVideoFormats: vi.fn().mockResolvedValue({}),
  getStandardVideoFormats: vi.fn().mockReturnValue({}),
}))
vi.mock('../../lib/helix-stream/component/settings_menu', () => ({
  defaultStreamSettings: () => ({ videoSizeCustom: {}, controllerConfig: {} }),
  getDefaultBitrateForResolution: () => 5000,
}))
vi.mock('../../hooks/useApi', () => ({
  default: () => ({
    getApiClient: () => ({
      v1ConfigList: vi.fn().mockResolvedValue({ data: {} }),
      v1ExternalAgentsClipboardCreate: streamState.clipboardCreate,
    }),
  }),
}))
vi.mock('../../hooks/useLightTheme', () => ({ default: () => false }))
vi.mock('../../contexts/account', () => ({
  useAccount: () => ({ initialized: true, user: { name: 'Kai' } }),
}))
vi.mock('../../contexts/VideoStreamContext', () => ({
  useVideoStream: () => ({ registerStream: () => () => {} }),
}))
vi.mock('../../utils/isMobileOrTablet', () => ({ isMobileOrTablet: () => false }))
vi.mock('./StatsOverlay', () => ({ default: () => null }))
vi.mock('./ChartsPanel', () => ({ default: () => null }))
vi.mock('./ConnectionOverlay', () => ({ default: () => null }))
vi.mock('./RemoteCursorsOverlay', () => ({ default: () => null }))
vi.mock('./AgentCursorOverlay', () => ({ default: () => null }))
vi.mock('./CursorRenderer', () => ({ default: () => null }))
vi.mock('./InsecureContextWarning', () => ({ default: () => null }))

function setClipboardText(text: string) {
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      read: async () => [
        { types: ['text/plain'], getType: async () => ({ text: async () => text }) },
      ],
    },
  })
}

async function connectedContainer() {
  const { container } = render(<DesktopStreamViewer sessionId="ses_test" />)
  await waitFor(() => expect(streamState.instances).toHaveLength(1))
  act(() => {
    streamState.instances[0].emit({ type: 'connected' })
    streamState.instances[0].emit({ type: 'connectionComplete', capabilities: { touch: false } })
  })
  const el = container.querySelector('.desktop-stream-viewer') as HTMLElement
  el.focus()
  return el
}

function pressV(el: HTMLElement, mods: { ctrlKey?: boolean; altKey?: boolean }) {
  act(() => {
    el.dispatchEvent(
      new KeyboardEvent('keydown', { code: 'KeyV', key: 'v', bubbles: true, cancelable: true, ...mods }),
    )
  })
}

describe('DesktopStreamViewer Type clipboard', () => {
  beforeEach(() => {
    streamState.instances = []
    streamState.input.calls.length = 0
    streamState.input.releaseAllKeys.mockClear()
    streamState.input.sendTextAsKeysyms.mockClear()
    streamState.input.onKeyDown.mockClear()
    streamState.clipboardCreate.mockClear()
    vi.spyOn(console, 'log').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    vi.spyOn(console, 'error').mockImplementation(() => {})
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    })
    globalThis.ResizeObserver = class {
      observe() {}
      disconnect() {}
    } as any
    globalThis.IntersectionObserver = class {
      constructor(private callback: IntersectionObserverCallback) {}
      observe(target: Element) {
        this.callback([{ isIntersecting: true, target } as IntersectionObserverEntry], this as any)
      }
      disconnect() {}
    } as any
  })

  it('Ctrl+Alt+V releases held keys, then types the clipboard and never uploads it', async () => {
    setClipboardText('P@ss!w0rd#')
    const el = await connectedContainer()
    pressV(el, { ctrlKey: true, altKey: true })

    await waitFor(() => expect(streamState.input.sendTextAsKeysyms).toHaveBeenCalledWith('P@ss!w0rd#'))
    expect(streamState.input.calls).toEqual(['releaseAllKeys', 'type:P@ss!w0rd#'])
    expect(streamState.clipboardCreate).not.toHaveBeenCalled()
    expect(
      streamState.input.onKeyDown.mock.calls.some(([e]: [KeyboardEvent]) => e.code === 'KeyV'),
    ).toBe(false)
  })

  it('refuses text outside printable ASCII instead of dropping characters', async () => {
    setClipboardText('café')
    const el = await connectedContainer()
    pressV(el, { ctrlKey: true, altKey: true })

    await screen.findByText(/characters that can't be typed/)
    expect(streamState.input.sendTextAsKeysyms).not.toHaveBeenCalled()
  })

  it('refuses a clipboard longer than the cap', async () => {
    setClipboardText('a'.repeat(TYPE_CLIPBOARD_MAX_CHARS + 1))
    const el = await connectedContainer()
    pressV(el, { ctrlKey: true, altKey: true })

    await screen.findByText(/too long to type/)
    expect(streamState.input.sendTextAsKeysyms).not.toHaveBeenCalled()
  })

  it('plain Ctrl+V still pastes through the clipboard API, not by typing', async () => {
    setClipboardText('hello')
    const el = await connectedContainer()
    pressV(el, { ctrlKey: true })

    await waitFor(() =>
      expect(streamState.clipboardCreate).toHaveBeenCalledWith('ses_test', { type: 'text', data: 'hello' }),
    )
    expect(streamState.input.sendTextAsKeysyms).not.toHaveBeenCalled()
  })
})
