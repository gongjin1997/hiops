// 软件仓库（DESIGN.md 7.10，P1）：管理不可覆盖的发布软件包制品，支持 multipart 上传、SHA-256 复制与下载。
import { useMemo, useState } from "react";
import { App as AntdApp, Button } from "antd";
import { Upload } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Bytes, CopyText, Mono } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { useMe, usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { softwareDownloadUrl, useSoftwarePackages, type SoftwareArtifact } from "../api";
import { PackageUploadDrawer } from "../PackageUploadDrawer";
import t from "../i18n/zh-CN/packageUpload.json";

const P = msg.ops.packages;

export function PackagesPage() {
  const env = useRequiredEnvId();
  const me = useMe();
  const perms = usePermissions(env);
  const canWrite = !!me.data?.user.id && !me.error && !perms.error && perms.all("ops.record:read", "ops.software:write");
  return <Warehouse key={JSON.stringify([env, me.data?.user.id, canWrite])} env={env} canWrite={canWrite} />;
}

function Warehouse({ env, canWrite }: { env: string; canWrite: boolean }) {
  const { message } = AntdApp.useApp();
  const list = useListState();

  const query = useSoftwarePackages(env);
  const [uploadOpen, setUploadOpen] = useState(false);
  const [saved, setSaved] = useState<{ id: string; filter: string }>();

  const rows = useMemo(() => {
    const kw = list.q.trim().toLowerCase();
    return (query.data ?? []).filter(
      (r) => !kw || r.name.toLowerCase().includes(kw) || r.version.toLowerCase().includes(kw) || r.filename.toLowerCase().includes(kw),
    );
  }, [query.data, list.q]);

  const cols: Column<SoftwareArtifact>[] = [
    { key: "name", title: P.cols.name, dataIndex: "name" },
    { key: "ver", title: P.cols.version, width: 124, render: (_, r) => <Mono>{r.version}</Mono> },
    { key: "file", title: P.cols.filename, render: (_, r) => <Mono>{r.filename}</Mono> },
    { key: "sha", title: P.cols.digest, width: 168, render: (_, r) => <CopyText value={r.sha256} /> },
    { key: "sz", title: P.cols.size, width: 112, align: "right", render: (_, r) => <Bytes value={r.size} /> },
    {
      key: "ops",
      title: P.cols.actions,
      width: 100,
      render: (_, r) => (
        <RowActions
          actions={[{ key: "dl", label: P.download, onClick: () => window.open(softwareDownloadUrl(env, r.id), "_blank", "noopener,noreferrer") }]}
        />
      ),
    },
  ];

  return (
    <Card fill>
      <Toolbar
        search={{ value: list.q, onChange: list.setQ, placeholder: P.search }}
        filtered={list.filtered}
        onReset={list.reset}
        updatedAt={query.dataUpdatedAt}
        onRefresh={() => void query.refetch()}
        refreshing={query.isFetching}
        actions={
          canWrite ? (
            <Button type="primary" icon={<Upload size={15} />} onClick={() => { message.destroy("package-upload"); setUploadOpen(true); }}>
              {P.upload}
            </Button>
          ) : undefined
        }
      />
      {list.filtered && saved?.filter === list.q && !rows.some(row => row.id === saved.id) &&
        <Notice action={<Button type="link" size="small" onClick={list.reset}>{msg.common.clearFilters}</Button>}>
          {t.hidden}
        </Notice>}
      <DataTable<SoftwareArtifact>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: P.noMatch } : { title: P.empty, description: P.emptyDesc }}
      />

      {canWrite && uploadOpen && <PackageUploadDrawer env={env} onClose={() => setUploadOpen(false)}
        read={async () => (await query.refetch({ throwOnError: true })).data ?? []}
        onSaved={artifact => {
          setSaved({ id: artifact.id, filter: list.q });
          setUploadOpen(false);
          void message.success({ key: "package-upload", content: P.uploaded });
        }} />}
    </Card>
  );
}
