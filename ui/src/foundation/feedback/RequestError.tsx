import { useState, type ReactElement, type ReactNode } from "react";
import { Button, Input } from "antd";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { copyText } from "@/lib/compat/clipboard";

const t = msg.common.errors;

function safeId(value: unknown): value is string {
  return typeof value === "string" && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(value)
    && !/^(?:hiops_(?:pat|sa)_|eyJ[^.]*\.)/i.test(value);
}

function shortMessage(id: string) {
  const short = /^req_[a-f0-9]{24}$/.test(id) ? id.slice(4, 12) : id.slice(0, 8);
  return t.requestFailed(short);
}

// 现有表单以 errorText 的字符串传递错误。只识别本地生成的完整两行，不能从服务端消息猜完整编号。
const separator = `\n${t.fullRequestId} `;
const numberedText = (id: string) => shortMessage(id) + separator + id;

export function internalError(error: unknown): { text: string; content?: ReactElement } | undefined {
  if (!isApiError(error) || error.status !== 500) return;
  if (!Object.hasOwn(error.details, "requestId")) return { text: t.internal };
  const id = error.details.requestId;
  if (!safeId(id)) return { text: t.invalidRequestId };
  return { text: numberedText(id), content: <RequestError key={id} id={id} /> };
}

export function renderErrorText(text: ReactNode): ReactNode {
  if (typeof text !== "string") return text;
  const offset = text.indexOf(separator);
  if (offset < 0) return text;
  const id = text.slice(offset + separator.length);
  if (!safeId(id) || text !== numberedText(id)) return text;
  return <RequestError key={id} id={id} />;
}

function RequestError({ id }: { id: string }) {
  const [state, setState] = useState<"idle" | "copying" | "copied" | "manual">("idle");
  const copy = async () => {
    if (state === "copying") return;
    setState("copying");
    setState((await copyText(id)) ? "copied" : "manual");
  };
  return (
    <span style={{ whiteSpace: "normal", overflowWrap: "anywhere" }}>
      {shortMessage(id)}
      <Button type="link" size="small" aria-disabled={state === "copying"} onClick={() => void copy()}>
        {t.copyRequestId}
      </Button>
      <span role="status">
        {state === "copying" && t.copying}
        {state === "copied" && msg.common.copied}
        {state === "manual" && t.manualCopy}
      </span>
      {state === "manual" && (
        <Input className="hi-mono" style={{ display: "block", marginTop: 4 }} aria-label={t.fullRequestId} readOnly value={id} autoComplete="off"
          autoFocus onFocus={event => event.currentTarget.select()}
          onKeyDown={event => {
            if (event.key === "Enter") {
              event.preventDefault();
              event.stopPropagation();
            }
          }} />
      )}
    </span>
  );
}
