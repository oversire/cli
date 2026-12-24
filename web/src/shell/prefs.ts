import { effect, signal } from '@preact/signals'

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

effect(() => {
  document.documentElement.dataset.theme = theme.value || 'system'
})
