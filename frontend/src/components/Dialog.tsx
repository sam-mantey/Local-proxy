import { useEffect, useRef, useState } from 'react'
import { CloseIcon } from './Icons'

interface Props {
  title: string
  width?: number
  onClose: () => void
  footer?: React.ReactNode
  children: React.ReactNode
  className?: string
}

/**
 * Compact modal dialog. It can be moved by its title bar, closes on Escape,
 * and always fits inside the window: the body scrolls when space is short.
 */
export function Dialog({ title, width = 560, onClose, footer, children, className }: Props) {
  const [pos, setPos] = useState({ x: 0, y: 0 })
  const drag = useRef<{ sx: number; sy: number; ox: number; oy: number } | null>(null)
  const boxRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') { e.stopPropagation(); onClose() }
    }
    const onMove = (e: MouseEvent) => {
      const d = drag.current
      if (!d || !boxRef.current) return
      // Keep the title bar reachable.
      const r = boxRef.current.getBoundingClientRect()
      const maxX = (window.innerWidth - r.width) / 2 + r.width - 80
      const maxY = (window.innerHeight - r.height) / 2
      setPos({
        x: Math.max(-maxX, Math.min(maxX, d.ox + e.clientX - d.sx)),
        y: Math.max(-maxY, Math.min(maxY + r.height - 40, d.oy + e.clientY - d.sy)),
      })
    }
    const onUp = () => { drag.current = null }
    window.addEventListener('keydown', onKey, true)
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
    return () => {
      window.removeEventListener('keydown', onKey, true)
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
    }
  }, [onClose])

  // Re-centre if the window is resized so the dialog can never be stranded off-screen.
  useEffect(() => {
    const onResize = () => setPos({ x: 0, y: 0 })
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [])

  return (
    <div className="dlg-backdrop">
      <div
        ref={boxRef}
        className={`dlg ${className ?? ''}`}
        role="dialog"
        aria-label={title}
        style={{ width, transform: `translate(${pos.x}px, ${pos.y}px)` }}
      >
        <div
          className="dlg-title"
          onMouseDown={(e) => {
            if ((e.target as HTMLElement).closest('button')) return
            e.preventDefault()
            drag.current = { sx: e.clientX, sy: e.clientY, ox: pos.x, oy: pos.y }
          }}
        >
          <span>{title}</span>
          <button className="dlg-x" onClick={onClose} title="Close (Esc)"><CloseIcon /></button>
        </div>
        <div className="dlg-body">{children}</div>
        {footer && <div className="dlg-footer">{footer}</div>}
      </div>
    </div>
  )
}
