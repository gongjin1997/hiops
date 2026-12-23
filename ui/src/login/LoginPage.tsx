// 登录和第一次改密码。宽屏左边是动画，右边是表单；窄屏只有表单。
import { useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Alert, Button, Form, Input } from "antd";
import { Lock, User } from "lucide-react";
import { api, errorText } from "@/lib/api";
import type { User as Account } from "@/lib/types";
import { Logo } from "@/components/Logo";
import { PasswordForm } from "@/app/PasswordDialog";
import { LoginStage } from "./stage/LoginStage";
import s from "./login.module.css";

interface Meta { site: string; version: string; passwordFile?: string }

/** 登录后回到原来的页面，只认本站的地址。 */
export const backTo = (raw: string | null): string => (raw && /^\/(?![/\\])/.test(raw) && !raw.startsWith("/login") ? raw : "/installs");

export function LoginPage() {
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const client = useQueryClient();
  const meta = useQuery({ queryKey: ["meta"], queryFn: () => api.get<Meta>("/meta") }).data;
  const [user, setUser] = useState<Account | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const password = useRef(""); // 第一次登录后直接带到改密码那一步，不用再输一遍，只在内存里

  const enter = () => { client.clear(); navigate(backTo(params.get("to")), { replace: true }); };
  const login = async (v: { username: string; password: string }) => {
    setBusy(true);
    setError("");
    try {
      const u = await api.post<Account>("/login", v);
      if (!u.mustChange) { enter(); return; }
      password.current = v.password;
      setUser(u);
    } catch (e) {
      setError(errorText(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <main className={s.canvas}>
      <LoginStage />
      <div className={s.panel}>
        <div className={s.column}>
          <div className={s.brand}>
            <Logo size={48} />
            <h1 className={s.product}>运维平台</h1>
            <p className={s.subtitle}>{meta?.site || "汉得基础架构中心"}</p>
          </div>
          <section className={s.card}>
            {user ? (
              <>
                <h2 className={s.cardTitle}>设置新密码</h2>
                <p className={s.cardDesc}><b>{user.username}</b> 现在用的是初始密码，改掉以后才能进入平台。</p>
                <PasswordForm old={password.current} oldLabel="初始密码" onDone={enter} submitText="保存并进入" />
              </>
            ) : (
              <Form layout="vertical" requiredMark={false} onFinish={(v) => void login(v)}>
                {error && <Alert className={s.notice} type="error" showIcon title={error} />}
                {!error && meta?.passwordFile && (
                  <Alert className={s.notice} type="info" title={<>第一次使用：用户名 <b>admin</b>，初始密码在平台服务器的 <span className="hi-mono">{meta.passwordFile}</span> 里。</>} />
                )}
                <Form.Item name="username" label="用户名" rules={[{ required: true, whitespace: true, message: "请输入用户名" }]}>
                  <Input size="large" prefix={<User size={16} aria-hidden />} autoComplete="username" autoFocus spellCheck={false} />
                </Form.Item>
                <Form.Item name="password" label="密码" rules={[{ required: true, message: "请输入密码" }]}>
                  <Input.Password size="large" prefix={<Lock size={16} aria-hidden />} autoComplete="current-password" />
                </Form.Item>
                <Button className={s.submit} type="primary" size="large" htmlType="submit" block loading={busy}>登录</Button>
              </Form>
            )}
          </section>
        </div>
      </div>
    </main>
  );
}
