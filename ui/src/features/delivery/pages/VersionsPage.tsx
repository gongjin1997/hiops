// 产品版本（DESIGN.md 7.10，P1）：不可变产品版本库，支持从交付对象存储引入清单第 2 版。
import { useMemo, useState } from "react";
import { Button, Checkbox, Form, Grid as AntGrid, Input, Radio, message } from "antd";
import { Plus } from "lucide-react";
import type { ImportRequest } from "@/api/schema";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, NameLink, type Column, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Mono, Person, Time } from "@/components/Display/Display";
import { Grid } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { FormModal } from "@/components/Overlay/Forms";
import { StatusDot, Tag } from "@/components/Status/Status";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { envHref, useRequiredEnvId } from "@/lib/env";
import { formatNumber } from "@/lib/format";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { enc } from "@/lib/request/client";
import { deliveryKeys, importPlatformVersion, useEnvVersions, type ProductVersionListItem } from "../api";
import { RegistrationAccount, registrationError, useRegistrationCheck } from "../sections/RegistrationAccount";
import { VersionDeployment } from "../sections/VersionDeployment";
import R from "../registrationMessages.json";
import L from "../versionDeployment.json";
import s from "../delivery.module.css";

const V = msg.delivery.versions;

function versionServiceCount({ serviceCount, services }: ProductVersionListItem): number | undefined {
  if (serviceCount !== undefined) {
    return Number.isSafeInteger(serviceCount) && serviceCount >= 0 ? serviceCount : undefined;
  }
  // 旧版只有实际返回服务清单时才能计数。同一版本的服务名唯一。
  if (!Array.isArray(services)) return undefined;
  const names = new Set<string>();
  for (const service of services) {
    if (typeof service?.name !== "string" || !service.name.trim() || names.has(service.name)) return undefined;
    names.add(service.name);
  }
  return services.length;
}

export function VersionsPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const isAdmin = !perms.error && perms.has("system.integration:write");
  const canBind = isAdmin && perms.all("ops.script:write", "ops.record:read");
  return <VersionList key={JSON.stringify([env, isAdmin, canBind])} env={env} isAdmin={isAdmin} canBind={canBind} />;
}

function VersionList({ env, isAdmin, canBind }: { env: string; isAdmin: boolean; canBind: boolean }) {
  const list = useListState();
  const compact = AntGrid.useBreakpoint().xs;
  const [importOpen, setImportOpen] = useState(false);
  const query = useEnvVersions(env);

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return query.data?.filter(
      (r) => !kw || r.version.toLowerCase().includes(kw) || r.product.toLowerCase().includes(kw) || (r.name ?? "").toLowerCase().includes(kw),
    );
  }, [query.data, list.q]);

  const cols: Column<ProductVersionListItem>[] = [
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
    { key: "prod", title: V.cols.product, dataIndex: "product", width: compact ? 80 : 160, priority: 1 },
    {
      key: "sig",
      title: V.cols.signature,
      width: 112,
      render: (_, r) => <StatusDot tone={r.signedVerified ? "success" : "neutral"}>{r.signedVerified ? V.signed : V.unsigned}</StatusDot>,
    },
    {
      key: "svc",
      title: V.cols.services,
      priority: 1,
      width: 96,
      align: "right",
      render: (_, r) => <span className="hi-num">{formatNumber(versionServiceCount(r))}</span>,
    },
    {
      key: "deployment",
      title: L.title,
      priority: 1,
      width: compact ? 136 : 184,
      render: (_, row) => <VersionDeployment env={env} row={row} total={versionServiceCount(row)} />,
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
      <DataTable<ProductVersionListItem>
        columns={cols}
        data={query.isError ? undefined : rows}
        noFoot={!query.isSuccess}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: V.noMatch } : { title: V.empty, description: V.emptyDesc }}
      />

      {importOpen && <ImportDialog env={env} canBind={canBind} onClose={() => setImportOpen(false)} />}
    </Card>
  );
}

function ImportDialog({ env, canBind, onClose }: { env: string; canBind: boolean; onClose: () => void }) {
  const check = useRegistrationCheck(env, "scriptRegistration");
  const [source, setSource] = useState<"store" | "upload">("store");
  const [form] = Form.useForm<ImportRequest>();

  const doImport = useAction(
    async (v: ImportRequest) => {
      const binding = await check(v.scriptRegistration);
      return importPlatformVersion({
        manifestRelPath: v.manifestRelPath.trim(),
        publicKeyBase64: (v.publicKeyBase64 ?? "").trim() || undefined,
        requireSignature: !!v.requireSignature,
        ...(binding && { scriptRegistration: binding }),
      });
    },
    {
      invalidate: [deliveryKeys.envVersions(env)],
      form, errorToast: false,
      success: pv => pv.notice ? "" : R.imported,
      onSuccess: (pv) => {
        onClose();
        if (pv?.notice) {
          void message.info(pv.notice);
        }
      },
    },
  );

  return (
    <FormModal
      open
      width={800}
      title={V.importTitle}
      submitText={V.startImport}
      submitting={doImport.isPending}
      readOnly={source === "upload"}
      onClose={onClose}
      error={registrationError(doImport.error, "scriptRegistration")}
      onSubmit={() => form.submit()}
    >
      <Form form={form} layout="vertical" initialValues={{ requireSignature: false }} disabled={doImport.isPending}
        onValuesChange={() => doImport.reset()} onFinish={v => { if (source === "store" && !doImport.isPending) doImport.mutate(v); }}>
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
            <Grid>
              <Form.Item
                name="manifestRelPath"
                label={V.manifestPath}
                extra={V.manifestPathHelp}
                rules={[{ required: true, whitespace: true, message: V.manifestRequired }]}
              >
                <Input />
              </Form.Item>
              <Form.Item name="publicKeyBase64" label={V.publicKey} extra={V.publicKeyHelp}>
                <Input />
              </Form.Item>
            </Grid>
            <Form.Item name="requireSignature" valuePropName="checked">
              <Checkbox>{V.requireSignature}</Checkbox>
            </Form.Item>
            {canBind ? <RegistrationAccount env={env} field="scriptRegistration" /> : <Notice type="info">{R.importDefaultHelp}</Notice>}
          </>
        )}
      </Form>
    </FormModal>
  );
}
