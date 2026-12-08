import { type ReactNode } from 'react'
import { Icon, type IconName } from '../icons'
import { Link } from '../router'

/* Material 3 buttons: filled, tonal, text, danger, and the round icon button. */

type ButtonProps = {
  children: ReactNode
  onClick?: () => void
  disabled?: boolean
  type?: 'submit' | 'button'
  icon?: IconName
  className?: string
  to?: string
  /** The id of the form a submit button outside it submits. */
  form?: string
}

/** Every button's shape; `look` is its colours and padding. */
export function ButtonBase({
  children,
  onClick,
  disabled,
  type = 'button',
  icon,
  className,
  to,
  form,
  look,
}: ButtonProps & { look: string }) {
  const cls = `state-layer inline-flex h-10 shrink-0 items-center justify-center gap-2 rounded-[var(--radius-md3-full)] text-sm font-medium tracking-[.1px] whitespace-nowrap no-underline disabled:pointer-events-none disabled:opacity-40 ${look} ${className ?? ''}`
  const inner = (
    <>
      {icon && <Icon name={icon} className="-ml-1 size-[18px]" />}
      {children}
    </>
  )
  if (to !== undefined)
    return (
      <Link to={to} className={cls}>
        {inner}
      </Link>
    )
  return (
    <button type={type} onClick={onClick} disabled={disabled} form={form} className={cls}>
      {inner}
    </button>
  )
}

export const FilledButton = (p: ButtonProps) => <ButtonBase {...p} look="bg-primary px-6 text-on-primary hover:shadow" />
export const TonalButton = (p: ButtonProps) => (
  <ButtonBase {...p} look="bg-secondary-container px-6 text-on-secondary-container" />
)
export const TextButton = (p: ButtonProps) => <ButtonBase {...p} look="px-3 text-primary" />
export const DangerButton = (p: ButtonProps) => <ButtonBase {...p} look="bg-error px-6 text-on-error" />

export function IconButton({
  icon,
  label,
  onClick,
  to,
  href,
  tone,
  pressed,
  disabled,
}: {
  icon: IconName
  label: string
  onClick?: () => void
  to?: string
  /** Outside the app, in a new tab. */
  href?: string
  tone?: 'error'
  pressed?: boolean
  disabled?: boolean
}) {
  const cls = `state-layer inline-flex size-10 shrink-0 items-center justify-center rounded-full disabled:pointer-events-none disabled:opacity-40 ${
    tone === 'error' ? 'text-error' : pressed ? 'bg-secondary-container text-on-secondary-container' : 'text-on-surface-variant'
  }`
  if (to !== undefined)
    return (
      <Link to={to} className={cls} aria-label={label} title={label}>
        <Icon name={icon} className="size-6" />
      </Link>
    )
  if (href !== undefined)
    return (
      <a href={href} target="_blank" rel="noreferrer" className={cls} aria-label={label} title={label}>
        <Icon name={icon} className="size-6" />
      </a>
    )
  return (
    <button type="button" className={cls} aria-label={label} title={label} onClick={onClick} disabled={disabled}>
      <Icon name={icon} className="size-6" />
    </button>
  )
}
