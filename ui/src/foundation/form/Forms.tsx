// 表单（DESIGN.md 5.4）：页面表单、抽屉表单、对话框表单三种容器，以及未保存修改的离开确认。
// 字段一律用组件库的 Form 和 Form.Item（竖排，标签在字段上方）；这里只放组件库没有的容器和守卫。
import { cloneElement, isValidElement, useCallback, useEffect, useId, useRef, useState, type ReactElement, type ReactNode, type Ref, type RefObject } from "react";
import { useBlocker } from "react-router";
import { AutoComplete, Button, Cascader, ConfigProvider, DatePicker, Drawer, Flex, Form, Input, InputNumber, Modal, Select, Steps, TimePicker, TreeSelect, Typography, type FormProps } from "antd";
import { msg } from "@/i18n";
import { useElementWidth } from "@/lib/compat/useElementWidth";
import { useConfirm } from "../feedback/Confirm";
import { Notice } from "../feedback/Notice";
import { Panel, type PanelProps } from "../layout/Panel";
import { RemoteSelect } from "../select/RemoteSelect";
import s from "./form.module.css";

/** 保存中锁定一块表单：里面的组件库控件全部禁用，防止重复提交（替代 Chrome 102 才有的 inert）。
 *  始终渲染同一层包装，切换时不会让表单重新挂载丢失输入；外层已禁用时保持禁用。 */
export function FormLock({ locked, children }: { locked: boolean; children: ReactNode }) {
  const { componentDisabled } = ConfigProvider.useConfig();
  return <ConfigProvider componentDisabled={!!(componentDisabled || locked)}>{children}</ConfigProvider>;
}

/** 有未保存的修改时，离开（点导航、浏览器后退、刷新）要确认。 */
export function useUnsavedGuard(dirty: boolean, onLeave?: () => void) {
  const confirm = useConfirm();
  const blocker = useBlocker(({ currentLocation, nextLocation }) => dirty && currentLocation.pathname !== nextLocation.pathname);
  // 确认离开时先让页面取消在途的请求：地址切换到页面卸载之间还有一次渲染，迟到的结果不能再往旧环境提交
  const leave = useRef(onLeave);
  leave.current = onLeave;
  useEffect(() => {
    if (blocker.state !== "blocked") return;
    void confirm({ title: msg.common.leaveTitle, content: msg.common.leaveBody, okText: msg.common.leave, cancelText: msg.common.continueEditing, warning: true }).then(
      (ok) => {
        if (!ok) return blocker.reset();
        leave.current?.();
        blocker.proceed();
      },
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

/**
 * 卡片里内联表单的操作行：跟在最后一个字段后面（离字段 32），靠右，主按钮在最右，
 * 危险的次要操作放在这一组的最左。整页表单的操作在页脚（FormPage），抽屉和对话框在页脚，排法相同。
 */
export function FormActions({ children }: { children: ReactNode }) {
  return (
    <Flex className={s.actions} align="center" justify="flex-end" gap={8} wrap>
      {children}
    </Flex>
  );
}

/**
 * 表单两栏：左边表单、右边摘要栏按 2:1 分满卡片（摘要栏至少 280），中间一条竖线；
 * 摘要栏写“将要做什么”（对象、关键参数、目标主机、预检结果、流程预览），随表单滚动时吸顶。
 * 宽度不够两栏（不到 784）时摘要栏排到表单下面，上面一条横线。
 * fill：两栏撑满所在的内容区（整页表单），竖线贯穿到卡片底部。
 */
export function FormColumns({ children, aside, fill }: { children: ReactNode; aside: ReactNode; fill?: boolean }) {
  const host = useRef<HTMLDivElement>(null);
  const width = useElementWidth(host);
  const stacked = width > 0 && width < 784;
  return (
    <div ref={host} className={stacked ? s.stacked : fill ? `${s.columns} ${s.columnsFill}` : s.columns}>
      <div className={s.main}>{children}</div>
      <aside className={s.aside}><div className={s.asideBody}>{aside}</div></aside>
    </div>
  );
}

export interface FormPageProps extends Pick<PanelProps, "extra" | "tabs" | "status" | "aria-label"> {
  /** 表单本身：组件库 Form，竖排 */
  children: ReactNode;
  /** 摘要栏（必填）：页面表单总有“将要做什么”可写；写不出摘要的表单改用抽屉 */
  aside: ReactNode;
  /** 页脚的操作：取消在左，主操作在最右 */
  actions: ReactNode;
  /** 服务端返回的非字段错误，显示在页脚左侧 */
  error?: ReactNode;
  /** 错误提示右侧的操作（如“去执行记录核对”） */
  errorAction?: ReactNode;
  /** 错误提示的容器：保存失败后把焦点移过去，读屏会读出错误 */
  errorRef?: Ref<HTMLDivElement>;
  /** 分步表单的步骤条：放在表单上方 */
  steps?: { current: number; items: { key?: string; title: ReactNode; content?: ReactNode }[] };
}

/** 页面表单：一张填满的卡片，表单和摘要栏两栏，操作贴着卡片底边，内容在卡片里滚动。 */
export function FormPage({ children, aside, actions, error, errorAction, errorRef, steps, status, ...panel }: FormPageProps) {
  return (
    <Panel
      {...panel}
      status={error ? undefined : status}
      footer={
        <>
          {error && (
            <div className={s.footError} ref={errorRef} tabIndex={errorRef ? -1 : undefined}>
              <Notice type="error" action={errorAction}>{error}</Notice>
            </div>
          )}
          {actions}
        </>
      }
    >
      {steps && <Steps className={s.steps} size="small" current={steps.current} items={steps.items} />}
      <FormColumns aside={aside} fill={!steps}>{children}</FormColumns>
    </Panel>
  );
}

/** 摘要栏里的一节：小标题（右侧可带计数或链接）和内容。 */
export function AsideSection({ title, extra, children }: { title: ReactNode; extra?: ReactNode; children: ReactNode }) {
  return (
    <section className={s.asideSection}>
      <Flex align="center" justify="space-between" gap={8}>
        <Typography.Title level={5} className={s.asideTitle}>{title}</Typography.Title>
        {extra}
      </Flex>
      {children}
    </section>
  );
}

/** 摘要栏里的编号步骤（流程预览）：组件库的竖排步骤条，序号、名称、一行说明，可再带一行提示。 */
export function NumberedSteps({ items }: { items: { key: string; title: ReactNode; detail?: ReactNode; extra?: ReactNode }[] }) {
  return (
    <Steps
      orientation="vertical"
      size="small"
      current={-1}
      items={items.map((it) => ({
        key: it.key,
        title: it.title,
        status: "wait",
        content: it.detail || it.extra ? (
          <>
            {it.detail}
            {it.extra}
          </>
        ) : undefined,
      }))}
    />
  );
}

/** 能接住 id 的单个输入控件：Field 自动把标签和它关联（label for = 控件 id），读屏念得出字段名。 */
const LABELABLE = new Set<unknown>([
  Input, Input.TextArea, Input.Password, Input.Search, InputNumber, Select, AutoComplete,
  DatePicker, DatePicker.RangePicker, TimePicker, TreeSelect, Cascader, RemoteSelect,
]);

/**
 * 受控字段：值由页面自己的状态管理、不经 Form 实例收集时用它。它就是组件库 Form.Item（标签在上、必填星号、错误标红并显示在控件下方），
 * 只是下边距为 0，字段之间的间距由外层 Flex 的 gap 给出。经 Form 实例收集的字段直接写 Form.Item。
 */
export function Field({ label, required, error, help, htmlFor, children, ...data }: {
  label?: ReactNode;
  required?: boolean;
  /** 校验错误：控件外框标红，文字显示在控件下方（role="alert"） */
  error?: ReactNode;
  /** 没有错误时控件下方的说明 */
  help?: ReactNode;
  /** 标签关联的控件 id（控件要写同一个 id）。不写时，子元素是单个输入控件就自动生成并关联；
   *  子元素是组合（输入框加按钮）时写在里面的输入框上 */
  htmlFor?: string;
  children: ReactNode;
  /** data-field 等定位用的属性，原样写到字段上 */
  [data: `data-${string}`]: string | undefined;
}) {
  const auto = useId();
  const errorId = auto + "-error";
  const single = !htmlFor && isValidElement<{ id?: string }>(children) && LABELABLE.has(children.type) && !children.props.id;
  // 单个输入控件：标签用 id 关联；有错误时错误文字也关联到控件（aria-describedby），读屏在控件上就能念出原因
  const control = single
    ? cloneElement(children as ReactElement<Record<string, unknown>>, {
        id: auto,
        "aria-invalid": error ? true : undefined,
        "aria-describedby": error ? errorId : undefined,
      })
    : children;
  return (
    <Form.Item
      {...data}
      data-invalid={error ? "" : undefined}
      layout="vertical"
      className={s.field}
      label={label}
      required={required}
      htmlFor={htmlFor ?? (single ? auto : undefined)}
      validateStatus={error ? "error" : undefined}
      help={error ? <span role="alert" id={errorId}>{error}</span> : help || undefined}
    >
      {control}
    </Form.Item>
  );
}

/** 设置表单：集成配置、环境设置这类排在卡片里的内联表单。宽屏上字段排两栏，不让右半边空着；操作行用 FormActions。 */
export function SettingsForm<V = unknown>({ className, ...props }: Omit<FormProps<V>, "layout" | "children"> & { children: ReactNode }) {
  return <Form<V> {...props} layout="vertical" className={["hi-settings", className].filter(Boolean).join(" ")} />;
}

/** 表单分组标题：16/24、600；上方 32、下方 16，第一个分组上方不留。 */
export function FormSection({ children }: { children: ReactNode }) {
  return <Typography.Title level={5} className={s.section}>{children}</Typography.Title>;
}

/** 表单里可增删的一组字段（编排步骤、按步骤覆盖的值）：标题行左边是组名，右边放这一组自己的操作（删除、上移、下移）；
 *  组与组之间一条分隔线，不画框、不加底色（5.4）。组用 role="group" 并以标题命名，读屏能分清字段属于哪一组。 */
export function FormGroup({ title, extra, children }: { title: ReactNode; extra?: ReactNode; children: ReactNode }) {
  const id = useId();
  return (
    <section role="group" aria-labelledby={id} className={s.group}>
      <Flex align="center" justify="space-between" gap={8} className={s.groupHead}>
        <Typography.Text strong id={id}>{title}</Typography.Text>
        {extra}
      </Flex>
      {children}
    </section>
  );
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
  /** 页脚里取消前面的次要操作（如“测试连接”） */
  extraFooter?: ReactNode;
}

/** 抽屉表单：6–15 个字段的新建和编辑。宽 720；选择器和简单详情 480；带编辑器或表格的 960。 */
export function FormDrawer({ open, title, onClose, onSubmit, submitting, submitText, cancelText, error, dirty, danger, children, readOnly, extraFooter, size = 720 }: OverlayFormProps & { size?: 480 | 720 | 960 }) {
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
      footer={
        <Flex align="center" justify="flex-end" gap={8} wrap>
          {error && (
            <div className={s.footError}>
              <Notice type="error">{error}</Notice>
            </div>
          )}
          {extraFooter}
          <Button onClick={() => void guardedClose()} disabled={submitting}>{cancelText ?? (readOnly ? msg.common.close : msg.common.cancel)}</Button>
          {!readOnly && (
            <Button type="primary" danger={danger} loading={submitting} onClick={onSubmit}>
              {submitText ?? msg.common.save}
            </Button>
          )}
        </Flex>
      }
    >
      <FormLock locked={!!submitting}>{children}</FormLock>
    </Drawer>
  );
}

/** 能填的字段：输入框、多行文本、下拉的搜索框、单选和复选；按钮、开关不算。禁用和只读的跳过。 */
const FIELD = 'input:not([type="hidden"]):not(:disabled):not([readonly]), textarea:not(:disabled):not([readonly]), [contenteditable="true"]';

/**
 * 对话框打开后，焦点落在体里第一个能填的字段上（DESIGN.md 5.14）。组件库在打开时把焦点给对话框自己或右上角的关闭按钮，
 * 字段上写的 autoFocus 在挂载时对话框还没进文档，常常不生效。入场动画结束得比快速操作晚：
 * 焦点已经被页面放到体里（出错的字段、只读的编号、复制请求编号的按钮）的不再移动；在头、脚或对话框外面的算还没落下。
 */
function focusFirstField(root: HTMLElement | null) {
  const body = root?.getElementsByClassName(s.modalBody)[0];
  if (!body) return;
  if (body.contains(document.activeElement)) return;
  body.querySelector<HTMLElement>(FIELD)?.focus();
}

/**
 * 受控字段（Field）的表单：提交没通过时滚到第一个出错的字段并聚焦（DESIGN.md 5.4“提交失败”）。
 * root 是包住这些字段的元素；error 是服务端返回的错误，变成有值时定位一次；返回的函数在每次点提交时调用，
 * 错误显示出来以后再定位，连点两次也会重新定位。经 Form 实例收集的字段用 Form 的 scrollToFirstError。
 */
export function useErrorFocus(root: RefObject<HTMLElement | null>, error?: unknown) {
  const [round, setRound] = useState(0);
  useEffect(() => {
    if (round && !focusErrorField(root.current)) root.current?.querySelector('[role="alert"]')?.scrollIntoView?.({ block: "center" });
  }, [round, root]);
  useEffect(() => {
    if (error) focusErrorField(root.current);
  }, [error, root]);
  return useCallback(() => setRound(n => n + 1), []);
}

/** 错误文字由组件库晚一次渲染才放进页面，所以认 Field 同步写上的 data-invalid；控件自己显示的错误（值不是“是”或“否”）认 role="alert"。 */
function focusErrorField(root: HTMLElement | null) {
  const field = Array.from(root?.getElementsByClassName(s.field) ?? [])
    .find(item => item.querySelector('[data-invalid], [role="alert"]'));
  if (!field) return false;
  field.scrollIntoView?.({ block: "center" });
  // 有的字段没有输入框，只有按钮（选择主机、是和否），焦点落在按钮上
  field.querySelector<HTMLElement>(FIELD + ", button:not(:disabled)")?.focus({ preventScroll: true });
  return true;
}

/** 对话框表单：不超过 5 个字段的简单输入。宽 520；导入、对比 800。打开后焦点在第一个能填的字段上。 */
export function FormModal({ open, title, onClose, onSubmit, submitting, submitText, cancelText, error, dirty, danger, children, readOnly, extraFooter, width = 520 }: OverlayFormProps & { width?: 520 | 800 }) {
  const guardedClose = useCloseGuard(!!dirty && !submitting, onClose);
  const panel = useRef<HTMLDivElement>(null);
  const focusTimer = useRef<number | undefined>(undefined);

  const scheduleFocus = () => {
    if (focusTimer.current !== undefined) window.cancelAnimationFrame(focusTimer.current);
    // 等两帧让门户节点和早期错误聚焦（如 setTimeout(0)）先完成，再补落第一个可填字段（兼容 Chrome 92 动画时序）
    focusTimer.current = window.requestAnimationFrame(() => {
      focusTimer.current = window.requestAnimationFrame(() => {
        focusTimer.current = undefined;
        focusFirstField(panel.current);
      });
    });
  };

  useEffect(() => {
    if (!open) return;
    scheduleFocus();
    return () => {
      if (focusTimer.current !== undefined) {
        window.cancelAnimationFrame(focusTimer.current);
        focusTimer.current = undefined;
      }
    };
  }, [open]);

  return (
    <Modal
      open={open}
      title={title}
      width={width}
      panelRef={panel}
      classNames={{ body: s.modalBody }}
      afterOpenChange={(visible) => {
        if (!visible) return;
        focusFirstField(panel.current);
        scheduleFocus();
      }}
      onCancel={() => void guardedClose()}
      mask={{ closable: !dirty }}
      keyboard={!submitting}
      destroyOnHidden
      footer={
        <Flex align="center" justify="flex-end" gap={8} wrap>
          {extraFooter}
          <Button onClick={() => void guardedClose()} disabled={submitting}>{cancelText ?? (readOnly ? msg.common.close : msg.common.cancel)}</Button>
          {!readOnly && (
            <Button type="primary" danger={danger} loading={submitting} onClick={onSubmit}>
              {submitText ?? msg.common.save}
            </Button>
          )}
        </Flex>
      }
    >
      <FormLock locked={!!submitting}>{children}</FormLock>
      {error && (
        <div className={s.modalError}>
          <Notice type="error">{error}</Notice>
        </div>
      )}
    </Modal>
  );
}

/**
 * 填写理由的对话框（终止、跳过、豁免、立即执行、回放……）：默认理由必填，至少 min 个字；
 * optional 时理由选填，填多少都行。没填够时在输入框下面直接说明。成功后由调用方的动作关掉对话框（onSuccess 里把打开状态清掉）。
 */
export function ReasonModal({
  open, title, label, placeholder, submitText, danger, min = 2, optional, submitting, onClose, onSubmit, children,
}: {
  open: boolean;
  title: ReactNode;
  label?: string;
  placeholder?: string;
  submitText?: ReactNode;
  danger?: boolean;
  min?: number;
  /** 理由可以不填（服务端会记默认理由），空着也能提交 */
  optional?: boolean;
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
      .then((v) => onSubmit((v.reason ?? "").trim()))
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
                if (n === 0) return optional ? Promise.resolve() : Promise.reject(new Error(msg.common.reasonRequired));
                if (!optional && n < min) return Promise.reject(new Error(msg.common.reasonMin(min)));
                return Promise.resolve();
              },
            },
          ]}
          required={!optional}
        >
          <Input.TextArea rows={3} placeholder={placeholder ?? (optional ? msg.common.reasonOptionalPlaceholder : msg.common.reasonPlaceholder)} showCount maxLength={500} autoFocus />
        </Form.Item>
      </Form>
    </FormModal>
  );
}
