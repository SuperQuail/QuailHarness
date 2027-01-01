import { useId, type ComponentPropsWithRef, type ReactNode } from 'react'
import { ChevronRight } from 'lucide-react'
import { AnimatePresence, motion as m, useIsPresent, useReducedMotion } from 'motion/react'
import { clsx } from 'clsx'
import { useControllable } from './core.js'

export { AnimatePresence }

export function Reveal({ children }: { children: ReactNode }) {
  const present = useIsPresent()
  const reduceMotion = useReducedMotion()
  if (reduceMotion) return present ? <div className="q-flow">{children}</div> : null
  return (
    <m.div
      inert={!present}
      className="q-clip"
      initial={{ height: 0, opacity: 0 }}
      animate={{ height: 'auto', opacity: 1 }}
      exit={{ height: 0, opacity: 0 }}
      transition={{ duration: 0.2, ease: [0.32, 0.08, 0.24, 1] }}
    >
      {children}
    </m.div>
  )
}

export type CollapseProps = Omit<ComponentPropsWithRef<'div'>, 'children'> & {
  open?: boolean
  defaultOpen?: boolean
  onOpenChange?: (value: boolean) => void
  children: ReactNode
  keepMounted?: boolean
  label?: ReactNode
}
export function Collapse({
  open,
  defaultOpen = false,
  onOpenChange,
  children,
  keepMounted,
  label,
  className,
  ...props
}: CollapseProps) {
  const [shown, toggle] = useControllable(open, defaultOpen, onOpenChange)
  const id = useId()
  const body = keepMounted ? (
    <div className="q-fold" aria-hidden={!shown} inert={!shown}>
      <div className="q-clip">{children}</div>
    </div>
  ) : (
    <AnimatePresence initial={false}>{shown && <Reveal>{children}</Reveal>}</AnimatePresence>
  )
  return label == null ? (
    body
  ) : (
    <div {...props} className={clsx('q-collapse', className)}>
      <button
        type="button"
        className="q-button"
        aria-expanded={shown}
        aria-controls={id}
        onClick={() => toggle(!shown)}
      >
        <ChevronRight size={14} className="q-collapse-icon" aria-hidden />
        {label}
      </button>
      <div id={id} className={shown ? 'q-collapse-body' : undefined}>
        {body}
      </div>
    </div>
  )
}
