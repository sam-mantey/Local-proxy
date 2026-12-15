import { useEffect, useState } from 'react'
import { api, errMsg } from '../lib/api'
import type { RulePreview, ScopeMode, ScopeRule, ScopeType } from '../lib/types'
import { Dialog } from './Dialog'

export const RULE_TYPES: { id: ScopeType; label: string; help: string; example: string }[] = [
  { id: 'host', label: 'Host', help: 'A host name or IP address. *.example.com also covers every subdomain; add :port to limit the port; CIDR ranges like 10.0.0.0/24 are accepted.', example: '*.example.com' },
  { id: 'prefix', label: 'URL prefix', help: 'A URL and everything below it. /api covers /api, /api/ and /api/users but not /apiv2. Leave out the scheme to match http and https.', example: 'https://example.com/api' },
  { id: 'exact', label: 'Exact URL', help: 'Exactly this URL, with any query string.', example: 'https://example.com/login' },
  { id: 'regex', label: 'Regex', help: 'An RE2 regular expression searched in the full URL, e.g. https://example.com/a?b=1 (default ports are left out). Use (?i) for case-insensitive.', example: '^https://[^/]+\\.example\\.com/' },
]

interface Props {
  initial: Partial<ScopeRule> | null // null: new rule
  defaultMode: ScopeMode
  onSave: (rules: Pick<ScopeRule, 'mode' | 'type' | 'pattern' | 'enabled'>[]) => Promise<boolean>
  onClose: () => void
}

/** Add or edit a scope rule, with a live preview against the Site Map. */
export function RuleDialog({ initial, defaultMode, onSave, onClose }: Props) {
  const editing = !!initial?.pattern
  const [mode, setMode] = useState<ScopeMode>(initial?.mode ?? defaultMode)
  const [type, setType] = useState<ScopeType>(initial?.type ?? 'host')
  const [pattern, setPattern] = useState(initial?.pattern ?? '')
  const [preview, setPreview] = useState<(RulePreview & { lines: number }) | null>(null)
  const [busy, setBusy] = useState(false)
  const lines = pattern.split('\n').map((l) => l.trim()).filter(Boolean)
  const info = RULE_TYPES.find((t) => t.id === type)!

  useEffect(() => {
    if (!lines.length) { setPreview(null); return }
    let stale = false
    const t = setTimeout(async () => {
      try {
        const ps = await Promise.all(lines.map((p) => api.previewScopeRule({ mode, type, pattern: p, enabled: true })))
        if (stale) return
        const bad = ps.findIndex((p) => p.error)
        if (bad >= 0) {
          setPreview({ ...ps[bad], error: (lines.length > 1 ? `Line ${bad + 1}: ` : '') + ps[bad].error, lines: lines.length })
        } else {
          setPreview({ ...ps[0], endpoints: ps.reduce((n, p) => n + p.endpoints, 0), lines: lines.length })
        }
      } catch (e) {
        if (!stale) setPreview({ pattern: '', error: errMsg(e), endpoints: 0, hosts: 0, total: 0, sample: [], lines: lines.length })
      }
    }, 200)
    return () => { stale = true; clearTimeout(t) }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pattern, type, mode])

  const valid = lines.length > 0 && preview !== null && !preview.error && (editing ? lines.length === 1 : true)
  const save = async () => {
    if (!valid || busy) return
    setBusy(true)
    const ok = await onSave(lines.map((p) => ({ mode, type, pattern: p, enabled: initial?.enabled ?? true })))
    setBusy(false)
    if (ok) onClose()
  }

  return (
    <Dialog
      title={editing ? 'Edit scope rule' : 'Add scope rule'}
      width={560}
      onClose={onClose}
      className="rule-dlg"
      footer={
        <div className="dlg-buttons">
          <span className="spacer" />
          <button onClick={onClose}>Cancel</button>
          <button className="primary" disabled={!valid || busy} onClick={save}>
            {editing ? 'Save' : lines.length > 1 ? `Add ${lines.length} rules` : 'Add'}
          </button>
        </div>
      }
    >
      <div className="rule-form">
        <div className="rf-row">
          <span className="rf-label">Mode</span>
          <div className="seg">
            <button className={mode === 'include' ? 'on' : ''} onClick={() => setMode('include')}>Include in scope</button>
            <button className={mode === 'exclude' ? 'on excl' : ''} onClick={() => setMode('exclude')}>Exclude from scope</button>
          </div>
        </div>
        <div className="rf-row">
          <span className="rf-label">Match by</span>
          <div className="seg">
            {RULE_TYPES.map((t) => <button key={t.id} className={type === t.id ? 'on' : ''} onClick={() => setType(t.id)}>{t.label}</button>)}
          </div>
        </div>
        <div className="field-note">{info.help}</div>
        <div className="rf-row top">
          <span className="rf-label">{editing ? 'Pattern' : 'Pattern(s)'}</span>
          <textarea
            className={`mono grow ${preview?.error ? 'invalid' : ''}`}
            autoFocus
            spellCheck={false}
            rows={editing ? 1 : Math.min(6, Math.max(2, lines.length + 1))}
            placeholder={info.example + (editing ? '' : '\n(one per line to add several)')}
            value={pattern}
            onChange={(e) => setPattern(editing ? e.target.value.replace(/\n/g, '') : e.target.value)}
            onKeyDown={(e) => { if (e.key === 'Enter' && (editing || e.ctrlKey)) { e.preventDefault(); save() } }}
          />
        </div>
        <div className="rule-preview">
          {!preview ? (
            <span className="muted">Matches are previewed against the Site Map as you type.</span>
          ) : preview.error ? (
            <span className="err">{preview.error.charAt(0).toUpperCase() + preview.error.slice(1)}</span>
          ) : (
            <>
              <div>
                {lines.length === 1 && preview.pattern !== lines[0] && <>Saved as <code>{preview.pattern}</code> · </>}
                Matches <b>{preview.endpoints.toLocaleString()}</b> of {preview.total.toLocaleString()} Site Map endpoints
                {lines.length === 1 && <> on <b>{preview.hosts}</b> host{preview.hosts === 1 ? '' : 's'}</>}
                {lines.length > 1 && <> across {lines.length} rules</>}
              </div>
              {preview.sample.length > 0 && (
                <ul className="rp-sample">{preview.sample.map((s) => <li key={s} className="mono">{s}</li>)}</ul>
              )}
            </>
          )}
        </div>
      </div>
    </Dialog>
  )
}
