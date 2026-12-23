// 系统设置：现场名称和时区、环境、用户。只有管理员能进。
import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { App, Badge, Button, Form, Input, Modal, Select, Switch, Table } from "antd";
import { Plus } from "lucide-react";
import { api, errorText } from "@/lib/api";
import { chooseEnv, useCan, useMe, useRefresh } from "@/lib/data";
import type { Env, Role, Settings, User } from "@/lib/types";
import { CopyButton, Loaded, Panel, RowActions, State, useAct } from "@/app/ui";
import { FormDialog, markField } from "@/app/form";
import s from "./settings.module.css";

export function SettingsPage() {
  if (!useCan("admin")) return <Panel fill><State title="只有管理员能看">要改设置，请找管理员。</State></Panel>;
  return (
    <div className={s.page}>
      <div className={s.left}><Site /><Envs /></div>
      <Users />
    </div>
  );
}

function zones(): string[] {
  const all = (Intl as unknown as { supportedValuesOf?: (k: string) => string[] }).supportedValuesOf?.("timeZone") ?? []; // Chrome 99 才有
  return [...new Set(["Asia/Shanghai", "Asia/Hong_Kong", "Asia/Singapore", "Asia/Tokyo", "Asia/Dubai", "Europe/London", "Europe/Berlin", "America/New_York", "America/Los_Angeles", "UTC", ...all])];
}

function Site() {
  const settings = useMe().data!.settings;
  const refresh = useRefresh();
  const { message } = App.useApp();
  const [form] = Form.useForm<Settings>();
  const [busy, setBusy] = useState(false);
  const save = async (v: Settings) => {
    setBusy(true);
    try {
      await api.put("/settings", v);
      await refresh("me", "meta");
      message.success("已保存");
    } catch (e) {
      if (!markField(form, e)) message.error(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Panel title="平台">
      <Form form={form} layout="vertical" requiredMark={false} initialValues={settings} onFinish={(v) => void save(v)}>
        <Form.Item name="site" label="现场名称" extra="显示在登录页和页面右上角，例如客户名" rules={[{ max: 50, message: "最多 50 个字" }]}><Input /></Form.Item>
        <Form.Item name="timezone" label="时区" extra="页面上的时间都按它显示"><Select showSearch options={zones().map((v) => ({ value: v, label: v }))} /></Form.Item>
        <Button type="primary" htmlType="submit" loading={busy}>保存</Button>
      </Form>
    </Panel>
  );
}

function Envs() {
  const envs = useMe().data!.envs;
  const refresh = useRefresh();
  const act = useAct();
  const { modal } = App.useApp();
  const [editing, setEditing] = useState<Env | null>(null);
  const remove = (e: Env) => modal.confirm({
    title: `删除环境“${e.name}”？`, okText: "删除", okButtonProps: { danger: true }, content: "里面的软件都卸载了、机器都删了才能删。以前的操作记录会留着。",
    onOk: async () => { if (await act(() => api.delete(`/envs/${e.id}`), "已删除")) await refresh("me"); },
  });
  return (
    <Panel flush title="环境" extra={<Button icon={<Plus size={14} aria-hidden />} onClick={() => setEditing({ id: "", name: "" })}>新建环境</Button>}>
      <div className="hi-table-card">
        <Table<Env> rowKey="id" size="middle" showHeader={false} pagination={false} dataSource={envs} columns={[
          { key: "name", dataIndex: "name" },
          { key: "do", width: 150, align: "right", render: (_, e) => <RowActions><Button type="link" size="small" onClick={() => setEditing(e)}>改名</Button>{envs.length > 1 && <Button type="link" size="small" onClick={() => remove(e)}>删除</Button>}</RowActions> },
        ]} />
      </div>
      {editing && (
        <FormDialog<{ name: string }> title={editing.id ? "环境改名" : "新建环境"} initial={{ name: editing.name }} onClose={() => setEditing(null)}
          onSubmit={async (v) => {
            const e = editing.id ? await api.put<Env>(`/envs/${editing.id}`, v) : await api.post<Env>("/envs", v);
            await refresh("me");
            if (!editing.id) chooseEnv(e.id);
          }}>
          <Form.Item name="name" label="名称" extra="例如 测试环境、生产环境。机器和安装按环境分开，右上角切换。" rules={[{ required: true, whitespace: true, message: "请填名称" }]}><Input autoFocus /></Form.Item>
        </FormDialog>
      )}
    </Panel>
  );
}

const roles: Record<Role, { name: string; text: string }> = {
  admin: { name: "管理员", text: "什么都能做" }, operator: { name: "实施", text: "接机器、装软件、看密码，不能改系统设置" }, viewer: { name: "只读", text: "只能看，看不到密码" },
};

function Users() {
  const me = useMe().data!.user;
  const query = useQuery({ queryKey: ["users"], queryFn: ({ signal }) => api.get<User[]>("/users", signal) });
  const refresh = useRefresh();
  const act = useAct();
  const { modal } = App.useApp();
  const [editing, setEditing] = useState<Partial<User> | null>(null);
  const [password, setPassword] = useState<{ username: string; password: string } | null>(null);
  const reset = (u: User) => modal.confirm({
    title: `重设 ${u.username} 的密码？`, okText: "重设", content: "原来的密码马上失效，这个用户在别处的登录也会退出。",
    onOk: () => act(async () => { setPassword({ username: u.username, ...(await api.post<{ password: string }>(`/users/${u.id}/reset`)) }); }),
  });
  return (
    <Panel fill flush className="hi-table-card" title="用户" extra={<Button type="primary" icon={<Plus size={14} aria-hidden />} onClick={() => setEditing({ role: "operator" })}>新建用户</Button>}>
      <Loaded query={query}>
        {(users) => (
          <Table<User> rowKey="id" size="middle" sticky pagination={false} dataSource={users} columns={[
            { title: "用户名", dataIndex: "username" }, { title: "姓名", dataIndex: "name" },
            { title: "角色", key: "role", render: (_, u) => roles[u.role].name },
            { title: "状态", key: "state", render: (_, u) => (u.disabled ? <Badge status="default" text="已停用" /> : u.mustChange ? <Badge status="warning" text="还没改初始密码" /> : <Badge status="success" text="正常" />) },
            { title: "操作", key: "do", width: 180, render: (_, u) => <RowActions><Button type="link" size="small" onClick={() => setEditing(u)}>修改</Button>{u.id !== me.id && <Button type="link" size="small" onClick={() => reset(u)}>重设密码</Button>}</RowActions> },
          ]} />
        )}
      </Loaded>
      {editing && (
        <FormDialog<User> title={editing.id ? `修改 ${editing.username}` : "新建用户"} initial={editing} onClose={() => setEditing(null)}
          onSubmit={async (v) => {
            if (editing.id) await api.put(`/users/${editing.id}`, { name: v.name, role: v.role, disabled: !!v.disabled });
            else setPassword({ username: v.username, ...(await api.post<{ password: string }>("/users", { username: v.username, name: v.name ?? "", role: v.role })) });
            await refresh("users", "me");
          }}>
          {!editing.id && <Form.Item name="username" label="用户名" extra="登录用，小写字母开头，可以有数字和 . _ -" rules={[{ required: true, message: "请填用户名" }]}><Input autoFocus autoComplete="off" spellCheck={false} /></Form.Item>}
          <Form.Item name="name" label="姓名"><Input /></Form.Item>
          <Form.Item name="role" label="角色"><Select optionLabelProp="title" options={(Object.keys(roles) as Role[]).map((r) => ({ value: r, title: roles[r].name, label: <>{roles[r].name}　<span className="hi-hint">{roles[r].text}</span></> }))} /></Form.Item>
          {editing.id && editing.id !== me.id && <Form.Item name="disabled" label="停用" valuePropName="checked" extra="停用后不能登录，记录都留着"><Switch /></Form.Item>}
        </FormDialog>
      )}
      <Modal open={!!password} title="把初始密码交给本人" footer={<Button type="primary" onClick={() => setPassword(null)}>知道了</Button>} onCancel={() => setPassword(null)}>
        {password && <><p style={{ marginBottom: 16 }}>只显示这一次。第一次登录后，平台会要求改掉它。</p>
          <p>用户名：<b>{password.username}</b></p><p>初始密码：<b className="hi-mono">{password.password}</b> <CopyButton text={`用户名 ${password.username}，初始密码 ${password.password}`} label="复制用户名和密码" /></p></>}
      </Modal>
    </Panel>
  );
}
