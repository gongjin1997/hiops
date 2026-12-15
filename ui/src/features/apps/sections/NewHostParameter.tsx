import { useRef, useState } from "react";
import { Input, type InputRef } from "antd";
import { Field, Sub, VStack } from "@/components/Layout/Layout";
import { FormModal } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import type { TemplateParam } from "../api";
import H from "./hostParamMessages.json";

const cols = msg.apps.editor.params.cols;
const trim = (value: string) => value.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, "");

// 普通模板参数还要能被主机表达式完整引用。下标属于引用，不属于参数名。
function keyError(key: string, params: TemplateParam[]) {
  if (!key) return msg.common.fieldRequired(cols.key);
  if (Array.from(key).length > 128) return H.limit;
  if (!/^\w+(?:\.\w+)?$/.test(key)) return H.invalid;
  if (params.some((p) => trim(p.key) === key)) return H.duplicate;
}

type Props = {
  params: TemplateParam[];
  replacing: boolean;
  onCancel: () => void;
  onCreate: (param: TemplateParam) => void;
};

export function NewHostParameter({ params, replacing, onCancel, onCreate }: Props) {
  const [name, setName] = useState("");
  const [display, setDisplay] = useState("");
  const [tried, setTried] = useState(false);
  const nameInput = useRef<InputRef>(null);
  const labelInput = useRef<InputRef>(null);
  const key = trim(name);
  const label = trim(display);
  const invalidKey = keyError(key, params);
  const invalidLabel = Array.from(label).length > 128 ? H.limit : undefined;
  const submit = () => {
    setTried(true);
    if (invalidKey) return nameInput.current?.focus();
    if (invalidLabel) return labelInput.current?.focus();
    onCreate({ key, type: "host", required: true, ...(label ? { label } : {}) });
  };
  return (
    <FormModal open title={H.title} onClose={onCancel} onSubmit={submit} submitText={H.submit}>
      <VStack gap={12}>
        <Sub>{H.hint}</Sub>
        <Field label={cols.key} required error={tried && invalidKey}>
          <Input
            ref={nameInput}
            autoFocus
            aria-label={cols.key}
            value={name}
            onChange={(e) => setName(e.target.value)}
            status={tried && invalidKey ? "error" : undefined}
          />
        </Field>
        <Field label={cols.label} optional error={tried && invalidLabel}>
          <Input
            ref={labelInput}
            aria-label={cols.label}
            value={display}
            onChange={(e) => setDisplay(e.target.value)}
            status={tried && invalidLabel ? "error" : undefined}
          />
        </Field>
        {replacing && <Sub>{H.replace}</Sub>}
      </VStack>
    </FormModal>
  );
}
