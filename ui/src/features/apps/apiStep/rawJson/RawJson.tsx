import { useRef, useState } from "react";
import { Button } from "antd";
import { CodeEditor } from "@/components/Code/Code";
import { HStack, SectionTitle, Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer } from "@/components/Overlay/Forms";
import type { RequestData } from "../input";
import { bytes } from "../rules";
import L from "../messages.json";
import { jsonProblem, limit } from "./check";
import J from "./messages.json";

type Props = {
  data: RequestData; matched: boolean; apply: (body: string) => void; table: () => void;
};

export function RawJson({ data, matched, apply, table }: Props) {
  const [editing, setEditing] = useState<RequestData>();
  const close = () => setEditing(undefined);
  return <VStack gap={8} data-field="body">
    <SectionTitle>{J.advanced}</SectionTitle>
    <HStack>
      <Button disabled={!matched} onClick={() => setEditing(data)}>{data.body ? J.edit : J.open}</Button>
      {data.body && <Button onClick={table}>{J.table}</Button>}
      {data.body && matched && <Sub>UTF-8 · {bytes(data.body)} {J.bytes}</Sub>}
    </HStack>
    {!matched && <Sub>{J.match}</Sub>}
    {data.body && <Sub>{J.readOnly}</Sub>}
    {editing === data && matched && <Editor initial={data.body ?? ""} replacing={!!data.bodyFields?.length}
      close={close} apply={value => { apply(value); close(); }} />}
  </VStack>;
}

const display = (value: string) => value.replace(/\r\n?/g, "\n");

// CodeMirror 使用 LF。整段粘贴取剪贴板原文，局部编辑保留未改部分原有的 CRLF/CR。
function sourceText(previous: string, next: string, pasted: string) {
  if (pasted && display(pasted) === next) return pasted;
  if (!previous.includes("\r") && !pasted.includes("\r")) return next;
  const before = display(previous);
  let start = 0, suffix = 0;
  while (start < before.length && before[start] === next[start]) start++;
  while (suffix < Math.min(before.length, next.length) - start &&
    before.at(-1 - suffix) === next.at(-1 - suffix)) suffix++;
  const offset = (index: number) => {
    let i = 0;
    for (let n = 0; n < index; n++) i += previous.startsWith("\r\n", i) ? 2 : 1;
    return i;
  };
  const middle = next.slice(start, next.length - suffix);
  return previous.slice(0, offset(start)) + (pasted && display(pasted) === middle ? pasted : middle) +
    previous.slice(offset(before.length - suffix));
}

function Editor({ initial, replacing, close, apply }: {
  initial: string; replacing: boolean; close: () => void; apply: (value: string) => void;
}) {
  const [body, setBody] = useState(initial);
  const [issue, setIssue] = useState<string>();
  const [reset, setReset] = useState(0);
  const pasted = useRef("");
  const edit = (next: string) => {
    const raw = sourceText(body, next, pasted.current);
    pasted.current = "";
    if (body === raw) return;
    const problem = jsonProblem(raw);
    setIssue(problem);
    if (problem === L.protected) {
      // 丢弃本次受保护输入和编辑器的撤销历史。
      setReset(n => n + 1);
    } else setBody(raw);
  };
  const submit = () => {
    const problem = issue || jsonProblem(body);
    if (problem) { setIssue(problem); return; }
    apply(body);
  };
  return <FormDrawer open title={J.open} submitText={J.apply} dirty={body !== initial} onClose={close} onSubmit={submit}>
    <VStack>
      {replacing && <Notice type="warning">{J.replace}</Notice>}
      <Sub>{J.fixed}</Sub>
      <div onPasteCapture={event => {
        const text = event.clipboardData.getData("text/plain");
        if (jsonProblem(text) === L.protected) {
          event.preventDefault();
          event.stopPropagation();
          setIssue(L.protected);
        } else pasted.current = text;
      }}>
        <CodeEditor key={reset} ariaLabel={J.open} value={display(body)} language="json" minHeight={320} onChange={edit} />
      </div>
      <Sub>UTF-8 · {bytes(body)} / {limit} {J.bytes}</Sub>
      {issue && <Notice type="error">{issue}</Notice>}
    </VStack>
  </FormDrawer>;
}
