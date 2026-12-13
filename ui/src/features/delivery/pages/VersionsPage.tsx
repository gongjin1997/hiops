// 产品版本（DESIGN.md 7.10，P1）：不可变产品版本库，支持从交付对象存储引入清单第 2 版。
import { useMemo, useState } from "react";
import { Button, Checkbox, Form, Input, Radio, message } from "antd";
import { Plus } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { deliveryKeys, importPlatformVersion, useEnvVersions, type ProductVersion } from "../api";
import s from "../delivery.module.css";

const V = msg.delivery.versions;

interface ImportFormValues {
  source: "store" | "upload";
  manifestRelPath: string;
  publicKeyBase64?: string;
  requireSignature?: boolean;
}

export function VersionsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const isAdmin = perms.has("system.integration:write");
  const list = useListState();
  const [importOpen, setImportOpen] = useState(false);
  const [source, setSource] = useState<"store" | "upload">("store");
  const [form] = Form.useForm<ImportFormValues>();

  const query = useEnvVersions(env);

  const doImport = useAction(
    (v: ImportFormValues) =>
      importPlatformVersion({
        manifestRelPath: v.manifestRelPath.trim(),
        publicKeyBase64: (v.publicKeyBase64 ?? "").trim() || undefined,
        requireSignature: !!v.requireSignature,
      }),
    {
      invalidate: [deliveryKeys.envVersions(env)],
      form,
      onSuccess: (pv) => {
        setImportOpen(false);
        form.resetFields();
        if (pv?.notice) {
          void message.info(pv.notice);
        }
      },
    },
  );

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter(
      (r) => !kw || r.version.toLowerCase().includes(kw) || r.product.toLowerCase().includes(kw) || (r.name ?? "").toLowerCase().includes(kw),
    );
  }, [query.data, list.q]);

  const cols: Column<ProductVersion>[] = [
    {
      key: "ver",
      title: V.cols.version,
      render: (_, r) => (
        <div>
          <NameLink to={envHref(env, `delivery/versions/${enc(r.id)}`)}><Mono>{r.version}</Mono></NameLink>
          {r.name && <div className={s.muted}>{r.name}</div>}
        </div>
      ),
    },
    { key: "prod", title: V.cols.product, dataIndex: "product", width: 160 },
    {
      key: "sig",
      title: V.cols.signature,
      width: 112,
      render: (_, r) => <StatusDot tone={r.signedVerified ? "success" : "neutral"}>{r.signedVerified ? V.signed : V.unsigned}</StatusDot>,
    },
    {
      key: "svc",
      title: V.cols.services,
      width: 96,
      align: "right",
      render: (_, r) => String((r.services ?? []).length),
    },
    {
      key: "up",
      title: V.cols.upgradeFrom,
      ellipsis: true,
      render: (_, r) => ((r.upgradeFrom ?? []).length > 0 ? <Mono>{r.upgradeFrom?.join(", ")}</Mono> : msg.common.empty),
    },
    {
      key: "scope",
      title: V.cols.scope,
      width: 120,
      render: (_, r) => <Tag>{V.scope[r.scope] ?? r.scope}</Tag>,
    },
    { key: "by", title: V.cols.creator, width: 112, render: (_, r) => <Person name={r.createdBy} /> },
    { key: "at", title: V.cols.createdAt, width: TIME_WIDTH, keepWidth: true, render: (_, r) => <Time value={r.createdAt} /> },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: V.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          isAdmin ? (
            <Button type="primary" icon={<Plus size={15} />} onClick={() => setImportOpen(true)}>
              {V.import}
            </Button>
          ) : undefined
        }
      />
      <DataTable<ProductVersion>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: V.noMatch } : { title: V.empty, description: V.emptyDesc }}
      />

      <FormModal
        open={importOpen}
        title={V.importTitle}
        submitText={V.startImport}
        submitting={doImport.isPending}
        readOnly={source === "upload"}
        onClose={() => setImportOpen(false)}
        onSubmit={async () => {
          if (source === "upload") return;
          const v = await form.validateFields();
          await doImport.mutateAsync(v);
        }}
      >
        <Form form={form} layout="vertical" initialValues={{ source: "store", requireSignature: false }}>
          <Form.Item label={V.importSource}>
            <Radio.Group
              value={source}
              onChange={(e) => setSource(e.target.value as "store" | "upload")}
              options={[
                { value: "store", label: V.importFromStore },
                { value: "upload", label: V.importUpload },
              ]}
            />
          </Form.Item>
          {source === "upload" ? (
            <Notice type="info">{V.importUploadUnavailable}</Notice>
          ) : (
            <>
              <Form.Item
                name="manifestRelPath"
                label={V.manifestPath}
                extra={V.manifestPathHelp}
                rules={[{ required: true, message: V.manifestRequired }]}
              >
                <Input />
              </Form.Item>
              <Form.Item name="publicKeyBase64" label={V.publicKey} extra={V.publicKeyHelp}>
                <Input />
              </Form.Item>
              <Form.Item name="requireSignature" valuePropName="checked">
                <Checkbox>{V.requireSignature}</Checkbox>
              </Form.Item>
            </>
          )}
        </Form>
      </FormModal>
    </Card>
  );
}
