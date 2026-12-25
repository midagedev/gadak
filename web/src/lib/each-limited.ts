/** Requests one bulk action keeps in flight. Each goes on to the origin, and
 *  the browser needs connections to the serve for everything else. */
const AT_ONCE = 3

/** Run `fn` over every item, a few at a time. */
export async function eachLimited<T>(items: readonly T[], fn: (item: T) => Promise<void>): Promise<void> {
  let next = 0
  const worker = async () => {
    while (next < items.length) await fn(items[next++]!)
  }
  await Promise.all(Array.from({ length: AT_ONCE }, worker))
}
