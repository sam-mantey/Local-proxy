import type { FlowDetail } from '../lib/types'
import { protoOfRaw } from '../lib/http'

/**
 * HTTP version(s) of an exchange: the client-side version, plus the upstream
 * one when LightProxy translated between them (e.g. HTTP/2 → HTTP/1.1).
 */
export function ProtoChip({ client, upstream, kind = 'proxy' }: { client: string; upstream?: string; kind?: 'proxy' | 'repeater' }) {
  if (!client && !upstream) return null
  const xlat = !!client && !!upstream && client !== upstream
  const side = kind === 'proxy' ? 'client ↔ LightProxy' : 'request as written'
  return (
    <>
      {client && <span className={`proto-chip ${client === 'HTTP/2' ? 'h2' : ''}`} title={`HTTP version: ${side}`}>{client}</span>}
      {xlat && <span className="proto-chip xlat" title={`LightProxy → server used ${upstream} (translated from ${client})`}>→ {upstream}</span>}
    </>
  )
}

/**
 * For translated exchanges: the version the response was received in
 * (from the server's status line), which differs from what the client got.
 */
export function serverProtoChip(d: FlowDetail) {
  const v = protoOfRaw(d.response?.head)
  if (!v || !d.clientProto || v === d.clientProto) return null
  return <span className="proto-chip xlat" title={`The response is shown as the server sent it (${v}); the client received it over ${d.clientProto}`}>from server: {v}</span>
}
