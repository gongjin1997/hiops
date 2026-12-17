import { useLayoutEffect, useRef, useState } from "react";
import { skipToken, useQuery, useQueryClient } from "@tanstack/react-query";
import { useLocation } from "react-router";
import { Button, Select, Flex, Row, Col } from "antd";
import { msg } from "@/i18n";
import { appsKeys, type StepInputField, type StepTypeDescriptor } from "../api";
import { fieldError, text, type Config, type Issue } from "../stepInputs";
import { RenderPreview } from "./preview/RenderPreview";
import { currentScope, useManifestScope } from "./access";
import { failure, readCatalog, type Service, type Revision } from "./catalog";
import M from "../stepMessages.json";
import L from "./messages.json";
import { Field, FormModal, Notice } from "@/foundation";

type Props = {
  env: string; config: Config; fields: StepInputField[]; issues: Issue[];
  readOnly?: boolean; update: (config: Config) => void;
};

export const manifestField = (key: string) => key === "serviceName" || key === "manifestRevisionId";

export function ManifestChoice({ env, config, fields, issues, readOnly, update }: Props) {
  const scope = useManifestScope(env);
  const location = useLocation();
  const types = useQuery<{ items: StepTypeDescriptor[] }>({ queryKey: appsKeys.stepTypes(env), queryFn: skipToken });
  const type = types.data?.items?.find(d => d.type === "containerDeploy");
  const pair = fields.filter(f => manifestField(f.key));
  const complete = pair.length === 2 && pair[0].key !== pair[1].key && pair.every(f => f.type === "string");
  const unavailable = pair.find(f => f.unavailableReason)?.unavailableReason;
  const wrongEnv = config.envId != null && config.envId !== "" && config.envId !== env;
  const reason = wrongEnv ? L.wrongEnv : unavailable || (!complete || types.error || type?.available === false ? L.blocked :
    !scope ? L.denied : undefined);
  const service = text(config.serviceName);
  const id = text(config.manifestRevisionId);
  return <Flex vertical gap={8} role="group" aria-label={L.choose}>
    <Row gutter={[24, 16]}>
      <Col xs={24} lg={12}><div data-field="serviceName"><Field label={M.serviceName} required error={fieldError(issues, "serviceName")}>
        <span>{service || L.none}</span>
      </Field></div></Col>
      <Col xs={24} lg={12}><div data-field="manifestRevisionId"><Field label={M.manifestRevisionId} required error={fieldError(issues, "manifestRevisionId")}>
        <span>{id || L.none}</span>
      </Field></div></Col>
    </Row>
    {!readOnly && reason && <Notice type="warning">{reason}</Notice>}
    <Flex gap={8} wrap align="center">
      {!readOnly && !reason && scope &&
        <Picker key={JSON.stringify([location.key, scope, service, id])} env={env} scope={scope} service={service} id={id}
          apply={(serviceName, manifestRevisionId) => update({ ...config, serviceName, manifestRevisionId })} />}
      {!wrongEnv && !unavailable && complete && !types.error && type?.available !== false && service && id &&
        <RenderPreview env={env} service={service} revisionId={id} namespace={text(config.namespace)} />}
    </Flex>
  </Flex>;
}

function Picker({ env, scope, service, id, apply }: {
  env: string; scope: string; service: string; id: string; apply: (name: string, revisionId: string) => void;
}) {
  const client = useQueryClient();
  const [open, setOpen] = useState(false);
  const [options, setOptions] = useState<Service[]>([]);
  const [chosen, setChosen] = useState<Service>();
  const [items, setItems] = useState<Revision[]>([]);
  const [selected, setSelected] = useState<string>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [tried, setTried] = useState(false);
  const active = useRef<AbortController | null>(null);
  useLayoutEffect(() => () => active.current?.abort(), []);
  const current = () => currentScope(client, env) === scope;
  const close = () => {
    active.current?.abort();
    setOpen(false);
  };
  const load = async (next?: Service) => {
    if (!current()) return;
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    const { signal } = controller;
    if (!next) setOptions([]);
    setItems([]);
    setChosen(next);
    setSelected(undefined);
    setBusy(true);
    setError("");
    setTried(false);
    setOpen(true);
    try {
      const data = await readCatalog(env, next, signal, current);
      if (signal.aborted || !current()) return;
      if (data.services) {
        setOptions(data.services);
        if (!data.services.length) setError(L.noService);
      } else if (next) {
        setItems(data.revisions);
        if (!data.revisions.length) setError(L.noRevision);
        const preferred = next.name === service && id ? id : next.active?.id;
        setSelected(data.revisions.find(r => r.id === preferred)?.id);
      }
    } catch (e) {
      if (!signal.aborted && current()) setError(failure(e));
    } finally {
      if (!signal.aborted && current()) setBusy(false);
    }
  };
  const confirm = () => {
    if (!current() || busy || error || !chosen || !selected || !items.some(r => r.id === selected)) {
      setTried(true);
      return;
    }
    if (chosen.name !== service || selected !== id) apply(chosen.name, selected);
    close();
  };
  const missing = !selected && chosen?.name === service && id && !items.some(r => r.id === id);
  return <>
    <Flex gap={8} wrap align="center"><Button size="small" onClick={() => void load()}>{L.choose}</Button></Flex>
    {open && <FormModal open title={L.choose} onClose={close} submitText={L.confirm} onSubmit={confirm}
      error={error || (tried && !busy && !selected ? L.required : undefined)}>
      <Flex vertical gap={16}>
        <Field label={M.serviceName} required>
          <Select aria-label={M.serviceName} placeholder={L.service} showSearch={{ optionFilterProp: "label" }}
            loading={busy && !chosen} value={chosen?.name} options={options.map(s => ({ label: s.name, value: s.name }))}
            onChange={name => { const next = options.find(s => s.name === name); if (next) void load(next); }} />
        </Field>
        <Field label={M.manifestRevisionId} required>
          <Select aria-label={M.manifestRevisionId} placeholder={L.revision} showSearch={{ optionFilterProp: "label" }}
            loading={busy && !!chosen} disabled={busy || !items.length} value={selected}
            onChange={value => { setSelected(value); setTried(false); }}
            options={items.map(r => ({ value: r.id,
              label: [r.status === "active" ? L.active : L.history, String(r.revision), r.id].join(msg.common.titleSep) }))} />
        </Field>
        {chosen && !busy && !error && (missing ? <Notice type="warning">{L.missing}</Notice> :
          !chosen.active && !selected && <Notice>{L.noActive}</Notice>)}
      </Flex>
    </FormModal>}
  </>;
}
