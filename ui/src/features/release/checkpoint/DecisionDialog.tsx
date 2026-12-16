import { useState } from "react";
import { Input } from "antd";
import { CopyText, Mono } from "@/components/Display/Display";
import { Field, HStack, Sub, VStack } from "@/components/Layout/Layout";
import { FormModal } from "@/components/Overlay/Forms";
import { msg } from "@/i18n";
import type { FlowRunDetail } from "../api";
import { bytes, currentChoice, reasonError, type Choice } from "./rules";
import L from "./messages.json";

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
    <VStack gap={12}>
      <HStack><Sub>{L.run}</Sub><strong>{data.run.spec.name}</strong><Mono>v{data.run.revision}</Mono></HStack>
      <HStack><Sub>{msg.release.workflows.runCols.id}</Sub><CopyText value={data.run.id} /></HStack>
      <HStack><Sub>{L.step}</Sub><Mono>{choice.key}</Mono></HStack>
      <Sub>{choice.action === "approve" ? L.confirm : L.refuse}{L.record}</Sub>
      <Field label={msg.common.reason} required error={tried ? invalid : undefined}>
        <Input.TextArea aria-label={msg.common.reason} autoFocus rows={4} value={value}
          status={tried && invalid ? "error" : undefined} placeholder={msg.common.reasonPlaceholder}
          disabled={busy || stale} onChange={event => setValue(event.target.value)} />
        <HStack justify="between"><Sub>{L.reasonHint}</Sub><Sub>{bytes(value)} / 2400 {L.bytes}</Sub></HStack>
      </Field>
    </VStack>
  </FormModal>;
}
