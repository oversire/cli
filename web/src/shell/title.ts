// The title of the tab and of the history: the page and its view. PageHead and NavTabs set the two.
const parts = { title: '', view: '' }

export function pageTitle(title: string, view?: string): string {
  return !view || title.endsWith(view) ? title : `${title}: ${view}`
}

export const pageView = (): string => parts.view

export function setTitle(part: Partial<typeof parts>): void {
  Object.assign(parts, part)
  document.title = `${pageTitle(parts.title, parts.view)} · OverSire`
}
