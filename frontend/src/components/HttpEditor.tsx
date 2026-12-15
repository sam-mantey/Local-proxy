import { forwardRef, memo, useCallback, useImperativeHandle, useLayoutEffect, useMemo, useRef } from 'react'
import { highlightHttp, type Tok } from '../lib/http'

export interface HttpEditorHandle {
  /** Select view range [s, e). With focus the caret is moved there too. */
  select: (s: number, e: number, focus?: boolean) => void
  selection: () => [number, number]
  focus: () => void
}

interface Props {
  value: string
  onChange?: (v: string) => void
  readOnly?: boolean
  /** Wrap long lines visually. No line breaks are added to the text. */
  wrap?: boolean
  placeholder?: string
  onSubmit?: () => void // Ctrl+Enter
  className?: string
  /** Range to highlight (and scroll to) in view offsets; seq re-triggers scrolling. */
  mark?: { s: number; e: number; seq: number } | null
  onSelect?: (s: number, e: number) => void
  onContextMenu?: (e: React.MouseEvent, s: number, end: number) => void
  /** Extra keyboard shortcuts; return true when handled. */
  onKey?: (e: React.KeyboardEvent<HTMLTextAreaElement>, s: number, end: number) => boolean
}

const HL_LIMIT = 400_000

/** Split highlight tokens so that view range [ms, me) is wrapped in <mark>. */
function render(toks: Tok[], mark: { s: number; e: number } | null): React.ReactNode[] {
  const out: React.ReactNode[] = []
  let pos = 0
  let k = 0
  const push = (t: string, c: string | undefined, marked: boolean) => {
    if (!t) return
    const node = c ? <span key={k++} className={c}>{t}</span> : t
    out.push(marked ? <mark key={k++} className="h-locate">{node}</mark> : node)
  }
  for (const t of toks) {
    const end = pos + t.t.length
    if (!mark || mark.e <= mark.s || end <= mark.s || pos >= mark.e) {
      push(t.t, t.c, false)
    } else {
      const a = Math.max(mark.s, pos) - pos
      const b = Math.min(mark.e, end) - pos
      push(t.t.slice(0, a), t.c, false)
      push(t.t.slice(a, b), t.c, true)
      push(t.t.slice(b), t.c, false)
    }
    pos = end
  }
  return out
}

/**
 * Syntax-highlighted HTTP editor: a transparent <textarea> over a highlighted
 * <pre>, both inside one scrolling box so they always lay out (and wrap)
 * identically. Very large messages use a plain textarea.
 */
export const HttpEditor = memo(forwardRef<HttpEditorHandle, Props>(function HttpEditor(
  { value, onChange, readOnly, wrap, placeholder, onSubmit, className, mark, onSelect, onContextMenu, onKey }, ref,
) {
  const taRef = useRef<HTMLTextAreaElement>(null)
  const boxRef = useRef<HTMLDivElement>(null)
  const highlight = value.length <= HL_LIMIT
  const toks = useMemo(() => (highlight ? highlightHttp(value) : []), [value, highlight])
  const markRange = mark && mark.e >= mark.s ? { s: mark.s, e: Math.max(mark.e, mark.s) } : null
  const nodes = useMemo(() => (highlight ? render(toks, markRange) : null), [toks, highlight, markRange?.s, markRange?.e]) // eslint-disable-line react-hooks/exhaustive-deps

  useImperativeHandle(ref, () => ({
    select: (s, e, focus) => {
      const t = taRef.current
      if (!t) return
      if (focus) t.focus({ preventScroll: true })
      t.setSelectionRange(s, e)
    },
    selection: () => {
      const t = taRef.current
      return t ? [t.selectionStart, t.selectionEnd] : [0, 0]
    },
    focus: () => taRef.current?.focus(),
  }), [])

  // Bring a newly marked range into view.
  useLayoutEffect(() => {
    if (!mark) return
    const el = boxRef.current?.querySelector('mark.h-locate')
    if (el) (el as HTMLElement).scrollIntoView({ block: 'center', inline: 'nearest' })
    else if (!highlight && taRef.current) taRef.current.setSelectionRange(mark.s, mark.e)
  }, [mark?.seq, mark?.s]) // eslint-disable-line react-hooks/exhaustive-deps

  const reportSelect = useCallback(() => {
    const t = taRef.current
    if (t && onSelect) onSelect(t.selectionStart, t.selectionEnd)
  }, [onSelect])

  const onKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
      const t = e.currentTarget
      if (onKey && onKey(e, t.selectionStart, t.selectionEnd)) {
        e.preventDefault()
        return
      }
      if (e.key === 'Enter' && (e.ctrlKey || e.metaKey) && onSubmit) {
        e.preventDefault()
        onSubmit()
        return
      }
      if (e.key === 'Tab' && !readOnly && !e.ctrlKey && !e.altKey) {
        e.preventDefault()
        const s = t.selectionStart, en = t.selectionEnd
        onChange?.(value.slice(0, s) + '  ' + value.slice(en))
        requestAnimationFrame(() => { t.selectionStart = t.selectionEnd = s + 2 })
      }
    },
    [onSubmit, onChange, value, readOnly, onKey],
  )

  const textarea = (
    <textarea
      ref={taRef}
      spellCheck={false}
      autoCorrect="off"
      autoCapitalize="off"
      value={value}
      readOnly={readOnly}
      placeholder={placeholder}
      onChange={(e) => onChange?.(e.target.value)}
      onSelect={reportSelect}
      onKeyDown={onKeyDown}
      onContextMenu={(e) => {
        if (!onContextMenu) return
        e.preventDefault()
        const t = e.currentTarget
        onContextMenu(e, t.selectionStart, t.selectionEnd)
      }}
      wrap={wrap ? 'soft' : 'off'}
    />
  )

  return (
    <div ref={boxRef} className={`http-editor ${wrap ? 'wrap' : 'nowrap'} ${highlight ? '' : 'plain'} ${readOnly ? 'ro' : ''} ${className ?? ''}`}>
      {highlight ? (
        <div className="he-inner">
          <pre className="hl" aria-hidden>
            {nodes}
            {'\n'}
          </pre>
          {textarea}
        </div>
      ) : textarea}
    </div>
  )
}))
