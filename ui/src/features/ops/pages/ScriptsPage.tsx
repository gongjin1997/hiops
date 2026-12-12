// 脚本仓库（DESIGN.md 7.10，P1）：管理 Shell/Python 运维脚本（使用 CodeEditor，R1 允许范围），支持提交登记、确认登记、停用与跳转执行。
import { useMemo, useState } from "react";
import { useNavigate } from "react-router";
import { Button, Input, Select } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { CodeEditor } from "@/components/Code/Code";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { CopyText, Mono, Time } from "@/components/Display/Display";
import { Field, Grid, Label, VStack } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  approveOpsScript,
  opsKeys,
  revokeOpsScript,
  saveOpsScript,
  submitOpsScript,
  useExecutionAccounts,
  useOpsScripts,
  type OpsScript,
} from "../api";
import { scriptCodeLanguage, scriptStatusTone } from "../util";

const S = msg.ops.scripts;
const ST = msg.ops.scriptStatus;

export function ScriptsPage() {
  const env = useRequiredEnvId();
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const confirm = useConfirm();
  const list = useListState({ filterKeys: ["status"] });

  const canWrite = perms.has("ops.script:write");
  const canApprove = perms.has("ops.script:approve");
  const canExec = perms.has("ops.command:execute");

  const query = useOpsScripts(env);
  const accounts = useExecutionAccounts(env);

  const [editing, setEditing] = useState<OpsScript | "new" | null>(null);
  const [tried, setTried] = useState(false);
  const [name, setName] = useState("");
  const [desc, setDesc] = useState("");
  const [type, setType] = useState("shell");
  const [execUser, setExecUser] = useState("");
  const [content, setContent] = useState("");

  const save = useAction(
    () =>
      saveOpsScript(env, editing && editing !== "new" ? editing.id : undefined, {
        scriptName: name.trim(),
        scriptDesc: desc.trim(),
        type,
        content,
        executeUser: execUser,
        grade: "normal",
        paramRules: {},
        outputs: [],
      }),
    {
      invalidate: [opsKeys.scripts(env)],
      success: S.saved,
      onSuccess: () => setEditing(null),
    },
  );

  const submit = useAction((id: string) => submitOpsScript(env, id), {
    invalidate: [opsKeys.scripts(env)],
    success: S.submitted,
  });
  const approve = useAction(({ id, sha256 }: { id: string; sha256: string }) => approveOpsScript(env, id, sha256), {
    invalidate: [opsKeys.scripts(env)],
    success: S.approved,
  });
  const revoke = useAction((id: string) => revokeOpsScript(env, id), {
    invalidate: [opsKeys.scripts(env)],
    success: S.revoked,
  });

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter((r) => {
      if (list.filters.status && r.status !== list.filters.status) return false;
      if (!kw) return true;
      return r.scriptName.toLowerCase().includes(kw) || (r.scriptDesc ?? "").toLowerCase().includes(kw);
    });
  }, [query.data, list.q, list.filters.status]);

  const openNew = () => {
    setName("");
    setDesc("");
    setType("shell");
    setExecUser("");
    setContent("#!/usr/bin/env bash\nset -euo pipefail\n");
    setTried(false);
    setEditing("new");
  };

  const openEdit = (r: OpsScript) => {
    setName(r.scriptName);
    setDesc(r.scriptDesc ?? "");
    setType(r.type || "shell");
    setExecUser(r.executeUser ?? "");
    setContent(r.content ?? "");
    setTried(false);
    setEditing(r);
  };

  const cols: Column<OpsScript>[] = [
    { key: "name", title: S.cols.name, dataIndex: "scriptName", ellipsis: true },
    { key: "type", title: S.cols.type, width: 96, render: (_, r) => <Tag>{S.types[r.type] ?? r.type}</Tag> },
    { key: "sha", title: S.cols.digest, width: 168, render: (_, r) => <CopyText value={r.sha256} /> },
    { key: "user", title: S.cols.execUser, width: 120, render: (_, r) => (r.executeUser ? <Mono>{r.executeUser}</Mono> : msg.common.empty) },
    {
      key: "st",
      title: S.cols.status,
      width: 112,
      render: (_, r) => <StatusDot tone={scriptStatusTone(r.status)}>{ST[r.status] ?? r.statusLabel ?? r.status}</StatusDot>,
    },
    { key: "upd", title: S.cols.updatedAt, width: 176, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: S.cols.actions,
      width: 260,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec && r.status === "approved"
              ? { key: "run", label: S.run, onClick: () => navigate(envHref(env, `ops/commands?scriptId=${enc(r.id)}`)) }
              : false,
            canWrite ? { key: "edit", label: S.edit, onClick: () => openEdit(r) } : false,
            canWrite && (r.status === "draft" || r.status === "unconfirmed")
              ? { key: "sub", label: S.submit, onClick: () => void submit.mutateAsync(r.id) }
              : false,
            canApprove && r.status !== "approved"
              ? {
                  key: "app",
                  label: S.approve,
                  onClick: () =>
                    void confirm({
                      title: S.approveTitle(r.scriptName),
                      content: S.approveBody,
                      okText: S.approve,
                      onOk: () => approve.mutateAsync({ id: r.id, sha256: r.sha256 }),
                    }),
                }
              : false,
            canApprove && r.status === "approved"
              ? {
                  key: "rev",
                  label: S.revoke,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: S.revokeTitle(r.scriptName),
                      content: S.revokeBody,
                      okText: S.revoke,
                      danger: true,
                      onOk: () => revoke.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: S.search }}
        filters={[
          {
            key: "status",
            label: S.status,
            value: list.filters.status,
            onChange: (v) => list.setFilter("status", v),
            options: Object.entries(ST).map(([value, label]) => ({ value, label })),
          },
        ]}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite ? (
            <Button type="primary" icon={<Plus size={15} />} onClick={openNew}>
              {S.add}
            </Button>
          ) : undefined
        }
      />
      <DataTable<OpsScript>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: S.noMatch } : { title: S.empty, description: S.emptyDesc }}
      />

      <FormDrawer
        open={editing !== null}
        title={editing === "new" ? S.addTitle : editing ? S.editTitle(editing.scriptName) : ""}
        size={720}
        submitting={save.isPending}
        onClose={() => setEditing(null)}
        onSubmit={() => {
          if (!name.trim() || !content.trim()) {
            setTried(true);
            return;
          }
          void save.mutateAsync();
        }}
      >
        <VStack gap={16}>
          <Grid cols={2}>
            <Field label={S.name} required error={tried && !name.trim() ? msg.common.fieldRequired(S.name) : undefined}>
              <Input value={name} status={tried && !name.trim() ? "error" : undefined} onChange={(e) => setName(e.target.value)} />
            </Field>
            <VStack gap={4}>
              <Label>{S.type}</Label>
              <Select
                value={type}
                onChange={setType}
                options={Object.entries(S.types).map(([value, label]) => ({ value, label }))}
              />
            </VStack>
          </Grid>
          <Grid cols={2}>
            <VStack gap={4}>
              <Label>{S.execUser}</Label>
              <Select
                allowClear
                showSearch
                optionFilterProp="label"
                value={execUser || undefined}
                onChange={(v) => setExecUser(v ?? "")}
                options={(accounts.data ?? []).map((a) => ({ value: a.username, label: `${a.name} (${a.username})` }))}
              />
            </VStack>
            <VStack gap={4}>
              <Label>{S.description}</Label>
              <Input value={desc} onChange={(e) => setDesc(e.target.value)} />
            </VStack>
          </Grid>
          <Field label={S.content} required error={tried && !content.trim() ? msg.common.fieldRequired(S.content) : undefined}>
            <CodeEditor
              value={content}
              onChange={setContent}
              language={scriptCodeLanguage(type)}
              ariaLabel={S.content}
              minHeight={320}
            />
          </Field>
        </VStack>
      </FormDrawer>
    </Card>
  );
}
