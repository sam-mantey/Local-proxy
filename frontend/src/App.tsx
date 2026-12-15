import { useEffect } from 'react'
import { useApp, type View } from './lib/store'
import { ProxyView } from './views/ProxyView'
import { HistoryView } from './views/HistoryView'
import { TargetView } from './views/TargetView'
import { RepeaterView } from './views/RepeaterView'
import { SettingsView } from './views/SettingsView'

const NAV: { id: View; label: string; key: string }[] = [
  { id: 'proxy', label: 'Proxy', key: '1' },
  { id: 'target', label: 'Target', key: '2' },
  { id: 'history', label: 'HTTP History', key: '3' },
  { id: 'repeater', label: 'Repeater', key: '4' },
  { id: 'settings', label: 'Settings', key: '5' },
]

export default function App() {
  const { view, setView, status, toasts, tabs } = useApp()

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.altKey && !e.ctrlKey) {
        const n = NAV.find((x) => x.key === e.key)
        if (n) {
          e.preventDefault()
          setView(n.id)
        }
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [setView])

  const queue = status?.queueLen ?? 0
  return (
    <div className="app">
      <header className="topbar">
        <div className="brand">
          <Logo />
          <span className="brand-name">LightProxy</span>
        </div>
        <nav>
          {NAV.map((n) => (
            <button key={n.id} className={view === n.id ? 'active' : ''} onClick={() => setView(n.id)} title={`Alt+${n.key}`}>
              {n.label}
              {n.id === 'proxy' && queue > 0 && <span className="badge pulse">{queue}</span>}
              {n.id === 'repeater' && tabs.length > 1 && <span className="badge dim">{tabs.length}</span>}
            </button>
          ))}
        </nav>
        <span className="spacer" />
        <div className={`pill ${status?.interceptRequests ? 'warn' : ''}`}>
          Intercept {status?.interceptRequests ? 'ON' : 'off'}
        </div>
      </header>

      <main>
        {/* Views stay mounted so editors keep state while switching. */}
        <div className="view" hidden={view !== 'proxy'}><ProxyView /></div>
        <div className="view" hidden={view !== 'target'}><TargetView active={view === 'target'} /></div>
        <div className="view" hidden={view !== 'history'}><HistoryView active={view === 'history'} /></div>
        <div className="view" hidden={view !== 'repeater'}><RepeaterView /></div>
        <div className="view" hidden={view !== 'settings'}><SettingsView active={view === 'settings'} /></div>
      </main>

      <footer className="statusbar">
        <span className={`dot ${status?.proxyRunning ? 'ok' : 'bad'}`} />
        <span className="sb-item">{status?.proxyRunning ? <>Proxy listening on <b>{status.proxyAddr}</b></> : <>Proxy stopped{status?.proxyError ? ` — ${status.proxyError}` : ''}</>}</span>
        <span className="sep" />
        <span className={`dot ${status?.mcpRunning ? 'ok' : 'off'}`} />
        <span className="sb-item">{status?.mcpRunning ? <>MCP <b>{status.mcpUrl}</b></> : <>MCP {status?.mcpError ? `error: ${status.mcpError}` : 'off'}</>}</span>
        <span className="spacer" />
        <span className="muted legal">For authorised testing only · v{status?.version ?? ''}</span>
      </footer>

      <div className="toasts">
        {toasts.map((t) => <div key={t.id} className={`toast ${t.kind}`}>{t.text}</div>)}
      </div>
    </div>
  )
}

function Logo() {
  return (
    <svg width="22" height="22" viewBox="0 0 64 64" aria-hidden>
      <defs>
        <linearGradient id="lg" x1="0" y1="0" x2="1" y2="1">
          <stop offset="0" stopColor="#ff8a4c" />
          <stop offset="1" stopColor="#ff4f2e" />
        </linearGradient>
      </defs>
      <path d="M32 4 8 13v17c0 15 10 26 24 30 14-4 24-15 24-30V13L32 4z" fill="url(#lg)" />
      <path d="M35 14 22 35h9l-3 15 14-22h-9l2-14z" fill="#16181d" />
    </svg>
  )
}
