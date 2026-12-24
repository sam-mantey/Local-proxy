// Typed access to the Go backend. Wails injects window.go.main.App.* (one
// promise-returning function per exported Go method) and window.runtime.
import type {
  ConfigReport, Filter, FlowDetail, FlowSummary, HistoryPage, InterceptItem, Report, RepeaterTabData, RulePreview,
  ScopeChange, ScopeCheck, ScopeRule, SendRequest, SendResult, Settings, SiteMapWire, Status,
} from './types'

type Fn = (...args: unknown[]) => Promise<unknown>

declare global {
  interface Window {
    go?: { main?: { App?: Record<string, Fn> } }
    runtime?: {
      EventsOn: (name: string, cb: (...data: unknown[]) => void) => () => void
      BrowserOpenURL: (url: string) => void
      WindowIsMaximised?: () => Promise<boolean>
      WindowGetSize?: () => Promise<{ w: number; h: number }>
      ClipboardSetText?: (text: string) => Promise<boolean>
    }
  }
}

function call<T>(method: string, ...args: unknown[]): Promise<T> {
  const fn = window.go?.main?.App?.[method]
  if (!fn) return Promise.reject(new Error(`backend unavailable (${method})`))
  return fn(...args) as Promise<T>
}

export const api = {
  initError: () => call<string>('InitError'),
  status: () => call<Status>('GetStatus'),
  settings: () => call<Settings>('GetSettings'),
  saveSettings: (s: Settings) => call<void>('SaveSettings', s),
  generateToken: () => call<string>('GenerateToken'),
  startProxy: () => call<void>('StartProxy'),
  stopProxy: () => call<void>('StopProxy'),
  setIntercept: (req: boolean, resp: boolean) => call<void>('SetIntercept', req, resp),
  queue: () => call<InterceptItem[]>('GetQueue'),
  forward: (id: number, raw: string, interceptResponse: boolean) => call<void>('ForwardIntercepted', id, raw, interceptResponse),
  drop: (id: number) => call<void>('DropIntercepted', id),
  forwardAll: () => call<number>('ForwardAll'),
  history: (f: Filter) => call<HistoryPage>('GetHistory', f),
  flow: (id: number) => call<FlowDetail>('GetFlow', id),
  analyze: (id: number) => call<Report>('AnalyzeFlow', id),
  annotate: (id: number, highlight: string, notes: string) => call<void>('AnnotateFlow', id, highlight, notes),
  deleteFlows: (ids: number[]) => call<void>('DeleteFlows', ids),
  clearHistory: () => call<boolean>('ClearHistory'),
  send: (r: SendRequest) => call<SendResult>('SendRequest', r),
  tabFromFlow: (id: number) => call<RepeaterTabData>('TabFromFlow', id),
  exportCA: () => call<string>('ExportCA'),
  launchBrowser: () => call<void>('LaunchBrowser'),
  mcpConfig: () => call<Record<string, string>>('MCPConfig'),
  clipboard: (text: string) => call<void>('ClipboardSet', text),
  uiState: () => call<Record<string, string>>('GetUIState'),
  setUIState: (key: string, value: string) => call<void>('SetUIState', key, value),
  scopeRules: () => call<ScopeRule[]>('GetScopeRules'),
  saveScopeRules: (rules: ScopeRule[]) => call<ScopeRule[]>('SaveScopeRules', rules),
  checkScopeURL: (url: string) => call<ScopeCheck>('CheckScopeURL', url),
  previewScopeRule: (r: Partial<ScopeRule>) => call<RulePreview>('PreviewScopeRule', r),
  includeInScope: (r: Partial<ScopeRule>) => call<ScopeChange>('IncludeInScope', r),
  excludeFromScope: (r: Partial<ScopeRule>, url: string) => call<ScopeChange>('ExcludeFromScope', r, url),
  siteMap: (after: number) => call<SiteMapWire>('GetSiteMap', after),
  endpointFlows: (id: number) => call<FlowSummary[]>('GetEndpointFlows', id),
  deleteEndpoints: (ids: number[]) => call<void>('DeleteEndpoints', ids),
  clearSiteMap: () => call<boolean>('ClearSiteMap'),
  /** Pick, preview, confirm and apply a configuration file; null if cancelled. */
  loadConfigFile: () => call<ConfigReport | null>('LoadConfigFile'),
  /** Save settings and scope to a file; '' if cancelled. */
  saveConfigFile: () => call<string>('SaveConfigFile'),
  configReports: () => call<ConfigReport[]>('GetConfigReports'),
  /** path '' opens a file dialog. Returns the new startup list. */
  addStartupConfigFile: (path: string) => call<string[] | null>('AddStartupConfigFile', path),
  removeStartupConfigFile: (path: string) => call<string[] | null>('RemoveStartupConfigFile', path),
}

export function onEvent<T>(name: string, cb: (data: T) => void): () => void {
  if (!window.runtime?.EventsOn) return () => {}
  return window.runtime.EventsOn('lp:' + name, (d) => cb(d as T))
}

export function errMsg(e: unknown): string {
  if (e instanceof Error) return e.message
  return String(e)
}
