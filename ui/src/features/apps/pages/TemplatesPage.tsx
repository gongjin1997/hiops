// 部署模板与运行组（DESIGN.md 7.4，P1）：模板导入导出、产品版本只读另存为、运行组编排与一键启动部署。
import { useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Form, Input, Select } from "antd";
import { Plus, Trash2, Upload } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Time } from "@/components/Display/Display";
import { Field, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  appsKeys,
  createRunGroup,
  executeRunGroup,
  exportTemplate,
  importTemplate,
  saveAsTemplate,
  useRunGroups,
  useTemplates,
  type DeployTemplate,
  type RunGroup,
  type RunGroupMember,
} from "../api";
import { parameterError } from "../parameters";
import { groupPreview, nextMemberKey, removeMember, renameMember } from "../groupGraph";
import { GroupDiagram } from "../sections/GroupDiagram";
import L from "../groupText.json";
import s from "../apps.module.css";

const T = msg.apps.templates;

export function TemplatesPage({ tab = "basic" }: { tab?: "basic" | "run-groups" }) {
  const env = useRequiredEnvId();
  return <EnvironmentTemplates key={env} env={env} tab={tab} />;
}

function EnvironmentTemplates({ env, tab }: { env: string; tab: "basic" | "run-groups" }) {
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const canWrite = perms.has("deploy.template:write");
  const canExec = perms.has("deploy.stack:execute");
  const list = useListState();
  const fileRef = useRef<HTMLInputElement>(null);

  const templates = useTemplates(env);
  const runGroups = useRunGroups(env);

  const [saveAsTarget, setSaveAsTarget] = useState<DeployTemplate | null>(null);
  const [saveAsForm] = Form.useForm<{ name: string; version?: string; description?: string }>();

  const memberRows = useRef<(HTMLDivElement | null)[]>([]);
  const [detailId, setDetailId] = useState<string>();
  const detail = runGroups.data?.find(group => group.id === detailId);
  const [rgOpen, setRgOpen] = useState(false);
  const [rgName, setRgName] = useState("");
  const [rgTried, setRgTried] = useState(false);
  const [rgDesc, setRgDesc] = useState("");
  const [rgMembers, setRgMembers] = useState<RunGroupMember[]>([]);

  const [execTarget, setExecTarget] = useState<RunGroup | null>(null);
  const [execForm] = Form.useForm<{ name?: string; serviceName?: string }>();

  const doSaveAs = useAction(
    (v: { name: string; version?: string; description?: string }) => saveAsTemplate(env, saveAsTarget?.id ?? "", v),
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      errorToast: false,
      onSuccess: (created) => {
        setSaveAsTarget(null);
        navigate(envHref(env, `apps/templates/${enc(created.id)}/edit`));
      },
    },
  );

  const doImport = useAction((tpl: DeployTemplate) => importTemplate(env, tpl), {
    invalidate: [appsKeys.templates(env)],
    success: T.imported,
    errorToast: false,
  });

  const doCreateGroup = useAction(() => createRunGroup(env, { name: rgName.trim(), description: rgDesc.trim(), members: rgMembers }), {
    invalidate: [appsKeys.runGroups(env)],
    success: T.groupCreated,
    onSuccess: () => {
      setRgOpen(false);
      setRgName("");
      setRgDesc("");
      setRgMembers([]);
    },
  });

  const doExecGroup = useAction((v: { name?: string; serviceName?: string }) => executeRunGroup(env, execTarget?.id ?? "", v), {
    invalidate: [appsKeys.stacks(env)],
    success: T.groupExecuted,
    onSuccess: (stack) => {
      setExecTarget(null);
      navigate(envHref(env, `apps/stacks/${enc(stack.id)}`));
    },
  });

  const handleExport = async (tpl: DeployTemplate) => {
    const res = await exportTemplate(env, tpl.id);
    const blob = new Blob([JSON.stringify(res, null, 2)], { type: "application/json;charset=utf-8" });
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${tpl.name}-${tpl.version || "v1"}.json`;
    a.click();
    URL.revokeObjectURL(url);
  };

  const handleImportFile = async (file: File | undefined) => {
    if (!canWrite || !file || doImport.isPending) return;
    doImport.reset();
    try {
      const input = fileRef.current;
      const text = await file.text();
      if (!input || fileRef.current !== input || !input.isConnected) return;
      // 兼容旧 amName / declaredVars / stepParams。导入原始字段，由后端统一校验和规范化。
      const parsed = JSON.parse(text);
      const tpl = parsed?.template ?? parsed;
      if (!tpl || (!tpl.name && !tpl.amName)) {
        void message.error(T.importInvalid);
        return;
      }
      doImport.mutate(tpl);
    } catch {
      void message.error(T.importInvalid);
    } finally {
      if (fileRef.current) fileRef.current.value = "";
    }
  };

  const filteredTemplates = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (templates.data ?? []).filter(
      (r) => !kw || r.name.toLowerCase().includes(kw) || (r.version ?? "").toLowerCase().includes(kw),
    );
  }, [templates.data, list.q]);

  const filteredGroups = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (runGroups.data ?? []).filter((r) => !kw || r.name.toLowerCase().includes(kw));
  }, [runGroups.data, list.q]);

  const tplCols: Column<DeployTemplate>[] = [
    {
      key: "name",
      title: T.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `apps/templates/${enc(r.id)}/edit`)}>{r.name}</NameLink>,
    },
    { key: "ver", title: T.cols.version, width: 112, render: (_, r) => <Mono>{r.version || "1.0.0"}</Mono> },
    {
      key: "src",
      title: T.cols.source,
      width: 132,
      render: (_, r) => <Tag>{r.readOnly || r.sourceVersionId ? T.sourceVersion : T.sourceLocal}</Tag>,
    },
    { key: "steps", title: T.cols.steps, width: 88, align: "right", render: (_, r) => String(r.steps?.length ?? 0) },
    { key: "params", title: T.cols.params, width: 88, align: "right", render: (_, r) => String(r.parameters?.length ?? 0) },
    { key: "upd", title: T.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: T.cols.actions,
      width: 240,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec
              ? { key: "dep", label: T.deploy, onClick: () => navigate(envHref(env, `apps/stacks/new?templateId=${enc(r.id)}`)) }
              : false,
            {
              key: "edit",
              label: r.readOnly || r.sourceVersionId || !canWrite ? T.view : T.edit,
              onClick: () => navigate(envHref(env, `apps/templates/${enc(r.id)}/edit`)),
            },
            canWrite
              ? {
                  key: "saveAs",
                  label: T.saveAs,
                  onClick: () => {
                    doSaveAs.reset();
                    saveAsForm.setFieldsValue({ name: `${r.name}-copy`, version: r.version || "1.0.0", description: r.description ?? "" });
                    setSaveAsTarget(r);
                  },
                }
              : false,
            { key: "exp", label: T.export, onClick: () => void handleExport(r) },
          ]}
        />
      ),
    },
  ];

  const preview = useMemo(() => groupPreview(rgMembers, templates.data ?? []), [rgMembers, templates.data]);
  const groupCols: Column<RunGroup>[] = [
    { key: "name", title: T.groupCols.name, render: (_, r) => (
      <button type="button" className="hi-link" onClick={() => setDetailId(r.id)}>{r.name}</button>
    ) },
    { key: "cnt", title: T.groupCols.members, width: 100, align: "right", render: (_, r) => String(r.members?.length ?? 0) },
    { key: "desc", title: T.groupCols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    { key: "upd", title: T.groupCols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: T.groupCols.actions,
      width: 140,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec
              ? {
                  key: "exec",
                  label: T.execute,
                  onClick: () => {
                    execForm.resetFields();
                    setExecTarget(r);
                  },
                }
              : false,
          ]}
        />
      ),
    },
  ];

  const submitGroup = async () => {
    if (!rgName.trim()) {
      setRgTried(true);
      return;
    }
    if (rgMembers.length === 0 || rgMembers.some((m) => !m.templateId)) {
      void message.error(T.groupNeedMember);
      return;
    }
    const problem = preview.find(col => col.error);
    if (problem) {
      void message.error(problem.label + " · " + problem.error);
      return;
    }
    await doCreateGroup.mutateAsync();
  };

  return (
    <Card fill>
      <CardTabs
        label={T.tabs.basic}
        active={tab}
        items={[
          { key: "basic", label: T.tabs.basic, to: envHref(env, "apps/templates"), count: templates.data?.length },
          { key: "run-groups", label: T.tabs.runGroups, to: envHref(env, "apps/templates/run-groups"), count: runGroups.data?.length },
        ]}
      />

      {tab === "basic" ? (
        <>
          {canWrite && <input
            ref={fileRef}
            type="file"
            accept=".json,application/json"
            className={s.hiddenInput}
            onChange={(e) => void handleImportFile(e.target.files?.[0])}
          />}
          <Toolbar
            search={{ value: list.q, onChange: list.setQ, placeholder: T.search }}
            filtered={list.filtered}
            onReset={list.reset}
            updatedAt={templates.dataUpdatedAt}
            onRefresh={() => void templates.refetch()}
            refreshing={templates.isFetching}
            actions={
              canWrite ? (
                <HStack>
                  <Button icon={<Upload size={15} />} loading={doImport.isPending} onClick={() => fileRef.current?.click()}>
                    {T.import}
                  </Button>
                  <Button type="primary" icon={<Plus size={15} />} onClick={() => navigate(envHref(env, "apps/templates/new"))}>
                    {T.add}
                  </Button>
                </HStack>
              ) : undefined
            }
          />
          {canWrite && !!doImport.error && <Notice type="error" action={<Button size="small"
            onClick={() => doImport.reset()}>{msg.common.close}</Button>}>{parameterError(doImport.error)}</Notice>}
          <DataTable<DeployTemplate>
            columns={tplCols}
            data={filteredTemplates}
            rowKey={(r) => r.id}
            query={templates}
            empty={list.filtered ? { title: T.noMatch } : { title: T.empty, description: T.emptyDesc }}
          />
        </>
      ) : (
        <>
          <Toolbar
            search={{ value: list.q, onChange: list.setQ, placeholder: T.searchGroup }}
            filtered={list.filtered}
            onReset={list.reset}
            updatedAt={runGroups.dataUpdatedAt}
            onRefresh={() => void runGroups.refetch()}
            refreshing={runGroups.isFetching}
            actions={
              canWrite ? (
                <Button
                  type="primary"
                  icon={<Plus size={15} />}
                  onClick={() => {
                    setRgName("");
                    setRgTried(false);
                    setRgDesc("");
                    setRgMembers([{ key: "m1", templateId: templates.data?.[0]?.id ?? "", dependsOn: [] }]);
                    setRgOpen(true);
                  }}
                >
                  {T.addGroup}
                </Button>
              ) : undefined
            }
          />
          <DataTable<RunGroup>
            columns={groupCols}
            data={filteredGroups}
            rowKey={(r) => r.id}
            query={runGroups}
            empty={{ title: T.groupEmpty, description: T.groupEmptyDesc }}
          />
        </>
      )}

      <FormModal
        open={canWrite && saveAsTarget !== null}
        title={saveAsTarget ? T.saveAsTitle(saveAsTarget.name) : ""}
        submitText={T.saveAs}
        submitting={doSaveAs.isPending}
        error={parameterError(doSaveAs.error)}
        onClose={() => setSaveAsTarget(null)}
        onSubmit={() => { if (canWrite && saveAsTarget) saveAsForm.submit(); }}
      >
        <Form form={saveAsForm} layout="vertical" onFinish={v => doSaveAs.mutate(v)}>
          <Form.Item name="name" label={T.saveAsName} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="version" label={T.saveAsVersion}>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={T.saveAsDesc}>
            <Input.TextArea rows={2} />
          </Form.Item>
        </Form>
      </FormModal>

      <FormDrawer open={!!detail} title={detail?.name || L.title} readOnly size={720}
        onClose={() => setDetailId(undefined)} onSubmit={() => setDetailId(undefined)}>
        {detail && <GroupDiagram key={detail.id} columns={groupPreview(detail.members ?? [], templates.data ?? [], true)} />}
      </FormDrawer>
      <FormDrawer
        open={rgOpen}
        title={T.groupTitle}
        size={720}
        submitting={doCreateGroup.isPending}
        onClose={() => setRgOpen(false)}
        onSubmit={() => void submitGroup()}
      >
        <VStack gap={16}>
          <Field label={T.groupName} required error={rgTried && !rgName.trim() ? msg.common.fieldRequired(T.groupName) : undefined}>
            <Input value={rgName} status={rgTried && !rgName.trim() ? "error" : undefined} onChange={(e) => setRgName(e.target.value)} />
          </Field>
          <VStack gap={4}>
            <Label optional>{T.groupDesc}</Label>
            <Input.TextArea rows={2} value={rgDesc} onChange={(e) => setRgDesc(e.target.value)} />
          </VStack>
          <HStack justify="between">
            <Label required>{T.groupMembers}</Label>
            <Button
              size="small"
              icon={<Plus size={14} />}
              onClick={() =>
                setRgMembers((prev) => [...prev, { key: nextMemberKey(prev), templateId: templates.data?.[0]?.id ?? "", dependsOn: [] }])
              }
            >
              {T.groupAddMember}
            </Button>
          </HStack>
          {rgMembers.map((mem, idx) => (
            <div key={idx} ref={el => { memberRows.current[idx] = el; }} className={s.box}>
              <HStack justify="between">
                <Input
                  className={s.selectShort}
                  value={mem.key}
                  placeholder={T.groupMemberKey}
                  onChange={(e) => setRgMembers((prev) => renameMember(prev, idx, e.target.value.trim()))}
                />
                <Select
                  className={s.selectMed}
                  value={mem.templateId || undefined}
                  placeholder={T.groupMemberTemplate}
                  onChange={(tid) => {
                    const tpl = (templates.data ?? []).find((x) => x.id === tid);
                    setRgMembers((prev) => prev.map((x, i) => (i === idx ? { ...x, templateId: tid, name: tpl?.name } : x)));
                  }}
                  options={(templates.data ?? []).map((t) => ({ value: t.id, label: `${t.name} (${t.version || "1.0.0"})` }))}
                />
                <Button
                  size="small"
                  type="text"
                  danger
                  icon={<Trash2 size={14} />}
                  aria-label={msg.common.remove}
                  onClick={() => setRgMembers((prev) => removeMember(prev, idx))}
                />
              </HStack>
              <Select
                mode="multiple"
                placeholder={T.groupMemberDepends}
                value={mem.dependsOn ?? []}
                onChange={(deps) => setRgMembers((prev) => prev.map((x, i) => (i === idx ? { ...x, dependsOn: deps } : x)))}
                options={rgMembers.slice(0, idx).filter(m => !!m.key).map((x) => ({ value: x.key, label: x.key }))}
              />
            </div>
          ))}
          {!!preview.length && <GroupDiagram columns={preview} onSelect={idx => {
            const row = memberRows.current[idx];
            row?.scrollIntoView({ block: "nearest" });
            row?.querySelector("input")?.focus({ preventScroll: true });
          }} />}
        </VStack>
      </FormDrawer>

      <FormModal
        open={execTarget !== null}
        title={execTarget ? T.execGroupTitle(execTarget.name) : ""}
        submitText={T.execute}
        submitting={doExecGroup.isPending}
        onClose={() => setExecTarget(null)}
        onSubmit={async () => {
          const v = await execForm.validateFields();
          await doExecGroup.mutateAsync(v);
        }}
      >
        <Form form={execForm} layout="vertical">
          <Form.Item name="name" label={T.execStackName}>
            <Input />
          </Form.Item>
          <Form.Item name="serviceName" label={T.execServiceName}>
            <Input />
          </Form.Item>
        </Form>
      </FormModal>
    </Card>
  );
}
