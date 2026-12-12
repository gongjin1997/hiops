// 表单的三种容器（DESIGN.md 5.7、5.19、5.20）与未保存修改的离开确认（8.6）。
// 页面表单：操作行在最后一个字段下方 32px、靠左，“创建工程、取消”，随内容滚动。
// 抽屉、对话框：页脚靠右，“取消、保存”。服务端返回的非字段错误显示在操作行上方的错误提示条里。
import { useEffect, type ReactNode } from "react";
import { useBlocker } from "react-router";
import { Button, Drawer, Form, Input, Modal } from "antd";
import { msg } from "@/i18n";
import { Notice } from "@/components/Notice/Notice";
import { useConfirm } from "./Confirm";
import s from "./overlay.module.css";

/** 必填与可选（DESIGN.md 5.7），全局配在 ConfigProvider 上：必填在标签前加红色星号，可选在标签后加“（可选）”。
 *  开关型表单项不标“（可选）”（overrides.css 第 7 条）。各表单不要再自己设 requiredMark。 */
export function formRequiredMark(label: ReactNode, { required }: { required: boolean }) {
  return required ? (
    <>
      <span className="hi-form-req" aria-hidden>
        *
      </span>
      {label}
    </>
  ) : (
    <>
      {label}
      <span className="hi-form-optional">{msg.common.optional}</span>
    </>
  );
}

/** 有未保存的修改时，离开（点导航、浏览器后退、刷新）要确认。 */
export function useUnsavedGuard(dirty: boolean) {
  const confirm = useConfirm();
  const blocker = useBlocker(({ currentLocation, nextLocation }) => dirty && currentLocation.pathname !== nextLocation.pathname);
  useEffect(() => {
    if (blocker.state !== "blocked") return;
    void confirm({ title: msg.common.leaveTitle, content: msg.common.leaveBody, okText: msg.common.leave, cancelText: msg.common.continueEditing, warning: true }).then(
      (ok) => (ok ? blocker.proceed() : blocker.reset()),
    );
  }, [blocker, confirm]);
  useEffect(() => {
    if (!dirty) return;
    const onBefore = (e: BeforeUnloadEvent) => {
      e.preventDefault();
    };
    window.addEventListener("beforeunload", onBefore);
    return () => window.removeEventListener("beforeunload", onBefore);
  }, [dirty]);
}

/** 关闭抽屉或对话框前：有修改时先确认。 */
export function useCloseGuard(dirty: boolean, onClose: () => void) {
  const confirm = useConfirm();
  return async () => {
    if (!dirty) return onClose();
    const ok = await confirm({ title: msg.common.leaveTitle, content: msg.common.leaveBody, okText: msg.common.leave, cancelText: msg.common.continueEditing, warning: true });
    if (ok) onClose();
  };
}

/** 页面表单（P5）：主卡片撑满，表单在卡片里滚动；最宽 640，表格式输入可以放宽到 960。 */
export function FormPage({ children, actions, error, wide }: { children: ReactNode; actions: ReactNode; error?: ReactNode; wide?: boolean }) {
  return (
    <div className={s.formPage}>
      <div className={wide ? s.formWide : s.formInner}>
        {children}
        {error && (
          <div className={s.formError}>
            <Notice type="error">{error}</Notice>
          </div>
        )}
        <div className={s.formActions}>{actions}</div>
      </div>
    </div>
  );
}

/**
 * 整页表单的两栏（P5、D25）：左边表单最宽 640；右边是摘要栏，至少 360，余下的宽度都给它，
 * 写“将要做什么”（对象、关键参数、目标主机和在线情况、预检结果、流程预览），随表单滚动时吸顶。
 * 卡片内容不到 1032 宽时摘要栏排到表单下面。不让卡片右侧空着。
 */
export function FormColumns({ children, aside }: { children: ReactNode; aside: ReactNode }) {
  return (
    <div className={s.formHost}>
      <div className={s.formCols}>
        <div className={s.formMain}>{children}</div>
        <aside className={s.formAside}>{aside}</aside>
      </div>
    </div>
  );
}

/** 摘要栏里的一节：小标题（右侧可带计数或链接）和内容。 */
export function AsideSection({ title, extra, children }: { title: ReactNode; extra?: ReactNode; children: ReactNode }) {
  return (
    <section className={s.asideSection}>
      <div className={s.asideHead}>
        <h3 className={s.asideTitle}>{title}</h3>
        {extra}
      </div>
      {children}
    </section>
  );
}

/** 摘要栏里的编号步骤：序号、名称、一行说明，可再带一行提示（如缺执行条件）。 */
export function NumberedSteps({ items }: { items: { key: string; title: ReactNode; detail?: ReactNode; extra?: ReactNode }[] }) {
  return (
    <ol className={s.steps}>
      {items.map((it, i) => (
        <li key={it.key} className={s.step}>
          <span className={s.stepIdx}>{i + 1}</span>
          <span className={s.stepText}>
            <span className={s.stepTitle}>{it.title}</span>
            {it.detail && <span className={s.stepDetail}>{it.detail}</span>}
            {it.extra}
          </span>
        </li>
      ))}
    </ol>
  );
}

/** 表单分组标题：16/24、600，上方 32、下方 16。 */
export function FormSection({ children }: { children: ReactNode }) {
  return <h3 className={s.section}>{children}</h3>;
}

interface OverlayFormProps {
  open: boolean;
  title: ReactNode;
  onClose: () => void;
  onSubmit: () => void;
  submitting?: boolean;
  submitText?: ReactNode;
  cancelText?: ReactNode;
  error?: ReactNode;
  dirty?: boolean;
  danger?: boolean;
  children: ReactNode;
  /** 只读查看时不显示保存 */
  readOnly?: boolean;
  extraFooter?: ReactNode;
}

/** 抽屉表单：6–15 个字段的新建和编辑；宽 720（选择器、简单详情 480）。四周离视口 8，圆角 16。 */
export function FormDrawer({ open, title, onClose, onSubmit, submitting, submitText, cancelText, error, dirty, danger, children, readOnly, extraFooter, size = 720 }: OverlayFormProps & { size?: 480 | 720 }) {
  const guardedClose = useCloseGuard(!!dirty && !submitting, onClose);
  return (
    <Drawer
      open={open}
      title={title}
      size={size}
      onClose={() => void guardedClose()}
      mask={{ closable: true }}
      keyboard={!submitting}
      destroyOnHidden
      styles={{
        wrapper: { top: 8, right: 8, bottom: 8, borderRadius: "var(--hi-radius-xl)", overflow: "hidden", boxShadow: "var(--hi-shadow-modal)" },
        header: { minHeight: 64, padding: "0 16px 0 24px" },
        body: { padding: 24 },
      }}
      footer={
        <div style={{ display: "flex", justifyContent: "flex-end", alignItems: "center", gap: 8 }}>
          {error && <div className={s.drawerFootError}><Notice type="error">{error}</Notice></div>}
          {extraFooter}
          <Button onClick={() => void guardedClose()} disabled={submitting}>{cancelText ?? (readOnly ? msg.common.close : msg.common.cancel)}</Button>
          {!readOnly && (
            <Button type="primary" danger={danger} loading={submitting} onClick={onSubmit}>
              {submitText ?? msg.common.save}
            </Button>
          )}
        </div>
      }
    >
      {children}
    </Drawer>
  );
}

/** 对话框表单：不超过 5 个字段的简单输入；宽 520（导入、对比 800）。 */
export function FormModal({ open, title, onClose, onSubmit, submitting, submitText, cancelText, error, dirty, danger, children, readOnly, width = 520 }: OverlayFormProps & { width?: number }) {
  const guardedClose = useCloseGuard(!!dirty && !submitting, onClose);
  return (
    <Modal
      open={open}
      title={title}
      width={width}
      onCancel={() => void guardedClose()}
      mask={{ closable: !dirty }}
      keyboard={!submitting}
      destroyOnHidden
      footer={[
        <Button key="cancel" onClick={() => void guardedClose()} disabled={submitting}>{cancelText ?? (readOnly ? msg.common.close : msg.common.cancel)}</Button>,
        !readOnly && (
          <Button key="ok" type="primary" danger={danger} loading={submitting} onClick={onSubmit}>
            {submitText ?? msg.common.save}
          </Button>
        ),
      ]}
    >
      {children}
      {error && (
        <div className={s.formError}>
          <Notice type="error">{error}</Notice>
        </div>
      )}
    </Modal>
  );
}

/**
 * 填写理由的对话框（终止、跳过、豁免、立即执行、回放……）：理由必填，至少 min 个字，
 * 没填够时在输入框下面直接说明，不再出现“点了确定没反应”（2026-12-12）。
 * 成功后由调用方的动作关掉对话框（onSuccess 里把打开状态清掉）。
 */
export function ReasonModal({
  open, title, label, placeholder, submitText, danger, min = 2, submitting, onClose, onSubmit, children,
}: {
  open: boolean;
  title: ReactNode;
  label?: string;
  placeholder?: string;
  submitText?: ReactNode;
  danger?: boolean;
  min?: number;
  submitting?: boolean;
  onClose: () => void;
  onSubmit: (reason: string) => unknown;
  /** 理由上方的说明（影响范围等） */
  children?: ReactNode;
}) {
  const [form] = Form.useForm<{ reason: string }>();
  useEffect(() => {
    if (open) form.resetFields();
  }, [open, form]);
  const submit = () =>
    void form
      .validateFields()
      .then((v) => onSubmit(v.reason.trim()))
      .catch(() => undefined);
  return (
    <FormModal open={open} title={title} submitText={submitText ?? msg.common.ok} submitting={submitting} danger={danger} onClose={onClose} onSubmit={submit}>
      {children}
      <Form form={form} layout="vertical" onFinish={submit}>
        <Form.Item
          name="reason"
          label={label ?? msg.common.reason}
          rules={[
            {
              validator: (_, v: string | undefined) => {
                const n = (v ?? "").trim().length;
                if (n === 0) return Promise.reject(new Error(msg.common.reasonRequired));
                if (n < min) return Promise.reject(new Error(msg.common.reasonMin(min)));
                return Promise.resolve();
              },
            },
          ]}
          required
        >
          <Input.TextArea rows={3} placeholder={placeholder ?? msg.common.reasonPlaceholder} showCount maxLength={500} autoFocus />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
