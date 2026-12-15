import { useEffect, useState } from 'react'
import { api, errMsg } from '../../lib/api'
import { useApp } from '../../lib/store'
import type { ScopeCheck, ScopeMode, ScopeRule } from '../../lib/types'
import { RULE_TYPES, RuleDialog } from '../../components/RuleDialog'
import { ScopeMark } from '../../components/Icons'

interface Props {
  rules: ScopeRule[]
  onRules: (r: ScopeRule[]) => void
  onShowSiteMap: () => void
}

const typeLabel = (t: string) => RULE_TYPES.find((x) => x.id === t)?.label ?? t

/** Target → Scope: include/exclude rules. Every change applies immediately. */
export function ScopePanel({ rules, onRules, onShowSiteMap }: Props) {
  const { toast } = useApp()
  const [dialog, setDialog] = useState<{ index: number | null; mode: ScopeMode } | null>(null)
  const [testURL, setTestURL] = useState('')
  const [check, setCheck] = useState<ScopeCheck | null>(null)

  const save = async (next: ScopeRule[]): Promise<boolean> => {
    try {
      onRules(await api.saveScopeRules(next))
      return true
    } catch (e) {
      toast(errMsg(e), 'error')
      return false
    }
  }

  useEffect(() => {
    if (!testURL.trim()) { setCheck(null); return }
    let stale = false
    const t = setTimeout(() => {
      api.checkScopeURL(testURL.trim()).then((c) => !stale && setCheck(c)).catch(() => {})
    }, 200)
    return () => { stale = true; clearTimeout(t) }
  }, [testURL, rules])

  const section = (mode: ScopeMode) => {
    const items = rules.map((r, i) => ({ r, i })).filter((x) => x.r.mode === mode)
    const incl = mode === 'include'
    return (
      <section className={`scope-sec ${mode}`}>
        <div className="scope-sec-head">
          <ScopeMark state={incl ? 'in' : 'excluded'} />
          <h3>{incl ? 'Include in scope' : 'Exclude from scope'}</h3>
          <span className="muted small">{incl ? 'URLs matching any of these are in scope…' : '…unless they match one of these.'}</span>
          <span className="spacer" />
          <button className="small" onClick={() => setDialog({ index: null, mode })}>Add…</button>
        </div>
        {items.length === 0 ? (
          <div className="scope-empty">
            {incl
              ? <>No include rules, so nothing is in scope. Add a host or URL, or right-click a host in the <button className="link" onClick={onShowSiteMap}>Site Map</button> and choose <i>Add to scope</i>.</>
              : 'No exclude rules.'}
          </div>
        ) : (
          <table className="scope-table">
            <thead>
              <tr><th className="c-on">On</th><th className="c-type">Type</th><th>Pattern</th><th className="c-act" /></tr>
            </thead>
            <tbody>
              {items.map(({ r, i }) => (
                <tr key={r.id || i} className={r.enabled ? '' : 'off'} onDoubleClick={() => setDialog({ index: i, mode })}>
                  <td className="c-on">
                    <input type="checkbox" checked={r.enabled} title={r.enabled ? 'Disable rule' : 'Enable rule'}
                      onChange={(e) => save(rules.map((x, j) => (j === i ? { ...x, enabled: e.target.checked } : x)))} />
                  </td>
                  <td className="c-type">{typeLabel(r.type)}</td>
                  <td className="mono pat" title={r.pattern}>{r.pattern}</td>
                  <td className="c-act">
                    <button className="small" onClick={() => setDialog({ index: i, mode })}>Edit</button>
                    <button className="small danger" onClick={() => save(rules.filter((_, j) => j !== i))}>Remove</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>
    )
  }

  return (
    <div className="scope-panel">
      <div className="scope-inner">
        <p className="scope-intro">
          A URL is <b>in scope</b> when it matches an enabled include rule and no enabled exclude rule. Scope drives the
          HTTP History and Site Map filters, the optional <i>only intercept in-scope items</i> setting and what AI agents see
          as in scope. It never blocks or changes traffic. Changes apply immediately.
        </p>
        <div className="scope-test">
          <span className="rf-label">Test a URL</span>
          <input className="mono grow" spellCheck={false} placeholder="https://example.com/api/users?id=1" value={testURL} onChange={(e) => setTestURL(e.target.value)} />
          {check && (check.error
            ? <span className="err small">{check.error.charAt(0).toUpperCase() + check.error.slice(1)}</span>
            : <span className={`check-res ${check.inScope ? 'in' : check.exclude ? 'excluded' : 'out'}`}>
                <ScopeMark state={check.inScope ? 'in' : check.exclude ? 'excluded' : 'out'} />
                <b>{check.inScope ? 'In scope' : 'Out of scope'}</b>
                <span className="muted">{check.explains}</span>
              </span>)}
        </div>
        {section('include')}
        {section('exclude')}
      </div>
      {dialog && (
        <RuleDialog
          initial={dialog.index === null ? null : rules[dialog.index]}
          defaultMode={dialog.mode}
          onClose={() => setDialog(null)}
          onSave={(made) => {
            if (dialog.index === null) return save([...rules, ...made.map((m) => ({ ...m, id: 0 }))])
            return save(rules.map((x, j) => (j === dialog.index ? { ...x, ...made[0] } : x)))
          }}
        />
      )}
    </div>
  )
}
