import { useEffect, useMemo, useRef, useState } from 'react'
import { SortDown, SortUp } from './Icons'

export interface VCol<T> {
  id: string
  head: string
  title?: string
  width: number
  grow?: boolean
  align?: 'right'
  cls?: string
  cell: (r: T) => React.ReactNode
  cellClass?: (r: T) => string
  /** Value used for sorting; omit to make the column unsortable. */
  sort?: (r: T) => string | number
}

interface Props<T> {
  cols: VCol<T>[]
  rows: T[]
  rowKey: (r: T) => string | number
  selected?: string | number | null
  onSelect?: (r: T) => void
  onActivate?: (r: T) => void // double-click / Enter
  onContextMenu?: (e: React.MouseEvent, r: T) => void
  rowClass?: (r: T) => string
  empty?: React.ReactNode
}

const ROW_H = 24
const HEAD_H = 26

/**
 * Virtualised, horizontally scrollable table with three-state column sorting
 * (descending, ascending, original order). Same look as HTTP History.
 */
export function VTable<T>({ cols, rows, rowKey, selected, onSelect, onActivate, onContextMenu, rowClass, empty }: Props<T>) {
  const [sort, setSort] = useState<{ id: string; desc: boolean } | null>(null)
  const [scrollTop, setScrollTop] = useState(0)
  const [viewH, setViewH] = useState(300)
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const el = ref.current
    if (!el) return
    const ro = new ResizeObserver(() => setViewH(el.clientHeight))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const sorted = useMemo(() => {
    const c = sort && cols.find((x) => x.id === sort.id)
    if (!sort || !c?.sort) return rows
    const key = c.sort
    const dir = sort.desc ? -1 : 1
    // Empty values sort last in both directions.
    return rows.slice().sort((a, b) => {
      const x = key(a), y = key(b)
      const ex = x === '' || x === 0, ey = y === '' || y === 0
      if (ex !== ey) return ex ? 1 : -1
      if (typeof x === 'number' && typeof y === 'number') return (x - y) * dir
      return String(x).localeCompare(String(y), undefined, { numeric: true, sensitivity: 'base' }) * dir
    })
  }, [rows, sort, cols])

  const width = cols.reduce((n, c) => n + c.width, 0)
  const first = Math.max(0, Math.floor(scrollTop / ROW_H) - 8)
  const last = Math.min(sorted.length, Math.ceil((scrollTop + viewH) / ROW_H) + 8)
  const style = (c: VCol<T>): React.CSSProperties => ({ flex: `${c.grow ? 1 : 0} 0 ${c.width}px`, width: c.width })

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!sorted.length || !onSelect) return
    const idx = sorted.findIndex((r) => rowKey(r) === selected)
    if (e.key === 'Enter' && idx >= 0) { onActivate?.(sorted[idx]); return }
    const step = { ArrowDown: 1, ArrowUp: -1, PageDown: 10, PageUp: -10, Home: -sorted.length, End: sorted.length }[e.key]
    if (step === undefined) return
    e.preventDefault()
    const n = Math.max(0, Math.min(sorted.length - 1, idx + step))
    onSelect(sorted[n])
    const el = ref.current
    if (el) {
      const top = n * ROW_H, room = el.clientHeight - HEAD_H
      if (top < el.scrollTop) el.scrollTop = top
      else if (top + ROW_H > el.scrollTop + room) el.scrollTop = top + ROW_H - room
    }
  }

  return (
    <div className="table" tabIndex={0} onKeyDown={onKeyDown}>
      <div className="tscroll" ref={ref} onScroll={(e) => setScrollTop(e.currentTarget.scrollTop)}>
        <div className="tinner" style={{ minWidth: width }}>
          <div className="thead">
            {cols.map((c) => (
              <div
                key={c.id}
                className={`th ${c.align === 'right' ? 'right' : ''} ${sort?.id === c.id ? 'sorted' : ''} ${c.sort ? '' : 'nosort'}`}
                style={style(c)}
                title={c.title ?? (c.sort ? `${c.head} — click to sort` : c.head)}
                onClick={() => c.sort && setSort((s) => (!s || s.id !== c.id ? { id: c.id, desc: true } : s.desc ? { id: c.id, desc: false } : null))}
              >
                <span className="th-label">{c.head}</span>
                {sort?.id === c.id && (sort.desc ? <SortDown /> : <SortUp />)}
              </div>
            ))}
          </div>
          {sorted.length === 0 ? (
            <div className="empty table-empty">{empty ?? 'Nothing to show.'}</div>
          ) : (
            <div className="trows" style={{ height: sorted.length * ROW_H }}>
              {sorted.slice(first, last).map((r, i) => {
                const k = rowKey(r)
                return (
                  <div
                    key={k}
                    className={`tr ${k === selected ? 'sel focus' : ''} ${rowClass?.(r) ?? ''}`}
                    style={{ top: (first + i) * ROW_H }}
                    onMouseDown={(e) => e.button === 0 && onSelect?.(r)}
                    onDoubleClick={() => onActivate?.(r)}
                    onContextMenu={(e) => { e.preventDefault(); onSelect?.(r); onContextMenu?.(e, r) }}
                  >
                    {cols.map((c) => (
                      <div key={c.id} className={`td ${c.cls ?? ''} ${c.align === 'right' ? 'right' : ''} ${c.cellClass?.(r) ?? ''}`} style={style(c)}>
                        {c.cell(r)}
                      </div>
                    ))}
                  </div>
                )
              })}
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
