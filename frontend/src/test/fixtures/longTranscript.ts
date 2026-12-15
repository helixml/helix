import { TypesInteraction, TypesPaginatedInteractions } from '../../api/api'

const BASE_TIME = Date.parse('2026-12-01T00:00:00Z')

// A finished agent turn with enough response entries to resemble a real
// Chief of Staff conversation.
export function makeInteraction(index: number, state = 'complete'): TypesInteraction {
  return {
    id: `int_${String(index).padStart(5, '0')}`,
    created: new Date(BASE_TIME + index * 60_000).toISOString(),
    state: state as TypesInteraction['state'],
    prompt_message: `Question ${index}`,
    response_message: '',
    response_entries: Array.from({ length: 20 }, (_, entry) => ({
      type: entry % 2 ? 'tool_call' : 'text',
      content: `Turn ${index} entry ${entry} `.repeat(40),
    })) as unknown as TypesInteraction['response_entries'],
  }
}

/**
 * In-memory stand-in for GET /api/v1/sessions/{id}/interactions with the
 * server's offset paging (`order=desc`, newest first). `addTurns` appends
 * turns between requests, shifting every offset as on a live session.
 */
export class LongTranscriptServer {
  interactions: TypesInteraction[]

  constructor(count = 400) {
    this.interactions = Array.from({ length: count }, (_, index) => makeInteraction(index))
  }

  addTurns(count: number) {
    const start = this.interactions.length
    for (let index = start; index < start + count; index++) {
      this.interactions.push(makeInteraction(index))
    }
  }

  page(page: number, perPage: number): TypesPaginatedInteractions {
    const newestFirst = [...this.interactions].reverse()
    return {
      interactions: newestFirst.slice(page * perPage, page * perPage + perPage),
      page,
      pageSize: perPage,
      totalCount: this.interactions.length,
      totalPages: Math.ceil(this.interactions.length / perPage),
    }
  }
}
