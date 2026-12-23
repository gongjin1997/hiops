// 主机资产：这个环境里有哪些机器、在不在线、上面装了什么。
import { useState } from "react";
import { Link, useNavigate, useSearchParams } from "react-router";
import { App, Badge, Button, Form, Input, Select, Table } from "antd";
import { Plus } from "lucide-react";
import { api } from "@/lib/api";
import { useCan, useHosts, useMe, useRefresh } from "@/lib/data";
import { ago, freeDisk, size } from "@/lib/format";
import type { Facts, Host } from "@/lib/types";
import { Loaded, Panel, RowActions, SearchBox, State, useAct } from "@/app/ui";
import { FormDialog } from "@/app/form";
import { JoinDialog } from "./JoinDialog";

const disks = (f: Facts) => (f.disks ?? []).map((d) => `${d.path} 剩 ${size(d.free)}，共 ${size(d.total)}`).join("\n");
const names = (h: Host) => h.installs.map((i) => i.name).join("、");
const config = (f: Facts) => [`${f.cpu} 核`, size(f.memory), ...(f.disks?.length ? [`磁盘剩 ${size(freeDisk(f)!)}`] : [])].join(" · ");

export function HostsPage() {
  const query = useHosts();
  const envs = useMe().data?.envs ?? [];
  const [params, setParams] = useSearchParams();
  const [search, setSearch] = useState("");
  const [editing, setEditing] = useState<Host | null>(null);
  const operator = useCan("operator");
  const navigate = useNavigate();
  const act = useAct();
  const refresh = useRefresh();
  const { modal } = App.useApp();
  const joining = params.has("join") && operator;
  const join = (open: boolean) => setParams(open ? { join: "1" } : {}, { replace: true });
  const button = operator && <Button type="primary" icon={<Plus size={14} aria-hidden />} onClick={() => join(true)}>接入机器</Button>;

  const remove = (h: Host) => {
    if (h.installs.length) {
      modal.warning({
        title: `${h.name} 还不能删`, okText: "知道了",
        content: `上面还装着 ${names(h)}。先把它们卸载，或者在“改设置”里去掉、换掉这台机器。机器已经没了也一样，卸载时可以选“只删记录”。`,
      });
      return;
    }
    modal.confirm({
      title: `从平台上删除 ${h.name}？`, okText: "删除", okButtonProps: { danger: true },
      content: `平台不再管这台机器，操作记录会留着。机器上的节点程序会自己卸掉${h.online ? "" : "；它现在离线，等连得上平台时再卸"}。`,
      onOk: async () => { if (await act(() => api.delete(`/hosts/${h.id}`), `已删除 ${h.name}`)) await refresh("hosts"); },
    });
  };
  return (
    <>
      <Loaded query={query}>
        {(hosts) => {
          if (!hosts.length) return <Panel fill><State title="还没有接入机器" action={button}>机器接进来以后，平台就能在上面装软件。机器只要能访问平台，不用开放端口。</State></Panel>;
          const word = search.trim().toLowerCase();
          const shown = hosts.filter((h) => [h.name, h.ip, ...(h.facts.ips ?? []), ...h.installs.map((i) => i.name)].some((v) => v.toLowerCase().includes(word)));
          return (
            <Panel fill flush className="hi-table-card" extra={
              <>
                <SearchBox hint="搜主机名、IP、装的软件" onChange={setSearch} />
                <span className="hi-muted">{hosts.filter((h) => h.online).length} 台在线，共 {hosts.length} 台</span>
                {button}
              </>
            }>
              <Table<Host> rowKey="id" dataSource={shown} sticky size="middle" pagination={shown.length > 100 ? { pageSize: 100 } : false} locale={{ emptyText: "没有找到" }}
                columns={[
                  { title: "主机名", dataIndex: "name", ellipsis: true },
                  { title: "IP", dataIndex: "ip", width: 130 },
                  { title: "状态", key: "online", width: 140, render: (_, h) => (h.online ? <Badge status="success" text="在线" />
                    : <Badge status="error" text={h.lastSeen ? `离线，${ago(h.lastSeen)}` : "没连上过"} />) },
                  { title: "系统", key: "os", width: "17%", ellipsis: true, render: (_, h) => `${h.facts.os} · ${h.facts.arch}` },
                  { title: "配置", key: "size", width: "21%", ellipsis: true, render: (_, h) => <span title={disks(h.facts)}>{config(h.facts)}</span> },
                  { title: "装了什么", key: "installs", ellipsis: true, render: (_, h) => (h.installs.length ? <Installs of={h} /> : "—") },
                  ...(operator ? [{ title: "操作", key: "do", width: 120, render: (_: unknown, h: Host) => (
                    <RowActions><Button type="link" size="small" onClick={() => setEditing(h)}>修改</Button><Button type="link" size="small" onClick={() => remove(h)}>删除</Button></RowActions>
                  ) }] : []),
                ]} />
            </Panel>
          );
        }}
      </Loaded>
      {editing && (
        <FormDialog<{ name: string; ip: string; env?: string }> title={`修改 ${editing.name}`} initial={{ name: editing.name, ip: editing.ip, env: editing.env }} onClose={() => setEditing(null)}
          onSubmit={async (v) => { await api.put(`/hosts/${editing.id}`, { env: editing.env, ...v }); await refresh("hosts"); }}>
          <Form.Item name="name" label="主机名" rules={[{ required: true, whitespace: true, message: "请填主机名" }]}><Input autoFocus /></Form.Item>
          <Form.Item name="ip" label="IP" extra={`装软件时用这个地址。这台机器有：${(editing.facts.ips ?? []).join("、")}${editing.installs.length ? "。改了以后，要到装在上面的软件里点“改设置 → 保存并执行”才用上" : ""}`}
            rules={[{ required: true, message: "请填 IP" }]}><Input /></Form.Item>
          {envs.length > 1 && (
            <Form.Item name="env" label="环境" extra={editing.installs.length ? `装着 ${names(editing)}，卸载以后才能换` : undefined}>
              <Select disabled={editing.installs.length > 0} options={envs.map((e) => ({ value: e.id, label: e.name }))} />
            </Form.Item>
          )}
        </FormDialog>
      )}
      {joining && query.data && <JoinDialog onClose={() => join(false)} onInstall={() => navigate("/installs")} />}
    </>
  );
}

/** 装在一台机器上的东西，点开看详情。 */
function Installs({ of }: { of: Host }) {
  return <span title={names(of)}>{of.installs.map((i, n) => <span key={i.id}>{n > 0 && "、"}<Link className="hi-link" to={`/installs/${i.id}`}>{i.name}</Link></span>)}</span>;
}
