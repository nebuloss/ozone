import { useState } from 'react'
import { api, type ApiToken, type TokenScope } from '../../api'
import {
  Banner,
  Card,
  CardTitle,
  Chip,
  Dialog,
  Field,
  FilledButton,
  FormDialog,
  IconButton,
  List,
  ListRow,
  SelectField,
  Spinner,
  TextButton,
  TonalButton,
  copyText,
  fmtAgo,
  useAction,
  useConfirm,
  useLoad,
  useSnack,
} from '../../kit'

/**
 * API tokens, on the Settings page: scripts and agents call the UI's API
 * with one (Authorization: Bearer), without the password. Its secret is
 * shown once, when it is made.
 */

const SCOPES: { id: TokenScope; label: string; help: string }[] = [
  { id: 'read', label: 'Read', help: 'Reads everything the UI shows; changes nothing.' },
  { id: 'sites', label: 'Sites', help: 'Reads, and adds, edits and removes sites.' },
  { id: 'full', label: 'Full', help: 'Changes everything the UI changes, DNS and settings too.' },
]

const scopeLabel = (s: TokenScope) => SCOPES.find((x) => x.id === s)?.label ?? s

export function TokensCard() {
  const { data, error, loading } = useLoad('tokens', () => api.tokens(), [], ['config'])
  const confirm = useConfirm()
  const [adding, setAdding] = useState(false)
  const [made, setMade] = useState<ApiToken | null>(null)

  return (
    <Card>
      <CardTitle
        description="For scripts and AI agents: they call this UI's API, or its MCP endpoint (/api/mcp), with Authorization: Bearer <token>, without the password. No token manages tokens or the account."
        aside={
          <TonalButton icon="add" onClick={() => setAdding(true)}>
            New token
          </TonalButton>
        }
      >
        API tokens
      </CardTitle>
      {error && <Banner tone="error">{error}</Banner>}
      {loading && !data && <Spinner />}
      {data && data.length === 0 && <p className="m-0 text-sm text-on-surface-variant">No tokens.</p>}
      {data && data.length > 0 && (
        <List>
          {data.map((t) => (
            <ListRow
              key={t.name}
              icon="key"
              title={t.name}
              sub={
                <span className="text-sm">
                  <code className="font-mono">{t.prefix}…</code> · made {fmtAgo(t.created)} ·{' '}
                  {t.last_used ? `used ${fmtAgo(t.last_used)}` : 'never used'}
                </span>
              }
              chips={<Chip tone={t.scope === 'full' ? 'warn' : t.scope === 'sites' ? 'accent' : 'plain'}>{scopeLabel(t.scope)}</Chip>}
              actions={
                <IconButton
                  icon="delete"
                  label={`Revoke ${t.name}`}
                  onClick={() =>
                    confirm.ask({
                      title: `Revoke ${t.name}?`,
                      body: <p className="m-0">Whatever uses it is refused from now on. This can't be undone: a new token has a new secret.</p>,
                      action: 'Revoke',
                      run: () => api.removeToken(t.name),
                    })
                  }
                />
              }
            />
          ))}
        </List>
      )}
      {adding && (
        <NewToken
          onClose={() => setAdding(false)}
          onMade={(t) => {
            setAdding(false)
            setMade(t)
          }}
        />
      )}
      {made && <Secret token={made} onClose={() => setMade(null)} />}
      {confirm.node}
    </Card>
  )
}

function NewToken({ onClose, onMade }: { onClose: () => void; onMade: (t: ApiToken) => void }) {
  const [name, setName] = useState('')
  const [scope, setScope] = useState<TokenScope>('sites')
  const { run, busy, error } = useAction()
  return (
    <FormDialog
      title="New API token"
      description="Its secret is shown once, next."
      onClose={onClose}
      onSubmit={() => {
        let made: ApiToken | null = null
        void run(async () => {
          made = await api.addToken(name.trim(), scope)
        }).then((ok) => ok && made && onMade(made))
      }}
      error={error}
      submit="Create"
      disabled={busy || name.trim() === ''}
    >
      <Field label="Name" value={name} onChange={setName} autoFocus mono help="Who uses it, e.g. deploy-bot. Letters, digits, dots, dashes, underscores." />
      <SelectField
        label="Scope"
        value={scope}
        onChange={setScope}
        options={SCOPES.map((s) => ({ id: s.id, label: s.label }))}
        help={SCOPES.find((s) => s.id === scope)?.help}
      />
    </FormDialog>
  )
}

function Secret({ token, onClose }: { token: ApiToken; onClose: () => void }) {
  const snack = useSnack()
  const secret = token.secret ?? ''
  const example = `curl -H "Authorization: Bearer ${secret}" ${window.location.origin}/api/sites`
  const mcp = `claude mcp add --transport http ozone-${token.name} ${window.location.origin}/api/mcp --header "Authorization: Bearer ${secret}"`
  const copy = async (text: string, what: string) =>
    snack((await copyText(text)) ? `${what} copied` : `The ${what.toLowerCase()} couldn't be copied`, 'info')
  return (
    <Dialog
      title={`Token ${token.name} created`}
      onClose={onClose}
      actions={<FilledButton onClick={onClose}>Done</FilledButton>}
    >
      <Banner tone="warn" className="mb-4">
        Copy the secret now: it is shown only this once. Lost, revoke the token and make another.
      </Banner>
      <div className="mb-4 flex items-center gap-2 rounded-[var(--radius-md3-m)] bg-surface-highest px-3 py-2">
        <code className="min-w-0 flex-1 font-mono text-sm break-all text-on-surface">{secret}</code>
        <TextButton icon="copy" onClick={() => void copy(secret, 'Secret')}>
          Copy
        </TextButton>
      </div>
      <p className="mt-0 mb-2 text-sm">For example, the sites:</p>
      <div className="flex items-start gap-2 rounded-[var(--radius-md3-m)] bg-surface-lowest px-3 py-2">
        <code className="min-w-0 flex-1 font-mono text-xs break-all text-on-surface-variant">{example}</code>
        <IconButton icon="copy" label="Copy the example" onClick={() => void copy(example, 'Example')} />
      </div>
      <p className="mt-4 mb-2 text-sm">For an AI agent, as MCP tools (here Claude Code):</p>
      <div className="flex items-start gap-2 rounded-[var(--radius-md3-m)] bg-surface-lowest px-3 py-2">
        <code className="min-w-0 flex-1 font-mono text-xs break-all text-on-surface-variant">{mcp}</code>
        <IconButton icon="copy" label="Copy the MCP command" onClick={() => void copy(mcp, 'Command')} />
      </div>
    </Dialog>
  )
}
