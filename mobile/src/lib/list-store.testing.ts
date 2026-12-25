/** Test seam: an empty phone. Also what a deletion from outside looks like. */
export function forgetAllLists(): Promise<void> {
  return new Promise((resolve, reject) => {
    const req = indexedDB.deleteDatabase('gadak-phone')
    req.onsuccess = () => resolve()
    req.onerror = () => reject(req.error)
    req.onblocked = () => reject(new Error('a connection to gadak-phone is still open'))
  })
}
