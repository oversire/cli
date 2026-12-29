import { effect } from '@preact/signals'
import { render } from 'preact'
import { reporter } from './api/report'
import { areas } from './shell/areas'
import { openTab, pinnedTab, startMacTab } from './shell/macTab'
import { notices } from './shell/notices'
import { firstPage, theme } from './shell/prefs'
import { register, registry } from './shell/registry'
import { current, navigate, samePage, startRouter } from './shell/router'
import { App, shellArea, viewState } from './shell/Shell'
import { Boundary } from './ui/Boundary'
import './styles/tokens.css'
import './styles/base.css'
import './styles/parts.css'
import './styles/charts.css'
import './styles/shell.css'

// The window of OverSire.app takes the color of its title bar from theme-color.
const ground = document.head.appendChild(
  Object.assign(document.createElement('meta'), { name: 'theme-color' }),
)
const paint = () => {
  ground.content = getComputedStyle(document.body).backgroundColor
}
effect(() => {
  document.documentElement.dataset.theme = theme.value || 'system'
  paint()
})
matchMedia('(prefers-color-scheme: dark)').addEventListener('change', paint)
addEventListener('load', paint)
register(areas, shellArea)
// A reload keeps the history state. Only a new tab goes to the first page.
const fresh = history.state === null
// A pinned tab keeps its page: a link to a different page opens in a new tab.
startRouter(
  viewState,
  (to) => pinnedTab() && !samePage(registry().routes, current.peek().path, to) && openTab(to),
)
startMacTab()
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
