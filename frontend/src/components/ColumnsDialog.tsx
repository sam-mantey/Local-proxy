import { useEffect, useRef, useState } from 'react'
import { DEFAULT_LAYOUT, colById, type Layout } from '../lib/columns'
import { Dialog } from './Dialog'
import { GripIcon } from './Icons'

interface Props {
  layout: Layout
  onChange: (l: Layout) => void
  onClose: () => void
}

const ROW = 26

/**
 * Column manager. Tick to show a column, drag a row to change its position.
 * Changes apply to the table immediately and are saved as they are made.
 */
export function ColumnsDialog({ layout, onChange, onClose }: Props) {
  const listRef = useRef<HTMLDivElement>(null)
  const [dragId, setDragId] = useState<string | null>(null)
  // A press anywhere on a row arms a drag; it starts once the pointer has
  // moved a few pixels, so plain clicks still toggle the checkbox.
  const armed = useRef<{ id: string; y: number } | null>(null)
  const dragged = useRef(false)
  const latest = useRef(layout)
  latest.current = layout

  useEffect(() => {
    const onMove = (e: MouseEvent) => {
      const a = armed.current
      if (!a) return
      if (!dragged.current) {
        if (Math.abs(e.clientY - a.y) < 4) return
        dragged.current = true
        setDragId(a.id)
      }
      const dragId = a.id
      const el = listRef.current
      if (!el) return
      const l = latest.current
      const from = l.order.indexOf(dragId)
      const y = e.clientY - el.getBoundingClientRect().top + el.scrollTop
      const to = Math.max(0, Math.min(l.order.length - 1, Math.floor(y / ROW)))
      if (to === from) return
      const order = l.order.slice()
      order.splice(to, 0, order.splice(from, 1)[0])
      onChange({ ...l, order })
    }
    const onUp = () => {
      armed.current = null
      setDragId(null)
      // Let the click that ends a drag be swallowed (see onClickCapture), then reset.
      setTimeout(() => { dragged.current = false }, 0)
    }
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
    return () => {
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
    }
  }, [onChange])

  const toggle = (id: string, show: boolean) => {
    const hidden = layout.hidden.filter((x) => x !== id)
    if (!show) hidden.push(id)
    if (hidden.length >= layout.order.length) return // keep at least one column
    onChange({ ...layout, hidden })
  }
  const move = (id: string, d: number) => {
    const from = layout.order.indexOf(id)
    const to = from + d
    if (to < 0 || to >= layout.order.length) return
    const order = layout.order.slice()
    order.splice(to, 0, order.splice(from, 1)[0])
    onChange({ ...layout, order })
  }
  const shown = layout.order.length - layout.hidden.length
  const isDefault = JSON.stringify(layout) === JSON.stringify(DEFAULT_LAYOUT)

  return (
    <Dialog
      title="Table layout"
      width={340}
      onClose={onClose}
      className="cols-dlg"
      footer={
        <div className="dlg-buttons">
          <button disabled={isDefault} onClick={() => onChange(DEFAULT_LAYOUT)} title="Default columns, order and widths">Restore Defaults</button>
          <span className="spacer" />
          <span className="muted small">Saved automatically</span>
          <button className="primary" onClick={onClose}>Done</button>
        </div>
      }
    >
      <div className="cols-hint">
        <span>{shown} of {layout.order.length} columns shown</span>
        <span className="muted">Drag rows to reorder</span>
      </div>
      <div ref={listRef} className={`cols-list ${dragId ? 'dragging' : ''}`}>
        {layout.order.map((id) => {
          const c = colById(id)!
          const on = !layout.hidden.includes(id)
          return (
            <div
              key={id}
              className={`cols-row ${dragId === id ? 'drag' : ''} ${on ? '' : 'off'}`}
              onMouseDown={(e) => {
                if (e.button !== 0) return
                armed.current = { id, y: e.clientY }
              }}
              onClickCapture={(e) => {
                if (dragged.current) { e.preventDefault(); e.stopPropagation() }
              }}
              onKeyDown={(e) => {
                if (e.altKey && e.key === 'ArrowUp') { e.preventDefault(); move(id, -1) }
                if (e.altKey && e.key === 'ArrowDown') { e.preventDefault(); move(id, 1) }
              }}
            >
              <span className="grip"><GripIcon /></span>
              <label className="check">
                <input type="checkbox" checked={on} onChange={(e) => toggle(id, e.target.checked)} title="Alt+↑ / Alt+↓ moves this column" />
                {c.label}
              </label>
            </div>
          )
        })}
      </div>
    </Dialog>
  )
}
