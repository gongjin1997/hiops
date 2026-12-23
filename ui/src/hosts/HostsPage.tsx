// 主机资产：这个环境里有哪些机器、在不在线、上面装了什么。
import { useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { App, Badge, Button, Form, Input, Table } from "antd";
import { Plus } from "lucide-react";
import { api } from "@/lib/api";
import { useCan, useHosts, useRefresh } from "@/lib/data";
import { ago, size } from "@/lib/format";
import type { Host } from "@/lib/types";
import { Command, Loaded, Panel, RowActions, SearchBox, State, useAct } from "@/app/ui";
import { FormDialog } from "@/app/form";
import { JoinDialog } from "./JoinDialog";

export function HostsPage() {
  const query = useHosts();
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
        content: `上面还装着 ${h.installs.join("、")}。先到“安装部署”里卸载；机器已经没了的话，卸载时可以选“只删记录”。`,
      });
      return;
    }
    modal.confirm({
      title: `从平台上删除 ${h.name}？`, width: 520, okText: "删除", okButtonProps: { danger: true },
      content: <><p style={{ marginBottom: 12 }}>平台不再管这台机器，操作记录会留着。机器上的节点程序要自己卸，登录那台机器执行：</p><Command>sudo /opt/hiops-agent/hiops agent remove</Command></>,
      onOk: async () => { if (await act(() => api.delete(`/hosts/${h.id}`), `已删除 ${h.name}`)) await refresh("hosts"); },
    });
  };
  return (
    <>
      <Loaded query={query}>
        {(hosts) => {
          if (!hosts.length) return <Panel fill><State title="还没有接入机器" action={button}>机器接进来以后，平台就能在上面装软件。机器只要能访问平台，不用开放端口。</State></Panel>;
          const word = search.trim().toLowerCase();
          const shown = hosts.filter((h) => [h.name, h.ip, ...(h.facts.ips ?? []), ...h.installs].some((v) => v.toLowerCase().includes(word)));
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
                  { title: "配置", key: "size", width: "21%", ellipsis: true, render: (_, h) => `${h.facts.cpu} 核 · ${size(h.facts.memory)} · 磁盘剩 ${size(h.facts.diskFree)}` },
                  { title: "装了什么", key: "installs", ellipsis: true, render: (_, h) => h.installs.join("、") || "—" },
                  ...(operator ? [{ title: "操作", key: "do", width: 120, render: (_: unknown, h: Host) => (
                    <RowActions><Button type="link" size="small" onClick={() => setEditing(h)}>修改</Button><Button type="link" size="small" onClick={() => remove(h)}>删除</Button></RowActions>
                  ) }] : []),
                ]} />
            </Panel>
          );
        }}
      </Loaded>
      {editing && (
        <FormDialog<{ name: string; ip: string }> title={`修改 ${editing.name}`} initial={{ name: editing.name, ip: editing.ip }} onClose={() => setEditing(null)}
          onSubmit={async (v) => { await api.put(`/hosts/${editing.id}`, v); await refresh("hosts"); }}>
          <Form.Item name="name" label="主机名" rules={[{ required: true, whitespace: true, message: "请填主机名" }]}><Input autoFocus /></Form.Item>
          <Form.Item name="ip" label="IP" extra={`装软件时用这个地址。这台机器有：${(editing.facts.ips ?? []).join("、")}`} rules={[{ required: true, message: "请填 IP" }]}><Input /></Form.Item>
        </FormDialog>
      )}
      {joining && <JoinDialog onClose={() => join(false)} onInstall={() => navigate("/installs")} />}
    </>
  );
}
