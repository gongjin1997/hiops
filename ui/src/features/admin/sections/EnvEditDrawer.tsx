// 新建与编辑环境抽屉（DESIGN.md 7.7）：不包含已取消的受保护/审批开关（D24）。
import { useEffect } from "react";
import { Form, Input, Select, Switch } from "antd";
import { msg } from "@/i18n";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Notice } from "@/components/Notice/Notice";
import { envKeys } from "@/lib/env";
import { errorText, useAction } from "@/lib/query/action";
import { adminApi, adminKeys, type SystemEnvironment, type SystemEnvironmentInput } from "../api";

const E = msg.admin.env;
const C = msg.admin.common;

interface EnvFormValues {
  name: string;
  class: string;
  description: string;
  localDeploymentParameters: boolean;
}

export function EnvEditDrawer({
  open,
  editing,
  onClose,
}: {
  open: boolean;
  editing: SystemEnvironment | null;
  onClose: () => void;
}) {
  const [form] = Form.useForm<EnvFormValues>();

  useEffect(() => {
    if (!open) return;
    if (editing) {
      form.setFieldsValue({
        name: editing.name,
        class: editing.class || "custom",
        description: editing.description || "",
        localDeploymentParameters: editing.localDeploymentParameters,
      });
    } else {
      form.setFieldsValue({
        name: "",
        class: "custom",
        description: "",
        localDeploymentParameters: false,
      });
    }
  }, [open, editing, form]);

  const save = useAction(
    async (vals: EnvFormValues) => {
      const payload: SystemEnvironmentInput = {
        name: vals.name.trim(),
        class: vals.class,
        description: vals.description.trim(),
        localDeploymentParameters: vals.localDeploymentParameters,
      };
      if (editing) {
        return adminApi.updateEnvironment(editing.id, { ...payload, revision: editing.revision });
      }
      return adminApi.createEnvironment(payload);
    },
    {
      invalidate: editing ? [adminKeys.envs, adminKeys.env(editing.id), envKeys.list] : [adminKeys.envs, envKeys.list],
      success: editing ? E.updated : E.created,
      errorToast: false,
      onSuccess: onClose,
    },
  );

  const onSubmit = async () => {
    const vals = await form.validateFields();
    save.mutate(vals);
  };

  return (
    <FormDrawer
      open={open}
      size={480}
      title={editing ? E.editTitle(editing.name) : E.create}
      submitText={editing ? C.save : C.create}
      submitting={save.isPending}
      onClose={onClose}
      onSubmit={() => void onSubmit()}
    >
      <Form form={form} layout="vertical" requiredMark="optional">
        {!!save.error && <Notice type="error">{errorText(save.error)}</Notice>}
        <Form.Item name="name" label={E.form.name} rules={[{ required: true, message: E.form.nameRequired }]}>
          <Input placeholder={E.form.namePlaceholder} maxLength={64} />
        </Form.Item>
        <Form.Item name="class" label={E.form.class} extra={E.form.classHelp}>
          <Select
            options={Object.entries(E.classes).map(([value, label]) => ({ value, label }))}
          />
        </Form.Item>
        <Form.Item name="description" label={E.form.description}>
          <Input.TextArea rows={3} placeholder={E.form.descriptionPlaceholder} maxLength={500} />
        </Form.Item>
        <Form.Item name="localDeploymentParameters" label={E.form.localParams} valuePropName="checked" extra={E.form.localParamsHelp}>
          <Switch />
        </Form.Item>
      </Form>
    </FormDrawer>
  );
}
