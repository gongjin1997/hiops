// 部署模板与运行组（DESIGN.md 7.4，P1）：模板导入导出、产品版本只读另存为、运行组编排与一键启动部署。
import { useRef, useState } from "react";
import { Navigate, useNavigate, useSearchParams } from "react-router";
import { App as AntdApp, Button, Form, Input, Select, Tooltip } from "antd";
import { Plus, Trash2, Upload } from "lucide-react";
import { msg } from "@/i18n";
import { formatNumber } from "@/lib/format";
import D from "./deployCountMessages.json";
import U from "./templateUpdaterMessages.json";
import S from "./templateVisibilityMessages.json";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Field, HStack, Label, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormDrawer, FormModal } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { CardTabs } from "@/components/Tabs/Tabs";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useNavigation, usePermissions } from "@/lib/auth";
import { ErrorState, ForbiddenState } from "@/components/States/States";
import { envHref, productionConfirmMeta, useCurrentEnvironment, useRequiredEnvId } from "@/lib/env";
import { useTemplateLists } from "./templateLists";
import P from "./templateListMessages.json";
import { errorText, useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import {
  appsKeys,
  createRunGroup,
  executeRunGroup,
  importTemplate,
  saveAsTemplate,
  type DeployTemplate,
  type RunGroup,
} from "../api";
import { parameterError } from "../parameters";
import { nextMemberKey, removeMember, renameMember } from "../groupGraph";
import { GroupDiagram } from "../sections/GroupDiagram";
import { useConfirm } from "@/components/Overlay/Confirm";
import { isApiError } from "@/lib/request/errors";
import { blocked, containsCustom } from "../legacySteps/model";
import W from "../legacySteps/messages.json";
import { StoredGroup, useGroupPreview } from "../versions/GroupVersions";
import { MemberTemplate } from "../memberTemplates/MemberTemplate";
import { memberPayload, useMemberPreview, type DraftMember } from "../memberTemplates/draft";
import M from "../memberTemplates/messages.json";
import { TemplateBatchTable } from "../batchExport/BatchTemplateExport";
import { TemplateExportDialog } from "../templateExport/TemplateExportDialog";
import { deployHref, hasCommon, hasRevision, product, useAppId, useIntent, validVersion } from "../versions/requests";
import V from "../versions/messages.json";
import L from "../groupText.json";
import s from "../apps.module.css";

const T = msg.apps.templates;

// 列表投影仅对应当前环境的当前版本。旧响应缺少的值不从历史版或其他行补齐。
type TemplateListRow = DeployTemplate & {
  deployCount?: unknown;
  updatedByName?: unknown;
  visibilityScope?: unknown;
  appId?: string;
  envId?: string;
  currentVersion?: string;
  current?: boolean;
};

function isCurrentVersion(env: string, row: TemplateListRow) {
  return (row.envId === undefined || row.envId === env) &&
    (row.current === undefined || row.current === true) &&
    (row.currentVersion === undefined || row.currentVersion === row.version) &&
    typeof row.version === "string" && validVersion(row.version);
}

// 旧 share 和来源描述的是其他属性。只接受当前列表明确返回的可见范围。
function visibility(env: string, app: string | undefined, row: TemplateListRow) {
  if (row.visibilityScope !== "environment" || !isCurrentVersion(env, row) ||
      (row.appId !== undefined && row.appId !== app)) {
    return <span className="hi-muted">{S.unknown}</span>;
  }
  return <span title={S.description}><Tag>{S.environment}</Tag></span>;
}

// 只接收服务端的显示姓名。Person 在缺姓名时会显示登录名，这里不传账号或创建人。
function currentUpdater(env: string, row: TemplateListRow) {
  const name = typeof row.updatedByName === "string" ? row.updatedByName.trim() : "";
  const internalId = /[a-f\d]{32}|[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}|^\d+$/i;
  if (!isCurrentVersion(env, row) || !/[^\p{White_Space}\p{Cf}]/u.test(name) ||
      /[\p{Cc}\p{Bidi_Control}]/u.test(name) || internalId.test(name)) {
    return <span className="hi-muted">{U.unknown}</span>;
  }
  return <span title={name}><Person name={name} /></span>;
}

function currentDeployCount(env: string, row: TemplateListRow) {
  const { deployCount } = row;
  if (!isCurrentVersion(env, row) || typeof deployCount !== "number" || !Number.isSafeInteger(deployCount) || deployCount < 0) {
    return <span className="hi-muted">{D.unknown}</span>;
  }
  const value = deployCount === 0 ? "0" : formatNumber(deployCount);
  return <span title={value}><Mono>{value}</Mono></span>;
}

export function TemplatesPage({ tab = "basic" }: { tab?: "basic" | "run-groups" }) {
  const env = useRequiredEnvId();
  const app = useAppId(env);
  const nav = useNavigation(env);
  const [previous, setPrevious] = useState(env);
  const [params] = useSearchParams();
  // 环境切换保留查询条件，但原环境的页码不适用。首次访问仍可直接打开分享的页码。
  if (previous !== env) {
    if (params.has("page")) {
      const next = new URLSearchParams(params);
      next.delete("page");
      return <Navigate replace to={{ search: next.toString() }} />;
    }
    setPrevious(env);
  }
  if (nav.error) return <ErrorState error={nav.error} onRetry={() => void nav.refetch()} />;
  if (nav.data?.environmentId !== env) return <ForbiddenState />;
  return <EnvironmentTemplates key={JSON.stringify([env, app, tab])} env={env} tab={tab} />;
}

function EnvironmentTemplates({ env, tab }: { env: string; tab: "basic" | "run-groups" }) {
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const confirm = useConfirm();
  const current = useCurrentEnvironment().env;
  const prod = productionConfirmMeta(current, env);
  const copyIntent = useIntent();
  const groupIntent = useIntent();
  const execIntent = useIntent();
  const canExport = !perms.error && perms.has("deploy.template:read");
  const canWrite = !perms.error && perms.has("deploy.template:write");
  const canExec = !perms.error && perms.has("deploy.stack:execute");
  const { templates, groups, list, search, pagination, denied, limited } = useTemplateLists(env, current?.appId, tab === "basic", canWrite);
  const fileRef = useRef<HTMLInputElement>(null);

  const [exportTarget, setExportTarget] = useState<DeployTemplate>();
  const [saveAsTarget, setSaveAsTarget] = useState<DeployTemplate | null>(null);
  const [saveAsForm] = Form.useForm<{ name: string; version?: string; description?: string }>();

  const memberRows = useRef<(HTMLDivElement | null)[]>([]);
  const [detailId, setDetailId] = useState<string>();
  const detail = groups.data?.items.find(group => group.id === detailId);
  const [rgOpen, setRgOpen] = useState(false);
  const [rgName, setRgName] = useState("");
  const [rgTried, setRgTried] = useState(false);
  const [rgDesc, setRgDesc] = useState("");
  const [rgMembers, setRgMembers] = useState<DraftMember[]>([]);

  const [execTarget, setExecTarget] = useState<RunGroup | null>(null);
  const stored = useGroupPreview(env, canExec ? execTarget?.members ?? [] : [], true);
  const groupLocked = stored.loading || stored.invalid || !execTarget?.members?.length;
  const [execForm] = Form.useForm<{ name?: string; serviceName?: string }>();

  const doSaveAs = useAction(
    async (v: { name: string; version?: string; description?: string }) => {
      if (!canWrite || !saveAsTarget?.version || !hasRevision(saveAsTarget.revision) || hasCommon(saveAsTarget.steps) || containsCustom(saveAsTarget.steps))
        throw new Error(V.unverified);
      const { id, version, revision } = saveAsTarget;
      const saved = await saveAsTemplate(env, id, v, { version, revision }, copyIntent.key(env, id, version, revision, v));
      if (!saved?.id || saved.id === id || product(saved)) throw new Error(V.invalidResponse);
      return saved;
    },
    {
      invalidate: [appsKeys.templates(env)],
      success: T.savedAs,
      errorToast: false,
      onSuccess: (created) => {
        copyIntent.reset();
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

  const doCreateGroup = useAction(async () => {
    const body = { name: rgName.trim(), description: rgDesc.trim(), members: rgMembers.map(memberPayload) };
    const group = await createRunGroup(env, body, groupIntent.key(env, body));
    if (!group?.id) throw new Error(V.invalidResponse);
    return group;
  }, {
    errorToast: false,
    invalidate: [appsKeys.runGroups(env), ...rgMembers.map(m => appsKeys.template(env, m.templateId))],
    success: T.groupCreated,
    onSuccess: () => {
      groupIntent.reset();
      setRgOpen(false);
      setRgName("");
      setRgDesc("");
      setRgMembers([]);
    },
  });

  const doExecGroup = useAction(async (v: { name?: string; serviceName?: string; confirmEnvironment?: string }) => {
    if (!canExec || !execTarget?.id || groupLocked) throw new Error(V.unavailable);
    const result = await executeRunGroup(env, execTarget.id, v, execIntent.key(env, execTarget.id, v));
    if (!result?.id) throw new Error(V.invalidResponse);
    return result;
  }, {
    invalidate: [appsKeys.stacks(env), ...(execTarget?.members ?? []).map(m => appsKeys.template(env, m.templateId))],
    success: V.accepted,
    errorToast: false,
    onSuccess: (stack) => {
      execIntent.reset();
      setExecTarget(null);
      navigate(envHref(env, `apps/stacks/${enc(stack.id)}`));
    },
  });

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
      if (!tpl || (!tpl.name && !tpl.amName) || (Array.isArray(tpl.steps) && containsCustom(tpl.steps))) {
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

  const rangeHint = limited && (
    <Notice action={list.page > 1 && <Button size="small" onClick={() => list.setPage(1)}>{P.first}</Button>}>
      {list.filtered ? P.limitedSearch : P.limited}
    </Notice>
  );
  const tplCols: Column<DeployTemplate>[] = [
    {
      key: "name",
      title: T.cols.name,
      render: (_, r) => <NameLink to={envHref(env, `apps/templates/${enc(r.id)}/edit`)}>{r.name}</NameLink>,
    },
    { key: "ver", title: V.current + T.cols.version, width: 100, priority: 1, render: (_, r) => <Mono>{r.version || msg.common.empty}</Mono> },
    {
      key: "visibilityScope",
      title: <Tooltip trigger={["hover", "focus"]} title={S.environment + " · " + S.description}>
        <span tabIndex={0}>{S.title}</span>
      </Tooltip>,
      width: 100, priority: 1,
      render: (_, row) => visibility(env, current?.appId, row),
    },
    {
      key: "src",
      title: T.cols.source,
      width: 140,
      render: (_, r) => <Tag>{r.readOnly || r.sourceVersionId ? T.sourceVersion : T.sourceLocal}</Tag>,
    },
    { key: "steps", title: T.cols.steps, width: 80, priority: 1, align: "right", render: (_, r) => String(r.steps?.length ?? 0) },
    {
      key: "deployCount", title: <span title={D.scope}>{V.count}</span>,
      align: "right", width: 100, priority: 1,
      render: (_, row) => currentDeployCount(env, row),
    },
    { key: "params", title: T.cols.params, width: 88, align: "right", render: (_, r) => String(r.parameters?.length ?? 0) },
    { key: "updatedByName", title: U.title, width: 120, priority: 1,
      render: (_, row) => currentUpdater(env, row) },
    { key: "upd", title: T.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, priority: 1, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: T.cols.actions,
      width: 160,
      render: (_, r) => (
        <RowActions
          actions={[
            canExec && r.version && !hasCommon(r.steps) && !blocked(r.steps ?? [])
              ? { key: "dep", label: T.deploy, onClick: () => navigate(deployHref(env, r.id, r.version)) }
              : false,
            {
              key: "edit",
              label: r.readOnly || r.sourceVersionId || !canWrite ? T.view : T.edit,
              onClick: () => navigate(envHref(env, `apps/templates/${enc(r.id)}/edit`)),
            },
            canWrite && !!r.version && hasRevision(r.revision) && !hasCommon(r.steps) && !containsCustom(r.steps)
              ? {
                  key: "saveAs",
                  label: T.saveAs,
                  onClick: () => {
                    doSaveAs.reset();
                    saveAsForm.setFieldsValue({ name: `${r.name}-copy`, version: r.version, description: r.description ?? "" });
                    setSaveAsTarget(r);
                  },
                }
              : false,
            canExport && { key: "exp", label: T.export, onClick: () => setExportTarget(r) },
          ]}
        />
      ),
    },
  ];

  const preview = useMemberPreview(env, rgOpen && canWrite ? rgMembers : []);
  const initial = templates.data?.items[0];
  const newMember = (key: string) => ({ key, templateId: initial?.id ?? "", label: initial?.name, dependsOn: [] });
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
                    doExecGroup.reset();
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

  const submitGroup = () => {
    if (!canWrite || doCreateGroup.isPending) return;
    if (!rgName.trim()) {
      setRgTried(true);
      return;
    }
    if (rgMembers.length === 0 || rgMembers.some((m) => !m.templateId)) {
      void message.error(T.groupNeedMember);
      return;
    }
    if (!canWrite || preview.loading || preview.invalid || rgMembers.some(m => !m.templateVersion || !m.revision)) {
      void message.error(preview.loading ? V.loading : V.readFailed);
      return;
    }
    const problem = preview.columns.find(col => col.error);
    if (problem) {
      void message.error(problem.label + " · " + problem.error);
      return;
    }
    doCreateGroup.mutate();
  };

  return (
    <Card fill>
      <CardTabs
        label={T.tabs.basic}
        active={tab}
        items={[
          { key: "basic", label: T.tabs.basic, to: envHref(env, "apps/templates"), count: denied ? undefined : templates.data?.tabTotal },
          { key: "run-groups", label: T.tabs.runGroups, to: envHref(env, "apps/templates/run-groups"), count: denied ? undefined : groups.data?.tabTotal },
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
            search={{ ...search, placeholder: T.search }}
            filtered={list.filtered}
            onReset={list.reset}
            updatedAt={templates.query.dataUpdatedAt}
            onRefresh={() => void templates.query.refetch()}
            refreshing={templates.query.isFetching}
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
          {rangeHint}
          <TemplateBatchTable
            key={JSON.stringify([list.q, list.page, list.pageSize, canExport, templates.query.dataUpdatedAt])}
            {...pagination}
            env={env}
            allowed={canExport}
            columns={tplCols}
            data={templates.data?.items}
            rowKey={(r) => r.id}
            query={templates.query}
            noMatch={list.filtered && { title: T.noMatch, onClear: list.reset }}
            empty={{ title: T.empty, description: T.emptyDesc }}
          />
        </>
      ) : (
        <>
          <Toolbar
            search={{ ...search, placeholder: T.searchGroup }}
            filtered={list.filtered}
            onReset={list.reset}
            updatedAt={groups.query.dataUpdatedAt}
            onRefresh={() => void groups.query.refetch()}
            refreshing={groups.query.isFetching}
            actions={
              canWrite ? (
                <Button
                  type="primary"
                  icon={<Plus size={15} />}
                  onClick={() => {
                    setRgName("");
                    setRgTried(false);
                    setRgDesc("");
                    doCreateGroup.reset();
                    setRgMembers([newMember("m1")]);
                    setRgOpen(true);
                  }}
                >
                  {T.addGroup}
                </Button>
              ) : undefined
            }
          />
          {rangeHint}
          <DataTable<RunGroup>
            key={JSON.stringify([list.q, list.page, list.pageSize])}
            {...pagination}
            columns={groupCols}
            data={groups.data?.items}
            rowKey={(r) => r.id}
            query={groups.query}
            noMatch={list.filtered && { title: P.noGroups, onClear: list.reset }}
            empty={{ title: T.groupEmpty, description: T.groupEmptyDesc }}
          />
        </>
      )}

      {tab === "basic" && canExport && exportTarget && templates.data?.items.includes(exportTarget) && (
        <TemplateExportDialog key={exportTarget.id} env={env} template={exportTarget} onClose={() => setExportTarget(undefined)} />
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
        <Form form={saveAsForm} layout="vertical" disabled={doSaveAs.isPending}
          onFinish={v => { if (!doSaveAs.isPending) doSaveAs.mutate(v); }}>
          <Form.Item name="name" label={T.saveAsName} rules={[{ required: true, whitespace: true },
            { validator: (_, v?: string) => v?.trim() === saveAsTarget?.name.trim() ? Promise.reject(new Error(V.nameRequired)) : Promise.resolve() }]}>
            <Input />
          </Form.Item>
          <Form.Item name="version" label={T.saveAsVersion}
            rules={[{ validator: (_, value?: string) => !value || validVersion(value) ? Promise.resolve() : Promise.reject(new Error(V.invalid)) }]}>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={T.saveAsDesc}>
            <Input.TextArea rows={2} />
          </Form.Item>
        </Form>
      </FormModal>

      <FormDrawer open={!!detail} title={detail?.name || L.title} readOnly size={720}
        onClose={() => setDetailId(undefined)} onSubmit={() => setDetailId(undefined)}>
        {detail && <StoredGroup key={detail.id} env={env} members={detail.members ?? []} />}
      </FormDrawer>
      <FormDrawer
        open={rgOpen && canWrite}
        error={doCreateGroup.error ? errorText(doCreateGroup.error) : undefined}
        title={T.groupTitle}
        size={720}
        submitting={doCreateGroup.isPending}
        onClose={() => setRgOpen(false)}
        onSubmit={() => void submitGroup()}
      >
        <VStack gap={16} inert={doCreateGroup.isPending}>
          <Notice>{V.groupRule}</Notice>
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
                setRgMembers((prev) => [...prev, newMember(nextMemberKey(prev))])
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
                {rgOpen && canWrite && <MemberTemplate env={env} member={mem} key={mem.templateId}
                  onChange={value => setRgMembers(prev => prev.map((m, i) =>
                    i === idx && m.templateId === mem.templateId
                      ? { ...value, key: m.key, dependsOn: m.dependsOn } : m))} />}
                <Button
                  size="small"
                  type="text"
                  danger
                  icon={<Trash2 size={14} />}
                  aria-label={msg.common.remove}
                  onClick={() => setRgMembers((prev) => removeMember(prev, idx))}
                />
              </HStack>
              {isApiError(doCreateGroup.error) && doCreateGroup.error.fieldErrors.filter(f => f.field.startsWith("members[" + idx + "]"))
                .map(f => <Notice type="error" key={f.field}>{f.message}</Notice>)}
              <Select
                mode="multiple"
                placeholder={T.groupMemberDepends}
                value={mem.dependsOn ?? []}
                onChange={(deps) => setRgMembers((prev) => prev.map((x, i) => (i === idx ? { ...x, dependsOn: deps } : x)))}
                options={rgMembers.slice(0, idx).filter(m => !!m.key).map((x) => ({ value: x.key, label: x.key }))}
              />
            </div>
          ))}
          {preview.changed && <Notice type="error">{M.changed}</Notice>}
          {preview.loading ? <Notice>{V.loading}</Notice> : !!preview.columns.length && <GroupDiagram columns={preview.columns} onSelect={idx => {
            const row = memberRows.current[idx];
            row?.scrollIntoView({ block: "nearest" });
            row?.querySelector("input")?.focus({ preventScroll: true });
          }} />}
        </VStack>
      </FormDrawer>

      <FormModal
        open={canExec && execTarget !== null}
        readOnly={groupLocked}
        error={doExecGroup.error ? errorText(doExecGroup.error) : undefined}
        title={execTarget ? T.execGroupTitle(execTarget.name) : ""}
        submitText={T.execute}
        submitting={doExecGroup.isPending}
        onClose={() => setExecTarget(null)}
        onSubmit={() => execForm.submit()}
      >
        {execTarget && <>
          <Notice>{V.groupRule}</Notice>
          {stored.loading ? <Notice>{V.loading}</Notice> : <>
            {groupLocked && <Notice type="warning">{W.group}</Notice>}
            <GroupDiagram columns={stored.columns} />
          </>}
        </>}
        <Form form={execForm} layout="vertical" disabled={groupLocked || doExecGroup.isPending} onFinish={async v => {
          if (!canExec || groupLocked || doExecGroup.isPending || !execTarget) return;
          if (prod.isProd && !await confirm({ title: T.execGroupTitle(execTarget.name),
            content: V.groupRule, okText: T.execute, ...prod.confirmProps })) return;
          doExecGroup.mutate({ ...v, confirmEnvironment: prod.confirmEnvironment });
        }}>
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
