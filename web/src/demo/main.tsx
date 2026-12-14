// The demo's entry (web/demo.html, `npm run demo`): installs the fake
// backend, mounts the demo bar outside the app's own #root, then imports
// the real app entry, which boots exactly as it does in production. This
// module and everything under src/demo/ stay out of the production
// bundle: vite.config.ts fails `npm run build` if any of them reaches it.
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'

import { DemoBar } from './DemoBar'
import { installDemo } from './install'
import { writePersonaChoice, type DemoRole } from './personas'
import './demo.css'

/** choosePersona stores role and reloads: the demo restarts signed in as that person. */
function choosePersona(role: DemoRole): void {
  writePersonaChoice(window.localStorage, role)
  window.location.reload()
}

const backend = installDemo()

const bar = document.createElement('div')
bar.id = 'narvi-demo-bar'
document.body.prepend(bar)
createRoot(bar).render(
  <StrictMode>
    <DemoBar role={backend.me?.role ?? 'admin'} onChoose={choosePersona} />
  </StrictMode>,
)

void import('../main')
