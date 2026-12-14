import { useEffect, useRef, useState } from "react";
import { Form, InputNumber, Select } from "antd";
import { msg } from "@/i18n";
import { VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import { useConfirm } from "@/components/Overlay/Confirm";
import { errorText, useAction } from "@/lib/query/action";
import { isApiError } from "@/lib/request/errors";
import { deliveryKeys, saveSitePlan, type ServiceBinding } from "../api";
import { quantities, readSpec, specErrors, writeSpec, type SpecErrors, type SpecValues } from "../specFields";
import L from "../planMessages.json";
import s from "../delivery.module.css";

const P = msg.delivery.params;
const cpu = [{ value: "m", label: P.unitMilli }, { value: "core", label: P.unitCore }];
const memory = [{ value: "Mi", label: "Mi" }, { value: "Gi", label: "Gi" }];

export interface SpecDraft {
  env: string;
  product: string;
  versionId: string;
  serviceName: string;
  current?: ServiceBinding;
  defaults?: Record<string, string>;
}

export function SpecEditor({ draft, close, stale }: { draft: SpecDraft; close: () => void; stale: boolean }) {
  const { env, product, versionId, serviceName, current, defaults } = draft;
  const useDefaults = !Object.keys(current?.spec ?? {}).length && !!Object.keys(defaults ?? {}).length;
  const original = (useDefaults ? defaults : current?.spec) ?? {};
  const initial = readSpec(original);
  const invalidInput = quantities.some(f => initial[f.name] == null && f.keys.some(k => original[k]?.trim()));
  const [form] = Form.useForm<SpecValues>();
  const [dirty, setDirty] = useState(false);
  const [error, setError] = useState("");
  const confirm = useConfirm();
  const locked = useRef(false);
  const save = useAction((binding: ServiceBinding) => saveSitePlan(env, { product, versionId, bindings: [binding] }), {
    invalidate: [deliveryKeys.sitePlan(env, product, versionId), [env, "delivery", "param-history"]],
    success: P.saved, errorToast: false, onSuccess: close,
  });
  // 请求失败回调执行时输入框可能仍禁用，等表单恢复后再滚动并聚焦。
  const [firstIssue, setFirstIssue] = useState<{ name: keyof SpecErrors }>();
  useEffect(() => {
    if (!firstIssue || save.isPending) return;
    form.scrollToField(firstIssue.name, { block: "nearest", focus: true });
  }, [firstIssue, form, save.isPending]);
  const report = (errors: SpecErrors, summary = "") => {
    setError(summary);
    form.setFields(quantities.map(f => ({ name: f.name, errors: errors[f.name] ?? [] })));
    const first = quantities.find(f => errors[f.name]?.length);
    setFirstIssue(first && { name: first.name });
  };
  const submit = async () => {
    if (locked.current || stale) return;
    const { spec, errors, clear, changed } = writeSpec(original, form.getFieldsValue());
    if (Object.keys(errors).length) { report(errors); return; }
    if (useDefaults && !changed) { close(); return; }
    locked.current = true;
    if (clear.length && !await confirm({ title: L.clearTitle, content: L.clearInfo + " " + clear.join(msg.common.listSep),
      okText: L.clearConfirm, warning: true })) { locked.current = false; return; }
    report({});
    save.mutate({
      ...(current ?? { targetEnvironment: "production", hosts: [], replicas: 1 }),
      product, serviceName, spec,
    }, {
      onError: err => {
        const fields = isApiError(err) && err.status === 422 ? err.fieldErrors : [];
        const { errors, other } = specErrors(fields);
        report(errors, fields.length ? other.join(msg.common.listSep) : errorText(err));
      },
      onSettled: () => { locked.current = false; },
    });
  };

  return <FormDrawer open title={P.spec + msg.common.titleSep + serviceName} size={480}
    submitting={save.isPending} dirty={dirty} error={stale ? L.stale : error}
    onClose={close} onSubmit={() => void submit()}>
    <Form form={form} initialValues={initial} layout="vertical" disabled={save.isPending || stale}
      onValuesChange={delta => {
        setDirty(true);
        setError("");
        const changed = quantities.find(f => f.name in delta || f.unit in delta);
        if (changed) form.setFields([{ name: changed.name, errors: [] }]);
      }}>
      <VStack gap={12}>
        {invalidInput && <Notice type="warning">{L.invalidStored}</Notice>}
        {useDefaults && <Notice>{L.defaults}</Notice>}
        {quantities.map(f => {
          const mem = f.initial === "Gi";
          return <Form.Item key={f.name} label={f.label} htmlFor={f.name}>
            <div className={s.specRow}>
              <Form.Item name={f.name} noStyle trigger="onInput">
                <InputNumber<string> stringMode changeOnBlur={false} controls={false} keyboard={false}
                  aria-label={f.label} onPressEnter={() => void submit()} />
              </Form.Item>
              <div className={mem ? s.selectMemUnit : s.selectUnit}>
                <Form.Item name={f.unit} noStyle>
                  <Select aria-label={f.label + L.unit} options={mem ? memory : cpu} />
                </Form.Item>
              </div>
            </div>
          </Form.Item>;
        })}
      </VStack>
    </Form>
  </FormDrawer>;
}
