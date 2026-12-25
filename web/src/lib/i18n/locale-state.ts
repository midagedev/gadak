/*
 * The active locale as reactive state (GDK-2034).
 *
 * setLocale used to hard-reload the page so every module would re-read its
 * catalogue; that threw away whatever was not persisted (a half-written
 * issue, an open detail edit, a live terminal). Reading the locale inside a
 * template, `$derived` or `$effect` now subscribes to it, so every string
 * that reaches t() / localeTag() re-renders when it changes.
 *
 * Why a SvelteMap and not a `$state` cell: the i18n runtime is imported by
 * nearly every unit test, and the default vitest project has no svelte
 * compiler on purpose (vitest.config.ts), so a runes module here would take
 * all of them down. `svelte/reactivity` is plain JS: in a component it is the
 * real tracker, in node it is a plain Map. createSubscriber would do too, but
 * it makes an effect on every read, and a list asks once a row (GDK-2263).
 */

import { SvelteMap } from 'svelte/reactivity'
import type { Locale } from './types'

const cell = new SvelteMap<'locale', Locale>([['locale', 'en']])

export function getLocale(): Locale {
  return cell.get('locale') ?? 'en'
}

export function writeLocale(next: Locale): void {
  cell.set('locale', next)
}
