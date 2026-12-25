/*
 * The two lists that grow with the workspace, kept in IndexedDB: localStorage
 * holds about 5 MB, and 17,000 issues are 29 (GDK-2264). Same addresses as the
 * rest (host-keys.ts). An older build's copy in localStorage is still read, and
 * goes when the list is next written.
 *
 * Storage is a convenience here, never a requirement: nothing in this file
 * throws, and a database that does not open counts as empty.
 */

const DB_NAME = 'gadak-phone'
const STORE = 'lists'
/** An open can wait for ever, without an error, on a delete or an upgrade. */
const OPEN_MS = 2_000

let opened: Promise<IDBDatabase> | null = null

function open(): Promise<IDBDatabase> {
  opened ??= new Promise<IDBDatabase>((resolve, reject) => {
    const req = indexedDB.open(DB_NAME, 1)
    req.onupgradeneeded = () => req.result.createObjectStore(STORE)
    req.onsuccess = () => {
      const db = req.result
      // Closed by the system, as after a long time in the background.
      db.onclose = () => (opened = null)
      db.onversionchange = () => {
        db.close()
        opened = null
      }
      resolve(db)
    }
    req.onerror = () => reject(req.error)
    setTimeout(() => reject(new Error('indexeddb-open-timeout')), OPEN_MS)
  })
  opened.catch(() => (opened = null))
  return opened
}

/** One request in a transaction of its own; settled when that is committed. */
async function run<T>(
  mode: IDBTransactionMode,
  ask: (lists: IDBObjectStore) => IDBRequest<T>,
): Promise<T> {
  const db = await open()
  return new Promise<T>((resolve, reject) => {
    const tx = db.transaction(STORE, mode)
    const req = ask(tx.objectStore(STORE))
    tx.oncomplete = () => resolve(req.result)
    tx.onabort = () => reject(tx.error)
  })
}

function legacy(key: string): string | null {
  try {
    return localStorage.getItem(key)
  } catch {
    return null
  }
}

function dropLegacy(key: string): void {
  try {
    localStorage.removeItem(key)
  } catch {
    /* ignore */
  }
}

export async function readList<T>(key: string): Promise<T | null> {
  try {
    const kept = await run('readonly', (lists) => lists.get(key))
    if (kept !== undefined) return kept as T
  } catch {
    /* as if it were empty */
  }
  try {
    const old = legacy(key)
    return old === null ? null : (JSON.parse(old) as T)
  } catch {
    return null
  }
}

export async function writeList(key: string, value: unknown): Promise<void> {
  try {
    await run('readwrite', (lists) => lists.put(value, key))
    dropLegacy(key)
  } catch {
    /* the list on screen does not depend on it */
  }
}

/** Every copy, before it answers: a workspace that was forgotten leaves none. */
export async function dropList(key: string): Promise<void> {
  dropLegacy(key)
  try {
    await run('readwrite', (lists) => lists.delete(key))
  } catch {
    /* ignore */
  }
}
