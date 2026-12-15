// Small inline icons (14px, stroke follows text colour).
const base = { width: 14, height: 14, viewBox: '0 0 16 16', fill: 'none', stroke: 'currentColor', strokeWidth: 1.5, strokeLinecap: 'round', strokeLinejoin: 'round' } as const

export const FilterIcon = () => (
  <svg {...base} aria-hidden><path d="M2 3h12l-4.6 5.4V13l-2.8-1.4V8.4L2 3z" /></svg>
)
export const ColumnsIcon = () => (
  <svg {...base} aria-hidden><rect x="2" y="2.5" width="12" height="11" rx="1.5" /><path d="M6 2.5v11M10 2.5v11" /></svg>
)
export const CloseIcon = () => (
  <svg {...base} aria-hidden><path d="M4 4l8 8M12 4l-8 8" /></svg>
)
export const GripIcon = () => (
  <svg width="10" height="14" viewBox="0 0 10 14" fill="currentColor" aria-hidden>
    {[2, 7, 12].map((y) => [2.5, 7.5].map((x) => <circle key={`${x}-${y}`} cx={x} cy={y} r="1.1" />))}
  </svg>
)
export const SortDown = () => (
  <svg className="sort-ind" width="8" height="8" viewBox="0 0 8 8" fill="currentColor" aria-label="sorted descending"><path d="M0.5 2h7L4 7z" /></svg>
)
export const SortUp = () => (
  <svg className="sort-ind" width="8" height="8" viewBox="0 0 8 8" fill="currentColor" aria-label="sorted ascending"><path d="M0.5 6h7L4 1z" /></svg>
)
export const TrashIcon = () => (
  <svg {...base} aria-hidden><path d="M3 4.5h10M6.5 4.5V3h3v1.5M4.5 4.5l.6 8.5h5.8l.6-8.5" /></svg>
)
export const ChevronIcon = ({ open }: { open: boolean }) => (
  <svg className={`chev ${open ? 'open' : ''}`} width="10" height="10" viewBox="0 0 10 10" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
    <path d="M3.5 2l3 3-3 3" />
  </svg>
)
export const GlobeIcon = () => (
  <svg {...base} aria-hidden><circle cx="8" cy="8" r="5.8" /><path d="M2.2 8h11.6M8 2.2c1.7 1.6 2.5 3.5 2.5 5.8S9.7 12.2 8 13.8M8 2.2C6.3 3.8 5.5 5.7 5.5 8s.8 4.2 2.5 5.8" /></svg>
)
export const FolderIcon = () => (
  <svg {...base} aria-hidden><path d="M2 4.5a1 1 0 0 1 1-1h3l1.3 1.5H13a1 1 0 0 1 1 1V12a1 1 0 0 1-1 1H3a1 1 0 0 1-1-1V4.5z" /></svg>
)
export const TargetIcon = () => (
  <svg {...base} aria-hidden><circle cx="8" cy="8" r="5.8" /><circle cx="8" cy="8" r="2.6" /><path d="M8 0.8v2.4M8 12.8v2.4M0.8 8h2.4M12.8 8h2.4" /></svg>
)
/** Scope status marker: filled = in scope, half = partly, ring = out, slashed = excluded. */
export const ScopeMark = ({ state }: { state: 'in' | 'out' | 'excluded' | 'mixed' }) => {
  const title = { in: 'In scope', out: 'Not in scope', excluded: 'Excluded from scope', mixed: 'Partly in scope' }[state]
  return (
    <svg className={`scope-mark sm-${state}`} width="10" height="10" viewBox="0 0 10 10" aria-label={title}>
      <title>{title}</title>
      {state === 'in' && <circle cx="5" cy="5" r="4" fill="currentColor" />}
      {state === 'mixed' && <><circle cx="5" cy="5" r="3.6" fill="none" stroke="currentColor" strokeWidth="1.2" /><path d="M5 1.4a3.6 3.6 0 0 1 0 7.2z" fill="currentColor" /></>}
      {state === 'out' && <circle cx="5" cy="5" r="3.6" fill="none" stroke="currentColor" strokeWidth="1.1" />}
      {state === 'excluded' && <><circle cx="5" cy="5" r="3.6" fill="none" stroke="currentColor" strokeWidth="1.3" /><path d="M2.5 7.5l5-5" stroke="currentColor" strokeWidth="1.3" /></>}
    </svg>
  )
}
