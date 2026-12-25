import './snap.css'
import type { PageArea } from '../../shell/registry'
import { navigate } from '../../shell/router'
import { Editor } from './Editor'
import { List } from './List'

export const area: PageArea = {
  routes: [
    { path: 'snap', view: List },
    { path: 'snap/:id', view: Editor },
  ],
  commands: [{ id: 'snap.go', title: 'Open Snap basket', icon: 'camera', run: () => navigate('snap') }],
}
