import { useEffect, useRef } from 'preact/hooks'
import { announce } from '../../ui/announce'

// Tells the polite live region a new state of the run that the user watches.
export function useStateNews(word: string | undefined, name: string): void {
  const last = useRef<string | undefined>(undefined)
  useEffect(() => {
    if (last.current && word && word !== last.current) announce(`${name}: ${word}`)
    last.current = word
  }, [word, name])
}
