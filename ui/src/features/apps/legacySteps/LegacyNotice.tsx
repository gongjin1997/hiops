import { Button } from "antd";
import { VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "@/components/Overlay/Confirm";
import type { TemplateStep } from "../api";
import { custom, oldKeys } from "./model";
import M from "./messages.json";

export function LegacyNotice({ original, confirmed, history, remove }: {
  original: TemplateStep[]; confirmed: string[]; history: boolean;
  remove?: (keys: string[]) => void;
}) {
  const confirm = useConfirm();
  const keys = oldKeys(original);
  const list = original.map((step, index) => custom(step) &&
    <div key={index}>{M.deletion} {index + 1} · {step.name} {step.key && "· " + step.key}</div>);
  const stage = async () => {
    if (!keys?.length || !remove) return;
    if (await confirm({ title: M.question, content: <VStack gap={8}>{list}{M.detail}</VStack>,
      okText: M.confirm, danger: true })) remove(keys);
  };
  return <Notice type="warning" title={M.title}
    action={!confirmed.length && keys && remove && <Button onClick={() => void stage()}>{M.action}</Button>}>
    <VStack gap={4}>
      <div>{confirmed.length ? M.removed : M.warning}</div>
      {list}
      {!keys && <div>{M.missing}</div>}
      {history && <div>{M.historic}</div>}
    </VStack>
  </Notice>;
}
