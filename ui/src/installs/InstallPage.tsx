// 一套安装的详情：左边是正在做或做过的过程，右边是访问信息、装在哪、历史。
import { useEffect, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { useQuery } from "@tanstack/react-query";
import { Alert, App, Button, Dropdown, Form, Input, Modal } from "antd";
import { Ellipsis } from "lucide-react";
import { api } from "@/lib/api";
import { useCan, useInstall, usePackages, useRefresh } from "@/lib/data";
import { duration, useTime } from "@/lib/format";
import type { InstallDetail, Run } from "@/lib/types";
import { actionText, Facts, InstallState, Loaded, Panel, RunState, Secret, settled, useAct, Value } from "@/app/ui";
import { FormDialog } from "@/app/form";
import { useCrumb } from "@/app/Shell";
import { RunView } from "./RunView";
import s from "./installs.module.css";

export function InstallPage() {
  const { id = "" } = useParams();
  const query = useInstall(id);
  useCrumb(query.data?.name ?? "");
  return <Loaded query={query}>{(d) => <Detail key={id} d={d} />}</Loaded>;
}

function Detail({ d }: { d: InstallDetail }) {
  const time = useTime();
  const [picked, setPicked] = useState("");
  const busy = d.run.status === "running" || d.run.status === "stopping";
  useEffect(() => { if (busy) setPicked(""); }, [d.run.id, busy]); // 有新的执行就跳到它；自动检查不打断正在看的
  const old = useQuery({ queryKey: ["run", picked], queryFn: ({ signal }) => api.get<Run>(`/runs/${picked}`, signal), enabled: !!picked && picked !== d.run.id });
  const latest = !picked || picked === d.run.id;
  const run = latest ? d.run : old.data;
  return (
    <div className={s.split}>
      <Panel fill flush title={<><InstallState status={d.status} action={d.action} />{d.checkedAt && <span className={`hi-hint ${s.checked}`}>{time(d.checkedAt)} 检查过</span>}</>} extra={<Actions d={d} />}>
        <div className={s.work}>
          {latest ? <><Notices d={d} /><RunView key={d.run.id} run={d.run} /></> : <Loaded query={old}>{(r) => <RunView key={r.id} run={r} />}</Loaded>}
        </div>
      </Panel>
      <div className={s.side}>
        <Side d={d} />
        <Panel flush title="执行记录"><History d={d} current={run?.id ?? picked} pick={setPicked} /></Panel>
      </div>
    </div>
  );
}

/** 马上开始做一件事，页面跟着刷新。 */
function useDo() {
  const act = useAct();
  const refresh = useRefresh();
  return async (f: () => Promise<unknown>) => {
    const ok = await act(f);
    await refresh("install", "installs");
    return ok;
  };
}

/** 要人处理的事：没做完的、检查没过的、设置过时的，每条都带着能点的下一步。 */
function Notices({ d }: { d: InstallDetail }) {
  const start = useDo();
  const { modal } = App.useApp();
  const operator = useCan("operator");
  const [busy, setBusy] = useState("");
  const button = (key: string, text: string, f: () => Promise<unknown>, primary = false) => operator && (
    <Button key={key} size="small" type={primary ? "primary" : "default"} loading={busy === key} disabled={!!busy && busy !== key}
      onClick={() => { setBusy(key); void start(f).finally(() => setBusy("")); }}>{text}</Button>
  );
  const run = (act: string) => () => api.post(`/runs/${d.run.id}/${act}`);
  // 重试只做没做成的那一步；前面的步骤也要重来（服务起来又退了、手工改过机器）时用这个
  const change = (body: object) => () => api.put(`/installs/${d.id}`, { ...body, base: d.last });
  const again = (step: number) => step > 0 && d.run.action !== "uninstall" && button("again", "从头再做", change({ version: d.run.version }));
  const back = d.canBack && button("back", d.version === d.run.version ? "改回原来的设置" : `回到 ${d.version}`, change({ back: true }));
  const list: ReactNode[] = [];
  const away = d.status === "offline" ? d.roles.flatMap((r) => r.hosts).filter((h) => !h.online).map((h) => h.name) : [];
  if (away.length) {
    list.push(<Alert key="away" type="warning" showIcon title={`${[...new Set(away)].join("、")} 离线，上面的服务现在好不好不知道。先让机器恢复连接；回不来的话，点“改设置”换一台，或者去掉它。`} />);
  }
  const failed = (d.run.tasks ?? []).filter((t) => t.status === "failed");
  if (d.run.status === "failed" && d.run.action === "check") {
    const steps = d.run.steps.map((x, i) => ({ name: x.name, tasks: failed.filter((t) => t.step === i) })).filter((x) => x.tasks.length);
    list.push(
      <Alert key="check" type="error" showIcon title={
        <>
          {steps.map((x) => (
            <div key={x.name}><b>“{x.name}”在 {x.tasks.map((t) => t.hostName).join("、")} 上没过</b><div className={s.reason}>{[...new Set(x.tasks.map((t) => t.error))].join("\n")}</div></div>
          ))}
          {operator && !away.length && (
            <div className={s.choices}>
              {button("check", "重新检查", () => api.post(`/installs/${d.id}/check`), true)}
              {again(1)}
            </div>
          )}
        </>
      } />,
    );
  } else if (d.run.status === "failed" && failed.length) {
    const step = d.run.steps[failed[0].step].name;
    list.push(
      <Alert key="failed" type="error" showIcon title={
        <>
          <b>“{step}”在 {failed.map((t) => t.hostName).join("、")} 上没做成</b>
          <div className={s.reason}>{[...new Set(failed.map((t) => t.error))].join("\n")}</div>
          {operator && (
            <div className={s.choices}>
              {button("retry", "重试", run("retry"), true)}
              {again(failed[0].step)}
              {back}
              <Button size="small" disabled={!!busy} onClick={() => modal.confirm({
                title: `跳过“${step}”？`, content: "当它已经做好了，接着做后面的。只在你已经手工处理好时用。", okText: "跳过",
                onOk: () => start(run("skip")),
              })}>跳过</Button>
            </div>
          )}
        </>
      } />,
    );
  }
  if (d.run.status === "stopped" && d.run.action !== "check") {
    const step = Math.max(0, ...(d.run.tasks ?? []).filter((t) => t.startedAt).map((t) => t.step));
    list.push(<Alert key="stopped" type="warning" showIcon title="停在半路，没有做完" action={<div className={s.choices}>{back}{again(step)}{button("retry", "接着做", run("retry"), true)}</div>} />);
  }
  for (const x of settled(d.status) || d.status === "unhealthy" ? d.sources.filter((x) => x.changed.length) : []) {
    list.push(<Alert key={x.id} type="warning" showIcon title={`“${x.name}”改过，这里的${x.changed.join("、")}还是旧的`}
      action={button("refresh", "更新", change({ version: d.version }), true)} />);
  }
  const late = d.status === "running" ? [] : d.usedBy.filter((x) => x.outdated);
  if (late.length) {
    list.push(<Alert key="late" type="warning" showIcon title={<>改过以后，用到它的 {late.map((x, i) => <span key={x.id}>{i > 0 && "、"}<Link className="hi-link" to={`/installs/${x.id}`}>{x.name}</Link></span>)} 还是旧的设置，点进去更新</>} />);
  }
  return list.length > 0 && <div className={s.alerts}>{list}</div>;
}

function Actions({ d }: { d: InstallDetail }) {
  const start = useDo();
  const navigate = useNavigate();
  const operator = useCan("operator");
  const [dialog, setDialog] = useState<"" | "rename" | "uninstall" | "forget">("");
  const [busy, setBusy] = useState(false);
  if (!operator) return null;
  if (d.removedAt) return d.versions.length > 0 && <Button onClick={() => navigate(`/installs/new?package=${d.package}&like=${d.id}`)}>再装一次</Button>;
  const now = (f: () => Promise<unknown>) => { setBusy(true); void start(f).finally(() => setBusy(false)); };
  if (d.status === "running") {
    const waiting = d.run.status === "stopping";
    return <Button danger loading={busy} onClick={() => now(() => api.post(`/runs/${d.run.id}/stop`))}>{waiting ? "不等了，马上停" : "停止"}</Button>;
  }
  const change = `/installs/${d.id}/change`;
  return (
    <>
      {d.canCheck && d.status === "ok" && <Button loading={busy} onClick={() => now(() => api.post(`/installs/${d.id}/check`))}>检查</Button>}
      <Button onClick={() => navigate(change)}>改设置</Button>
      {d.latest && d.status !== "failed" && <Button type="primary" onClick={() => navigate(`${change}?version=${d.latest}`)}>升级到 {d.latest}</Button>}
      <Dropdown trigger={["click"]} menu={{
        items: [{ key: "rename", label: "改名称" }, { type: "divider" }, { key: "uninstall", label: "卸载", danger: true }, { key: "forget", label: "只删记录", danger: true }],
        onClick: ({ key }) => setDialog(key as typeof dialog),
      }}>
        <Button aria-label="更多操作" icon={<Ellipsis size={16} aria-hidden />} />
      </Dropdown>
      {dialog === "rename" && (
        <FormDialog<{ name: string }> title="改名称" initial={{ name: d.name }} onClose={() => setDialog("")}
          onSubmit={async (v) => { await api.put(`/installs/${d.id}/name`, v); await start(async () => {}); }}>
          <Form.Item name="name" label="名称" rules={[{ required: true, whitespace: true, message: "起个名字" }, { max: 50, message: "最多 50 个字" }]}><Input autoFocus /></Form.Item>
        </FormDialog>
      )}
      {dialog === "uninstall" && <Uninstall d={d} onClose={() => setDialog("")} forget={() => setDialog("forget")} />}
      <Modal open={dialog === "forget"} title="只删记录？" okText="删除记录" okButtonProps={{ danger: true }} onCancel={() => setDialog("")}
        onOk={async () => { if (await start(() => api.delete(`/installs/${d.id}`))) navigate("/installs"); }}>
        机器上的东西不动，照样运行，只是平台上不再管“{d.name}”。机器已经没了，或者改用别的办法管它时用。
      </Modal>
    </>
  );
}

/** 卸载前把后果说清楚：在哪些机器上做、谁还在用、哪些机器离线。 */
function Uninstall({ d, onClose, forget }: { d: InstallDetail; onClose: () => void; forget: () => void }) {
  const start = useDo();
  const hosts = d.roles.flatMap((r) => r.hosts).filter((h, i, all) => all.findIndex((x) => x.id === h.id) === i);
  const offline = hosts.filter((h) => !h.online);
  if (hosts.length > 0 && offline.length === hosts.length) {
    return (
      <Modal open title="现在卸载不了" okText="只删记录" okButtonProps={{ danger: true }} onOk={forget} onCancel={onClose}>
        {offline.map((h) => h.name).join("、")} 都离线，没法在上面执行卸载。等它们上线再卸载；机器已经没了的话，删掉平台上的记录就行。
      </Modal>
    );
  }
  return (
    <FormDialog<{ name: string }> title={`卸载 ${d.name}`} okText="卸载" danger onClose={onClose}
      onSubmit={async () => { await start(() => api.post(`/installs/${d.id}/uninstall`, { skipOffline: offline.length > 0 })); }}>
      <p style={{ marginBottom: 16 }}>
        会在 {hosts.filter((h) => h.online).map((h) => h.name).join("、")} 上{d.canUninstall ? "执行安装包里的卸载步骤，再清掉平台下发的文件" : "清掉平台下发的文件"}。数据删不删，看安装包怎么写的，先备份。
      </p>
      {!d.canUninstall && <Alert type="warning" showIcon style={{ marginBottom: 16 }} title="这个安装包没写卸载步骤，已经装好的服务会继续运行，要自己到机器上停。" />}
      {d.usedBy.length > 0 && <Alert type="warning" showIcon style={{ marginBottom: 16 }} title={`${d.usedBy.map((x) => x.name).join("、")} 还在用它，卸载后会受影响。`} />}
      {offline.length > 0 && <Alert type="warning" showIcon style={{ marginBottom: 16 }} title={`${offline.map((h) => h.name).join("、")} 离线，这次不管它，上面的东西会留着。`} />}
      <Form.Item name="name" label={`输入“${d.name}”确认`} rules={[{ validator: (_, v?: string) => (v?.trim() === d.name ? Promise.resolve() : Promise.reject(new Error("和名称不一样"))) }]}>
        <Input autoFocus autoComplete="off" />
      </Form.Item>
    </FormDialog>
  );
}

function Side({ d }: { d: InstallDetail }) {
  const time = useTime();
  const packages = usePackages().data;
  const spec = packages?.find((p) => p.name === d.package && p.version === (d.version || d.target))?.spec;
  const people = d.usedBy.map((x, i) => <span key={x.id}>{i > 0 && "、"}<Link className="hi-link" to={`/installs/${x.id}`}>{x.name}</Link></span>);
  const secrets = (spec?.params ?? []).filter((p) => p.type === "password" && p.name in d.params && !p.from);
  return (
    <>
      {!d.removedAt && <Panel title="访问信息">
        {d.status === "failed" && d.outputs.length > 0 && <p className={`hi-hint ${s.stale}`}>上次{actionText[d.run.action]}没做完，这是那以前的。</p>}
        {d.outputs.length ? <Facts items={d.outputs.map((o) => [o.title, o.secret ? <Secret install={d.id} name={o.name} /> : <Value text={o.value} />])} />
          : <span className="hi-muted">{d.version ? "这个安装包没有写访问信息。" : "装好以后，地址和账号显示在这里。"}</span>}
      </Panel>}
      <Panel title="装了什么">
        <Facts items={[
          ["软件", `${d.title} ${d.version || d.target}`],
          ...d.roles.map((r) => [r.title, r.hosts.length ? r.hosts.map((h) => <div key={h.id}>{h.name} <span className="hi-hint">{h.ip}{h.deleted ? " · 已删除" : h.online ? "" : " · 离线"}</span></div>) : "没有选"] as [string, ReactNode]),
          ...d.sources.map((x) => ["用到", <Link key={x.id} className="hi-link" to={`/installs/${x.id}`}>{x.name}</Link>] as [string, ReactNode]),
          ...(people.length ? [["谁在用它", people] as [string, ReactNode]] : []),
          ...(spec?.params ?? []).filter((p) => !p.from && p.type !== "password" && d.params[p.name]).map((p) => [p.title,
            p.type === "bool" ? (d.params[p.name] === "true" ? "是" : "否") : p.options?.find((o) => o.value === d.params[p.name])?.title ?? d.params[p.name]] as [string, ReactNode]),
          ...(d.outputs.some((o) => o.secret) ? [] : secrets.map((p) => [p.title, <Secret key={p.name} install={d.id} name={p.name} />] as [string, ReactNode])),
          ["安装", `${d.createdBy}，${time(d.createdAt)}`],
        ]} />
      </Panel>
    </>
  );
}

function History({ d, current, pick }: { d: InstallDetail; current: string; pick: (id: string) => void }) {
  const time = useTime();
  return (
    <ul className={s.history}>
      {d.runs.map((r) => (
        <li key={r.id}>
          <a role="button" tabIndex={0} aria-pressed={r.id === current} className={r.id === current ? `${s.record} ${s.current}` : s.record} onClick={() => pick(r.id)}
            onKeyDown={(e) => { if (e.key === "Enter" || e.key === " ") { e.preventDefault(); pick(r.id); } }}>
            <span>{actionText[r.action]} {r.oldVersion && r.oldVersion !== r.version ? `${r.oldVersion} → ${r.version}` : r.version}</span><RunState value={r.status} />
            <span className="hi-hint">{time(r.createdAt)} · {r.createdBy || "平台自动"}{r.finishedAt ? ` · ${duration(r.finishedAt - r.createdAt)}` : ""}</span>
          </a>
        </li>
      ))}
    </ul>
  );
}
