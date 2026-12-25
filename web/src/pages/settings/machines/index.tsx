import type { Parts } from '../frame/pages'
import { Stub } from '../frame/Stub'

export const machines: Parts<'machines' | 'runbooks'> = {
  machines: { rows: ['Test slots', 'Order of the machines', 'Heavy tests'], view: Stub },
  runbooks: { rows: ['Slots for all projects', 'Pause at a full account'], view: Stub },
}
