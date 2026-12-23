// 安装包库：基础环境和产品都是安装包。上传、看里面写了什么、删除。
import { useRef, useState } from "react";
import { useNavigate } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { Alert, App, Button, Drawer, Dropdown, Modal, Progress, Table, Upload } from "antd";
import { ChevronDown, Upload as UploadIcon } from "lucide-react";
import { api, ApiError, errorText, upload } from "@/lib/api";
import { useCan, useMe, usePackages, useRefresh } from "@/lib/data";
import { size, useTime } from "@/lib/format";
import type { Incoming, Package, Step } from "@/lib/types";
import { Facts, Loaded, Panel, RowActions, SearchBox, State, useAct } from "@/app/ui";
import s from "./packages.module.css";

interface Job { id: number; file: File; part: number; error?: string; exists?: boolean; abort: AbortController }

export function PackagesPage() {
  const query = usePackages();
  const operator = useCan("operator");
  const navigate = useNavigate();
  const refresh = useRefresh();
  const act = useAct();
  const time = useTime();
  const { message, modal } = App.useApp();
  const [search, setSearch] = useState("");
  const [open, setOpen] = useState<Package | null>(null);
  const [importing, setImporting] = useState(false);
  const [jobs, setJobs] = useState<Job[]>([]);
  const count = useRef(0);

  const change = (id: number, next: Partial<Job>) => setJobs((all) => all.map((j) => (j.id === id ? { ...j, ...next } : j)));
  const drop = (id: number) => setJobs((all) => all.filter((j) => j.id !== id));
  const send = async (file: File, replace = false) => {
    const job: Job = { id: ++count.current, file, part: 0, abort: new AbortController() };
    setJobs((all) => [...all, job]);
    try {
      const p = await upload<Package>(`/packages${replace ? "?replace=1" : ""}`, file, (part) => change(job.id, { part }), job.abort.signal);
      drop(job.id);
      message.success(`${p.spec.title} ${p.version} 已放入安装包库`);
      await refresh("packages");
    } catch (e) {
      if (e instanceof ApiError && e.code === "aborted") drop(job.id);
      else change(job.id, { error: errorText(e), exists: e instanceof ApiError && e.code === "exists" });
    }
  };
  const remove = (p: Package) => modal.confirm({
    title: `删除 ${p.spec.title} ${p.version}？`, okText: "删除", okButtonProps: { danger: true }, content: "已经装好的不受影响，照样运行；只是不能再用这个版本安装、检查和卸载。",
    onOk: async () => { if (await act(() => api.delete(`/packages/${p.name}/${encodeURIComponent(p.version)}`), "已删除")) await refresh("packages"); },
  });
  const sample = async () => { if (await act(() => api.post("/sample"), "示例包已放入安装包库")) await refresh("packages"); };

  const buttons = operator && (
    <>
      <Dropdown trigger={["click"]} menu={{
        items: [{ key: "import", label: "从服务器目录导入" }, { key: "sample", label: "放入示例包" }, { type: "divider" }, { key: "store", label: "下载示例：基础服务" }, { key: "app", label: "下载示例：产品" }],
        onClick: ({ key }) => {
          if (key === "import") setImporting(true);
          else if (key === "sample") void sample();
          else window.location.assign(`/api/sample.tar.gz?name=demo-${key}`);
        },
      }}>
        <Button>更多<ChevronDown size={14} aria-hidden /></Button>
      </Dropdown>
      <Upload multiple showUploadList={false} accept=".gz,.tgz,.tar,.zip" beforeUpload={(f) => { void send(f); return false; }}>
        <Button type="primary" icon={<UploadIcon size={14} aria-hidden />}>上传安装包</Button>
      </Upload>
    </>
  );
  const sending = jobs.filter((j) => !j.error);
  const progress = (
    <>
      {jobs.filter((j) => j.error).map((j) => (
        <Alert key={j.id} type="error" showIcon closable={{ onClose: () => drop(j.id) }} title={j.exists ? j.error : <><b>{j.file.name} 不能用</b><div style={{ whiteSpace: "pre-wrap" }}>{j.error}</div></>}
          action={j.exists && <Button size="small" onClick={() => { drop(j.id); void send(j.file, true); }}>替换</Button>} />
      ))}
      {sending.length > 0 && (
        <Panel>
          <div className={s.jobs}>
            {sending.map((j) => (
              <div key={j.id} className={s.job}><span>{j.file.name}</span><Progress percent={Math.floor(j.part * 100)} showInfo={false} /><span className="hi-hint">{j.part < 1 ? `${Math.floor(j.part * 100)}%` : "正在检查"}</span>
                <Button size="small" onClick={() => j.abort.abort()}>取消</Button></div>
            ))}
          </div>
        </Panel>
      )}
    </>
  );
  return (
    <>
      {progress}
      <Loaded query={query}>
        {(all) => {
          if (!all.length) {
            return (
              <Panel fill>
                <State title="安装包库是空的" action={<>{operator && <Button onClick={() => void sample()}>放入示例包</Button>}{buttons}</>}>
                  基础环境（数据库、ES、K8s）和产品都做成安装包：一个 package.yaml，加上脚本和文件，打成 tar.gz 或 zip。照着示例包改最快。
                </State>
              </Panel>
            );
          }
          const word = search.trim().toLowerCase();
          const shown = all.filter((p) => [p.name, p.version, p.spec.title, p.spec.description].some((v) => v.toLowerCase().includes(word)));
          return (
            <Panel fill flush className="hi-table-card" extra={<><SearchBox hint="搜安装包" onChange={setSearch} />{buttons}</>}>
              <Table<Package> rowKey={(p) => `${p.name} ${p.version}`} dataSource={shown} sticky size="middle" pagination={shown.length > 100 ? { pageSize: 100 } : false} locale={{ emptyText: "没有找到" }}
                columns={[
                  { title: "软件", key: "title", width: 200, ellipsis: true, render: (_, p) => <a role="button" tabIndex={0} className="hi-name" onClick={() => setOpen(p)} onKeyDown={(e) => { if (e.key === "Enter") setOpen(p); }}>{p.spec.title}</a> },
                  { title: "版本", dataIndex: "version", width: 120 },
                  { title: "类型", key: "kind", width: 110, render: (_, p) => (p.spec.kind === "base" ? "基础环境" : "产品"),
                    filters: [{ text: "基础环境", value: "base" }, { text: "产品", value: "product" }], onFilter: (v, p) => p.spec.kind === v },
                  { title: "说明", key: "description", ellipsis: true, render: (_, p) => p.spec.description || "—" },
                  { title: "大小", key: "size", width: 100, render: (_, p) => size(p.size) },
                  { title: "放入时间", key: "at", width: 170, render: (_, p) => <span className="hi-num" title={`${p.createdBy} 放入`}>{time(p.createdAt)}</span> },
                  ...(operator ? [{ title: "操作", key: "do", width: 130, render: (_: unknown, p: Package) => (
                    <RowActions><Button type="link" size="small" onClick={() => navigate(`/installs/new?package=${p.name}&version=${encodeURIComponent(p.version)}`)}>安装</Button>
                      <Button type="link" size="small" onClick={() => remove(p)}>删除</Button></RowActions>
                  ) }] : []),
                ]} />
            </Panel>
          );
        }}
      </Loaded>
      <Drawer open={!!open} width={640} title={open && `${open.spec.title} ${open.version}`} onClose={() => setOpen(null)}>{open && <Detail p={open} />}</Drawer>
      {importing && <Import onClose={() => setImporting(false)} />}
    </>
  );
}

const where = (x: Step, p: Package) => [x.on?.length ? x.on.map((r) => p.spec.hosts.find((h) => h.role === r)?.title ?? r).join("、") : "", x.first ? "只在第一台" : "", x.serial ? "一台一台做" : ""].filter(Boolean).join("，");

function Detail({ p }: { p: Package }) {
  const spec = p.spec, need = spec.requires;
  const steps: [string, Step[] | null][] = [["安装", spec.install], ["升级", spec.upgrade], ["检查", spec.check], ["卸载", spec.uninstall]];
  const wants = [need.arch?.length ? need.arch.join("、") : "", need.cpu ? `CPU ${need.cpu} 核` : "", need.memory ? `内存 ${size(need.memory)}` : "", need.disk ? `磁盘 ${size(need.disk)}` : ""].filter(Boolean);
  return (
    <>
      <Facts items={[
        ["包名", <span key="n" className="hi-mono">{p.name}</span>],
        ["说明", spec.description || "—"],
        ["机器", spec.hosts.map((h) => `${h.title}${h.min === h.max ? ` ${h.min} 台` : h.max ? ` ${h.min} 到 ${h.max} 台` : ` 至少 ${h.min} 台`}`).join("；")],
        ...(wants.length ? [["要求", wants.join("，")] as [string, string]] : []),
      ]} />
      {!!spec.params?.length && <><h3 className={s.part}>安装时要填的</h3><Table size="small" rowKey="name" pagination={false} dataSource={spec.params} columns={[
        { title: "名称", dataIndex: "title" }, { title: "变量", dataIndex: "name", render: (v: string) => <span className="hi-mono">{v}</span> },
        { title: "默认", key: "default", render: (_, x) => (x.from ? `取自 ${x.from}` : x.generate ? "自动生成" : x.type === "password" && x.default ? "••••••••" : x.default ?? (x.optional ? "可以不填" : "必须填")) },
      ]} /></>}
      {steps.map(([title, list]) => !!list?.length && (
        <div key={title}><h3 className={s.part}>{title}</h3><Table size="small" rowKey={(x) => `${x.name}${x.run}${x.http}${x.tcp}`} showHeader={false} pagination={false} dataSource={list} columns={[
          { key: "name", dataIndex: "name", width: 200 }, { key: "run", render: (_, x) => <span className={`hi-mono ${s.ellipsis}`} title={x.run || x.http || x.tcp}>{(x.run || x.http || x.tcp).split("\n")[0]}</span>, ellipsis: true },
          ...(list.some((x) => where(x, p)) ? [{ key: "where", width: 160, render: (_: unknown, x: Step) => <span className="hi-hint">{where(x, p)}</span> }] : []),
        ]} /></div>
      ))}
      <h3 className={s.part}>文件</h3>
      <Table size="small" rowKey="path" pagination={p.files.length > 50 ? { pageSize: 50 } : false} dataSource={p.files} columns={[
        { title: "路径", dataIndex: "path", render: (v: string) => <span className="hi-mono">{v}</span> }, { title: "大小", dataIndex: "size", width: 100, render: size },
      ]} />
    </>
  );
}

/** 几个 GB 的包用浏览器传太慢，先用别的办法拷到服务器的目录里，再从这里收进来。 */
function Import({ onClose }: { onClose: () => void }) {
  const dir = useMe().data?.importDir;
  const time = useTime();
  const refresh = useRefresh();
  const act = useAct();
  const { message, modal } = App.useApp();
  const [busy, setBusy] = useState("");
  const query = useQuery({ queryKey: ["incoming"], queryFn: ({ signal }) => api.get<Incoming[]>("/incoming", signal), refetchInterval: 3000 });
  const take = async (name: string, replace = false) => {
    setBusy(name);
    try {
      const p = await api.post<Package>("/incoming", { name, replace });
      message.success(`${p.spec.title} ${p.version} 已放入安装包库`);
      await refresh("packages");
    } catch (e) {
      if (e instanceof ApiError && e.code === "exists") modal.confirm({ title: errorText(e), okText: "替换", onOk: () => take(name, true) });
      else await act(() => Promise.reject(e));
    } finally {
      setBusy("");
    }
  };
  return (
    <Modal open width={720} title="从服务器目录导入" footer={null} onCancel={onClose}>
      <p style={{ marginBottom: 16 }}>包很大时，先把文件拷到平台服务器的 <span className="hi-mono">{dir}</span>，这里就会列出来。</p>
      <Loaded query={query}>
        {(files) => (
          <Table<Incoming> size="small" rowKey="name" pagination={false} dataSource={files} locale={{ emptyText: "目录里还没有文件" }} columns={[
            { title: "文件", dataIndex: "name" }, { title: "大小", dataIndex: "size", width: 100, render: size }, { title: "时间", dataIndex: "at", width: 150, render: (v: number) => time(v) },
            { title: "", key: "do", width: 90, render: (_, f) => <Button size="small" loading={busy === f.name} disabled={!!busy && busy !== f.name} onClick={() => void take(f.name)}>导入</Button> },
          ]} />
        )}
      </Loaded>
    </Modal>
  );
}
