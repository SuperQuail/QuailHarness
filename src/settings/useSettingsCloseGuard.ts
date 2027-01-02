import { useEffectEvent, useLayoutEffect } from 'react'

// A hidden settings section may still own a manual draft. Name the section
// instead of silently discarding it when another window requests an exit.
export function useSettingsCloseGuard(blocked: boolean, message: string, notify?: () => void) {
  const onBlocked = useEffectEvent(() => notify?.())
  useLayoutEffect(() => {
    if (!blocked) return
    function guard(event: Event) {
      event.preventDefault()
      if (event instanceof CustomEvent && event.detail) event.detail.message ||= message
      onBlocked()
    }
    window.addEventListener('qh:before-settings-close', guard)
    return () => window.removeEventListener('qh:before-settings-close', guard)
  }, [blocked, message])
}
