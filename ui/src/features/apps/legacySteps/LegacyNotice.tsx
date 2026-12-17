import { Button, Flex } from "antd";
import type { TemplateStep } from "../api";
import { custom, oldKeys } from "./model";
import M from "./messages.json";
import { Notice, useConfirm } from "@/foundation";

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
    if (await confirm({ title: M.question, content: <Flex vertical gap={8}>{list}{M.detail}</Flex>,
      okText: M.confirm, danger: true })) remove(keys);
  };
  return <Notice type="warning" title={M.title}
    action={!confirmed.length && keys && remove && <Button onClick={() => void stage()}>{M.action}</Button>}>
    <Flex vertical gap={4}>
      <div>{confirmed.length ? M.removed : M.warning}</div>
      {list}
      {!keys && <div>{M.missing}</div>}
      {history && <div>{M.historic}</div>}
    </Flex>
  </Notice>;
}
