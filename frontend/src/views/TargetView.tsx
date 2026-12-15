import { useEffect, useState } from 'react'
import { api, onEvent } from '../lib/api'
import { getPref, setPref } from '../lib/prefs'
import type { ScopeRule } from '../lib/types'
import { SiteMapPanel } from './target/SiteMapPanel'
import { ScopePanel } from './target/ScopePanel'

type Tab = 'sitemap' | 'scope'

const TAB_EVENT = 'lp-target-tab'

/** Switch Target to a sub-tab (used by links elsewhere in the app). */
export function showTargetTab(tab: Tab) {
  window.dispatchEvent(new CustomEvent<Tab>(TAB_EVENT, { detail: tab }))
}

/** Target: the Site Map built from proxy traffic, and the testing scope. */
export function TargetView({ active }: { active: boolean }) {
  const [tab, setTab] = useState<Tab>(() => (getPref<string>('target.tab', 'sitemap') === 'scope' ? 'scope' : 'sitemap'))
  const [rules, setRules] = useState<ScopeRule[]>([])
  useEffect(() => setPref('target.tab', tab), [tab])
  useEffect(() => {
    const on = (e: Event) => setTab((e as CustomEvent<Tab>).detail)
    window.addEventListener(TAB_EVENT, on)
    return () => window.removeEventListener(TAB_EVENT, on)
  }, [])
  useEffect(() => {
    api.scopeRules().then(setRules).catch(() => {})
    // Scope can also change from the Site Map, HTTP History or an AI agent.
    return onEvent<ScopeRule[]>('scope', (r) => setRules(r ?? []))
  }, [])

  const include = rules.filter((r) => r.mode === 'include' && r.enabled).length
  const exclude = rules.filter((r) => r.mode === 'exclude' && r.enabled).length
  return (
    <div className="target-view">
      <div className="subtabs">
        <button className={tab === 'sitemap' ? 'on' : ''} onClick={() => setTab('sitemap')}>Site map</button>
        <button className={tab === 'scope' ? 'on' : ''} onClick={() => setTab('scope')}>
          Scope
          <span className="subtab-count" title={`${include} include, ${exclude} exclude rules enabled`}>{include + exclude}</span>
        </button>
      </div>
      <div className="subview" hidden={tab !== 'sitemap'}>
        <SiteMapPanel active={active && tab === 'sitemap'} scopeDefined={include > 0} onShowScope={() => setTab('scope')} />
      </div>
      <div className="subview" hidden={tab !== 'scope'}>
        <ScopePanel rules={rules} onRules={setRules} onShowSiteMap={() => setTab('sitemap')} />
      </div>
    </div>
  )
}
