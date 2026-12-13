// 组件模板（DESIGN.md 7.4，D26）：复用同一结构化步骤编排器保存一组可重用步骤，无手写 JSON/YAML。
import { useMemo, useState } from "react";
import { App as AntdApp, Button, Input } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { Field, Grid, Label, VStack } from "@/components/Layout/Layout";
import { useConfirm } from "@/components/Overlay/Confirm";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { appsKeys, createComponent, deleteComponent, useComponents, type ComponentTemplate, type TemplateStep } from "../api";
import { StepOrchestrator } from "../sections/StepOrchestrator";

const C = msg.apps.components;

export function ComponentsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const canWrite = perms.has("deploy.component:write") || perms.has("deploy.template:write");
  const confirm = useConfirm();
  const list = useListState();

  const query = useComponents(env);
  const [createOpen, setCreateOpen] = useState(false);
  const [viewing, setViewing] = useState<ComponentTemplate | null>(null);
  const [name, setName] = useState("");
  const [tried, setTried] = useState(false);
  const [category, setCategory] = useState("");
  const [description, setDescription] = useState("");
  const [steps, setSteps] = useState<TemplateStep[]>([]);

  const save = useAction(() => createComponent(env, { name: name.trim(), category: category.trim(), description: description.trim(), steps }), {
    invalidate: [appsKeys.components(env)],
    success: C.created,
    onSuccess: () => {
      setCreateOpen(false);
      setName("");
      setCategory("");
      setDescription("");
      setSteps([]);
    },
  });

  const del = useAction((id: string) => deleteComponent(env, id), {
    invalidate: [appsKeys.components(env)],
    success: C.removed,
  });

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter(
      (r) => !kw || r.name.toLowerCase().includes(kw) || (r.category ?? "").toLowerCase().includes(kw),
    );
  }, [query.data, list.q]);

  const cols: Column<ComponentTemplate>[] = [
    { key: "name", title: C.cols.name, dataIndex: "name" },
    { key: "cat", title: C.cols.category, width: 140, render: (_, r) => (r.category ? <Tag>{r.category}</Tag> : msg.common.empty) },
    { key: "steps", title: C.cols.steps, width: 96, align: "right", render: (_, r) => String(r.steps?.length ?? 0) },
    { key: "desc", title: C.cols.description, dataIndex: "description", ellipsis: true, render: (v) => (v ? String(v) : msg.common.empty) },
    { key: "upd", title: C.cols.updatedAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.updatedAt} /> },
    {
      key: "ops",
      title: C.cols.actions,
      width: 140,
      render: (_, r) => (
        <RowActions
          actions={[
            { key: "view", label: C.view, onClick: () => setViewing(r) },
            canWrite
              ? {
                  key: "del",
                  label: C.remove,
                  danger: true,
                  onClick: () =>
                    void confirm({
                      title: C.removeTitle(r.name),
                      content: C.removeBody,
                      okText: C.remove,
                      danger: true,
                      onOk: () => del.mutateAsync(r.id),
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
        search={{ value: list.q, onChange: list.setQ, placeholder: C.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite ? (
            <Button
              type="primary"
              icon={<Plus size={15} />}
              onClick={() => {
                setName("");
                setTried(false);
                setCategory("");
                setDescription("");
                setSteps([]);
                setCreateOpen(true);
              }}
            >
              {C.add}
            </Button>
          ) : undefined
        }
      />
      <DataTable<ComponentTemplate>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: C.noMatch } : { title: C.empty, description: C.emptyDesc }}
      />

      <FormDrawer
        open={createOpen}
        title={C.addTitle}
        size={720}
        submitting={save.isPending}
        onClose={() => setCreateOpen(false)}
        onSubmit={() => {
          if (!name.trim()) {
            setTried(true);
            return;
          }
          if (steps.length === 0) {
            void message.error(C.needStep);
            return;
          }
          void save.mutateAsync();
        }}
      >
        <VStack gap={16}>
          <Grid cols={2}>
            <Field label={C.name} required error={tried && !name.trim() ? msg.common.fieldRequired(C.name) : undefined}>
              <Input value={name} status={tried && !name.trim() ? "error" : undefined} onChange={(e) => setName(e.target.value)} />
            </Field>
            <VStack gap={4}>
              <Label optional>{C.category}</Label>
              <Input value={category} onChange={(e) => setCategory(e.target.value)} />
            </VStack>
          </Grid>
          <VStack gap={4}>
            <Label optional>{C.description}</Label>
            <Input.TextArea rows={2} value={description} onChange={(e) => setDescription(e.target.value)} />
          </VStack>
          <Label required>{C.steps}</Label>
          <StepOrchestrator env={env} steps={steps} onChange={setSteps} allowInsertComponent={false} />
        </VStack>
      </FormDrawer>

      <FormDrawer
        open={viewing !== null}
        title={viewing ? C.viewTitle(viewing.name) : ""}
        size={720}
        readOnly
        onClose={() => setViewing(null)}
        onSubmit={() => setViewing(null)}
      >
        {viewing && <StepOrchestrator env={env} steps={viewing.steps ?? []} onChange={() => undefined} readOnly allowInsertComponent={false} />}
      </FormDrawer>
    </Card>
  );
}
