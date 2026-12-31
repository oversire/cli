import { signal } from '@preact/signals'

// The settings of this browser.
export type Theme = 'system' | 'dark' | 'light'

// A browser that blocks storage keeps the values until the tab closes.
function stored<T extends string>(key: string) {
  let first: string | null = null
  try {
    first = localStorage.getItem(key)
  } catch {}
  const value = signal((first ?? '') as T | '')
  value.subscribe((v) => {
    try {
      localStorage.setItem(key, v)
    } catch {}
  })
  return value
}

export const theme = stored<Theme>('oversire.theme')
// The route that a new tab opens. '' is Home.
export const firstPage = stored('oversire.firstPage')
// The order and the state filter of the two epic tables, as a query string. '' is the default.
export const epicItemsView = stored('oversire.epicItems')
export const epicChangesView = stored('oversire.epicChanges')
// The file panel of a review: a tree or a list, and what comes first when the review has sub-items.
export const reviewView = stored<'tree' | 'list'>('oversire.reviewView')
export const reviewGroup = stored<'item' | 'repo'>('oversire.reviewGroup')
