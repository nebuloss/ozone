import { api } from '../api'
import { FilledButton, useAction, useSnack } from '../kit'

/**
 * Saving applies at once, so this is for one case only: the agent runs
 * something other than what is saved (it restarted with an older
 * configuration, or Caddy was changed by hand). Shown only then.
 */
export function ApplySaved() {
  const snack = useSnack()
  const { run, busy } = useAction()
  const apply = async () => {
    await api.apply()
    snack('The saved configuration is applied.')
  }
  return (
    <FilledButton icon="forward" disabled={busy} onClick={() => void run(apply, { snackError: true })}>
      {busy ? 'Applying…' : 'Apply the saved configuration'}
    </FilledButton>
  )
}
