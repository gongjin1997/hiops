// 确认（DESIGN.md 5.21、8.3）：L2 用确认框写明对象和后果；L3 再加“输入名称以确认”。对生产环境执行时在标题上方显示红色的环境标签。
// 用法：const confirm = useConfirm(); const ok = await confirm({ title, content, okText, danger: true, typeToConfirm, onOk });
import { createContext, useCallback, useContext, useRef, useState, type ReactNode } from "react";
import { Button, Input, Modal } from "antd";
import { TriangleAlert, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { Notice } from "@/components/Notice/Notice";
import { StatusTag } from "@/components/Status/Status";
import { isApiError } from "@/lib/request/errors";
import s from "./overlay.module.css";

export interface ConfirmOptions {
  title: ReactNode;
  content?: ReactNode;
  okText: ReactNode;
  cancelText?: ReactNode;
  /** 危险操作：错误色主按钮、标题前的错误色图标圆 */
  danger?: boolean;
  /** 警告色图标圆（非破坏但需注意） */
  warning?: boolean;
  /** L3：输入这个名称以确认，完全一致之前危险按钮禁用 */
  typeToConfirm?: string;
  /** 要输入的是什么：对象名称（默认）或环境名称（生产环境执行，8.3） */
  typeKind?: "name" | "environment";
  /** 对生产环境执行：标题上方的红色环境标签文字，如“生产 · 华东生产” */
  productionLabel?: string;
  /** 点确认后执行；抛错时错误留在对话框里，不关闭 */
  onOk?: () => Promise<unknown> | unknown;
  width?: number;
}

type Pending = ConfirmOptions & { resolve: (ok: boolean) => void };

const Ctx = createContext<(o: ConfirmOptions) => Promise<boolean>>(() => Promise.resolve(false));

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [pending, setPending] = useState<Pending | null>(null);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>("");
  const cancelRef = useRef<HTMLButtonElement>(null);

  const open = useCallback((o: ConfirmOptions) => new Promise<boolean>((resolve) => {
    setTyped("");
    setError("");
    setBusy(false);
    setPending({ ...o, resolve });
  }), []);

  const close = (ok: boolean) => {
    if (busy) return;
    pending?.resolve(ok);
    setPending(null);
  };

  const confirmOk = async () => {
    if (!pending) return;
    if (pending.onOk) {
      setBusy(true);
      setError("");
      try {
        await pending.onOk();
      } catch (e) {
        setBusy(false);
        setError(isApiError(e) || e instanceof Error ? e.message : msg.common.errors.operationFailed(0));
        return;
      }
      setBusy(false);
    }
    pending.resolve(true);
    setPending(null);
  };

  const p = pending;
  const blocked = !!p?.typeToConfirm && typed !== p.typeToConfirm;
  const icon = p?.danger ? <Trash2 size={20} aria-hidden /> : p?.warning ? <TriangleAlert size={20} aria-hidden /> : null;
  return (
    <Ctx.Provider value={open}>
      {children}
      <Modal
        open={!!p}
        width={p?.width ?? 440}
        closable={!busy}
        mask={{ closable: !busy }}
        keyboard={!busy}
        onCancel={() => close(false)}
        afterOpenChange={(v) => v && !p?.typeToConfirm && cancelRef.current?.focus()}
        title={
          p && (
            <div>
              {p.productionLabel && (
                <div className={s.confirmEnv}>
                  <StatusTag tone="error" icon={false}>{p.productionLabel}</StatusTag>
                </div>
              )}
              <div className={s.confirmHead}>
                {icon && <span className={[s.confirmIcon, p.warning && !p.danger ? s.confirmIconWarn : ""].join(" ")}>{icon}</span>}
                <span className={s.confirmTitle}>{p.title}</span>
              </div>
            </div>
          )
        }
        footer={
          p && [
            <Button key="cancel" ref={cancelRef} onClick={() => close(false)} disabled={busy}>{p.cancelText ?? msg.common.cancel}</Button>,
            <Button key="ok" type="primary" danger={p.danger} loading={busy} disabled={blocked} onClick={() => void confirmOk()}>
              {p.okText}
            </Button>,
          ]
        }
      >
        {p && (
          <div className={[s.confirmBody, icon ? s.indent : ""].join(" ")}>
            {p.content}
            {p.typeToConfirm && (
              <>
                <label className={s.typeLabel} htmlFor="hi-type-confirm">
                  {p.typeKind === "environment" ? msg.common.typeEnvToConfirmBefore : msg.common.typeToConfirmBefore} <b>{p.typeToConfirm}</b> {msg.common.typeToConfirmAfter}
                </label>
                <Input id="hi-type-confirm" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" autoFocus
                  onPressEnter={() => !blocked && void confirmOk()} />
              </>
            )}
            {error && (
              <div className={s.confirmError}>
                <Notice type="error">{error}</Notice>
              </div>
            )}
          </div>
        )}
      </Modal>
    </Ctx.Provider>
  );
}

export const useConfirm = () => useContext(Ctx);
