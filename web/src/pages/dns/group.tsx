import { useState } from 'react'
import { api, type DNSRecord, type RecordGroup, type RecordInput } from '../../api'
import {
  Banner,
  Empty,
  Field,
  FilledButton,
  FormDialog,
  IconButton,
  List,
  ListRow,
  PageHeader,
  Scroll,
  SectionTitle,
  SelectField,
  Spinner,
  Strong,
  TextButton,
  plural,
  useAction,
  useConfirm,
  useSnack,
} from '../../kit'
import { dnsHref, dnsSearchHref } from '../../route'
import { navigate } from '../../router'
import { useDNS } from './use-dns'

function RecordDialog({ record, groups, group, onClose }: { record: DNSRecord | null; groups: RecordGroup[]; group: number; onClose: () => void }) {
  const [form, setForm] = useState<RecordInput>(
    record ? { name: record.name, type: record.type, value: record.value, group_id: record.group_id } : { name: '', type: 'A', value: '', group_id: group },
  )
  const { run, busy, error } = useAction()
  const snack = useSnack()
  const ready = form.name.trim() !== '' && form.value.trim() !== ''
  const save = () => {
    if (!ready) return
    void run(async () => {
      await (record ? api.updateRecord(record.id, form) : api.createRecord(form))
      snack(`Saved and applied: ${form.name}.`)
      onClose()
    })
  }
  return (
    <FormDialog
      title={record ? 'Edit the record' : 'Add a record'}
      description="Answered by this agent for this exact name, before any upstream server is asked."
      onClose={onClose}
      onSubmit={save}
      error={error}
      submit={busy ? 'Applying…' : 'Save'}
      disabled={busy || !ready}
    >
      <Field label="Name" value={form.name} onChange={(name) => setForm((f) => ({ ...f, name }))} mono autoFocus help="e.g. hermes.insia.net" />
      <div className="grid grid-cols-[8rem_minmax(0,1fr)] gap-3">
        <SelectField
          label="Type"
          value={form.type}
          onChange={(type) => setForm((f) => ({ ...f, type }))}
          options={['A', 'AAAA', 'CNAME'].map((t) => ({ id: t, label: t }))}
        />
        <Field
          label={form.type === 'CNAME' ? 'Target' : 'Address'}
          value={form.value}
          onChange={(value) => setForm((f) => ({ ...f, value }))}
          mono
          help={form.type === 'CNAME' ? 'The name it points to.' : form.type === 'AAAA' ? 'An IPv6 address.' : 'An IPv4 address.'}
        />
      </div>
      {groups.length > 1 && (
        <SelectField
          label="Group"
          value={String(form.group_id)}
          onChange={(v) => setForm((f) => ({ ...f, group_id: Number(v) }))}
          options={groups.map((g) => ({ id: String(g.id), label: g.name }))}
        />
      )}
    </FormDialog>
  )
}

function RenameDialog({ group, onClose }: { group: RecordGroup; onClose: () => void }) {
  const [name, setName] = useState(group.name)
  const { run, busy, error } = useAction()
  const snack = useSnack()
  const save = () => {
    const n = name.trim()
    if (n === '' || n === group.name) return onClose()
    void run(async () => {
      const g = await api.updateGroup(group.id, n)
      snack(`Renamed to ${g?.name ?? n}.`)
      navigate(dnsHref('groups', g?.name ?? n))
    })
  }
  return (
    <FormDialog title="Rename the group" onClose={onClose} onSubmit={save} error={error} submit="Rename" disabled={busy || name.trim() === ''}>
      <Field label="Name" value={name} onChange={setName} autoFocus required />
    </FormDialog>
  )
}

/** /dns/groups/<name> */
export function GroupPage({ name }: { name: string }) {
  const { data, error: loadError, loading } = useDNS()
  const group = data?.groups.find((g) => g.name === name)
  const [record, setRecord] = useState<DNSRecord | 'new' | null>(null)
  const [renaming, setRenaming] = useState(false)
  const snack = useSnack()
  const confirm = useConfirm()

  if (loadError) return <Banner tone="error">{loadError}</Banner>
  if (loading && !data) return <Spinner />
  if (!data || !group) return <Empty>No record group is called {name}.</Empty>
  const full = (id: number) => data.records.find((r) => r.id === id) ?? null

  return (
    <div className="flex min-h-0 max-w-[960px] flex-1 flex-col gap-6">
      <PageHeader
        title={group.name}
        subtitle="Static records, answered by this agent for their exact names before any upstream server is asked."
        actions={
          <>
            <IconButton icon="edit" label="Rename this group" onClick={() => setRenaming(true)} />
            <IconButton
              icon="delete"
              label="Remove this group"
              tone="error"
              onClick={() =>
                confirm.remove({
                  what: 'group',
                  body: `Its ${plural(group.records.length, 'record')} are removed with it, at once: those names go back to the upstream servers.`,
                  run: async () => {
                    await api.deleteGroup(group.id)
                    snack(`Removed ${group.name}.`)
                    navigate('/dns')
                  },
                })
              }
            />
          </>
        }
      />
      <section className="flex min-h-0 flex-1 flex-col">
        <SectionTitle
          aside={
            <TextButton icon="add" onClick={() => setRecord('new')}>
              Add a record
            </TextButton>
          }
        >
          Records
        </SectionTitle>
        {group.records.length === 0 ? (
          <Empty action={<FilledButton icon="add" onClick={() => setRecord('new')}>Add a record</FilledButton>}>No records in this group yet.</Empty>
        ) : (
          <Scroll>
          <List>
            {group.records.map((r) => (
              <ListRow
                key={r.id}
                icon="dns"
                tone="ok"
                title={r.name}
                sub={
                  <span className="font-mono text-[13px]">
                    {r.type} {r.value}
                  </span>
                }
                actions={
                  <>
                    <IconButton icon="search" label={`Look up ${r.name}`} to={dnsSearchHref(r.name)} />
                    <IconButton icon="edit" label={`Edit ${r.name}`} onClick={() => setRecord(full(r.id))} />
                    <IconButton
                      icon="delete"
                      label={`Remove ${r.name}`}
                      tone="error"
                      onClick={() =>
                        confirm.remove({
                          what: 'record',
                          body: (
                            <>
                              <Strong>{r.name}</Strong> goes back to the upstream servers, at once.
                            </>
                          ),
                          run: async () => {
                            await api.deleteRecord(r.id)
                            snack(`Removed ${r.name}.`)
                          },
                        })
                      }
                    />
                  </>
                }
              />
            ))}
          </List>
          </Scroll>
        )}
      </section>
      {confirm.node}
      {renaming && <RenameDialog group={group} onClose={() => setRenaming(false)} />}
      {record !== null && (
        <RecordDialog record={record === 'new' ? null : record} groups={data.groups} group={group.id} onClose={() => setRecord(null)} />
      )}
    </div>
  )
}
