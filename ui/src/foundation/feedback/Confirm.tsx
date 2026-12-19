// 确认（DESIGN.md 5.14、8.3）：L2 用确认框写明对象和后果；L3 再加“输入名称以确认”。对生产环境执行时在标题上方显示红色的环境标签。
// 用法：const confirm = useConfirm(); const ok = await confirm({ title, content, okText, danger: true, typeToConfirm, onOk });
import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { Button, Flex, Form, Input, Modal, type InputRef } from "antd";
import { TriangleAlert, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { StatusTag } from "../display/Status";
import { Notice } from "./Notice";
import { errorText } from "@/lib/query/action";
import s from "./confirm.module.css";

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
  const okRef = useRef<HTMLButtonElement>(null);
  const bodyRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<InputRef>(null);
  const focusFrame = useRef<number | undefined>(undefined);

  const focusInitial = useCallback((item: Pending | null) => {
    if (!item) return;
    if (item.typeToConfirm) {
      const input = inputRef.current?.input;
      if (input && document.activeElement !== input) input.focus();
      return;
    }
    const cancel = cancelRef.current;
    if (!cancel) return;
    const active = document.activeElement;
    // 已经由操作者或失败提示移到正文或底部按钮上的焦点不再抢回；落在弹窗外、外框或关闭按钮上时归位到“取消”。
    const inContent = active === cancel || active === okRef.current || !!(active && bodyRef.current?.contains(active));
    if (!inContent) cancel.focus();
  }, []);

  useEffect(() => {
    if (!pending) return;
    if (focusFrame.current !== undefined) window.cancelAnimationFrame(focusFrame.current);
    focusFrame.current = window.requestAnimationFrame(() => {
      focusFrame.current = window.requestAnimationFrame(() => {
        focusFrame.current = undefined;
        focusInitial(pending);
      });
    });
    return () => {
      if (focusFrame.current !== undefined) {
        window.cancelAnimationFrame(focusFrame.current);
        focusFrame.current = undefined;
      }
    };
  }, [pending, focusInitial]);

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
        setError(errorText(e));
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
        afterOpenChange={(v) => v && focusInitial(p)}
        title={
          p && (
            <Flex vertical gap={8} align="flex-start">
              {p.productionLabel && <StatusTag tone="error" icon={false}>{p.productionLabel}</StatusTag>}
              <Flex align="center" gap={16}>
                {icon && <span className={[s.icon, p.warning && !p.danger ? s.warn : ""].join(" ")}>{icon}</span>}
                <span className={s.title}>{p.title}</span>
              </Flex>
            </Flex>
          )
        }
        footer={
          p && [
            <Button key="cancel" ref={cancelRef} onClick={() => close(false)} disabled={busy}>{p.cancelText ?? msg.common.cancel}</Button>,
            <Button key="ok" ref={okRef} type="primary" danger={p.danger} loading={busy} disabled={blocked} onClick={() => void confirmOk()}>
              {p.okText}
            </Button>,
          ]
        }
      >
        {p && (
          <Flex ref={bodyRef} vertical gap={12} className={[s.body, icon ? s.indent : ""].join(" ")}>
            {p.content && <div>{p.content}</div>}
            {p.typeToConfirm && (
              <Form layout="vertical" component={false}>
                <Form.Item
                  htmlFor="hi-type-confirm"
                  style={{ marginBottom: 0 }}
                  label={<span>{p.typeKind === "environment" ? msg.common.typeEnvToConfirmBefore : msg.common.typeToConfirmBefore} <b>{p.typeToConfirm}</b> {msg.common.typeToConfirmAfter}</span>}
                >
                  <Input ref={inputRef} id="hi-type-confirm" value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" autoFocus
                    onPressEnter={() => !blocked && void confirmOk()} />
                </Form.Item>
              </Form>
            )}
            {error && <Notice type="error">{error}</Notice>}
          </Flex>
        )}
      </Modal>
    </Ctx.Provider>
  );
}

export const useConfirm = () => useContext(Ctx);
