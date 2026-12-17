import { useState } from "react";
import { Input, Flex } from "antd";
import { msg } from "@/i18n";
import type { FlowRunDetail } from "../api";
import { bytes, currentChoice, reasonError, type Choice } from "./rules";
import L from "./messages.json";
import { CopyText, Field, FormModal, Hint, Mono } from "@/foundation";

type Props = {
  data: FlowRunDetail; choice: Choice; busy: boolean; refreshing: boolean; error: string;
  onClose: () => void; submit: (value: string) => void;
};

export function DecisionDialog({ data, choice, busy, refreshing, error, onClose, submit }: Props) {
  const [value, setValue] = useState("");
  const [tried, setTried] = useState(false);
  const stale = !currentChoice(data, choice);
  const invalid = reasonError(value);
  const label = L[choice.action];
  return <FormModal open title={label + L.name} readOnly={stale} submitText={label} submitting={busy || refreshing}
    danger={choice.action === "reject"} onClose={onClose} error={stale ? L.old : error}
    onSubmit={() => {
      setTried(true);
      if (!stale && !invalid && !busy && !refreshing) submit(value);
    }}>
    <Flex vertical gap={12}>
      <Flex gap={8} wrap align="center"><Hint>{L.run}</Hint><strong>{data.run.spec.name}</strong><Mono>v{data.run.revision}</Mono></Flex>
      <Flex gap={8} wrap align="center"><Hint>{msg.release.workflows.runCols.id}</Hint><CopyText value={data.run.id} /></Flex>
      <Flex gap={8} wrap align="center"><Hint>{L.step}</Hint><Mono>{choice.key}</Mono></Flex>
      <Hint>{choice.action === "approve" ? L.confirm : L.refuse}{L.record}</Hint>
      <Field label={msg.common.reason} required error={tried ? invalid : undefined}>
        <Input.TextArea aria-label={msg.common.reason} autoFocus rows={4} value={value}
          status={tried && invalid ? "error" : undefined} placeholder={msg.common.reasonPlaceholder}
          disabled={busy || stale} onChange={event => setValue(event.target.value)} />
        <Flex gap={8} wrap align="center" justify="space-between"><Hint>{L.reasonHint}</Hint><Hint>{bytes(value)} / 2400 {L.bytes}</Hint></Flex>
      </Field>
    </Flex>
  </FormModal>;
}
