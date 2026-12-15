import { useEffect, useState } from 'react'
import type { FlowDetail, MessageView } from '../lib/types'
import type { Span } from '../lib/httpparse'
import { fmtBytes } from '../lib/http'
import { MessageEditor, type Locate } from './MessageEditor'

interface Props {
  title: React.ReactNode
  msg: MessageView | null | undefined
  emptyText?: string
  actions?: React.ReactNode
  prefKey: string
  onSelectRaw?: (span: Span) => void
  locate?: Locate | null
}

/** The message text a captured MessageView stands for (binary bodies omitted). */
export function viewRaw(msg: MessageView | null | undefined): string | null {
  if (!msg) return null
  return msg.isBinary ? msg.head : msg.raw
}

/** Read-only Pretty/Raw/Render viewer for captured traffic. It never changes the message. */
export function MessageViewer({ title, msg, emptyText, actions, prefKey, onSelectRaw, locate }: Props) {
  const note = !msg ? undefined
    : msg.isBinary ? `[binary body: ${fmtBytes(msg.decodedSize)}, ${msg.contentType || 'unknown type'} — not shown as text]`
    : msg.truncated ? `[… the body is ${fmtBytes(msg.decodedSize)}; only its first 4 MB were loaded into the viewer]` : undefined
  const html = msg && !msg.isBinary ? msg.html ?? null : null
  return (
    <MessageEditor
      raw={viewRaw(msg)}
      title={title}
      actions={actions}
      emptyText={emptyText}
      note={note}
      complete={!msg?.truncated}
      html={html}
      prefKey={prefKey}
      onSelectRaw={onSelectRaw}
      locate={locate}
      meta={msg && (
        <span className="muted small">
          {fmtBytes(msg.bodySize)}
          {msg.encoding ? ` · ${msg.encoding} → ${fmtBytes(msg.decodedSize)}` : ''}
        </span>
      )}
    />
  )
}

/**
 * For traffic edited while intercepted: which version of the request and
 * response to show. Resets to the edited (sent) version for each new flow.
 */
export function useOriginals(detail: FlowDetail | null) {
  const [orig, setOrig] = useState({ request: false, response: false })
  const id = detail?.id
  useEffect(() => setOrig({ request: false, response: false }), [id])
  const request = detail ? (orig.request && detail.originalRequest ? detail.originalRequest : detail.request) : null
  const response = detail ? (orig.response && detail.originalResponse ? detail.originalResponse : detail.response) : null
  const toggle = (side: 'request' | 'response') => {
    const has = side === 'request' ? detail?.originalRequest : detail?.originalResponse
    if (!has) return null
    return (
      <div className="seg orig-seg" title="This message was edited while intercepted. History keeps both versions.">
        <button className={!orig[side] ? 'on' : ''} onClick={() => setOrig((o) => ({ ...o, [side]: false }))}>Edited</button>
        <button className={orig[side] ? 'on' : ''} onClick={() => setOrig((o) => ({ ...o, [side]: true }))}>Original</button>
      </div>
    )
  }
  return { request, response, toggle, key: `${id}:${orig.request}:${orig.response}` }
}
