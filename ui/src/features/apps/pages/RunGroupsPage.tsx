// 运行分组（docs/design/页面设计.md 7.4，P1，D51）：把几个部署模板的指定版本编在一起，作为一次组合执行启动。
// 应用部署下的独立菜单；新建运行组的每个成员是一组可增删的字段（FormGroup），不画框。
import { useRef, useState } from "react";
import { useNavigate } from "react-router";
import { App as AntdApp, Button, Col, Flex, Form, Input, Row, Select } from "antd";
import { Plus, Trash2 } from "lucide-react";
import { msg } from "@/i18n";
import { usePermissions } from "@/lib/auth";
import { envHref, productionConfirmMeta, useCurrentEnvironment } from "@/lib/env";
import { errorText, useAction } from "@/lib/query/action";
import { labelOf } from "@/lib/status";
import { enc } from "@/lib/request/client";
import { isApiError } from "@/lib/request/errors";
import { appsKeys, createRunGroup, executeRunGroup, type RunGroup } from "../api";
import { mergeGroupParameters, paramKind, stackValues, type Override } from "../parameters";
import PM from "../parameterMessages.json";
import { StackParameterRow, ValueHint } from "../sections/ParameterFields";
import { nextMemberKey, removeMember, renameMember } from "../groupGraph";
import { GroupDiagram } from "../sections/GroupDiagram";
import W from "../legacySteps/messages.json";
import { StoredGroup, useGroupPreview } from "../versions/GroupVersions";
import { MemberTemplate } from "../memberTemplates/MemberTemplate";
import { memberPayload, useMemberPreview, type DraftMember } from "../memberTemplates/draft";
import M from "../memberTemplates/messages.json";
import { useIntent } from "../versions/requests";
import V from "../versions/messages.json";
import L from "../groupText.json";
import { EnvironmentGate } from "./EnvironmentGate";
import { useTemplateLists } from "./templateLists";
import P from "./templateListMessages.json";
import {
  DataTable, Field, FormDrawer, FormGroup, FormSection, Hint, IconButton, NameLink, Notice, RowActions, Time, TIME_WIDTH, useConfirm, type Column,
} from "@/foundation";

const T = msg.apps.templates;
const S = msg.apps.stacks.createPage;
const PT = msg.apps.editor.params.types;

export function RunGroupsPage() {
  return <EnvironmentGate>{(env, app) => <EnvironmentRunGroups key={JSON.stringify([env, app])} env={env} />}</EnvironmentGate>;
}

function EnvironmentRunGroups({ env }: { env: string }) {
  const navigate = useNavigate();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const confirm = useConfirm();
  const current = useCurrentEnvironment().env;
  const prod = productionConfirmMeta(current, env);
  const groupIntent = useIntent();
  const execIntent = useIntent();
  const canWrite = !perms.error && perms.has("deploy.template:write");
  const canExec = !perms.error && perms.has("deploy.stack:execute");
  const { templates, groups, list, search, pagination, limited } = useTemplateLists(env, current?.appId, "run-groups", canWrite);

  const panel = useRef<HTMLDivElement>(null);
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
  // 启动参数：合并成员模板声明的参数（与服务端同一规则），只提交手动填写的值。
  const [overrides, setOverrides] = useState(new Map<string, Override>());
  const [execTried, setExecTried] = useState(false);
  const { params: groupParams, conflicts } = mergeGroupParameters(stored.members);
  const { rows: paramRows, inputs } = stackValues(groupParams, overrides);
  const missingRequired = paramRows.filter(r => r.param.required && r.missing);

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

  const doExecGroup = useAction(async (v: { name?: string; serviceName?: string; confirmEnvironment?: string; parameters?: Record<string, string> }) => {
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

  const rangeHint = limited && (
    <Notice action={list.page > 1 && <Button size="small" onClick={() => list.setPage(1)}>{P.first}</Button>}>
      {list.filtered ? P.limitedSearch : P.limited}
    </Notice>
  );

  const execErrors = isApiError(doExecGroup.error) ? doExecGroup.error.fieldErrors : [];
  const preview = useMemberPreview(env, rgOpen && canWrite ? rgMembers : []);
  const initial = templates.data?.items[0];
  const newMember = (key: string) => ({ key, templateId: initial?.id ?? "", label: initial?.name, dependsOn: [] });
  const cols: Column<RunGroup>[] = [
    { key: "name", title: T.groupCols.name, render: (_, r) => (
      <NameLink onClick={() => setDetailId(r.id)}>{r.name}</NameLink>
    ) },
    { key: "cnt", title: T.groupCols.members, width: 100, align: "right", render: (_, r) => String(r.members?.length ?? 0) },
    { key: "desc", title: T.groupCols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    { key: "upd", title: T.groupCols.updatedAt, width: TIME_WIDTH, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: T.groupCols.actions,
      width: 120,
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
                    setOverrides(new Map());
                    setExecTried(false);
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

  const updateMember = (idx: number, patch: (m: DraftMember) => DraftMember) =>
    setRgMembers(prev => prev.map((m, i) => (i === idx ? patch(m) : m)));

  return (
    <>
      <DataTable<RunGroup>
        id="apps.runGroups"
        toolbar={{
          search: { ...search, placeholder: T.searchGroup },
          filtered: list.filtered,
          onReset: list.reset,
          updatedAt: groups.query.dataUpdatedAt,
          onRefresh: () => void groups.query.refetch(),
          refreshing: groups.query.isFetching,
          actions: canWrite ? (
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
          ) : undefined,
        }}
        notice={rangeHint}
        key={JSON.stringify([list.q, list.page, list.pageSize])}
        {...pagination}
        columns={cols}
        data={groups.data?.items}
        rowKey={(r) => r.id}
        query={groups.query}
        noMatch={list.filtered && { title: P.noGroups, onClear: list.reset }}
        empty={{ title: T.groupEmpty, description: T.groupEmptyDesc }}
      />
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
        <Flex vertical gap={24} ref={panel}>
          <Field label={T.groupName} required
            error={rgTried && !rgName.trim() ? msg.common.fieldRequired(T.groupName) : undefined}>
            <Input value={rgName} status={rgTried && !rgName.trim() ? "error" : undefined} onChange={(e) => setRgName(e.target.value)} />
          </Field>
          <Field label={T.groupDesc}>
            <Input.TextArea rows={2} value={rgDesc} onChange={(e) => setRgDesc(e.target.value)} />
          </Field>
          {rgMembers.map((mem, idx) => (
            <FormGroup
              key={idx}
              title={T.memberTitle(idx + 1, mem.key)}
              extra={rgMembers.length > 1 && (
                <IconButton danger icon={<Trash2 size={16} />} label={T.removeMember(idx + 1, mem.key)}
                  onClick={() => setRgMembers((prev) => removeMember(prev, idx))} />
              )}
            >
              {rgOpen && canWrite && <MemberTemplate env={env} member={mem} key={mem.templateId}
                onChange={value => setRgMembers(prev => prev.map((m, i) =>
                  i === idx && m.templateId === mem.templateId
                    ? { ...value, key: m.key, dependsOn: m.dependsOn } : m))} />}
              <Row gutter={[24, 16]}>
                <Col span={12}>
                  <Field label={T.groupMemberKey} data-member={String(idx)}>
                    <Input value={mem.key} onChange={(e) => setRgMembers((prev) => renameMember(prev, idx, e.target.value.trim()))} />
                  </Field>
                </Col>
                <Col span={12}>
                  <Field label={T.groupMemberDepends}>
                    <Select
                      mode="multiple"
                      value={mem.dependsOn ?? []}
                      onChange={(deps) => updateMember(idx, (x) => ({ ...x, dependsOn: deps }))}
                      options={rgMembers.slice(0, idx).filter(m => !!m.key).map((x) => ({ value: x.key, label: x.key }))}
                    />
                  </Field>
                </Col>
              </Row>
              {isApiError(doCreateGroup.error) && doCreateGroup.error.fieldErrors.filter(f => f.field.startsWith("members[" + idx + "]"))
                .map(f => <Notice type="error" key={f.field}>{f.message}</Notice>)}
            </FormGroup>
          ))}
          <Button type="dashed" block icon={<Plus size={16} />}
            onClick={() => setRgMembers((prev) => [...prev, newMember(nextMemberKey(prev))])}>
            {T.groupAddMember}
          </Button>
          {preview.changed && <Notice type="error">{M.changed}</Notice>}
          {preview.loading ? <Notice>{V.loading}</Notice> : !!preview.columns.length && <GroupDiagram columns={preview.columns} onSelect={idx => {
            const row = panel.current?.querySelector<HTMLElement>(`[data-member="${idx}"]`);
            row?.scrollIntoView({ block: "nearest" });
            row?.querySelector("input")?.focus({ preventScroll: true });
          }} />}
        </Flex>
      </FormDrawer>
      <FormDrawer
        open={canExec && execTarget !== null}
        readOnly={groupLocked}
        error={doExecGroup.error ? errorText(doExecGroup.error) : undefined}
        title={execTarget ? T.execGroupTitle(execTarget.name) : ""}
        submitText={T.execute}
        submitting={doExecGroup.isPending}
        dirty={overrides.size > 0}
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
          setExecTried(true);
          if (conflicts.size) {
            void message.error(T.execConflicts);
            return;
          }
          if (missingRequired.length) {
            void message.error(S.missingParams(missingRequired.length));
            return;
          }
          if (paramRows.some(r => r.invalid)) {
            void message.error(PM.boolInvalid);
            return;
          }
          if (prod.isProd && !await confirm({ title: T.execGroupTitle(execTarget.name),
            content: V.groupRule, okText: T.execute, ...prod.confirmProps })) return;
          doExecGroup.mutate({ ...v, ...(Object.keys(inputs).length ? { parameters: inputs } : {}),
            confirmEnvironment: prod.confirmEnvironment });
        }}>
          <Row gutter={[24, 0]}>
            <Col span={12}>
              <Form.Item name="name" label={T.execStackName}>
                <Input />
              </Form.Item>
            </Col>
            <Col span={12}>
              <Form.Item name="serviceName" label={T.execServiceName}>
                <Input />
              </Form.Item>
            </Col>
          </Row>
        </Form>
        {execTarget && !stored.loading && !groupLocked && <>
          <FormSection>{T.execParams}</FormSection>
          {!paramRows.length ? <Hint>{T.execParamsEmpty}</Hint> : <>
            <Hint>{T.execParamsHint}</Hint>
            {execTried && missingRequired.length > 0 && <Notice type="warning">{S.missingParams(missingRequired.length)}</Notice>}
            {paramRows.map(({ param, value, override, missing }) => {
              const types = conflicts.get(param.key);
              const server = execErrors.find(e => e.field === "parameters." + param.key)?.message;
              const error = server || (types ? T.execParamConflict(types.map(t => labelOf(PT, t, "apps.paramType"))) : undefined) ||
                (execTried && param.required && missing ? PM.missingRequired : undefined);
              const change = (next?: string) => {
                if (doExecGroup.isError) doExecGroup.reset();
                setOverrides(prev => {
                  const updated = new Map(prev);
                  if (next === undefined) updated.delete(param.key);
                  else updated.set(param.key, { type: paramKind(param), value: next });
                  return updated;
                });
              };
              return (
                <StackParameterRow key={param.key} env={env} param={param} value={value} error={error} onChange={change}
                  hints={<><Hint>{T.execParamFrom(param.members)}</Hint><ValueHint param={param} override={override} missing={missing} /></>}
                  reset={override !== undefined ? { onClick: () => change(),
                    label: param.defaultValue ? msg.common.restoreDefault : PM.reset } : undefined} />
              );
            })}
          </>}
        </>}
      </FormDrawer>
    </>
  );
}
