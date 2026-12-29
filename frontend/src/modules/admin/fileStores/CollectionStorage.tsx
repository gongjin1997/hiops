// 环境详情 · 文件收集存储：选用平台为这个环境登记的一个对象存储。
import { useState } from 'react'
import type { CollectionBinding, FileStoreSummary } from '@/api/schema'
import { useAction } from '@/lib/query/action'
import { selectStore, storeKeys, useBinding } from './api'
import L from './messages.json'
import s from '../admin.module.css'
import {
  Button,
  DescriptionList,
  ErrorState,
  Form,
  FormActions,
  Hint,
  Loading,
  Notice,
  SectionTitle,
  Select,
  useConfirm,
} from '@/kit'

export function CollectionStorage({ env, write }: { env: string; write: boolean }) {
  const query = useBinding(env)
  return (
    <div className={s.section}>
      <SectionTitle topic="upload">{L.binding}</SectionTitle>
      <Hint>{L.history}</Hint>
      {query.data ? (
        // 选用变了（别人改的也算），没提交的选择作废
        <Binding
          key={JSON.stringify([env, write, query.data.revision])}
          env={env}
          binding={query.data}
          write={write}
        />
      ) : query.error ? (
        <ErrorState error={query.error} onRetry={() => void query.refetch()} />
      ) : (
        <Loading rows={2} />
      )}
    </div>
  )
}

function Binding({
  env,
  binding,
  write,
}: {
  env: string
  binding: CollectionBinding
  write: boolean
}) {
  const confirm = useConfirm()
  const current = binding.stores.find((store) => store.id === binding.storeId)
  const [selection, setChosen] = useState<FileStoreSummary>()
  // 存储可以单独修改，绑定修订不一定变化。只提交操作者看到的那一版。
  const chosen =
    binding.stores.find(
      (store) => store.id === selection?.id && store.revision === selection.revision,
    ) ?? current
  const select = useAction(
    (store?: FileStoreSummary) =>
      selectStore(env, {
        revision: binding.revision,
        storeId: store?.id ?? '',
        storeRevision: store?.revision ?? 0,
      }),
    {
      invalidate: [storeKeys.binding(env)],
      success: (_, store) => (store ? L.bindingSaved : L.unbound),
    },
  )
  const unbind = () =>
    void confirm({
      title: `${L.unbind} · ${current?.name}`,
      content: L.unbindHint,
      okText: L.unbind,
      danger: true,
      onOk: () => select.mutateAsync(undefined),
    })
  return (
    <>
      {!current && (
        <Notice type="warning">
          {L.gate}
          {!binding.stores.length && L.noOptions}
        </Notice>
      )}
      {!write ? (
        <DescriptionList
          columns={1}
          items={[{ label: L.current, value: current?.name ?? L.none }]}
        />
      ) : binding.stores.length > 0 ? (
        <Form disabled={select.isPending}>
          <Form.Item label={L.current}>
            <Select
              aria-label={L.current}
              placeholder={L.chooseHint}
              options={binding.stores.map((store) => ({ value: store.id, label: store.name }))}
              value={chosen?.id}
              onChange={(id) => setChosen(binding.stores.find((store) => store.id === id))}
            />
          </Form.Item>
          <FormActions>
            {current && (
              <Button variant="destructive-outline" onClick={unbind}>
                {L.unbind}
              </Button>
            )}
            <Button
              disabled={!chosen || chosen.id === current?.id}
              loading={select.isPending}
              onClick={() => select.mutate(chosen)}
            >
              {L.saveBinding}
            </Button>
          </FormActions>
        </Form>
      ) : null}
    </>
  )
}
