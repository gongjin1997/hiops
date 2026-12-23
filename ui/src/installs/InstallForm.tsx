// 装一套软件，或者改一套装好的：版本、机器、设置。先选软件，再填这一页，右边随时能看到会做什么。
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router";
import { Alert, Button, Collapse, Form, Input, InputNumber, Select, Switch } from "antd";
import { api, errorText } from "@/lib/api";
import { useEnv, useHosts, useInstall, useInstalls, usePackages, useRefresh } from "@/lib/data";
import { freeDisk, size } from "@/lib/format";
import type { Host, HostRole, InstallDetail, InstallRow, Package, Param, Spec } from "@/lib/types";
import { Facts, Loaded, Panel, SearchBox, State } from "@/app/ui";
import { markField } from "@/app/form";
import { useCrumb } from "@/app/Shell";
import s from "./installs.module.css";

export function InstallForm() {
  const { id = "" } = useParams();
  const [search] = useSearchParams();
  const packages = usePackages();
  const like = !id && search.get("like") ? search.get("like")! : ""; // 照着以前卸载掉的那套再装一次
  const detail = useInstall(id || like);
  const hosts = useHosts();
  const installs = useInstalls();
  const name = id ? detail.data?.package : search.get("package");
  const title = packages.data?.find((p) => p.name === name)?.spec.title ?? name;
  useCrumb(id ? `${search.has("version") ? "升级" : "改设置"}：${detail.data?.name ?? ""}` : title ? `安装${title}` : "安装软件");
  return (
    <Loaded query={packages}>
      {(all) => (!id && !name ? <Chooser packages={all} /> : (
        <Loaded query={hosts}>
          {(h) => (
            <Loaded query={installs}>
              {(i) => {
                const versions = all.filter((p) => p.name === name);
                if ((id || like) && !detail.data) return <Loaded query={detail}>{() => null}</Loaded>;
                if (!versions.length) return <Panel fill><State title="安装包不在库里">把 {name} 的安装包重新上传到安装包库，再回来操作。</State></Panel>;
                return <Editor key={id || name} versions={versions} detail={id ? detail.data : undefined} like={detail.data} hosts={h} installs={i} />;
              }}
            </Loaded>
          )}
        </Loaded>
      ))}
    </Loaded>
  );
}

function Chooser({ packages }: { packages: Package[] }) {
  const [search, setSearch] = useState("");
  const word = search.trim().toLowerCase();
  const latest = packages.filter((p, i) => packages.findIndex((q) => q.name === p.name) === i);
  const shown = latest.filter((p) => [p.name, p.spec.title, p.spec.description].some((v) => v.toLowerCase().includes(word)));
  if (!latest.length) {
    return <Panel fill><State title="安装包库是空的" action={<Link to="/packages"><Button type="primary">去安装包库</Button></Link>}>先上传安装包，或者放入示例包。</State></Panel>;
  }
  return (
    <Panel fill extra={<SearchBox autoFocus hint="搜软件" onChange={setSearch} />}>
      {(["base", "product"] as const).map((kind) => {
        const list = shown.filter((p) => p.spec.kind === kind);
        return list.length > 0 && (
          <section key={kind}>
            <h2 className={s.kind}>{kind === "base" ? "基础环境" : "产品"}</h2>
            <div className={s.cards}>
              {list.map((p) => (
                <Link key={p.name} className={s.card} to={`/installs/new?package=${p.name}`}>
                  <span className={s.cardName}><span>{p.spec.title}</span><span className="hi-hint">{p.version}</span></span>
                  <span className={s.cardText}>{p.spec.description || p.name}</span>
                </Link>
              ))}
            </div>
          </section>
        );
      })}
      {!shown.length && <State title="没有找到">换个词试试。</State>}
    </Panel>
  );
}

interface Values {
  name?: string; version: string; hosts?: Record<string, string[] | undefined>;
  params?: Record<string, string | number | boolean | null | undefined>; sources?: Record<string, string | undefined>;
}
const asText = (v: string | number | boolean | null | undefined): string => (v === undefined || v === null ? "" : String(v).trim());
const sourceOf = (p: Param): string => p.from.split(".")[0];
/** 没有默认值、不会自动生成、又不能空着的，必须由人填。 */
const mustFill = (p: Param): boolean => p.default === null && !p.optional && !p.generate && p.type !== "bool";

/** 机器够不够装，不够只提醒，不拦着：测试环境常常就是小。 */
function shortage(spec: Spec, h: Host): string {
  const out: string[] = [], { cpu, memory, disk } = spec.requires, f = h.facts;
  if (cpu && f.cpu < cpu) out.push(`CPU ${f.cpu} 核，要 ${cpu} 核`);
  if (memory && f.memory < memory * 0.9) out.push(`内存 ${size(f.memory)}，要 ${size(memory)}`); // 系统报的总要比标称的少一些
  const free = freeDisk(f);
  if (disk && free !== undefined && free < disk) out.push(`磁盘最多的分区剩 ${size(free)}，要 ${size(disk)}`);
  return out.length ? `${h.name}：${out.join("；")}` : "";
}

/** detail 是要改的那套，新装时没有；like 是填的时候照着的那套：改的时候是它自己，再装一次时是以前那套。 */
function Editor({ versions, detail, like, hosts, installs }: { versions: Package[]; detail?: InstallDetail; like?: InstallDetail; hosts: Host[]; installs: InstallRow[] }) {
  const env = useEnv();
  const navigate = useNavigate();
  const refresh = useRefresh();
  const [search] = useSearchParams();
  const [form] = Form.useForm<Values>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [base] = useState(detail?.last); // 照着哪次改动填的，中途别人改过的话平台会拦下来
  const [more, setMore] = useState(() => !!like || (versions[0].spec.params ?? []).filter((p) => !p.from).length <= 4); // 项数少就直接展开

  // 只在打开时算一次；后面别处的变化不能冲掉正在填的
  const [initial] = useState<Values>(() => {
    const wanted = search.get("version");
    // 上次没做完的，接着上次要装的版本改
    const before = like && (like.status === "failed" || !like.version ? like.target : like.version);
    const start = versions.find((p) => p.version === (wanted ?? before)) ?? versions[0];
    const fit = hosts.filter((h) => h.online && (!start.spec.requires.arch?.length || start.spec.requires.arch.includes(h.facts.arch)));
    return {
      name: [like?.name, start.spec.title].find((x) => x && !installs.some((i) => i.name === x)),
      version: start.version,
      hosts: like ? Object.fromEntries(like.roles.map((r) => [r.role, r.hosts.filter((h) => !h.deleted).map((h) => h.id)]))
        : Object.fromEntries(start.spec.hosts.map((r) => [r.role, r.min > 0 && fit.length === 1 ? [fit[0].id] : []])),
    };
  });
  const version = Form.useWatch("version", form) ?? initial.version;
  const spec = (versions.find((p) => p.version === version) ?? versions[0]).spec;
  const chosen = Form.useWatch("hosts", form) ?? initial.hosts ?? {};
  const sources = Form.useWatch("sources", form) ?? {};
  const values = Form.useWatch([], form) as Values | undefined;
  const params = spec.params ?? [];
  const from = [...new Set(params.filter((p) => p.from).map(sourceOf))];
  const plain = params.filter((p) => !p.from);
  const failed = detail?.status === "failed";
  const now = detail?.version ? (failed ? detail.target : detail.version) : ""; // 机器上现在多半是哪个版本，没装成过为空
  const at = (v: string) => versions.findIndex((p) => p.version === v);
  const down = !!now && version !== now && at(now) >= 0 && at(version) > at(now);
  const verb = !now ? "安装" : version === now ? "保存并执行" : `${down ? "回退" : "升级"}到 ${version}`;
  const note = (v: string) => (!detail?.version ? "" : failed && v === detail.target && v !== detail.version ? "（上次没装完的）" : v !== detail.version ? "" : failed && v !== detail.target ? "（原来的）" : "（现在的）");
  // 这次执行的是不是专门的升级步骤，和平台同一个判断。是的话不能同时换机器：新加的机器上没有旧版本可升
  const swap = version !== now || (failed && ["upgrade", "rollback"].includes(detail.action));
  const locked = !!now && swap && (spec.upgrade ?? []).length > 0;
  useEffect(() => { if (locked) form.setFieldValue("hosts", { ...form.getFieldValue("hosts"), ...initial.hosts }); }, [locked, form, initial]);
  const used = [...new Set(Object.values(chosen).flatMap((ids) => ids ?? []))];
  const short = used.map((id) => hosts.find((h) => h.id === id)).filter((h) => h !== undefined).map((h) => shortage(spec, h)).filter(Boolean);
  const twice = installs.filter((i) => i.package === spec.name && i.id !== detail?.id).flatMap((i) => {
    const same = used.map((id) => hosts.find((h) => h.id === id)?.name).filter((x) => x && i.hosts.includes(x));
    return same.length ? [`${same.join("、")} 上已经装着“${i.name}”`] : [];
  });
  const offline = used.map((id) => hosts.find((h) => h.id === id)).filter((h) => h && !h.online).map((h) => h!.name);

  const save = async (v: Values) => {
    setBusy(true);
    setError("");
    const body = {
      version: v.version,
      hosts: Object.fromEntries(spec.hosts.map((r) => [r.role, v.hosts?.[r.role] ?? []])),
      params: Object.fromEntries(Object.entries(v.params ?? {}).map(([k, x]) => [k, asText(x)])),
      sources: Object.fromEntries(from.map((pkg) => [pkg, v.sources?.[pkg] ?? ""])),
      ...(detail ? { base } : like ? { like: like.id } : {}),
    };
    try {
      const id = detail ? detail.id : (await api.post<{ id: string }>("/installs", { ...body, env, name: v.name, package: spec.name })).id;
      if (detail) await api.put(`/installs/${id}`, body);
      await refresh("installs", "install");
      navigate(`/installs/${id}`);
    } catch (e) {
      setMore(true); // 出错的那一项可能收在“更多设置”里
      window.setTimeout(() => { if (!markField(form, e)) setError(errorText(e)); });
      setBusy(false);
    }
  };

  const field = (p: Param) => <ParamField key={p.name} param={p} old={like?.params[p.name]} keep={detail ? "空着就是不改" : like ? "空着就用以前的" : ""} />;
  const later = plain.filter((p) => !mustFill(p));
  return (
    <Form<Values> form={form} layout="vertical" requiredMark={false} initialValues={initial} className={s.split} scrollToFirstError={{ block: "center" }}
      onFinish={(v) => void save(v)} onFinishFailed={({ errorFields }) => { if (errorFields.some((f) => later.some((p) => p.name === f.name[1]))) setMore(true); }}>
      <Panel fill>
        <div className={s.two}>
          {!detail && <Form.Item name="name" label="名称" extra="在平台上怎么叫它" rules={[{ required: true, whitespace: true, message: "起个名字" }, { max: 50, message: "最多 50 个字" }]}><Input /></Form.Item>}
          <Form.Item name="version" label="版本">
            <Select options={versions.map((p) => ({ value: p.version, label: p.version + note(p.version) }))} />
          </Form.Item>
        </div>
        {down && <Alert type="warning" showIcon title="回退只换程序，升级时改过的数据不会还原。先看看这个软件能不能退，数据要先备份。" style={{ marginBottom: 24 }} />}
        {spec.hosts.length > 1 && <h2 className={s.section}>装到哪些机器</h2>}
        {!hosts.length && <Alert type="warning" showIcon title={<>这个环境还没有机器，先<Link className="hi-link" to="/hosts?join=1">接入机器</Link>。</>} style={{ marginBottom: 24 }} />}
        {spec.hosts.map((r) => <HostField key={r.role} role={r} spec={spec} hosts={hosts} locked={locked && !!initial.hosts?.[r.role]} />)}
        {offline.length > 0 && <Alert type="warning" showIcon title={`${offline.join("、")} 离线，现在装不了。先让它恢复连接，或者换一台。`} style={{ marginBottom: 24 }} />}
        {short.length > 0 && <Alert type="warning" showIcon title="机器比要求的小，可能装不上或跑不动" description={short.map((x) => <div key={x}>{x}</div>)} style={{ marginBottom: 24 }} />}
        {twice.length > 0 && <Alert type="warning" showIcon title={`${twice.join("；")}，是同一个软件，端口和目录可能会撞。`} style={{ marginBottom: 24 }} />}
        <div key={detail ? "" : version}>
          {(from.length > 0 || plain.some(mustFill)) && <h2 className={s.section}>设置</h2>}
          {from.map((pkg) => (
            <SourceField key={pkg} pkg={pkg} params={params.filter((p) => p.from && sourceOf(p) === pkg)} like={like} chosen={sources[pkg]}
              installs={installs.filter((i) => i.package === pkg && i.version && i.id !== detail?.id)} field={field} />
          ))}
          <div className={s.two}>{plain.filter(mustFill).map(field)}</div>
          {later.length > 0 && (
            <Collapse ghost activeKey={more ? ["more"] : []} onChange={(k) => setMore(k.length > 0)}
              items={[{ key: "more", label: `更多设置（${later.length} 项，不改也能装）`, forceRender: true, children: <div className={s.two}>{later.map(field)}</div> }]} />
          )}
        </div>
      </Panel>
      <Panel fill title={detail ? "会改什么" : "会装什么"} foot={
        <><Button type="primary" htmlType="submit" loading={busy} style={{ flex: 1 }}>{verb}</Button><Button onClick={() => navigate(-1)}>取消</Button></>
      }>
        <Summary spec={spec} steps={(locked ? spec.upgrade : spec.install) ?? []} detail={detail} values={values} hosts={hosts} installs={installs} />
        {error && <Alert type="error" showIcon title={error} style={{ marginTop: 16 }} />}
      </Panel>
    </Form>
  );
}

function HostField({ role, spec, hosts, locked }: { role: HostRole; spec: Spec; hosts: Host[]; locked: boolean }) {
  const count = role.min === role.max ? `选 ${role.min} 台` : role.max ? `选 ${role.min} 到 ${role.max} 台` : role.min ? `至少 ${role.min} 台` : "可以不选";
  return (
    <Form.Item name={["hosts", role.role]} label={role.title} extra={locked ? "这次只换版本。要加机器、去掉机器，等做完再改" : [role.help, count].filter(Boolean).join("。")}
      rules={[{ validator: (_, v?: string[]) => {
        const n = v?.length ?? 0;
        return n < role.min || (role.max && n > role.max) ? Promise.reject(new Error(count)) : Promise.resolve();
      } }]}>
      <Select mode="multiple" disabled={locked} placeholder="选机器" optionLabelProp="title" showSearch={{ filterOption: (word, o) => String(o?.search).toLowerCase().includes(word.trim().toLowerCase()) }}
        notFoundContent={hosts.length ? "没有找到" : "还没有接入机器"}
        options={hosts.map((h) => {
          const wrong = !!spec.requires.arch?.length && !spec.requires.arch.includes(h.facts.arch);
          return {
            value: h.id, title: h.name, disabled: wrong, search: `${h.name} ${h.ip}`,
            label: (
              <span className={s.option}>
                <span>{h.name}</span><span className="hi-hint">{h.ip}</span>
                <span className="hi-hint">{wrong ? `${h.facts.arch}，装不了` : `${h.online ? "" : "离线 · "}${h.facts.cpu} 核 · ${size(h.facts.memory)}`}{h.installs.length > 0 && ` · 装着${h.installs.map((i) => i.name).join("、")}`}</span>
              </span>
            ),
          };
        })} />
    </Form.Item>
  );
}

/** old 是以前填的值，keep 是密码空着时的说明：原来的密码不显示，空着就接着用。 */
function ParamField({ param: p, old, keep }: { param: Param; old?: string; keep: string }) {
  const start = old ?? p.default ?? "";
  const kept = p.type === "password" && old !== undefined && keep !== "";
  const need = mustFill(p) && !kept;
  const hint = p.type === "password" ? (kept ? keep : p.default !== null ? "空着就用安装包里的默认密码" : p.generate ? "空着由平台生成一个" : "") : p.optional ? "可以不填" : "";
  const common = {
    name: ["params", p.name], label: p.title, extra: p.help || undefined, preserve: false, className: p.type === "textarea" ? s.wide : undefined,
    rules: need ? [{ validator: (_: unknown, v: unknown) => (asText(v as string) ? Promise.resolve() : Promise.reject(new Error(`请填“${p.title}”`))) }] : [],
  };
  switch (p.type) {
    case "bool": return <Form.Item {...common} initialValue={start === "true"} valuePropName="checked"><Switch /></Form.Item>;
    case "select":
      return <Form.Item {...common} initialValue={start || undefined}><Select placeholder="请选择" allowClear={p.optional} options={(p.options ?? []).map((o) => ({ value: o.value, label: o.title }))} /></Form.Item>;
    case "number": case "port":
      return <Form.Item {...common} initialValue={start === "" ? undefined : Number(start)}><InputNumber controls={false} placeholder={hint} {...(p.type === "port" ? { min: 1, max: 65535, precision: 0 } : {})} /></Form.Item>;
    case "textarea": return <Form.Item {...common} initialValue={start}><Input.TextArea rows={4} placeholder={hint} spellCheck={false} /></Form.Item>;
    case "password": return <Form.Item {...common} initialValue={kept ? "" : start}><Input.Password placeholder={hint} autoComplete="new-password" /></Form.Item>;
    default: return <Form.Item {...common} initialValue={start}><Input placeholder={hint} spellCheck={false} /></Form.Item>;
  }
}

/** 取自别的安装的一组设置：选了那一套，地址和密码就不用抄；没有就手工填。 */
function SourceField({ pkg, params, like, installs, chosen, field }: {
  pkg: string; params: Param[]; like?: InstallDetail; installs: InstallRow[]; chosen?: string; field: (p: Param) => React.ReactNode;
}) {
  const names = params.map((p) => p.title).join("、");
  const before = like ? (like.sources.find((x) => x.package === pkg)?.id ?? "") : (installs[0]?.id ?? "");
  const title = usePackages().data?.find((p) => p.name === pkg)?.spec.title ?? installs[0]?.title ?? pkg;
  return (
    <>
      <Form.Item name={["sources", pkg]} label={`用哪一套${title}`} preserve={false} initialValue={installs.some((i) => i.id === before) ? before : ""}
        extra={chosen ? `${names} 自动从它那里取，不用填。` : installs.length ? undefined : `这个环境里还没有装${title}。可以先去装，或者在下面填一套现成的。`}>
        <Select options={[...installs.map((i) => ({ value: i.id, label: `${i.name}（${i.hosts.join("、")}）` })), { value: "", label: "都不是，我手工填" }]} />
      </Form.Item>
      {!chosen && <div className={s.two}>{params.map(field)}</div>}
    </>
  );
}

function Summary({ spec, steps, detail, values, hosts, installs }: { spec: Spec; steps: { name: string }[]; detail?: InstallDetail; values?: Values; hosts: Host[]; installs: InstallRow[] }) {
  const nameOf = (id: string) => hosts.find((h) => h.id === id)?.name ?? id;
  const machines = spec.hosts.map((r) => [r.title, values?.hosts?.[r.role] ?? []] as const);
  const sources = Object.values(values?.sources ?? {}).map((id) => installs.find((i) => i.id === id)?.name).filter(Boolean);
  const removes = !!detail && spec.hosts.some((r) => detail.roles.find((x) => x.role === r.role)?.hosts.some((h) => !(values?.hosts?.[r.role] ?? []).includes(h.id)));
  const changes = useMemo(() => {
    if (!detail || !values) return [];
    const out: string[] = [];
    const now = detail.status === "failed" ? detail.target : detail.version || detail.target;
    if (values.version !== now) out.push(`版本 ${now} → ${values.version}`);
    for (const r of spec.hosts) {
      const before = detail.roles.find((x) => x.role === r.role)?.hosts.map((h) => h.id) ?? [], after = values.hosts?.[r.role] ?? [];
      const add = after.filter((id) => !before.includes(id)), drop = before.filter((id) => !after.includes(id));
      if (add.length) out.push(`${r.title}加上 ${add.map(nameOf).join("、")}`);
      if (drop.length) out.push(`${r.title}去掉 ${drop.map(nameOf).join("、")}，会在上面执行卸载`);
    }
    for (const p of spec.params ?? []) {
      if (!values.params || !(p.name in values.params)) continue;
      const after = asText(values.params[p.name]), before = detail.params[p.name] ?? p.default ?? (p.type === "bool" ? "false" : "");
      if (p.type === "password" ? after !== "" : after !== before) out.push(p.type === "password" ? `换${p.title}` : `${p.title} ${before || "（空）"} → ${after || "（空）"}`);
    }
    for (const x of detail.sources) if (x.changed.length) out.push(`${x.changed.join("、")}换成 ${x.name} 现在的`);
    return out;
  }, [detail, values, spec, hosts]); // eslint-disable-line react-hooks/exhaustive-deps
  return (
    <Facts items={[
      ["软件", `${spec.title} ${values?.version ?? ""}`],
      ...machines.map(([title, ids]) => [title, ids.length ? ids.map(nameOf).join("、") : <span className="hi-muted">还没选</span>] as [string, React.ReactNode]),
      ...(sources.length ? [["用到", sources.join("、")] as [string, string]] : []),
      ...(detail ? [["改动", changes.length ? <ul className={s.list}>{changes.map((c) => <li key={c}>{c}</li>)}</ul> : (detail.status === "failed" ? "没有改动，按上次填的从头再做" : "没有改动，按原来的设置再执行一遍")] as [string, React.ReactNode]] : []),
      ["依次执行", <ol key="steps" className={s.steps}>{["检查机器，下发文件", ...steps.map((x) => x.name), ...(spec.check ?? []).map((x) => x.name), ...(removes ? ["在去掉的机器上执行卸载"] : [])].map((x, i) => <li key={i}>{x}</li>)}</ol>],
    ]} />
  );
}
