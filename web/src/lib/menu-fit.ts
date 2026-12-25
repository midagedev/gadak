/** What the menu keeps from the edge, px. */
const GAP = 8

/** The box that would cut the menu off: the nearest clipping ancestor, inside the window. */
function room(node: HTMLElement): { left: number; right: number } {
  for (let el = node.parentElement; el; el = el.parentElement) {
    if (getComputedStyle(el).overflowX === 'visible') continue
    const box = el.getBoundingClientRect()
    return { left: Math.max(0, box.left), right: Math.min(innerWidth, box.right) }
  }
  return { left: 0, right: innerWidth }
}

/** How far to move a menu that spans `left`..`right`; its left edge wins. */
export function shiftInto(menu: { left: number; right: number }, box: { left: number; right: number }): number {
  const back = Math.min(0, box.right - GAP - menu.right)
  return Math.max(back, box.left + GAP - menu.left)
}

/**
 * For a dropdown hung on its button's left edge (`absolute left-0`): slide it
 * back when it would run out of its column (GDK-2226). Not only the sight of it
 * is lost there. Focus going into the hidden part scrolls the whole column
 * sideways, and nothing on screen scrolls it back.
 */
export function keepInWindow(node: HTMLElement) {
  function place() {
    node.style.left = ''
    const { left, right } = node.getBoundingClientRect()
    const by = shiftInto({ left, right }, room(node))
    if (by < 0) node.style.left = `${by}px`
  }
  place()
  window.addEventListener('resize', place)
  return { destroy: () => window.removeEventListener('resize', place) }
}
