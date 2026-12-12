import { act, render, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import DesktopStreamViewer from './DesktopStreamViewer'

const state = vi.hoisted(() => ({
  instances: [] as any[],
  sent: [] as Array<[boolean, number]>,
  clipboardCreate: null as any,
}))

vi.mock('../../lib/helix-stream/stream/websocket-stream', async () => {
  const { StreamInput, defaultStreamInputConfig } = await import('../../lib/helix-stream/stream/input')
  class WebSocketStream {
    listener?: (event: any) => void
    input = new StreamInput({ ...defaultStreamInputConfig(), useEvdevCodes: true })

    constructor() {
      // @ts-ignore - record what reaches the wire, as the transport patch would send
      this.input.sendKey = (isDown: boolean, key: number) => state.sent.push([isDown, key])
      state.instances.push(this)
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
      v1ExternalAgentsClipboardCreate: state.clipboardCreate,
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

// evdev codes
const CTRL = 29
const SHIFT = 42
const ALT = 56
const META = 125
const V = 47
const Z = 44

async function renderConnected() {
  const { container } = render(<DesktopStreamViewer sessionId="ses_test" />)
  await waitFor(() => expect(state.instances).toHaveLength(1))
  act(() => {
    state.instances[0].emit({ type: 'connected' })
    state.instances[0].emit({ type: 'connectionComplete', capabilities: { touch: false } })
  })
  const el = container.querySelector('.desktop-stream-viewer') as HTMLElement
  el.focus()
  expect(document.activeElement).toBe(el)
  return el
}

const press = (el: HTMLElement, type: 'keydown' | 'keyup', init: KeyboardEventInit) =>
  act(() => {
    el.dispatchEvent(new KeyboardEvent(type, { bubbles: true, cancelable: true, ...init }))
  })

describe('DesktopStreamViewer paste', () => {
  beforeEach(() => {
    state.instances = []
    state.sent = []
    state.clipboardCreate = vi.fn().mockResolvedValue({})
    vi.spyOn(console, 'log').mockImplementation(() => {})
    vi.spyOn(console, 'warn').mockImplementation(() => {})
    vi.spyOn(console, 'error').mockImplementation(() => {})
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      value: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    })
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { readText: vi.fn().mockResolvedValue('hello') },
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

  it('releases the held Cmd and sends a clean Ctrl+V; the late Cmd keyup sends nothing', async () => {
    const el = await renderConnected()
    press(el, 'keydown', { key: 'Meta', code: 'MetaLeft', metaKey: true })
    press(el, 'keydown', { key: 'v', code: 'KeyV', metaKey: true })

    await waitFor(() => expect(state.clipboardCreate).toHaveBeenCalled())
    await waitFor(() =>
      expect(state.sent).toEqual([
        [true, META],
        [false, META],
        [true, CTRL],
        [true, V],
        [false, V],
        [false, CTRL],
      ]),
    )

    // The WebKit Paste prompt swallowed it, or it arrives late: either way nothing is sent.
    press(el, 'keyup', { key: 'Meta', code: 'MetaLeft' })
    expect(state.sent).toHaveLength(6)
  })

  it('sends real Shift edges for a shift-paste after releasing the user Shift', async () => {
    const el = await renderConnected()
    press(el, 'keydown', { key: 'Meta', code: 'MetaLeft', metaKey: true })
    press(el, 'keydown', { key: 'Shift', code: 'ShiftLeft', metaKey: true, shiftKey: true })
    press(el, 'keydown', { key: 'V', code: 'KeyV', metaKey: true, shiftKey: true })

    await waitFor(() =>
      expect(state.sent).toEqual([
        [true, META],
        [true, SHIFT],
        [false, META],
        [false, SHIFT],
        [true, CTRL],
        [true, SHIFT],
        [true, V],
        [false, V],
        [false, SHIFT],
        [false, CTRL],
      ]),
    )
  })

  it('re-presses a modifier still held on the next keystroke after paste', async () => {
    const el = await renderConnected()
    press(el, 'keydown', { key: 'Meta', code: 'MetaLeft', metaKey: true })
    press(el, 'keydown', { key: 'v', code: 'KeyV', metaKey: true })
    await waitFor(() => expect(state.sent).toHaveLength(6))
    state.sent = []

    // Chrome: Cmd still physically held, user presses Z
    press(el, 'keydown', { key: 'z', code: 'KeyZ', metaKey: true })
    expect(state.sent).toEqual([
      [true, META],
      [true, Z],
    ])
  })

  it('re-presses nothing when the user let go of Cmd to click the WebKit Paste prompt', async () => {
    const el = await renderConnected()
    press(el, 'keydown', { key: 'Meta', code: 'MetaLeft', metaKey: true })
    press(el, 'keydown', { key: 'v', code: 'KeyV', metaKey: true })
    await waitFor(() => expect(state.sent).toHaveLength(6))
    state.sent = []

    press(el, 'keydown', { key: 'a', code: 'KeyA' })
    expect(state.sent).toEqual([[true, 30]])
    expect(state.sent.some(([, k]) => k === META || k === ALT)).toBe(false)
  })

  it('releases held keys when the clipboard is empty', async () => {
    ;(navigator.clipboard.readText as any).mockResolvedValue('')
    const el = await renderConnected()
    press(el, 'keydown', { key: 'Meta', code: 'MetaLeft', metaKey: true })
    press(el, 'keydown', { key: 'v', code: 'KeyV', metaKey: true })

    await waitFor(() =>
      expect(state.sent).toEqual([
        [true, META],
        [false, META],
      ]),
    )
    expect(state.clipboardCreate).not.toHaveBeenCalled()
  })

  it('releases a held Cmd when focus leaves the stream (Cmd+Tab / Alt+Tab)', async () => {
    const el = await renderConnected()
    press(el, 'keydown', { key: 'Meta', code: 'MetaLeft', metaKey: true })
    act(() => el.blur())

    expect(state.sent).toEqual([
      [true, META],
      [false, META],
    ])
    press(el, 'keyup', { key: 'Meta', code: 'MetaLeft' })
    expect(state.sent).toHaveLength(2)
  })
})
