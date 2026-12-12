// 制品规则（DESIGN.md 7.10，P2）：左栏统一制品规则组，右栏对象存储与镜像仓库路径规则及变量替换校验。
import { useMemo, useState } from "react";
import { Button, Form, Input } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { CardHead, Pane, SplitCard } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { HStack } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { EmptyState } from "@/components/States/States";
import { StatusDot, Tag } from "@/components/Status/Status";
import { SearchInput, Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useAction } from "@/lib/query/action";
import {
  deleteArtifactRule,
  deleteArtifactRuleset,
  deliveryKeys,
  saveArtifactRule,
  saveArtifactRuleset,
  useArtifactRules,
  useArtifactRulesets,
  type ArtifactRule,
  type ArtifactRuleset,
} from "../api";
import { parseVariableNames, unresolvedRuleVariables } from "../util";
import s from "../delivery.module.css";

const R = msg.delivery.rules;

export function ArtifactRulesPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const canWrite = perms.has("delivery.rule:write");
  const confirm = useConfirm();

  const [setQ, setSetQ] = useState("");
  const [selectedId, setSelectedId] = useState<string>("");
  const [editSet, setEditSet] = useState<ArtifactRuleset | "new" | null>(null);
  const [editRule, setEditRule] = useState<ArtifactRule | "new" | null>(null);
  const [setForm] = Form.useForm<{ name: string; description: string }>();
  const [ruleForm] = Form.useForm<{ name: string; nameCn: string; storageRule: string; registryRule: string; varsText: string }>();

  const sets = useArtifactRulesets(env);
  const filteredSets = useMemo(() => {
    const kw = setQ.trim().toLowerCase();
    return (sets.data ?? []).filter((x) => !kw || x.name.toLowerCase().includes(kw) || x.description.toLowerCase().includes(kw));
  }, [sets.data, setQ]);

  const activeSetId = selectedId || filteredSets[0]?.id || "";
  const activeSet = (sets.data ?? []).find((x) => x.id === activeSetId);
  const rules = useArtifactRules(env, activeSetId || undefined);

  const saveSet = useAction(
    (v: { name: string; description: string }) => saveArtifactRuleset(env, editSet && editSet !== "new" ? editSet.id : undefined, v),
    {
      invalidate: [deliveryKeys.rulesets(env)],
      success: R.saved,
      form: setForm,
      onSuccess: (created) => {
        setEditSet(null);
        if (created?.id) setSelectedId(created.id);
      },
    },
  );
  const delSet = useAction((id: string) => deleteArtifactRuleset(env, id), {
    invalidate: [deliveryKeys.rulesets(env)],
    success: R.deleted,
    onSuccess: () => setSelectedId(""),
  });
  const saveRule = useAction(
    (v: { name: string; nameCn: string; storageRule: string; registryRule: string; varsText: string }) =>
      saveArtifactRule(env, editRule && editRule !== "new" ? editRule.id : undefined, {
        rulesetId: activeSetId,
        name: v.name.trim(),
        nameCn: v.nameCn.trim(),
        storageRule: v.storageRule.trim(),
        registryRule: (v.registryRule ?? "").trim(),
        variables: (v.varsText ?? "").split(/\r?\n/).map((x) => x.trim()).filter(Boolean),
      }),
    {
      invalidate: [deliveryKeys.rules(env, activeSetId)],
      success: R.saved,
      form: ruleForm,
      onSuccess: () => setEditRule(null),
    },
  );
  const delRule = useAction((id: string) => deleteArtifactRule(env, id), {
    invalidate: [deliveryKeys.rules(env, activeSetId)],
    success: R.deleted,
  });

  const openNewSet = () => {
    setForm.resetFields();
    setEditSet("new");
  };
  const openEditSet = (rs: ArtifactRuleset) => {
    setForm.setFieldsValue({ name: rs.name, description: rs.description });
    setEditSet(rs);
  };
  const openNewRule = () => {
    ruleForm.resetFields();
    setEditRule("new");
  };
  const openEditRule = (r: ArtifactRule) => {
    ruleForm.setFieldsValue({
      name: r.name,
      nameCn: r.nameCn,
      storageRule: r.storageRule,
      registryRule: r.registryRule,
      varsText: parseVariableNames(r.variables).join("\n"),
    });
    setEditRule(r);
  };

  const cols: Column<ArtifactRule>[] = [
    { key: "cn", title: R.ruleCols.name, render: (_, r) => <div><div className={s.strong}>{r.nameCn}</div><Mono>{r.name}</Mono></div> },
    { key: "st", title: R.ruleCols.storePath, render: (_, r) => <Mono>{r.storageRule}</Mono> },
    { key: "rg", title: R.ruleCols.registryPath, render: (_, r) => (r.registryRule ? <Mono>{r.registryRule}</Mono> : msg.common.empty) },
    {
      key: "vars",
      title: R.ruleCols.replace,
      width: 190,
      render: (_, r) => {
        const declared = parseVariableNames(r.variables);
        const missing = unresolvedRuleVariables(r.storageRule, r.registryRule, declared);
        return (
          <HStack gap={4}>
            {declared.map((v) => (
              <Tag key={v}>{v}</Tag>
            ))}
            {missing.length > 0 && <StatusDot tone="warning">{R.unresolved}</StatusDot>}
          </HStack>
        );
      },
    },
    {
      key: "ops",
      title: R.ruleCols.actions,
      width: 140,
      render: (_, r) => (
        <RowActions
          actions={[
            canWrite ? { key: "ed", label: msg.common.edit, onClick: () => openEditRule(r) } : false,
            canWrite
              ? {
                  key: "del",
                  label: msg.common.delete,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: R.deleteRuleTitle(r.nameCn || r.name),
                      content: R.deleteBody,
                      okText: msg.common.delete,
                      danger: true,
                      onOk: () => delRule.mutateAsync(r.id),
                    }),
                }
              : false,
          ]}
        />
      ),
    },
  ];

  return (
    <SplitCard>
      <Pane width="side">
        <div className={s.sidePad}>
          <HStack justify="between">
            <SearchInput value={setQ} onChange={setSetQ} placeholder={R.search} width={170} />
            {canWrite && (
              <Button size="small" type="primary" icon={<Plus size={14} />} onClick={openNewSet}>
                {R.newSet}
              </Button>
            )}
          </HStack>
          <div className={`${s.scroll} ${s.listBox}`}>
            {filteredSets.length === 0 ? (
              <EmptyState title={R.empty} description={R.emptyDesc} />
            ) : (
              filteredSets.map((rs) => (
                <button
                  key={rs.id}
                  type="button"
                  className={[s.listBtn, rs.id === activeSetId ? s.listBtnActive : ""].join(" ")}
                  onClick={() => setSelectedId(rs.id)}
                >
                  <span>{rs.name}</span>
                </button>
              ))
            )}
          </div>
        </div>
      </Pane>

      <Pane>
        {!activeSet ? (
          <div className={s.pad}>
            <EmptyState title={R.selectSet} description={R.emptyDesc} />
          </div>
        ) : (
          <>
            <CardHead
              title={activeSet.name}
              sub={activeSet.description}
              line
              extra={
                canWrite ? (
                  <HStack>
                    <Button size="small" onClick={() => openEditSet(activeSet)}>{R.editSet}</Button>
                    <Button
                      size="small"
                      danger
                      onClick={() =>
                        void confirm({
                          title: R.deleteSetTitle(activeSet.name),
                          content: R.deleteBody,
                          okText: msg.common.delete,
                          danger: true,
                          onOk: () => delSet.mutateAsync(activeSet.id),
                        })
                      }
                    >
                      {msg.common.delete}
                    </Button>
                  </HStack>
                ) : undefined
              }
            />
            <Toolbar
              updatedAt={rules.dataUpdatedAt}
              onRefresh={() => void rules.refetch()}
              refreshing={rules.isFetching}
              actions={
                canWrite ? (
                  <Button type="primary" icon={<Plus size={15} />} onClick={openNewRule}>
                    {R.newRule}
                  </Button>
                ) : undefined
              }
            />
            <DataTable<ArtifactRule>
              columns={cols}
              data={rules.data ?? []}
              rowKey={(r) => r.id}
              query={rules}
              empty={{ title: R.rulesEmpty }}
            />
          </>
        )}
      </Pane>

      <FormDrawer
        open={editSet !== null}
        title={editSet === "new" ? R.newSet : R.editSet}
        size={480}
        submitting={saveSet.isPending}
        onClose={() => setEditSet(null)}
        onSubmit={async () => {
          const v = await setForm.validateFields();
          await saveSet.mutateAsync({ name: v.name.trim(), description: (v.description ?? "").trim() });
        }}
      >
        <Form form={setForm} layout="vertical">
          <Form.Item name="name" label={R.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="description" label={R.description}>
            <Input.TextArea rows={3} />
          </Form.Item>
        </Form>
      </FormDrawer>

      <FormDrawer
        open={editRule !== null}
        title={editRule === "new" ? R.newRule : R.editRule}
        size={480}
        submitting={saveRule.isPending}
        onClose={() => setEditRule(null)}
        onSubmit={async () => {
          const v = await ruleForm.validateFields();
          await saveRule.mutateAsync(v);
        }}
      >
        <Form form={ruleForm} layout="vertical">
          <Form.Item name="name" label={R.nameEn} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="nameCn" label={R.nameCn} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="storageRule" label={R.storePath} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="registryRule" label={R.registryPath}>
            <Input />
          </Form.Item>
          <Form.Item name="varsText" label={R.vars} extra={R.varsHelp}>
            <Input.TextArea rows={4} />
          </Form.Item>
        </Form>
      </FormDrawer>
    </SplitCard>
  );
}
