import { useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { OverlayScrollbar } from '@quail/ui'

type Target = {
  viewport: { current: HTMLElement }
  host: Element
  vertical: boolean
  horizontal: boolean
}

// Keep the native scrolling surface intact. Share one pair of tracks across
// panels, code blocks, menus and textareas without wrapping their contents.
function targetFor(node: Element, active: Target | null): Target | null {
  for (let el: Element | null = node; el; el = el.parentElement) {
    if (!(el instanceof HTMLElement)) continue
    if (el !== active?.viewport.current && el.matches('[data-q-overlay-vertical],[data-q-overlay-horizontal]')) {
      return null
    }
    const tall = el.scrollHeight > el.clientHeight + 1
    const wide = el.scrollWidth > el.clientWidth + 1
    if (!tall && !wide) continue
    const style = getComputedStyle(el)
    const vertical = tall && /^(auto|scroll)$/.test(style.overflowY)
    const horizontal = wide && /^(auto|scroll)$/.test(style.overflowX)
    if (!vertical && !horizontal) continue
    if (el === active?.viewport.current && vertical === active.vertical && horizontal === active.horizontal) {
      return active
    }
    // Keep the track within modal focus boundaries and popover outside-click checks.
    const host = el.closest('.q-panel, dialog, [data-q-theme]') ?? document.body
    return { viewport: { current: el }, host, vertical, horizontal }
  }
  return null
}

export function WindowScrollbars() {
  const [target, setTarget] = useState<Target | null>(null)
  const active = useRef<Target | null>(null)
  const layer = useRef<HTMLDivElement>(null)

  useLayoutEffect(() => {
    const contrast = matchMedia('(forced-colors: active)')
    function clear() {
      active.current = null
      setTarget(null)
    }
    function update(event: Event) {
      if (contrast.matches || !(event.target instanceof Element)) return
      // The mounted thumb follows normal scroll events without a React render.
      if (event.type === 'scroll' && active.current?.viewport.current === event.target) return
      if (event.target.closest('.q-scrollbar') || layer.current?.querySelector('[data-dragging]')) return
      const next = targetFor(event.target, active.current)
      if (next === active.current) return
      active.current = next
      setTarget(next)
    }
    const events = ['pointerover', 'focusin', 'scroll', 'input']
    for (const name of events) document.addEventListener(name, update, true)
    contrast.addEventListener('change', clear)
    return () => {
      for (const name of events) document.removeEventListener(name, update, true)
      contrast.removeEventListener('change', clear)
    }
  }, [])

  useLayoutEffect(() => {
    if (!target || !layer.current) return
    const box = layer.current
    const panel = target.viewport.current
    panel.setAttribute('data-scroll-anchor', '')
    // Older WebView2 versions lack anchor positioning.
    const anchored = CSS.supports('position-anchor: --q-scroll-viewport')
    function place() {
      if (active.current !== target) return
      if (!panel.isConnected || !panel.clientHeight || !panel.clientWidth) {
        active.current = null
        setTarget(null)
        return
      }
      if (anchored) return
      const rect = panel.getBoundingClientRect()
      Object.assign(box.style, {
        left: rect.left + 'px', top: rect.top + 'px',
        width: rect.width + 'px', height: rect.height + 'px',
      })
    }
    const resize = new ResizeObserver(place)
    resize.observe(panel)
    if (!anchored) {
      window.addEventListener('resize', place)
      place()
    }
    return () => {
      panel.removeAttribute('data-scroll-anchor')
      resize.disconnect()
      window.removeEventListener('resize', place)
    }
  }, [target])

  if (!target) return null
  return createPortal(
    <div ref={layer} className="window-scrollbars" aria-hidden="true"
      data-project-list={target.viewport.current.classList.contains('project-list') || undefined}>
      {target.vertical && <OverlayScrollbar viewport={target.viewport} revealOnMount />}
      {target.horizontal && <OverlayScrollbar viewport={target.viewport} orientation="horizontal" revealOnMount />}
    </div>,
    target.host,
  )
}
