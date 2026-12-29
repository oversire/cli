// The columns of an aligned list. parts.css has the widths of each set.
export type Cols =
  | 'item'
  | 'member'
  | 'epic'
  | 'epic2'
  | 'lane'
  | 'next'
  | 'review'
  | 'change'
  | 'ask'
  | 'act'
  | 'pull'
  | 'session'
  | 'tree'
  | 'short'
  | 'mach'
  | 'dev'
  | 'rt'
  | 'proj'

// The width of the key column, in letters: the longest key of the page. A long name of a group does not make
// the column wider than 14.
export const keyWidth = (keys: string[]): number => Math.min(14, Math.max(0, ...keys.map((k) => k.length)))

// The width in px of a key column of a ui/Table: the longest key and its space, with no limit. Give it all rows,
// so that a filter does not move the columns.
export const keyPx = (keys: string[]): number =>
  Math.ceil(Math.max(0, ...keys.map((k) => k.length)) * 7.25 + 18)
