import { useEffect, useLayoutEffect, useRef, useState, type KeyboardEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { App, Button, Drawer, Form, Input, InputNumber, Select, Switch, Flex, Row, Col } from "antd";
import { msg } from "@/i18n";
import { authKeys, type Navigation } from "@/lib/auth";
import { assetKeys, saveRegionRule, type RegionRule } from "../api";
import { feedback, fieldPaths, type Issue } from "./feedback";
import { canManage, draft, labelError, ruleDefaults, submission, validRule, type RuleForm } from "./rules";
import L from "./messages.json";
import { FormDrawer, FormSection, Notice, useCloseGuard } from "@/foundation";

const R = msg.assets.topology.rules;
const focusOptions = { block: "center", scrollMode: "always", focus: true } as const;
type Options = { label: string; value: string }[];
interface Props {
  env: string;
  editing: RegionRule | null;
  regions: Options;
  zones: Options;
  nodes: Options;
  onClose: () => void;
}

function check(message?: string) {
  return message ? Promise.reject(new Error(message)) : Promise.resolve();
}

export function RuleDrawer({ env, editing, regions, zones, nodes, onClose }: Props) {
  const client = useQueryClient();
  const { message } = App.useApp();
  const [form] = Form.useForm<RuleForm>();
  const [dirty, setDirty] = useState(false);
  const [pending, setPending] = useState(false);
  const [issue, setIssue] = useState<Issue>();
  const active = useRef(false);
  const locked = useRef(false);
  const notice = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, []);
  useEffect(() => {
    if (pending || !issue) return;
    const first = issue.fields[0]?.name;
    if (first) form.scrollToField(first, focusOptions);
    else notice.current?.focus();
  }, [form, issue, pending]);

  function current() {
    const nav = client.getQueryState<Navigation>(authKeys.navigation(env));
    return active.current && !nav?.error && canManage(env, nav?.data);
  }

  function clearErrors(changed?: Partial<RuleForm>) {
    const paths = fieldPaths(form.getFieldsValue().labels.length);
    const cleared = paths.filter(name => {
      const errors = form.getFieldError(name);
      if (!errors.length) return false;
      if (!changed) return true;
      if (Array.isArray(name)) return changed.labels?.[name[1]]?.[name[2]] !== undefined;
      if (errors.includes(L.needCondition) && (changed.patternsText?.trim() || changed.labels?.length)) return true;
      if (errors.includes(R.needTarget) && (changed.targetSecurityZone || changed.targetTopologyNode)) return true;
      return Object.hasOwn(changed, name);
    });
    if (cleared.length) form.setFields(cleared.map(name => ({ name, errors: [] })));
  }

  async function save(values: RuleForm) {
    if (locked.current || !current() || (editing && !validRule(editing, env))) return;
    const sent = submission(values);
    // Ant Design leaves manual errors on controls without local validators.
    clearErrors();
    locked.current = true;
    setPending(true);
    setIssue(undefined);
    try {
      const saved = await saveRegionRule(env, editing?.id, sent.body);
      if (!current()) return;
      if (!validRule(saved, env) || (editing && saved.id !== editing.id)) {
        setIssue({ fields: [], failure: L.failed });
        return;
      }
      void client.invalidateQueries({ queryKey: assetKeys.regionRules(env) });
      void message.success(R.saved);
      onClose();
    } catch (error) {
      if (!current()) return;
      const next = feedback(error, sent);
      form.setFields(next.fields);
      setIssue(next);
    } finally {
      locked.current = false;
      if (active.current) setPending(false);
    }
  }

  const submit = () => { if (!locked.current) form.submit(); };
  const close = () => { if (!locked.current) onClose(); };
  const guardedClose = useCloseGuard(dirty && !pending, close);
  const title = editing ? R.editTitle : R.addTitle;
  // Pick the container once per opening so resizing cannot remount a dirty form.
  const [compact] = useState(() => window.innerWidth < 768);
  function keyDown(e: KeyboardEvent<HTMLFormElement>) {
    if (e.key !== "Enter" || e.nativeEvent.isComposing || !(e.target instanceof HTMLInputElement) ||
      !e.currentTarget.contains(e.target) || e.target.getAttribute("role") === "combobox") return;
    e.preventDefault();
    submit();
  }
  function change(changed: Partial<RuleForm>) {
    setDirty(true);
    setIssue(undefined);
    clearErrors(changed);
  }
  const alert = (text: string) => <div tabIndex={-1} ref={notice}><Notice type="error">{text}</Notice></div>;
  const hint = (field: "priority" | "cidrsText" | "patternsText", text: string) =>
    <Form.Item noStyle shouldUpdate>{() => form.getFieldError(field).length ? null : text}</Form.Item>;
  const content = <Flex vertical gap={16}>
    {issue?.top && alert(issue.top)}
    <Form form={form} layout="vertical" initialValues={draft(editing)} disabled={pending} validateTrigger="onBlur"
      scrollToFirstError={focusOptions} onValuesChange={change} onKeyDown={keyDown} onFinish={save}>
      <Form.Item name="name" label={R.name} required rules={[{ validator: (_, value: string) =>
        check(!value.trim() ? L.required : [...value.trim()].length > 128 || value.includes("\0") ? L.name : undefined) }]}>
        <Input />
      </Form.Item>
      <Form.Item name="priority" label={R.priority} extra={hint("priority", R.priorityHelp)}
        rules={[{ validator: (_, priority) => check(ruleDefaults({ priority }) ? undefined : L.priority) }]}>
        <InputNumber controls={false} />
      </Form.Item>
      <Form.Item name="enabled" label={R.enabled} valuePropName="checked"
        rules={[{ validator: (_, enabled) => check(typeof enabled === "boolean" ? undefined : L.enabled) }]}>
        <Switch />
      </Form.Item>
      <FormSection>{L.condition}</FormSection>
      <Form.Item name="cidrsText" label={R.cidrs} extra={hint("cidrsText", R.cidrsHelp)} validateTrigger={[]}
        rules={[{ validator: (_, raw: string) => check(raw.trim() || form.getFieldValue("patternsText")?.trim() ||
          form.getFieldValue("labels")?.length ? undefined : L.needCondition) }]}>
        <Input.TextArea rows={3} />
      </Form.Item>
      <Form.Item name="patternsText" label={R.patterns} extra={hint("patternsText", R.patternsHelp)}>
        <Input.TextArea rows={3} />
      </Form.Item>
      <Form.List name="labels" rules={[{ validator: (_, rows) => check(rows.length > 32 ? L.labelError : undefined) }]}>
        {(fields, { add, remove }, { errors }) => <>
          {fields.map(({ key, name }) => <div key={key}>
            <Row gutter={[24, 16]}>
              <Col xs={24} lg={12}><Form.Item name={[name, "key"]} label={L.labelKey} required rules={[{ validator: (_, value: string) =>
                check(labelError(value, true, form.getFieldsValue().labels.map(pair => pair.key))) }]}>
                <Input />
              </Form.Item></Col>
              <Col xs={24} lg={12}><Form.Item name={[name, "value"]} label={L.labelValue} required
                rules={[{ validator: (_, value: string) => check(labelError(value, false)) }]}>
                <Input />
              </Form.Item></Col>
            </Row>
            <Button type="link" onClick={() => remove(name)}>{L.removeLabel.replace("{n}", String(name + 1))}</Button>
          </div>)}
          <Form.ErrorList errors={errors} />
          <Button onClick={() => add({ key: "", value: "" })} disabled={pending || fields.length >= 32}>{L.addLabel}</Button>
        </>}
      </Form.List>
      <FormSection>{L.target}</FormSection>
      <Form.Item name="targetRegion" label={R.region} validateTrigger={[]} rules={[{ validator: (_, region) =>
        check(region || form.getFieldValue("targetSecurityZone") || form.getFieldValue("targetTopologyNode") ? undefined : R.needTarget) }]}>
        <Select allowClear options={regions} />
      </Form.Item>
      <Form.Item name="targetSecurityZone" label={R.zone}><Select allowClear options={zones} /></Form.Item>
      <Form.Item name="targetTopologyNode" label={R.node}><Select allowClear showSearch options={nodes} /></Form.Item>
      <Form.Item name="description" label={R.description} rules={[{ validator: (_, value: string) =>
        check([...value].length > 500 || value.includes("\0") ? L.description : undefined) }]}>
        <Input.TextArea rows={2} />
      </Form.Item>
    </Form>
    {issue?.failure && alert(issue.failure)}
  </Flex>;

  if (!compact) return <FormDrawer open title={title} submitting={pending} dirty={dirty}
    onClose={close} onSubmit={submit}>{content}</FormDrawer>;
  return <Drawer open size="100%" title={title} keyboard={!pending} closable={!pending}
    onClose={() => void guardedClose()} footer={<Flex gap={8} wrap align="center" justify="flex-end">
      <Button onClick={() => void guardedClose()} disabled={pending}>{msg.common.cancel}</Button>
      <Button type="primary" onClick={submit} loading={pending}>{msg.common.save}</Button>
    </Flex>}>{content}</Drawer>;
}
