/*
 * A long column draws its first rows and adds more as its end comes near
 * (GDK-2261, GDK-2263). For rows of unequal height, where VirtualRows cannot
 * say how far down a row is: rows are only ever added, so none above moves.
 *
 *   {#each items.slice(0, shown) as it (it.id)} … {/each}
 *   {#if shown < items.length}
 *     {#key shown}<div use:nearEnd={() => (shown += 48)} aria-hidden="true"></div>{/key}
 *   {/if}
 *
 * The {#key} makes a new mark after every step, so one still in view asks again.
 */

/** How far below the edge the next rows are drawn: more than a flick covers. */
const AHEAD = '1200px 0px'

function scrollerOf(el: HTMLElement): HTMLElement | null {
  for (let p = el.parentElement; p; p = p.parentElement) {
    if (/auto|scroll/.test(getComputedStyle(p).overflowY)) return p
  }
  return null
}

export function nearEnd(el: HTMLElement, onNear: () => void): { destroy: () => void } {
  const seen = new IntersectionObserver(
    (entries) => {
      if (entries.some((e) => e.isIntersecting)) onNear()
    },
    { root: scrollerOf(el), rootMargin: AHEAD },
  )
  seen.observe(el)
  return { destroy: () => seen.disconnect() }
}
