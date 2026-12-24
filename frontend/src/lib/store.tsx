import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { api, errMsg, onEvent } from './api'
import type { RepeaterTabData, SendResult, Status, ConfigReport } from './types'

export type View = 'proxy' | 'target' | 'history' | 'repeater' | 'settings'

export interface RepeaterTab extends RepeaterTabData {
  id: string
  results: SendResult[]
  index: number // selected result in results (-1 = none)
  sending: boolean
  fixLength: boolean
}

export interface Toast { id: number; text: string; kind: 'info' | 'error' | 'ok' }

interface Ctx {
  view: View
  setView: (v: View) => void
  status: Status | null
  refreshStatus: () => void
  toast: (text: string, kind?: Toast['kind']) => void
  toasts: Toast[]
  tabs: RepeaterTab[]
  activeTab: string
  setActiveTab: (id: string) => void
  openRepeater: (t: RepeaterTabData, focus?: boolean) => void
  sendFlowToRepeater: (flowId: number, focus?: boolean) => void
  updateTab: (id: string, patch: Partial<RepeaterTab> | ((t: RepeaterTab) => Partial<RepeaterTab>)) => void
  closeTab: (id: string) => void
  newTab: () => void
}

const AppCtx = createContext<Ctx | null>(null)

export function useApp(): Ctx {
  const c = useContext(AppCtx)
  if (!c) throw new Error('useApp outside provider')
  return c
}

const TABS_KEY = 'repeater:tabs:v1'
let tabSeq = 0
const newId = () => `t${Date.now().toString(36)}${(tabSeq++).toString(36)}`

function blankTab(n: number): RepeaterTab {
  return {
    id: newId(), name: `Tab ${n}`, host: '', port: 443, tls: true,
    raw: 'GET / HTTP/1.1\nHost: example.com\nUser-Agent: LightProxy\nAccept: */*\n\n',
    results: [], index: -1, sending: false, fixLength: true,
  }
}

function loadTabs(): RepeaterTab[] {
  try {
    const saved = JSON.parse(localStorage.getItem(TABS_KEY) ?? '[]') as Partial<RepeaterTab>[]
    return saved.map((t, i) => ({ ...blankTab(i + 1), ...t, id: newId(), results: [], index: -1, sending: false }))
  } catch {
    return []
  }
}

export function AppProvider({ children }: { children: React.ReactNode }) {
  const [view, setView] = useState<View>('proxy')
  const [status, setStatus] = useState<Status | null>(null)
  const [toasts, setToasts] = useState<Toast[]>([])
  const [tabs, setTabs] = useState<RepeaterTab[]>(() => {
    const t = loadTabs()
    return t.length ? t : [blankTab(1)]
  })
  const [activeTab, setActiveTab] = useState<string>(() => tabs[0]?.id ?? '')
  const toastSeq = useRef(0)

  const toast = useCallback((text: string, kind: Toast['kind'] = 'info') => {
    const id = ++toastSeq.current
    setToasts((t) => [...t.slice(-3), { id, text, kind }])
    setTimeout(() => setToasts((t) => t.filter((x) => x.id !== id)), kind === 'error' ? 6000 : 3000)
  }, [])

  const refreshStatus = useCallback(() => {
    api.status().then(setStatus).catch(() => {})
  }, [])

  useEffect(() => {
    refreshStatus()
    api.initError().then((e) => e && toast('Startup error: ' + e, 'error')).catch(() => {})
    // Configuration files loaded during startup: say so if one failed.
    api.configReports().then((rs) => {
      const bad = (rs ?? []).filter((r) => r.error)
      if (bad.length) toast(`Startup configuration file not loaded: ${baseName(bad[0].file)} — ${bad[0].error} (see Settings)`, 'error')
    }).catch(() => {})
    const offs = [
      onEvent<ConfigReport>('config', (r) => {
        if (r.error) toast(`Configuration file not loaded: ${baseName(r.file)} — ${r.error}`, 'error')
        else toast(`Configuration loaded: ${baseName(r.file)} (${r.changes.length ? `${r.changes.length} change${r.changes.length === 1 ? '' : 's'}` : 'nothing to change'})`, 'ok')
      }),
      onEvent<Status>('status', setStatus),
      onEvent<RepeaterTabData>('repeater:open', (t) => {
        openRef.current(t, false)
        toast(`AI agent opened Repeater tab “${t.name}”`, 'ok')
      }),
    ]
    return () => offs.forEach((f) => f())
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // Persist tab requests (not responses).
  useEffect(() => {
    const slim = tabs.map(({ name, host, port, tls, raw, fixLength }) => ({ name, host, port, tls, raw, fixLength }))
    localStorage.setItem(TABS_KEY, JSON.stringify(slim))
  }, [tabs])

  const openRepeater = useCallback((t: RepeaterTabData, focus = true) => {
    const tab: RepeaterTab = { ...blankTab(0), ...t, id: newId() }
    setTabs((ts) => {
      // Replace a pristine single default tab instead of piling up.
      if (ts.length === 1 && ts[0].results.length === 0 && ts[0].host === '' && ts[0].name === 'Tab 1') return [tab]
      return [...ts, tab]
    })
    setActiveTab(tab.id)
    if (focus) setView('repeater')
  }, [])
  const openRef = useRef(openRepeater)
  openRef.current = openRepeater

  const sendFlowToRepeater = useCallback(
    (flowId: number, focus = false) => {
      api
        .tabFromFlow(flowId)
        .then((t) => {
          openRepeater(t, focus)
          if (!focus) toast(`Sent #${flowId} to Repeater`, 'ok')
        })
        .catch((e) => toast(errMsg(e), 'error'))
    },
    [openRepeater, toast],
  )

  const updateTab = useCallback<Ctx['updateTab']>((id, patch) => {
    setTabs((ts) => ts.map((t) => (t.id === id ? { ...t, ...(typeof patch === 'function' ? patch(t) : patch) } : t)))
  }, [])

  const closeTab = useCallback((id: string) => {
    setTabs((ts) => {
      const i = ts.findIndex((t) => t.id === id)
      const next = ts.filter((t) => t.id !== id)
      const final = next.length ? next : [blankTab(1)]
      setActiveTab((cur) => (cur === id ? final[Math.max(0, Math.min(i, final.length - 1))].id : cur))
      return final
    })
  }, [])

  const newTab = useCallback(() => {
    setTabs((ts) => {
      const t = blankTab(ts.length + 1)
      setActiveTab(t.id)
      return [...ts, t]
    })
  }, [])

  const value = useMemo<Ctx>(
    () => ({
      view, setView, status, refreshStatus, toast, toasts, tabs, activeTab, setActiveTab,
      openRepeater, sendFlowToRepeater, updateTab, closeTab, newTab,
    }),
    [view, status, refreshStatus, toast, toasts, tabs, activeTab, openRepeater, sendFlowToRepeater, updateTab, closeTab, newTab],
  )
  return <AppCtx.Provider value={value}>{children}</AppCtx.Provider>
}

/** Last component of a file path. */
export function baseName(path: string): string {
  return path.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || path
}
