// UI preferences that must survive restarts (history filter, table layout,
// split positions, window geometry). They are kept in ui.json by the Go
// backend; localStorage is only a fallback when the backend is unreachable.
import { api } from './api'

let cache: Record<string, string> = {}
let backend = false
const timers = new Map<string, number>()

/** Load all preferences. Call once before the first render. */
export async function loadPrefs(): Promise<void> {
  try {
    cache = (await api.uiState()) ?? {}
    backend = true
  } catch {
    cache = {}
    backend = false
  }
}

export function getPref<T>(key: string, def: T): T {
  const raw = backend ? cache[key] : localStorage.getItem('lp:' + key)
  if (raw === undefined || raw === null || raw === '') return def
  try {
    return JSON.parse(raw) as T
  } catch {
    return def
  }
}

export function setPref(key: string, value: unknown): void {
  const raw = JSON.stringify(value)
  if (!backend) {
    localStorage.setItem('lp:' + key, raw)
    return
  }
  if (cache[key] === raw) return
  cache[key] = raw
  window.clearTimeout(timers.get(key))
  timers.set(key, window.setTimeout(() => {
    timers.delete(key)
    api.setUIState(key, cache[key]).catch(() => {})
  }, 150))
}
