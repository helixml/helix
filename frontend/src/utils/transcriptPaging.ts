import { TypesInteraction } from '../api/api'

// Client-side merging of paginated transcript pages.
//
// The interactions API pages by offset in newest-first order
// (`order=desc`). New turns arriving between requests shift every offset, so
// a naive "page N+1" either repeats interactions (duplicates) or — when the
// polled newest page moves past interactions nobody stored — drops them
// (gaps). Keeping every fetched interaction in one id-keyed list and asking
// for the page that contains offset `loaded.length` avoids both.

const createdAt = (interaction: TypesInteraction) => {
  const time = interaction.created ? Date.parse(interaction.created) : NaN
  return Number.isNaN(time) ? 0 : time
}

// Oldest first, matching the API's `created ASC, id ASC` order.
export const compareInteractions = (a: TypesInteraction, b: TypesInteraction) => {
  const byTime = createdAt(a) - createdAt(b)
  if (byTime !== 0) return byTime
  return (a.id || '').localeCompare(b.id || '')
}

/**
 * Union of `held` and `incoming` by interaction id, oldest first. An
 * interaction present in both takes the `incoming` copy (fresher state).
 * Returns `held` itself when no id is new and no `updated`/`state` changed,
 * so feeding a re-fetched but identical page into React state is a no-op.
 */
export function mergeInteractions(
  held: readonly TypesInteraction[],
  incoming: readonly TypesInteraction[],
): TypesInteraction[] {
  if (incoming.length === 0) return held as TypesInteraction[]
  const byId = new Map<string, TypesInteraction>()
  for (const interaction of held) if (interaction.id) byId.set(interaction.id, interaction)
  let changed = false
  for (const interaction of incoming) {
    if (!interaction.id) continue
    const current = byId.get(interaction.id)
    if (!current || current.updated !== interaction.updated || current.state !== interaction.state) changed = true
    byId.set(interaction.id, interaction)
  }
  if (!changed) return held as TypesInteraction[]
  return Array.from(byId.values()).sort(compareInteractions)
}

/**
 * Whether the polled newest page connects to what is already held. When more
 * turns land between two polls than fit on the newest page, the two lists no
 * longer overlap and merging them would leave a silent gap.
 */
export function connectsToHeld(
  held: readonly TypesInteraction[],
  newestPage: readonly TypesInteraction[],
): boolean {
  if (held.length === 0 || newestPage.length === 0) return true
  const heldIds = new Set(held.map((interaction) => interaction.id))
  return newestPage.some((interaction) => heldIds.has(interaction.id))
}

/**
 * The page (0-indexed, newest first) whose range contains the first
 * interaction older than the `loadedCount` newest ones.
 */
export const nextOlderPage = (loadedCount: number, perPage: number) =>
  Math.floor(loadedCount / perPage)
