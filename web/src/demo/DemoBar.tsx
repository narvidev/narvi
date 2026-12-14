// DemoBar is the demo's permanent marker, fixed above the app: it says
// the data is fictional and that nothing leaves the browser, and holds the
// persona switcher. Switching persona (or restarting) reloads the page:
// the app signs in afresh as that person, and the fictional data starts
// over, as every reload does.
import { DEMO_ROLES, PERSONAS, type DemoRole } from './personas'

export function DemoBar({ role, onChoose }: { role: DemoRole; onChoose: (role: DemoRole) => void }) {
  return (
    <div className="narvi-demo-bar" role="note" aria-label="Demo mode">
      <span className="narvi-demo-badge">Demo</span>
      <span className="narvi-demo-text">Fictional data. Nothing here is real, and nothing leaves this browser.</span>
      <span className="narvi-demo-spacer" />
      <label className="narvi-demo-persona">
        Viewing as
        <select
          value={role}
          onChange={(e) => {
            const next = DEMO_ROLES.find((r) => r === e.target.value)
            if (next) onChoose(next)
          }}
          aria-label="Demo persona"
        >
          {DEMO_ROLES.map((r) => (
            <option key={r} value={r}>
              {PERSONAS[r].displayName} ({r})
            </option>
          ))}
        </select>
      </label>
      <button type="button" className="narvi-demo-restart" onClick={() => onChoose(role)}>
        Restart
      </button>
    </div>
  )
}
