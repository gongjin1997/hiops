// 接入机器：在机器上执行一条命令，或者由平台用 SSH 登录过去接。接进来的马上显示在下面。
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Alert, Badge, Button, Form, Input, Modal, Radio, Select, Tabs } from "antd";
import { api, errorText } from "@/lib/api";
import { useEnv, useHosts, useMe, useRefresh } from "@/lib/data";
import { useTime } from "@/lib/format";
import { Command } from "@/app/ui";
import s from "./hosts.module.css";

/** 机器访问平台用的地址。浏览器里就是能用的地址时用它；用 127.0.0.1 打开平台时，机器连不过来，换成服务器自己的。 */
export function serverAddresses(origin: string, own: string[]): string[] {
  const local = /\/\/(localhost|127\.|\[::1\])/.test(origin);
  return [...new Set(local ? [...own, origin] : [origin, ...own])];
}

/** 一行一个地址，也认 10.0.0.11-15 这种一段。 */
export function parseAddresses(text: string): string[] {
  const out: string[] = [];
  for (const word of text.split(/[\s,，;；、]+/).filter(Boolean)) {
    const m = /^(\d+\.\d+\.\d+\.)(\d+)-(\d+)(:\d+)?$/.exec(word);
    if (!m || Number(m[3]) < Number(m[2]) || Number(m[3]) > 255) { out.push(word); continue; }
    for (let i = Number(m[2]); i <= Number(m[3]); i++) out.push(`${m[1]}${i}${m[4] ?? ""}`);
  }
  return [...new Set(out)];
}

export function JoinDialog({ onClose, onInstall }: { onClose: () => void; onInstall: () => void }) {
  const me = useMe().data;
  const env = useEnv();
  const hosts = useHosts().data;
  const options = serverAddresses(window.location.origin, me?.addresses ?? []);
  const [server, setServer] = useState(options[0]);
  const before = useRef(new Set(hosts?.map((h) => h.id))); // 打开时已经有的
  const fresh = (hosts ?? []).filter((h) => !before.current.has(h.id));
  const refresh = useRefresh();
  useEffect(() => { const t = window.setInterval(() => void refresh("hosts"), 2000); return () => window.clearInterval(t); }, [refresh]);
  const where = me && me.envs.length > 1 ? `到“${me.envs.find((e) => e.id === env)?.name}”` : "";
  return (
    <Modal open width={720} title={`接入机器${where}`} onCancel={onClose} footer={fresh.length ? <><Button onClick={onClose}>完成</Button><Button type="primary" onClick={onInstall}>去安装软件</Button></> : null}>
      <div className={s.server}>
        机器用这个地址找平台，要能访问到
        <Select aria-label="平台地址" value={server} onChange={setServer} popupMatchSelectWidth={false} options={options.map((v) => ({ value: v, label: v }))} />
      </div>
      <Tabs items={[
        { key: "command", label: "在机器上执行命令", children: <JoinCommand env={env} server={server} /> },
        { key: "ssh", label: "用 SSH 批量接入", children: <JoinSSH env={env} server={server} /> },
      ]} />
      {fresh.length > 0 && (
        <div className={s.new} role="status">
          <b>接进来了 {fresh.length} 台</b>
          {fresh.map((h) => <div key={h.id} className={s.row}><Badge status={h.online ? "success" : "processing"} text={h.name} /><span className="hi-hint">{h.ip}</span><span className="hi-hint">{h.facts.os} · {h.facts.arch}</span></div>)}
        </div>
      )}
    </Modal>
  );
}

function JoinCommand({ env, server }: { env: string; server: string }) {
  const time = useTime();
  const token = useQuery({ queryKey: ["join", env], queryFn: () => api.post<{ token: string; expiresAt: number }>("/hosts/join", { env }), staleTime: Infinity, gcTime: 0 });
  if (token.error) return <Alert type="error" showIcon title={errorText(token.error)} />;
  if (!token.data) return null;
  const secure = server.startsWith("https:"), url = `${server}/join/${token.data.token}`;
  return (
    <div style={{ paddingTop: 16 }}>
      <p className={s.lead}>登录要接入的机器，执行下面这条命令。几台机器可以用同一条，{time(token.data.expiresAt)} 前有效。</p>
      <Command>{`curl --noproxy '*' -fsSL${secure ? "k" : ""} ${url} | sh`}</Command>
      <p className="hi-hint" style={{ marginTop: 8 }}>只装一个节点程序到 /opt/hiops-agent，它主动连平台，机器不用开放端口。不是 root 时会用 sudo。机器有多个 IP 时，在命令最后加上 -s -- --ip 地址，指定用哪个。</p>
      <p className="hi-hint">机器上没有 curl 的话，竖线前面换成 wget --no-proxy {secure && "--no-check-certificate "}-qO- 和同一个网址。</p>
    </div>
  );
}

interface Machine { address: string; state: "waiting" | "doing" | "ok" | "failed"; error?: string }
const badges = { waiting: ["default", "排队"], doing: ["processing", "正在接入"], ok: ["success", "已接入"], failed: ["error", "没接上"] } as const;

function JoinSSH({ env, server }: { env: string; server: string }) {
  const [form] = Form.useForm<{ addresses: string; user: string; by: "password" | "key"; password?: string; key?: string }>();
  const by = Form.useWatch("by", form) ?? "password";
  const [list, setList] = useState<Machine[]>([]);
  const [busy, setBusy] = useState(false);
  const results = useRef<HTMLDivElement>(null);
  useEffect(() => results.current?.scrollIntoView({ block: "nearest" }), [list]); // 屏幕矮时结果在下面，自动滚到
  const start = async (v: { addresses: string; user: string; by: string; password?: string; key?: string }) => {
    const done = new Set(list.filter((m) => m.state === "ok").map((m) => m.address)); // 再点一次只接没接上的
    const all: Machine[] = parseAddresses(v.addresses).map((address) => ({ address, state: done.has(address) ? "ok" : "waiting" }));
    const show = (address: string, next: Partial<Machine>) => setList((old) => old.map((m) => (m.address === address ? { ...m, ...next } : m)));
    setList(all);
    setBusy(true);
    const queue = all.filter((m) => m.state !== "ok");
    const work = async () => {
      for (let m = queue.shift(); m; m = queue.shift()) {
        const { address } = m;
        show(address, { state: "doing" });
        try {
          await api.post("/hosts/ssh", { env, server, address, user: v.user, password: v.password ?? "", key: v.by === "key" ? v.key ?? "" : "" });
          show(address, { state: "ok" });
        } catch (e) {
          show(address, { state: "failed", error: errorText(e) });
        }
      }
    };
    await Promise.all(Array.from({ length: 5 }, work)); // 同时接 5 台
    setBusy(false);
  };
  return (
    <Form form={form} layout="vertical" requiredMark={false} style={{ paddingTop: 16 }} initialValues={{ user: "root", by: "password" }} onFinish={(v) => void start(v)}>
      <div className={s.two}>
        <Form.Item name="addresses" label="机器地址" extra="一行一个。连着的一段写成 10.0.0.11-15；SSH 端口不是 22 就写成 10.0.0.11:2222"
          rules={[{ required: true, whitespace: true, message: "请填机器地址" }]}>
          <Input.TextArea rows={by === "key" ? 10 : 7} autoFocus spellCheck={false} />
        </Form.Item>
        <div>
          <Form.Item name="user" label="用户名" extra="不是 root 的话，要能用 sudo" rules={[{ required: true, message: "请填用户名" }]}><Input autoComplete="off" /></Form.Item>
          <Form.Item name="by" label="登录方式"><Radio.Group options={[{ value: "password", label: "密码" }, { value: "key", label: "私钥" }]} /></Form.Item>
          {by === "key" && <Form.Item name="key" label="私钥" rules={[{ required: true, message: "请贴上私钥" }]}><Input.TextArea rows={3} spellCheck={false} placeholder="-----BEGIN OPENSSH PRIVATE KEY-----" /></Form.Item>}
          <Form.Item name="password" label={by === "key" ? "私钥的密码，或者 sudo 密码" : "密码"} rules={[{ required: by === "password", message: "请填密码" }]}>
            <Input.Password autoComplete="new-password" placeholder={by === "key" ? "没有就空着" : undefined} />
          </Form.Item>
        </div>
      </div>
      <p className={`${s.lead} hi-hint`}>密码和私钥只在这一次用，不保存。第一次连接，平台不核对机器的 SSH 指纹。</p>
      <Button type="primary" htmlType="submit" loading={busy}>{list.some((m) => m.state === "failed") && !busy ? "再接没接上的" : "开始接入"}</Button>
      {list.length > 0 && (
        <div className={s.new} ref={results} role="status">
          {list.map((m) => <div key={m.address} className={s.row}><span>{m.address}</span><Badge status={badges[m.state][0]} text={badges[m.state][1]} />{m.error && <span className="hi-hint">{m.error}</span>}</div>)}
        </div>
      )}
    </Form>
  );
}
