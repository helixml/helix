import { describe, expect, it } from 'vitest'

import { LongTranscriptServer, makeInteraction } from '../test/fixtures/longTranscript'
import { connectsToHeld, mergeInteractions, nextOlderPage } from './transcriptPaging'

const PER_PAGE = 5
const ids = (list: { id?: string }[]) => list.map((interaction) => interaction.id)

describe('transcript paging', () => {
  it('pages a 400-turn transcript without gaps or duplicates while new turns arrive', () => {
    const server = new LongTranscriptServer(400)
    let held = mergeInteractions([], server.page(0, PER_PAGE).interactions!)

    while (held.length < server.interactions.length) {
      // A reply lands between every history request, shifting offsets.
      server.addTurns(1)
      const newest = server.page(0, PER_PAGE).interactions!
      expect(connectsToHeld(held, newest)).toBe(true)
      held = mergeInteractions(held, newest)

      const older = server.page(nextOlderPage(held.length, PER_PAGE), PER_PAGE).interactions!
      held = mergeInteractions(held, older)
    }

    expect(ids(held)).toEqual(ids(server.interactions))
    expect(new Set(ids(held)).size).toBe(held.length)
  })

  it('keeps turns that scroll out of the polled newest page', () => {
    const server = new LongTranscriptServer(20)
    let held = mergeInteractions([], server.page(0, PER_PAGE).interactions!)
    for (let poll = 0; poll < 4; poll++) {
      server.addTurns(2)
      held = mergeInteractions(held, server.page(0, PER_PAGE).interactions!)
    }
    expect(ids(held)).toEqual(ids(server.interactions.slice(15)))
  })

  it('detects a newest page that no longer overlaps what is held', () => {
    const server = new LongTranscriptServer(20)
    const held = mergeInteractions([], server.page(0, PER_PAGE).interactions!)
    server.addTurns(PER_PAGE + 1)
    expect(connectsToHeld(held, server.page(0, PER_PAGE).interactions!)).toBe(false)
  })

  it('takes the fresher copy of an interaction and keeps the list stable otherwise', () => {
    const held = mergeInteractions([], [makeInteraction(0), makeInteraction(1, 'waiting')])
    // A re-fetched copy of the same rows is not a change.
    expect(mergeInteractions(held, [makeInteraction(1, 'waiting')])).toBe(held)

    const done = makeInteraction(1, 'complete')
    expect(mergeInteractions(held, [done])[1]).toBe(done)
  })
})
