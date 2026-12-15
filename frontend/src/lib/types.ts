// Mirrors of the Go types returned by the Wails backend (app.go / internal/core).

export interface Header { name: string; value: string }
export interface Param { source: string; name: string; value: string }

export interface FlowSummary {
  id: number
  time: string
  source: 'proxy' | 'repeater' | 'mcp' | string
  scheme: string
  host: string
  port: number
  method: string
  path: string
  status: number
  mime: string
  reqLen: number
  respLen: number
  durationMs: number
  error?: string
  edited: boolean
  highlight: string
  notes: string
  ext: string
  title: string
  ip: string
  listenerPort: number
  url: string
}

export interface MessageView {
  raw: string
  head: string
  startLine: string
  headers: Header[]
  /** The decoded body, only for HTML (for rendering); otherwise read it from raw. */
  html?: string
  isBinary: boolean
  bodySize: number
  decodedSize: number
  contentType: string
  encoding: string
  truncated: boolean
}

export interface FlowDetail extends FlowSummary {
  request: MessageView
  response: MessageView | null
  params: Param[]
  /** As captured, before being edited while intercepted (null when not edited). */
  originalRequest: MessageView | null
  originalResponse: MessageView | null
}

export interface Filter {
  query?: string
  host?: string
  method?: string
  status?: string
  source?: string
  mime?: string
  highlight?: string
  afterId?: number
  beforeId?: number
  limit?: number
  offset?: number
  ascending?: boolean
  hosts?: string[]
  regex?: boolean
  caseSensitive?: boolean
  negative?: boolean
  scopeOnly?: boolean
  hideNoResponse?: boolean
  paramsOnly?: boolean
  hideMime?: string[]
  hideStatus?: number[]
  showExt?: string[]
  hideExt?: string[]
  notesOnly?: boolean
  highlightedOnly?: boolean
  listenerPort?: number
  sortBy?: string
  sortDesc?: boolean
}

/** total: flows matching the filter; all: flows in history. */
export interface HistoryPage { flows: FlowSummary[]; total: number; all: number }

export interface InterceptItem {
  id: number
  kind: 'request' | 'response'
  time: string
  method: string
  url: string
  host: string
  port: number
  tls: boolean
  status?: number
  raw: string
  request?: string
}

export interface Status {
  version: string
  proxyRunning: boolean
  proxyAddr: string
  proxyError: string
  interceptRequests: boolean
  interceptResponses: boolean
  queueLen: number
  mcpRunning: boolean
  mcpUrl: string
  mcpError: string
  caFingerprint: string
  caPath: string
  configDir: string
  dataDir: string
}

export interface Settings {
  proxyAddr: string
  interceptRequests: boolean
  interceptResponses: boolean
  interceptScopeOnly: boolean
  interceptSkipExt: string[]
  scope?: string[] // v0.2 host list; imported into scope rules on upgrade
  passthrough: string[]
  upstreamProxy: string
  timeoutSec: number
  maxBodyMB: number
  recordRepeater: boolean
  mcpEnabled: boolean
  mcpAddr: string
  mcpToken: string
  mcpAllowIntercept: boolean
}

export interface SendRequest { host: string; port: number; tls: boolean; raw: string; fixLength: boolean; source?: string }

export interface SendResult {
  flowId: number
  status: number
  durationMs: number
  ttfbMs: number
  sent: string
  response: MessageView | null
  error: string
}

export interface RepeaterTabData { name: string; host: string; port: number; tls: boolean; raw: string }

export interface Finding { severity: 'info' | 'low' | 'medium' | 'high'; title: string; detail: string }
export interface Report { findings: Finding[]; technologies: string[]; reflectedParams: string[] }

// ---- Target ----

export type ScopeMode = 'include' | 'exclude'
export type ScopeType = 'host' | 'prefix' | 'exact' | 'regex'

export interface ScopeRule { id: number; mode: ScopeMode; type: ScopeType; pattern: string; enabled: boolean }

export interface ScopeCheck {
  url: string
  inScope: boolean
  include: ScopeRule | null
  exclude: ScopeRule | null
  error: string
  defined: boolean
  explains: string
}

export interface RulePreview { pattern: string; error: string; endpoints: number; hosts: number; total: number; sample: string[] }
export interface ScopeChange { message: string; rules: ScopeRule[] }

/** A Site Map entry: one method + URL without query string. */
export interface Endpoint {
  id: number
  scheme: string
  host: string
  port: number
  method: string
  path: string
  hits: number
  firstSeen: number
  lastSeen: number
  lastFlowId: number
  status: number
  mime: string
  title: string
  respLen: number
  params: boolean
  inScope: boolean
  excluded: boolean
}

/** One compact Site Map page as sent by the backend (see decodeSiteMap). */
export interface SiteMapWire {
  origins: [string, string, number][]
  rows: [number, number, string, string, number, number, number, number, number, string, string, number, number][]
  cursor: number
  more: boolean
  defined: boolean
}
