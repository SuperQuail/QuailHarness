import { useLayoutEffect, useRef, type PointerEvent, type RefObject } from 'react'

type Props = {
  viewport: RefObject<HTMLElement | null>
  orientation?: 'vertical' | 'horizontal'
  /** Show the thumb immediately when attaching to a panel already in use. */
  revealOnMount?: boolean
}

export function OverlayScrollbar({ viewport, orientation = 'vertical', revealOnMount }: Props) {
  const track = useRef<HTMLDivElement>(null)
  const thumb = useRef<HTMLDivElement>(null)
  const grabOffset = useRef(0)
  const horizontal = orientation === 'horizontal'

  useLayoutEffect(() => {
    const panel = viewport.current
    const rail = track.current
    const handle = thumb.current
    if (!panel || !rail || !handle) return
    const marker = 'data-q-overlay-' + orientation
    panel.setAttribute(marker, '')
    let fadeTimer: number
    let scale = 0

    function position() {
      if (!panel || !handle) return
      const offset = (horizontal ? panel.scrollLeft : panel.scrollTop) * scale
      handle.style.transform = horizontal ? `translateX(${offset}px)` : `translateY(${offset}px)`
    }

    function measure() {
      if (!panel || !rail || !handle) return
      const scrollSize = horizontal ? panel.scrollWidth : panel.scrollHeight
      const clientSize = horizontal ? panel.clientWidth : panel.clientHeight
      const trackSize = horizontal ? rail.clientWidth : rail.clientHeight
      const range = scrollSize - clientSize
      const minThumb = Math.min(32, Math.max(16, trackSize * 0.5))
      const size = Math.min(
        trackSize,
        Math.max(minThumb, (trackSize * clientSize) / Math.max(1, scrollSize)),
      )
      rail.style.visibility = range > 1 && trackSize > size ? 'visible' : 'hidden'
      scale = range > 0 ? (trackSize - size) / range : 0
      if (horizontal) handle.style.width = `${size}px`
      else handle.style.height = `${size}px`
      position()
    }

    function scroll() {
      if (!rail) return
      position()
      rail.dataset.scrolling = 'true'
      window.clearTimeout(fadeTimer)
      fadeTimer = window.setTimeout(() => delete rail.dataset.scrolling, 850)
    }

    // The overlay sits outside the viewport, so forward wheel input over its hit area.
    function wheel(event: WheelEvent) {
      if (!panel || event.ctrlKey) return
      const delta = horizontal ? event.deltaX || (event.shiftKey ? event.deltaY : 0) : event.deltaY
      if (!delta) return
      event.preventDefault()
      const page = horizontal ? panel.clientWidth : panel.clientHeight
      const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? page : 1
      if (horizontal) panel.scrollLeft += delta * unit
      else panel.scrollTop += delta * unit
    }

    const observer = new ResizeObserver(measure)
    observer.observe(panel)
    observer.observe(rail)
    for (const child of panel.children) observer.observe(child)
    const mutations = new MutationObserver((changes) => {
      // Appending a row should not re-register the entire list.
      for (const change of changes) {
        for (const child of change.removedNodes) if (child instanceof Element) observer.unobserve(child)
        for (const child of change.addedNodes) if (child instanceof Element) observer.observe(child)
      }
      measure()
    })
    mutations.observe(panel, { childList: true })
    measure()
    if (revealOnMount) scroll()
    panel.addEventListener('input', measure)
    panel.addEventListener('scroll', scroll)
    rail.addEventListener('wheel', wheel, { passive: false })
    return () => {
      window.clearTimeout(fadeTimer)
      delete rail.dataset.scrolling
      observer.disconnect()
      mutations.disconnect()
      panel.removeAttribute(marker)
      panel.removeEventListener('input', measure)
      panel.removeEventListener('scroll', scroll)
      rail.removeEventListener('wheel', wheel)
    }
  }, [viewport, horizontal, orientation, revealOnMount])

  function move(event: PointerEvent<HTMLDivElement>) {
    const rail = event.currentTarget
    if (!rail.hasPointerCapture(event.pointerId)) return
    const panel = viewport.current
    const handle = thumb.current
    if (!panel || !handle) return
    const travel = horizontal
      ? rail.clientWidth - handle.offsetWidth
      : rail.clientHeight - handle.offsetHeight
    if (travel <= 0) return
    const rect = rail.getBoundingClientRect()
    const pos = (horizontal ? event.clientX - rect.left : event.clientY - rect.top) - grabOffset.current
    if (horizontal) panel.scrollLeft = (pos / travel) * (panel.scrollWidth - panel.clientWidth)
    else panel.scrollTop = (pos / travel) * (panel.scrollHeight - panel.clientHeight)
  }

  return (
    <div
      ref={track}
      aria-hidden="true"
      data-scrollbar={orientation}
      className="q-scrollbar"
      onPointerDown={(event) => {
        if (event.button !== 0 || !event.isPrimary) return
        event.preventDefault()
        const rail = event.currentTarget
        const handle = thumb.current
        if (!handle) return
        const rect = handle.getBoundingClientRect()
        if (horizontal) {
          grabOffset.current =
            event.clientX >= rect.left && event.clientX <= rect.right
              ? event.clientX - rect.left
              : rect.width / 2
        } else {
          grabOffset.current =
            event.clientY >= rect.top && event.clientY <= rect.bottom
              ? event.clientY - rect.top
              : rect.height / 2
        }
        rail.setPointerCapture(event.pointerId)
        rail.dataset.dragging = 'true'
        move(event)
      }}
      onPointerMove={move}
      onLostPointerCapture={(event) => {
        delete event.currentTarget.dataset.dragging
      }}
    >
      <div ref={thumb} className="q-thumb" />
    </div>
  )
}
