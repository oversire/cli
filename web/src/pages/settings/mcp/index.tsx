import type { Parts } from '../frame/pages'
import { Mcp } from './Mcp'
import './mcp.css'

export const mcp: Parts<'mcp'> = {
  mcp: { rows: ['Use it from', 'Address', 'Key', 'Set up a client'], view: Mcp },
}
