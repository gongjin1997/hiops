// 用户管理（用户、用户组、服务账号）与角色权限（P6-15，DESIGN.md 7.17）。
import React, { useState } from "react";
import {
  Button,
  DataTable,
  FormField,
  Input,
  Modal,
  OneTimeSecret,
  PageCard,
  StatusDot,
  Switch,
  Tabs,
  Tag,
  Toolbar,
  useToast,
} from "../../components";
import { api } from "../../lib/request/client";
import { useQuery } from "../../lib/query";
import { normalizeList } from "../../lib/format";

export function UsersPage() {
  const toast = useToast();
  const [tab, setTab] = useState("users"); // users | groups | service-accounts
  const [userOpen, setUserOpen] = useState(false);
  const [userForm, setUserForm] = useState({ username: "", name: "", isAdmin: false });
  const [oneTime, setOneTime] = useState(null);
  const [groupOpen, setGroupOpen] = useState(false);
  const [groupName, setGroupName] = useState("");
  const [saOpen, setSaOpen] = useState(false);
  const [saName, setSaName] = useState("");

  const usersQ = useQuery(["sys-users"], () => api.get("/accounts"), { enabled: tab === "users" });
  const groupsQ = useQuery(["sys-groups"], () => api.get("/system/groups"), { enabled: tab === "groups" });
  const saQ = useQuery(["sys-sa"], () => api.get("/system/service-accounts"), { enabled: tab === "service-accounts" });

  return (
    <PageCard>
      <Tabs
        activeKey={tab}
        onChange={setTab}
        items={[
          { key: "users", label: "用户" },
          { key: "groups", label: "用户组" },
          { key: "service-accounts", label: "服务账号" },
        ]}
      />
      {oneTime ? (
        <div style={{ padding: "12px 24px 0" }}>
          <OneTimeSecret title={oneTime.title} secret={oneTime.secret} expiresAt={oneTime.expiresAt} onClose={() => setOneTime(null)} />
        </div>
      ) : null}

      {tab === "users" ? (
        <>
          <Toolbar updatedAt={usersQ.updatedAt} onRefresh={usersQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setUserOpen(true)}>开通账号</Button>} />
          <DataTable
            loading={usersQ.loading}
            error={usersQ.error}
            onRetry={usersQ.refetch}
            rows={normalizeList(usersQ.data)}
            emptyTitle="暂无平台用户"
            columns={[
              { key: "username", title: "登录名", mono: true, render: (r) => <span className="name">{r.username}</span> },
              { key: "name", title: "姓名" },
              { key: "isAdmin", title: "平台角色", render: (r) => <Tag tone={r.isAdmin ? "info" : "neutral"}>{r.isAdmin ? "平台管理员" : "成员"}</Tag> },
              { key: "status", title: "状态", render: (r) => <StatusDot status={r.status || "active"} /> },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <div className="actions">
                    <Button variant="link" onClick={async () => {
                      try {
                        const res = await api.post(`/accounts/${encodeURIComponent(r.id)}/credential`, {});
                        setOneTime({ title: `${r.username} 的一次性激活码`, secret: res.code, expiresAt: res.expiresAt });
                      } catch (err) { toast.error(err.message); }
                    }}>签发一次性码</Button>
                    <Button variant="link" onClick={async () => {
                      try {
                        await api.post(`/accounts/${encodeURIComponent(r.id)}/unlock`, {});
                        toast.success("已解锁账号");
                        usersQ.refetch();
                      } catch (err) { toast.error(err.message); }
                    }}>解锁</Button>
                  </div>
                ),
              },
            ]}
          />
        </>
      ) : tab === "groups" ? (
        <>
          <Toolbar updatedAt={groupsQ.updatedAt} onRefresh={groupsQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setGroupOpen(true)}>新建用户组</Button>} />
          <DataTable
            loading={groupsQ.loading}
            rows={normalizeList(groupsQ.data)}
            emptyTitle="暂无用户组"
            columns={[
              { key: "name", title: "用户组名称", render: (r) => <span className="name">{r.name}</span> },
              { key: "description", title: "说明" },
            ]}
          />
        </>
      ) : (
        <>
          <Toolbar updatedAt={saQ.updatedAt} onRefresh={saQ.refetch} right={<Button variant="primary" icon="plus" onClick={() => setSaOpen(true)}>新建服务账号</Button>} />
          <DataTable
            loading={saQ.loading}
            rows={normalizeList(saQ.data)}
            emptyTitle="暂无服务账号"
            columns={[
              { key: "name", title: "服务账号名", render: (r) => <span className="name">{r.name}</span> },
              { key: "id", title: "账号 ID", mono: true },
              {
                key: "actions",
                title: "操作",
                render: (r) => (
                  <Button variant="link" onClick={async () => {
                    try {
                      const res = await api.post(`/system/service-accounts/${encodeURIComponent(r.id)}/tokens`, { name: "api-token", expiresInDays: 90 });
                      setOneTime({ title: `服务账号令牌 · ${r.name}`, secret: res.token || res.secret, expiresAt: res.expiresAt });
                    } catch (err) { toast.error(err.message); }
                  }}>签发令牌</Button>
                ),
              },
            ]}
          />
        </>
      )}

      <Modal open={userOpen} title="开通平台账号" onClose={() => setUserOpen(false)} footer={<><Button onClick={() => setUserOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          const res = await api.post("/accounts", userForm);
          setUserOpen(false);
          setUserForm({ username: "", name: "", isAdmin: false });
          if (res?.code) setOneTime({ title: `${userForm.username} 的一次性激活码`, secret: res.code, expiresAt: res.expiresAt });
          usersQ.refetch();
          toast.success("账号已开通");
        } catch (err) { toast.error(err.message); }
      }}>开通</Button></>}>
        <FormField label="登录名" required><Input value={userForm.username} onChange={(e) => setUserForm({ ...userForm, username: e.target.value })} /></FormField>
        <FormField label="显示姓名" required><Input value={userForm.name} onChange={(e) => setUserForm({ ...userForm, name: e.target.value })} /></FormField>
        <FormField label="平台管理员"><Switch checked={userForm.isAdmin} onChange={(v) => setUserForm({ ...userForm, isAdmin: v })} label="授予平台管理员角色" /></FormField>
      </Modal>

      <Modal open={groupOpen} size="sm" title="新建用户组" onClose={() => setGroupOpen(false)} footer={<><Button onClick={() => setGroupOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post("/system/groups", { name: groupName.trim() });
          setGroupOpen(false);
          setGroupName("");
          groupsQ.refetch();
          toast.success("用户组已创建");
        } catch (err) { toast.error(err.message); }
      }}>创建</Button></>}>
        <FormField label="用户组名称" required><Input value={groupName} onChange={(e) => setGroupName(e.target.value)} /></FormField>
      </Modal>

      <Modal open={saOpen} size="sm" title="新建服务账号" onClose={() => setSaOpen(false)} footer={<><Button onClick={() => setSaOpen(false)}>取消</Button><Button variant="primary" onClick={async () => {
        try {
          await api.post("/system/service-accounts", { name: saName.trim() });
          setSaOpen(false);
          setSaName("");
          saQ.refetch();
          toast.success("服务账号已创建");
        } catch (err) { toast.error(err.message); }
      }}>创建</Button></>}>
        <FormField label="服务账号名称" required><Input value={saName} onChange={(e) => setSaName(e.target.value)} /></FormField>
      </Modal>
    </PageCard>
  );
}

export function RolesPage() {
  const rolesQ = useQuery(["sys-roles"], () => api.get("/system/roles"));
  const permsQ = useQuery(["sys-perms"], () => api.get("/system/permissions"));
  const [tab, setTab] = useState("roles");

  return (
    <PageCard>
      <Tabs activeKey={tab} onChange={setTab} items={[{ key: "roles", label: "角色列表" }, { key: "perms", label: "权限项字典" }]} />
      <Toolbar updatedAt={rolesQ.updatedAt} onRefresh={() => { rolesQ.refetch(); permsQ.refetch(); }} />
      {tab === "roles" ? (
        <DataTable
          loading={rolesQ.loading}
          error={rolesQ.error}
          onRetry={rolesQ.refetch}
          rows={normalizeList(rolesQ.data)}
          emptyTitle="暂无角色"
          columns={[
            { key: "name", title: "角色名称", render: (r) => <span className="name">{r.name || r.id}</span> },
            { key: "id", title: "角色编码", mono: true },
            { key: "scope", title: "作用域", render: (r) => <Tag tone={r.scope === "platform" ? "info" : "neutral"}>{r.scope}</Tag> },
            { key: "builtin", title: "类型", render: (r) => <Tag>{r.builtin ? "内置角色" : "自定义"}</Tag> },
          ]}
        />
      ) : (
        <DataTable
          loading={permsQ.loading}
          rows={normalizeList(permsQ.data)}
          emptyTitle="暂无权限项"
          columns={[
            { key: "code", title: "权限编码", mono: true, render: (r) => r.code || r },
            { key: "scope", title: "作用域", render: (r) => <Tag>{r.scope || "—"}</Tag> },
            { key: "description", title: "说明", render: (r) => r.description || r.name || "—" },
          ]}
        />
      )}
    </PageCard>
  );
}
