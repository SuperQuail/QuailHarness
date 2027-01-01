import type { ComponentPropsWithRef, ReactNode } from 'react'
import { clsx } from 'clsx'

type DivProps = ComponentPropsWithRef<'div'>
type RowProps = DivProps & { label: ReactNode; children: ReactNode; htmlFor?: string }

export function SettingRow({ label, children, className, htmlFor, ...props }: RowProps) {
  return (
    <div {...props} className={clsx('q-row', className)}>
      {htmlFor ? (
        <label className="q-label" htmlFor={htmlFor}>
          {label}
        </label>
      ) : (
        <span className="q-label">{label}</span>
      )}
      {children}
    </div>
  )
}

export function PageHeader({
  title,
  as: Heading = 'h2',
  children,
  className,
  ...props
}: Omit<DivProps, 'title'> & {
  title: ReactNode
  as?: 'h1' | 'h2' | 'h3' | 'h4'
  children?: ReactNode
}) {
  return (
    <div {...props} className={clsx('q-header', className)}>
      <Heading className="q-heading">{title}</Heading>
      {children}
    </div>
  )
}

export function Actions({
  children,
  status,
  className,
  ...props
}: DivProps & {
  children: ReactNode
  status?: ReactNode
}) {
  return (
    <div {...props} className={clsx('q-actions', className)}>
      {status !== undefined && <output className="q-status">{status}</output>}
      {children}
    </div>
  )
}
