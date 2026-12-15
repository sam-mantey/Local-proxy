import { useCallback, useEffect, useRef, useState } from 'react'
import { getPref, setPref } from '../lib/prefs'

interface Props {
  dir: 'h' | 'v' // h: side by side, v: stacked
  initial?: number // fraction for first pane
  min?: number // px
  storageKey?: string
  /** For dir="h": stack the panes vertically when the container is narrower than this (px). */
  stackBelow?: number
  children: [React.ReactNode, React.ReactNode]
}

/** Two resizable panes. The split ratio is remembered per storageKey. */
export function Split({ dir, initial = 0.5, min = 120, storageKey, stackBelow, children }: Props) {
  const [ratio, setRatio] = useState(() => {
    const s = storageKey ? getPref<number>('split:' + storageKey, NaN) : NaN
    return typeof s === 'number' && s > 0.02 && s < 0.98 ? s : initial
  })
  const [stacked, setStacked] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  const dragging = useRef(false)
  const eff = dir === 'h' && stacked ? 'v' : dir

  useEffect(() => {
    const el = ref.current
    if (!el || dir !== 'h' || !stackBelow) return
    const ro = new ResizeObserver(() => setStacked(el.clientWidth < stackBelow))
    ro.observe(el)
    return () => ro.disconnect()
  }, [dir, stackBelow])

  const onMove = useCallback(
    (e: MouseEvent) => {
      if (!dragging.current || !ref.current) return
      const r = ref.current.getBoundingClientRect()
      const total = eff === 'h' ? r.width : r.height
      const pos = eff === 'h' ? e.clientX - r.left : e.clientY - r.top
      const m = Math.min(min, total / 3)
      setRatio(Math.min(Math.max(pos, m), total - m) / total)
    },
    [eff, min],
  )
  const onUp = useCallback(() => {
    if (!dragging.current) return
    dragging.current = false
    document.body.classList.remove('resizing-h', 'resizing-v')
  }, [])

  useEffect(() => {
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
    return () => {
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
    }
  }, [onMove, onUp])

  useEffect(() => {
    if (storageKey) setPref('split:' + storageKey, ratio)
  }, [ratio, storageKey])

  const first = `${ratio * 100}%`
  return (
    <div ref={ref} className={`split split-${eff}`}>
      <div className="split-pane" style={eff === 'h' ? { width: first } : { height: first }}>{children[0]}</div>
      <div
        className="split-handle"
        onMouseDown={(e) => {
          e.preventDefault()
          dragging.current = true
          document.body.classList.add(eff === 'h' ? 'resizing-h' : 'resizing-v')
        }}
        onDoubleClick={() => setRatio(initial)}
      />
      <div className="split-pane grow">{children[1]}</div>
    </div>
  )
}
