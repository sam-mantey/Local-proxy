import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import App from './App'
import { AppProvider } from './lib/store'
import { getPref, loadPrefs, setPref } from './lib/prefs'
import './styles.css'

// Remember the window geometry so the next launch opens the same way. The
// window itself (title bar, resize, maximise, snapping) belongs to the
// desktop's window manager; we only record the result.
function trackWindow() {
  let timer: number | undefined
  window.addEventListener('resize', () => {
    window.clearTimeout(timer)
    timer = window.setTimeout(async () => {
      const rt = window.runtime
      if (!rt?.WindowIsMaximised || !rt.WindowGetSize) return
      try {
        const prev = getPref('window', { w: 1440, h: 900, max: false })
        if (await rt.WindowIsMaximised()) {
          setPref('window', { ...prev, max: true })
        } else {
          const { w, h } = await rt.WindowGetSize()
          setPref('window', { w, h, max: false })
        }
      } catch { /* not running inside the desktop shell */ }
    }, 400)
  })
}

loadPrefs().then(() => {
  trackWindow()
  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <AppProvider>
        <App />
      </AppProvider>
    </StrictMode>,
  )
})
