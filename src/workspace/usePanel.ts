import { useCallback, useEffect, useState } from 'react'

export function usePanel(maxWidth: number, defaultOpen = true) {
  const [query] = useState(() => matchMedia(`(width < ${maxWidth}px)`))
  const [open, setOpen] = useState(defaultOpen && !query.matches)
  useEffect(() => {
    const change = () => setOpen(defaultOpen && !query.matches)
    query.addEventListener('change', change)
    return () => query.removeEventListener('change', change)
  }, [query, defaultOpen])
  const collapse = useCallback(() => {
    if (query.matches) setOpen(false)
  }, [query])
  return {
    open,
    toggle: () => setOpen((v) => !v),
    collapse,
  }
}
