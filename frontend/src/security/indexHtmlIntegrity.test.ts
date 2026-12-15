/**
 * Static third-party resources referenced by index.html must pin a version
 * and carry a subresource-integrity hash, so a change on the CDN cannot
 * alter what the app loads.
 */
import { describe, expect, it } from 'vitest'
import fs from 'fs'
import path from 'path'

const INDEX_HTML = fs.readFileSync(path.resolve(__dirname, '../../index.html'), 'utf8')

const externalStylesheets = (): string[] =>
  [...INDEX_HTML.matchAll(/<link\b[^>]*>/g)]
    .map((m) => m[0])
    .filter((tag) => /rel="stylesheet"/.test(tag) && /href="https:\/\//.test(tag))

describe('index.html third-party stylesheets', () => {
  it('pin integrity for every CDN stylesheet', () => {
    const stylesheets = externalStylesheets()
    expect(stylesheets.length).toBeGreaterThan(0)
    for (const tag of stylesheets) {
      expect(tag).toMatch(/integrity="sha384-[A-Za-z0-9+/=]+"/)
      expect(tag).toMatch(/crossorigin="anonymous"/)
      expect(tag).toMatch(/@\d+\.\d+\.\d+\//)
    }
  })
})
