/*
 * Issue Navigator — favorites store ([personal], contract §2)
 *
 * Favorites (mirror DB via GET/PUT/DELETE favorites/). Only the hosted demo,
 * which has no server to keep them, keeps them in localStorage; anywhere else a
 * failed request is a failed request, never a change of where they live
 * (GDK-2219).
 *
 * Favorites are an exception to credential gating: the loopback mirror is
 * single-user and never 401s them. Read-only features work with no credential.
 *
 * Reactivity: use svelte/reactivity SvelteSet so add/delete trigger updates.
 */

import { SvelteSet } from 'svelte/reactivity'
import * as api from '../lib/api'
import { isHostedDemo } from '../lib/config'
import { t } from '../lib/i18n'
import { stepTarget } from '../lib/reorder'
import { STORAGE_KEYS } from '../lib/storage'
import { untilAnswered } from '../lib/until-answered'

function favoritesKey(): string {
  return STORAGE_KEYS.favorites
}
function favoritesOrderKey(): string {
  return STORAGE_KEYS.favoritesOrder
}

function loadArray(key: string): string[] {
  try {
    const raw = localStorage.getItem(key)
    if (!raw) return []
    const arr = JSON.parse(raw) as unknown
    return Array.isArray(arr) ? (arr.filter((v) => typeof v === 'string') as string[]) : []
  } catch {
    return []
  }
}

function saveArray(key: string, arr: string[]): void {
  try {
    localStorage.setItem(key, JSON.stringify(arr))
  } catch (e) {
    console.warn(`[me] ${key} 저장 실패`, e)
  }
}

class FavoritesStore {
  keys = new SvelteSet<string>()

  /** Read the set; asked again until the server answers. */
  load = untilAnswered(() => this.#load(), 'favorites')

  /** Settles once every toggle so far has its answer. */
  #written: Promise<unknown> = Promise.resolve()

  async #load(): Promise<void> {
    if (isHostedDemo()) {
      this.#show(loadArray(favoritesKey()))
      return
    }
    let res: Awaited<ReturnType<typeof api.getFavorites>>
    let written: Promise<unknown>
    // An answer that a toggle overtook does not know that toggle (GDK-2237).
    do {
      written = this.#written
      await written
      res = await api.getFavorites()
    } while (written !== this.#written)
    // Server returns add-order only. Prefer user drag order when present, then
    // append keys that exist only on the server (added in another window).
    const wanted = new Set(res.keys)
    const dragged = loadArray(favoritesOrderKey()).filter((k) => wanted.has(k))
    this.#show([...dragged, ...res.keys])
    await this.#migrateLocalToServer()
  }

  #show(keys: string[]): void {
    this.keys.clear()
    for (const k of keys) this.keys.add(k)
  }

  /** One-shot: local gadak:favorites → server. What the server has taken
   *  leaves the local key; the rest waits for the next load. */
  async #migrateLocalToServer(): Promise<void> {
    const left = loadArray(favoritesKey())
    if (!left.length) return
    try {
      while (left.length) {
        if (!this.keys.has(left[0])) await api.addFavorite(left[0])
        this.keys.add(left[0])
        left.shift()
      }
      localStorage.removeItem(favoritesKey())
    } catch (e) {
      console.warn('[me] 즐겨찾기 이관 실패 — 나머지는 다음에', e)
      saveArray(favoritesKey(), left)
    }
  }

  has(key: string): boolean {
    return this.keys.has(key)
  }

  /** Optimistic toggle; a write the server did not take is undone and said. */
  async toggle(key: string): Promise<void> {
    const before = [...this.keys]
    const wasFavorite = this.keys.has(key)
    if (wasFavorite) this.keys.delete(key)
    else this.keys.add(key)

    if (isHostedDemo()) {
      saveArray(favoritesKey(), [...this.keys])
      return
    }

    try {
      const call = wasFavorite ? api.removeFavorite(key) : api.addFavorite(key)
      this.#written = Promise.allSettled([this.#written, call])
      await call
    } catch (e) {
      console.warn('[me] 즐겨찾기 저장 실패(롤백)', e)
      if (wasFavorite) {
        // Back in its place, around whatever else changed meanwhile.
        const now = new Set(this.keys).add(key)
        this.#show([...before.filter((k) => now.has(k)), ...now])
      } else {
        this.keys.delete(key)
      }
      // write imports the store graph this module is part of.
      const { write } = await import('./write.svelte')
      write.toast(t('personal.favoriteFailed', { key }), 'error')
    }
  }

  reorder(sourceKey: string, targetKey: string): void {
    if (sourceKey === targetKey) return
    const ordered = [...this.keys]
    const sourceIndex = ordered.indexOf(sourceKey)
    const targetIndex = ordered.indexOf(targetKey)
    if (sourceIndex < 0 || targetIndex < 0) return

    const [moved] = ordered.splice(sourceIndex, 1)
    const insertAt = ordered.indexOf(targetKey) + (sourceIndex < targetIndex ? 1 : 0)
    ordered.splice(insertAt, 0, moved)
    this.keys.clear()
    for (const key of ordered) this.keys.add(key)
    // Always persist order locally — server favorites has no order column, and
    // session-only drag order reshuffles on every refresh (regression).
    saveArray(favoritesOrderKey(), ordered)
    if (isHostedDemo()) saveArray(favoritesKey(), ordered)
  }

  /**
   * Move one favorite a single step (GDK-733) — the keyboard half of the drag
   * reorder above, sharing SidebarSection's Alt+Arrow gesture and its
   * no-wrap edge rule via lib/reorder. Persistence is reorder()'s, unchanged.
   */
  move(key: string, delta: -1 | 1): void {
    const target = stepTarget([...this.keys], key, delta)
    if (target === null) return
    this.reorder(key, target)
  }
}

/** App-wide singleton. */
export const favorites = new FavoritesStore()
