// 表单共用的两件事：把平台说的错误标到对应的那一项上，和“弹出来填几项”的小表单。
import { useState, type ReactNode } from "react";
import { Alert, Form, Modal, type FormInstance } from "antd";
import { ApiError, errorText } from "@/lib/api";

/** 平台说得出是哪一项不对，而且表单里有这一项，就标在它上面并滚过去。返回标上了没有。 */
export function markField(form: FormInstance, e: unknown): boolean {
  if (!(e instanceof ApiError) || !e.field) return false;
  const name = e.field.split(".");
  if (!form.getFieldsError().some((f) => f.name.join(".") === e.field)) return false;
  form.setFields([{ name, errors: [e.message] }]);
  form.scrollToField(name, { block: "center", focus: true });
  return true;
}

export function FormDialog<T extends object>({ title, initial, okText = "保存", danger, onSubmit, onClose, children }: {
  title: string; initial?: Partial<T>; okText?: string; danger?: boolean; onSubmit: (v: T) => Promise<unknown>; onClose: () => void; children: ReactNode;
}) {
  const [form] = Form.useForm<T>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const submit = async (v: T) => {
    setBusy(true);
    setError("");
    try {
      await onSubmit(v);
      onClose();
    } catch (e) {
      if (!markField(form, e)) setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal open title={title} okText={okText} okButtonProps={{ danger }} confirmLoading={busy} onOk={form.submit} onCancel={onClose}>
      <Form<T> form={form} layout="vertical" requiredMark={false} initialValues={initial} onFinish={(v) => void submit(v)}>
        {children}
        {error && <Alert type="error" showIcon title={error} />}
      </Form>
    </Modal>
  );
}
