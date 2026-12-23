// 安装部署：这个环境里装了什么、好不好、从哪里打开。还什么都没装时显示三步引导。
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { Button, Switch, Table, Tag } from "antd";
import { Check, Download, Plus } from "lucide-react";
import { api } from "@/lib/api";
import { useCan, useEnv, useHosts, useInstalls, usePackages, useRefresh } from "@/lib/data";
import { useTime } from "@/lib/format";
import type { InstallRow } from "@/lib/types";
import { InstallState, Loaded, Panel, SearchBox, settled, useAct } from "@/app/ui";
import s from "./installs.module.css";

export function InstallList() {
  const [removed, setRemoved] = useState(false);
  const [search, setSearch] = useState("");
  const query = useInstalls(removed);
  const env = useEnv();
  const time = useTime();
  const navigate = useNavigate();
  const operator = useCan("operator");
  return (
    <Loaded query={query}>
      {(rows) => {
        if (!rows.length && !removed) return <Guide />;
        const word = search.trim().toLowerCase();
        const shown = rows.filter((r) => [r.name, r.title, r.package, ...r.hosts].some((v) => v.toLowerCase().includes(word)));
        return (
          <Panel fill flush className="hi-table-card" extra={
            <>
              <SearchBox hint="搜名称、软件、机器" onChange={setSearch} />
              <label><Switch size="small" checked={removed} onChange={setRemoved} /> 看已卸载的</label>
              <Button icon={<Download size={14} aria-hidden />} href={`/api/export.csv?env=${env}`}>导出交付清单</Button>
              {operator && <Button type="primary" icon={<Plus size={14} aria-hidden />} onClick={() => navigate("/installs/new")}>安装软件</Button>}
            </>
          }>
            <Table<InstallRow> rowKey="id" dataSource={shown} sticky pagination={shown.length > 100 ? { pageSize: 100 } : false} size="middle"
              locale={{ emptyText: removed && !search ? "没有卸载过东西" : "没有找到" }}
              columns={[
                { title: "名称", key: "name", ellipsis: true, render: (_, r) => <Link className="hi-name" to={`/installs/${r.id}`}>{r.name}</Link> },
                { title: "软件", key: "software", width: "17%", ellipsis: true, render: (_, r) => `${r.title} ${r.version || r.target}` },
                { title: "类型", key: "kind", width: 100, render: (_, r) => (r.kind === "base" ? "基础环境" : "产品"),
                  filters: [{ text: "基础环境", value: "base" }, { text: "产品", value: "product" }], onFilter: (v, r) => r.kind === v },
                { title: "状态", key: "status", width: 170, render: (_, r) => (
                  <span className={s.status}><InstallState status={r.status} action={r.action} />{!settled(r.status) ? null : r.outdated ? <Tag color="gold" title="它用到的安装改过，点进去更新">设置旧了</Tag> : r.latest && <Tag color="gold" title={`可以升级到 ${r.latest}`}>有新版本</Tag>}</span>
                ) },
                { title: "机器", key: "hosts", ellipsis: true, render: (_, r) => <span title={r.hosts.join("、")}>{r.hosts.length > 1 ? `${r.hosts[0]} 等 ${r.hosts.length} 台` : r.hosts[0]}</span> },
                { title: "访问地址", key: "address", width: "18%", ellipsis: true, render: (_, r) => (r.address ? <a className="hi-link" href={r.address} target="_blank" rel="noreferrer">{r.address}</a> : "—") },
                { title: removed ? "删除时间" : "最近改动", key: "at", width: 160, render: (_, r) => <span className="hi-num">{time(r.removedAt ?? r.updatedAt)}</span> },
              ]} />
          </Panel>
        );
      }}
    </Loaded>
  );
}

function Guide() {
  const hosts = useHosts().data?.length ?? 0;
  const packages = usePackages().data?.length ?? 0;
  const operator = useCan("operator");
  const act = useAct();
  const refresh = useRefresh();
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  const sample = async () => {
    setBusy(true);
    if (await act(() => api.post("/sample"), "示例包已经放进安装包库")) await refresh("packages");
    setBusy(false);
  };
  const next = !hosts ? 0 : !packages ? 1 : 2;
  const steps = [
    { name: "接入机器", text: hosts ? `已接入 ${hosts} 台。` : "在机器上执行一条命令，或者填 SSH 账号，机器就归平台管。", done: hosts > 0,
      action: <Button type={next === 0 ? "primary" : "default"} onClick={() => navigate("/hosts?join=1")}>接入机器</Button> },
    { name: "加安装包", text: packages ? `库里有 ${packages} 个。` : "基础环境（数据库、ES、K8s）和产品都做成安装包。手上没有的话，先用示例包走一遍。", done: packages > 0,
      action: packages ? <Button onClick={() => navigate("/packages")}>去安装包库</Button>
        : <><Button type={next === 1 ? "primary" : "default"} loading={busy} onClick={() => void sample()}>放入示例包</Button><Button onClick={() => navigate("/packages")}>上传安装包</Button></> },
    { name: "安装", text: "选软件、选机器、填几项设置，剩下的平台来做。先装基础环境，再装产品。", done: false,
      action: <Button type={next === 2 ? "primary" : "default"} disabled={next < 2} onClick={() => navigate("/installs/new")}>安装软件</Button> },
  ];
  return (
    <Panel fill>
      <div style={{ minHeight: "100%", display: "flex" }}>
        <div className={s.guide}>
          <div className={s.guideHead}>
            <h2 className={s.guideTitle}>三步装好一套环境</h2>
            <p className="hi-muted">这个环境里还没有装东西。</p>
          </div>
          <ol className={s.guideSteps}>
            {steps.map((x, i) => (
              <li key={x.name} className={s.guideStep}>
                <span className={x.done ? `${s.guideNo} ${s.guideDone}` : s.guideNo}>{x.done ? <Check size={16} aria-label="已完成" /> : i + 1}</span>
                <span className={s.guideName}>{x.name}</span>
                <p>{x.text}</p>
                {operator && <div className={s.guideDo}>{x.action}</div>}
              </li>
            ))}
          </ol>
        </div>
      </div>
    </Panel>
  );
}
