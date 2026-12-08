import { useEffect, useRef, useState, type FormEvent, type InputHTMLAttributes, type ReactNode, type SelectHTMLAttributes } from 'react'
import { Icon, type IconName } from '../icons'
import { ButtonBase, FilledButton, IconButton, TextButton, TonalButton } from './buttons'
import { useAction, useSnack } from './overlay'

/* Form fields, and the pieces around them: filters, a form's footer, the unsaved bar. */

/** M3 filled text field with a floating label. */
export function Field({
  label,
  value,
  onChange,
  help,
  mono,
  type = 'text',
  autoFocus,
  autoComplete = 'off',
  required,
  disabled,
  error,
  name,
}: {
  label: string
  value: string
  onChange: (v: string) => void
  help?: ReactNode
  mono?: boolean
  type?: string
  autoFocus?: boolean
  autoComplete?: string
  required?: boolean
  disabled?: boolean
  error?: string
  name?: string
}) {
  return (
    <label className="mb-5 block">
      <span className="relative block">
        <input
          name={name}
          type={type}
          value={value}
          autoFocus={autoFocus}
          required={required}
          disabled={disabled}
          placeholder=" "
          spellCheck={false}
          autoComplete={autoComplete}
          onChange={(e) => onChange(e.target.value)}
          className={`peer h-14 w-full rounded-t-[var(--radius-md3-xs)] border-0 border-b bg-surface-highest px-4 pt-5 pb-1 text-base text-on-surface outline-none focus:border-b-2 focus:pb-[3px] disabled:opacity-60 ${
            error ? 'border-error focus:border-error' : 'border-on-surface-variant focus:border-primary'
          } ${mono ? 'font-mono text-sm' : ''}`}
        />
        <span
          className={`pointer-events-none absolute top-2 left-4 text-xs transition-all peer-placeholder-shown:top-4 peer-placeholder-shown:text-base peer-focus:top-2 peer-focus:text-xs ${
            error ? 'text-error' : 'text-on-surface-variant peer-focus:text-primary'
          }`}
        >
          {label}
        </span>
      </span>
      {(error || help) && (
        <span className={`block px-4 pt-1 text-xs ${error ? 'text-error' : 'text-on-surface-variant'}`}>{error ?? help}</span>
      )}
    </label>
  )
}

export function Switch({
  checked,
  onChange,
  label,
  description,
  disabled,
}: {
  checked: boolean
  onChange: (v: boolean) => void
  label: string
  description?: string
  disabled?: boolean
}) {
  return (
    <label className={`flex cursor-pointer items-center gap-4 py-3 ${disabled ? 'opacity-60' : ''}`}>
      <span className="min-w-0 flex-1">
        <span className="block text-sm text-on-surface">{label}</span>
        {description && <span className="block text-xs text-on-surface-variant">{description}</span>}
      </span>
      <input
        type="checkbox"
        role="switch"
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
        className="peer sr-only"
      />
      <span
        aria-hidden="true"
        className={`relative h-8 w-[52px] shrink-0 rounded-full border-2 transition-colors peer-focus-visible:outline-3 peer-focus-visible:outline-offset-2 peer-focus-visible:outline-primary ${
          checked ? 'border-primary bg-primary' : 'border-outline bg-surface-highest'
        }`}
      >
        <span
          className={`absolute rounded-full transition-all ${
            checked ? 'top-0.5 left-[22px] size-6 bg-on-primary' : 'top-1.5 left-1.5 size-4 bg-outline'
          }`}
        />
      </span>
    </label>
  )
}

/** A choice among a few, as an M3 select over the filled field look. */
export function SelectField<T extends string>({
  label,
  value,
  onChange,
  options,
  help,
}: {
  label: string
  value: T
  onChange: (v: T) => void
  options: { id: T; label: string }[]
  help?: ReactNode
}) {
  return (
    <label className="mb-5 block">
      <span className="relative block">
        <select
          value={value}
          onChange={(e) => onChange(e.target.value as T)}
          className="h-14 w-full cursor-pointer appearance-none rounded-t-[var(--radius-md3-xs)] border-0 border-b border-on-surface-variant bg-surface-highest px-4 pt-5 pb-1 text-base text-on-surface outline-none focus:border-b-2 focus:border-primary"
        >
          {options.map((o) => (
            <option key={o.id} value={o.id}>
              {o.label}
            </option>
          ))}
        </select>
        <span className="pointer-events-none absolute top-2 left-4 text-xs text-on-surface-variant">{label}</span>
        <Icon name="chevron" className="pointer-events-none absolute top-4 right-3 size-5 rotate-90 text-on-surface-variant" />
      </span>
      {help && <span className="block px-4 pt-1 text-xs text-on-surface-variant">{help}</span>}
    </label>
  )
}

/** The search box every list has. */
export function SearchField({ value, onChange, placeholder }: { value: string; onChange: (v: string) => void; placeholder: string }) {
  return (
    <label className="flex h-12 max-w-md min-w-[220px] flex-1 items-center gap-3 rounded-full bg-surface-high px-4 has-[:focus-visible]:outline-3 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-primary">
      <Icon name="search" className="size-5 text-on-surface-variant" />
      <input
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        aria-label="Search"
        className="min-w-0 flex-1 bg-transparent text-base text-on-surface outline-none placeholder:text-on-surface-variant"
      />
    </label>
  )
}

/*
 * The parts of a list edited in place (ListField, a site's redirects): its
 * values as rows on the lightest surface, and a small outlined input and
 * select to add one more.
 */

/** The rows of a list edited in place. */
export function EditRows({ children, className = 'mb-2' }: { children: ReactNode; className?: string }) {
  return <ul className={`m-0 flex list-none flex-col gap-0.5 p-0 ${className}`}>{children}</ul>
}

/** One value of EditRows, its remove button at the end. */
export function EditRow({ children }: { children: ReactNode }) {
  return (
    <li className="flex items-center gap-3 rounded-[var(--radius-md3-xs)] bg-surface-lowest py-1 pr-1 pl-4 first:rounded-t-[var(--radius-md3-m)] last:rounded-b-[var(--radius-md3-m)]">
      {children}
    </li>
  )
}

/** The small input beside a list's Add button; invalid draws it red. The width is the caller's. */
export function InlineInput({ invalid, className = '', ...rest }: InputHTMLAttributes<HTMLInputElement> & { invalid?: boolean }) {
  return (
    <input
      spellCheck={false}
      {...rest}
      className={`h-10 rounded-[var(--radius-md3-xs)] border bg-surface-highest px-3 font-mono text-sm text-on-surface outline-none placeholder:font-sans placeholder:text-on-surface-variant focus:border-2 focus:px-[11px] ${
        invalid ? 'border-error' : 'border-outline-variant focus:border-primary'
      } ${className}`}
    />
  )
}

/** A select of the same height and look as InlineInput. */
export function InlineSelect(p: SelectHTMLAttributes<HTMLSelectElement>) {
  return <select {...p} className="h-10 cursor-pointer rounded-[var(--radius-md3-xs)] border border-outline-variant bg-surface-highest px-2 text-sm text-on-surface" />
}

/**
 * A list of short values (names, addresses, CIDRs): what is in it, as
 * removable rows, then a field and an Add button for one more. Enter adds
 * too; several pasted at once, separated by spaces or commas, are each
 * added. What is still in the field when the form is saved is added then.
 */
export function ListField({
  label,
  values,
  onChange,
  help,
  placeholder,
  empty,
  validate,
  disabled,
}: {
  label: string
  values: string[]
  onChange: (v: string[]) => void
  help?: ReactNode
  placeholder?: string
  /** Shown when the list is empty. */
  empty?: ReactNode
  /** Why a value can't be added, or '' when it can. */
  validate?: (v: string) => string
  disabled?: boolean
}) {
  const [draft, setDraft] = useState('')
  const [error, setError] = useState('')
  const add = () => {
    const more = draft
      .split(/[\s,]+/)
      .map((x) => x.trim())
      .filter((x) => x !== '')
    if (more.length === 0) return
    for (const m of more) {
      const why = validate?.(m) ?? ''
      if (why !== '') {
        setError(why)
        return
      }
      if (values.includes(m)) {
        setError(`${m} is already in the list.`)
        return
      }
    }
    onChange([...values, ...more])
    setDraft('')
    setError('')
  }
  return (
    <div className="mb-5">
      <div className="mb-1.5 text-sm font-medium text-on-surface">{label}</div>
      {values.length === 0 ? (
        empty && <p className="m-0 mb-2 text-sm text-on-surface-variant">{empty}</p>
      ) : (
        <EditRows>
          {values.map((v) => (
            <EditRow key={v}>
              <span className="min-w-0 flex-1 font-mono text-sm break-all text-on-surface">{v}</span>
              {!disabled && <IconButton icon="close" label={`Remove ${v}`} onClick={() => onChange(values.filter((x) => x !== v))} />}
            </EditRow>
          ))}
        </EditRows>
      )}
      {!disabled && (
        <div className="flex items-start gap-2">
          <label className="min-w-0 flex-1">
            <InlineInput
              value={draft}
              aria-label={label}
              placeholder={placeholder}
              invalid={error !== ''}
              onChange={(e) => {
                setDraft(e.target.value)
                setError('')
              }}
              onKeyDown={(e) => {
                if (e.key === 'Enter') {
                  e.preventDefault()
                  add()
                }
              }}
              onBlur={() => draft.trim() !== '' && add()}
              className="w-full"
            />
          </label>
          <TonalButton icon="add" onClick={add} disabled={draft.trim() === ''}>
            Add
          </TonalButton>
        </div>
      )}
      {(error || help) && <span className={`block pt-1 text-xs ${error ? 'text-error' : 'text-on-surface-variant'}`}>{error || help}</span>}
    </div>
  )
}

/* Segmented: from claudication's primitives, unchanged. */

/**
 * A segmented control: one bordered group, divided into options.
 *
 * The group carries the boundary rather than each option, which is what keeps a
 * row of three from looking like three separate buttons — and means the
 * unselected options are still visibly part of a control at rest.
 */
export function Segmented<T extends string>({
  options,
  value,
  onChange,
  label,
}: {
  options: { id: T; label: string; content: ReactNode }[]
  value: T
  onChange: (id: T) => void
  label: string
}) {
  return (
    <div
      role="radiogroup"
      aria-label={label}
      className="inline-flex overflow-hidden rounded-[var(--radius-md3-full)] border border-outline"
    >
      {options.map((o, i) => (
        <button
          key={o.id}
          type="button"
          role="radio"
          aria-checked={value === o.id}
          title={o.label}
          onClick={() => onChange(o.id)}
          className={`state-layer grid h-8 min-w-8 place-items-center px-3 text-xs font-medium ${
            i > 0 ? 'border-l border-outline' : ''
          } ${
            value === o.id
              ? 'bg-secondary-container text-on-secondary-container'
              : 'text-on-surface-variant'
          }`}
        >
          {o.content}
        </button>
      ))}
    </div>
  )
}

/**
 * M3 filter chips that pick one: what a list shows (a part of the DNS, a
 * severity). Each may carry an icon and a count.
 */
export function FilterChips<T extends string>({
  options,
  value,
  onChange,
  label,
  className = '',
}: {
  options: { id: T; label: string; icon?: IconName; count?: number }[]
  value: T
  onChange: (id: T) => void
  label: string
  className?: string
}) {
  return (
    <div className={`flex flex-wrap gap-1.5 ${className}`} role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button
          key={o.id}
          type="button"
          role="radio"
          aria-checked={value === o.id}
          onClick={() => onChange(o.id)}
          className={`state-layer flex h-8 cursor-pointer items-center gap-1.5 rounded-[var(--radius-md3-s)] border px-3 text-[13px] font-medium ${
            value === o.id ? 'border-transparent bg-secondary-container text-on-secondary-container' : 'border-outline-variant bg-transparent text-on-surface-variant'
          }`}
        >
          {o.icon && <Icon name={o.icon} className="size-4" />}
          {o.label}
          {o.count !== undefined && <span className="tabular-nums opacity-70">{o.count}</span>}
        </button>
      ))}
    </div>
  )
}

/**
 * A form's footer: Cancel, a link back to `cancel` (none without it), then
 * the submit button, which says busyLabel while the form is being saved.
 */
export function FormActions({
  busy,
  cancel,
  label = 'Save and apply',
  busyLabel = 'Applying…',
  className = '',
}: {
  busy: boolean
  cancel?: string
  label?: string
  busyLabel?: string
  className?: string
}) {
  return (
    <div className={`flex justify-end gap-2 ${className}`}>
      {cancel !== undefined && <TextButton to={cancel}>Cancel</TextButton>}
      <FilledButton type="submit" disabled={busy}>
        {busy ? busyLabel : label}
      </FilledButton>
    </div>
  )
}

/**
 * The bar a form edited in place shows while it differs from what is
 * saved, stuck to the bottom of the window: Discard, and the submit button.
 * Inside the form.
 */
export function UnsavedBar({ busy, onDiscard }: { busy: boolean; onDiscard: () => void }) {
  return (
    <div className="sticky bottom-4 z-20 flex flex-wrap items-center gap-3 rounded-[var(--radius-md3-l)] bg-inverse-surface px-4 py-3 text-inverse-on-surface shadow-lg [animation:rise_200ms_cubic-bezier(.2,0,0,1)]">
      <span className="flex-1 text-sm">Unsaved changes</span>
      <ButtonBase look="px-4 text-inverse-primary" onClick={onDiscard}>
        Discard
      </ButtonBase>
      <FilledButton type="submit" disabled={busy}>
        {busy ? 'Applying…' : 'Save and apply'}
      </FilledButton>
    </div>
  )
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)

/**
 * A form that edits what a page loaded (source, a useLoad), the way every
 * edit page behaves. While nothing is changed, the form follows the latest
 * data (another tab saving, a check); once something is typed it stops, so
 * nothing typed is overwritten, and it is dirty until saved or discarded.
 * A save makes what was saved the baseline, and the form follows the data
 * again; discard() goes back to the latest data.
 *
 * pick turns the data into the form, or undefined while there is nothing to
 * edit (a new item): the form then stays as blank started it. save sends the
 * form; done, after a successful save, says what to tell (a snackbar) and may
 * navigate. A failure is kept in error, and the page goes up to show it.
 *
 * Spread formProps on the <form>: it submits, and marks the form tracked,
 * and unsaved while dirty, for update.ts to know whether a reload is safe.
 */
export function useEditForm<D, T extends object, R>({
  source,
  pick,
  blank,
  save,
  done,
}: {
  source: { data: D | null; stale: boolean }
  pick: (data: D) => T | undefined
  blank: T
  save: (form: T) => Promise<R>
  done?: (r: R, form: T) => string | void
}) {
  const [saved, setSaved] = useState<T>(blank)
  const [form, setForm] = useState<T>(blank)
  // Whether the form has been taken from the data at least once.
  const [seeded, setSeeded] = useState(false)
  const { run, busy, error, setError } = useAction()
  const snack = useSnack()
  const savedRef = useRef(saved)
  savedRef.current = saved

  // Only the fresh read is followed, not a remembered one shown meanwhile;
  // and only a change of what pick makes of it, not every read again.
  const fresh = source.data !== null && !source.stale ? pick(source.data) : undefined
  const freshKey = fresh === undefined ? '' : JSON.stringify(fresh)
  useEffect(() => {
    if (fresh === undefined) return
    const was = savedRef.current
    setSaved(fresh)
    setForm((f) => (same(f, was) ? fresh : f))
    setSeeded(true)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [freshKey])

  const dirty = !same(form, saved)
  const set =
    <K extends keyof T>(k: K) =>
    (v: T[K]) =>
      setForm((f) => ({ ...f, [k]: v }))
  const discard = () => {
    setForm(saved)
    setError('')
  }
  const onSubmit = (e: FormEvent) => {
    e.preventDefault()
    const sent = form
    void run(
      async () => {
        const r = await save(sent)
        setSaved(sent)
        const said = done?.(r, sent)
        if (said) snack(said)
      },
      { scrollUp: true },
    )
  }
  return {
    form,
    set,
    setForm,
    dirty,
    seeded,
    busy,
    error,
    discard,
    formProps: { onSubmit, 'data-tracked': true, 'data-unsaved': dirty || undefined },
  }
}
