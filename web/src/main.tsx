import { effect } from '@preact/signals'
import { render } from 'preact'
import { reporter } from './api/report'
import { areas } from './shell/areas'
import { notices } from './shell/notices'
import { firstPage, theme } from './shell/prefs'
import { register } from './shell/registry'
import { current, navigate, startRouter } from './shell/router'
import { App, shellArea, viewState } from './shell/Shell'
import { Boundary } from './ui/Boundary'
import './styles/tokens.css'
import './styles/base.css'
import './styles/parts.css'
import './styles/shell.css'

effect(() => {
  document.documentElement.dataset.theme = theme.value || 'system'
})
register(areas, shellArea)
// A reload keeps the history state. Only a new tab goes to the first page.
const fresh = history.state === null
startRouter(viewState)
reporter.start()
notices.start()
if (fresh && current.peek().path === '' && firstPage.peek()) navigate(firstPage.peek(), { replace: true })

const host = document.getElementById('app')
if (host)
  render(
    <Boundary part="app" page>
      <App />
    </Boundary>,
    host,
  )
