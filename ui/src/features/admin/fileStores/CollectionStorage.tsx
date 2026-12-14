import { useState } from "react";
import { App, Button, Form, Select, Skeleton } from "antd";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { HStack, SectionTitle, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ConfirmProvider, useConfirm } from "@/components/Overlay/Confirm";
import { FormActions } from "@/components/Overlay/Forms";
import { usePageCrumbs } from "@/lib/page/meta";
import { msg } from "@/i18n";
import { authKeys } from "@/lib/auth";
import { newIdempotencyKey } from "@/lib/request/client";
import { bindingKey, fileStores, problem, type Binding, type Candidate, type Selection } from "./api";
import { useOperation } from "./useOperation";
import L from "./messages.json";
import s from "../admin.module.css";

export interface StorageAccess { actor: string; write: boolean }
interface Props { env: string; name: string; access: StorageAccess; standalone?: boolean }

function StorageCrumbs({ name }: { name: string }) {
  usePageCrumbs([{ label: name }, { label: L.binding }]);
  return null;
}

export function CollectionStorage({ env, name, access, standalone }: Props) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const queryKey = [...bindingKey(env), access.actor, access.write];
  const query = useQuery({
    queryKey, queryFn: ({ signal }) => fileStores.binding(env, signal), retry: false, gcTime: 0, staleTime: 0,
  });
  const [warning, setWarning] = useState("");
  const operation = useOperation();
  const denied = warning === L.denied || problem(query.error, "") === L.denied;
  const binding = !denied && !query.error ? query.data : undefined;
  const locked = operation.busy || query.isFetching;

  async function refresh() {
    if (denied) await client.invalidateQueries({ queryKey: authKeys.navigation(env) });
    await query.refetch();
    setWarning("");
  }

  function save(input: Selection) {
    if (!access.write || !binding || locked || binding.revision !== input.revision) return;
    setWarning("");
    void operation.run(signal => fileStores.bind(env, input, newIdempotencyKey(), signal), next => {
      client.setQueryData(queryKey, next);
      void message.success(next.storeId ? L.bindingSaved : L.unbound);
    }, error => {
      const issue = problem(error, L.bindingUnknown, true);
      setWarning(issue);
      if (issue === L.denied) {
        void client.invalidateQueries({ queryKey: authKeys.navigation(env) });
      } else {
        void query.refetch();
      }
    });
  }

  const issue = query.error ? problem(query.error, L.readError, true) : warning;
  return (
    <div className={s.section}>
      {standalone && <StorageCrumbs name={name} />}
      <div className={s.formCard}>
        <SectionTitle extra={<Button loading={query.isFetching} disabled={operation.busy} onClick={() => void refresh()}>
          {issue ? L.reread : msg.admin.common.refresh}
        </Button>}>{L.binding} · {name}</SectionTitle>
        <Notice type={binding && !binding.storeId ? "warning" : "info"}>{L.gate}{L.history}</Notice>
        {issue && <Notice type="error">{issue}</Notice>}
        {query.isLoading && <Skeleton active paragraph={{ rows: 2 }} />}
        {binding && (
          <ConfirmProvider key={JSON.stringify([binding.revision, binding.storeId, binding.stores, warning])}>
            <BindingForm binding={binding} write={access.write} locked={locked} saving={operation.busy} save={save} />
          </ConfirmProvider>
        )}
      </div>
    </div>
  );
}

function BindingForm({ binding, write, locked, saving, save }: {
  binding: Binding; write: boolean; locked: boolean; saving: boolean; save: (next: Selection) => void;
}) {
  const [chosen, setChosen] = useState<Candidate>();
  const confirm = useConfirm();
  const current = binding.stores.find(row => row.id === binding.storeId);
  const options = binding.stores.map(row => ({ value: row.id, label: row.name + " · " + L.revision + " " + row.revision }));

  async function unbind() {
    if (!current || locked) return;
    const accepted = await confirm({
      title: <span className={s.channelLabel}>{L.unbind} · {current.name}</span>, content: L.unbindHint, okText: L.confirmUnbind, danger: true,
    });
    if (accepted) save({ revision: binding.revision, storeId: "", storeRevision: 0 });
  }

  return (
    <VStack>
      <HStack>
        <strong>{L.current}</strong>
        <span className={s.channelLabel}>{current?.name ?? L.none}</span>
        <span className={s.muted}>{L.selectionRevision} {binding.revision}</span>
      </HStack>
      {!write && <span className={s.muted}>{L.noWrite}</span>}
      {!options.length && <Notice>{L.noOptions}</Notice>}
      {write && options.length > 0 && (
        <Form layout="vertical" disabled={locked}>
          <Form.Item label={L.choose} required>
            <Select aria-label={L.choose} placeholder={L.chooseHint} options={options} value={chosen?.id ?? current?.id}
              onChange={id => setChosen(binding.stores.find(row => row.id === id))} />
          </Form.Item>
          <FormActions>
            {current && <Button danger onClick={() => void unbind()}>{L.unbind}</Button>}
            <Button type="primary" disabled={locked || !chosen || chosen.id === current?.id} loading={saving}
              onClick={() => chosen && save({ revision: binding.revision, storeId: chosen.id, storeRevision: chosen.revision })}>
              {L.saveBinding}
            </Button>
          </FormActions>
        </Form>
      )}
    </VStack>
  );
}
