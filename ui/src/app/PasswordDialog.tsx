// 修改自己的密码。保存后别处的登录全部退出，这里不用重新登录。
import { useState } from "react";
import { App, Button, Form, Input, Modal } from "antd";
import { api, ApiError, errorText } from "@/lib/api";
import { PasswordRules, passwordValid } from "@/login/PasswordRules";

export function PasswordDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const { message } = App.useApp();
  const done = () => { message.success("密码已修改，别处的登录已退出"); onClose(); };
  return <Modal title="修改密码" open={open} onCancel={onClose} footer={null} destroyOnHidden>{open && <PasswordForm onDone={done} />}</Modal>;
}

export function PasswordForm({ old = "", oldLabel = "原密码", onDone, submitText = "保存" }: { old?: string; oldLabel?: string; onDone: () => void; submitText?: string }) {
  const [form] = Form.useForm<{ old: string; password: string; again: string }>();
  const typed = Form.useWatch("password", form) ?? "";
  const [busy, setBusy] = useState(false);
  const save = async (v: { old: string; password: string }) => {
    setBusy(true);
    try {
      await api.post("/me/password", { old: v.old, password: v.password });
      onDone();
    } catch (e) {
      const field = e instanceof ApiError && (e.field === "old" || e.field === "password") ? e.field : "password";
      form.setFields([{ name: field, errors: [errorText(e)] }]);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Form form={form} layout="vertical" requiredMark={false} initialValues={{ old }} onFinish={(v) => void save(v)}>
      <Form.Item name="old" label={oldLabel} rules={[{ required: true, message: `请输入${oldLabel}` }]}>
        <Input.Password autoComplete="current-password" autoFocus={!old} />
      </Form.Item>
      <Form.Item name="password" label="新密码" extra={<PasswordRules value={typed} />}
        rules={[{ validator: (_, v?: string) => (passwordValid(v ?? "") ? Promise.resolve() : Promise.reject(new Error("新密码不满足下面的规则"))) }]}>
        <Input.Password autoComplete="new-password" autoFocus={!!old} />
      </Form.Item>
      <Form.Item name="again" label="再输一遍" dependencies={["password"]}
        rules={[({ getFieldValue }) => ({ validator: (_, v) => (v && v === getFieldValue("password") ? Promise.resolve() : Promise.reject(new Error("两次输入的不一样"))) })]}>
        <Input.Password autoComplete="new-password" />
      </Form.Item>
      <Button type="primary" htmlType="submit" block loading={busy}>{submitText}</Button>
    </Form>
  );
}
