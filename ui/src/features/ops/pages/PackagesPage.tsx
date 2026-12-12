// 软件仓库（DESIGN.md 7.10，P1）：管理不可覆盖的发布软件包制品，支持 multipart 上传、SHA-256 复制与下载。
import { useMemo, useRef, useState } from "react";
import { App as AntdApp, Button, Form, Input } from "antd";
import { Upload } from "lucide-react";
import { msg } from "@/i18n";
import { Card } from "@/components/Card/Card";
import { DataTable, RowActions, type Column } from "@/components/DataTable/DataTable";
import { Bytes, CopyText, Mono } from "@/components/Display/Display";
import { HStack, Label, VStack } from "@/components/Layout/Layout";
import { FormDrawer } from "@/components/Overlay/Forms";
import { Toolbar } from "@/components/Toolbar/Toolbar";
import { usePermissions } from "@/lib/auth";
import { useRequiredEnvId } from "@/lib/env";
import { useListState } from "@/lib/list";
import { useAction } from "@/lib/query/action";
import { opsKeys, softwareDownloadUrl, uploadSoftwarePackage, useSoftwarePackages, type SoftwareArtifact } from "../api";
import s from "../ops.module.css";

const P = msg.ops.packages;

export function PackagesPage() {
  const env = useRequiredEnvId();
  const perms = usePermissions(env);
  const { message } = AntdApp.useApp();
  const canWrite = perms.has("ops.software:write");
  const list = useListState();
  const fileRef = useRef<HTMLInputElement>(null);

  const query = useSoftwarePackages(env);
  const [uploadOpen, setUploadOpen] = useState(false);
  const [file, setFile] = useState<File | null>(null);
  const [form] = Form.useForm<{ name: string; version: string }>();

  const upload = useAction(
    ({ name, version, f }: { name: string; version: string; f: File }) => uploadSoftwarePackage(env, name, version, f),
    {
      invalidate: [opsKeys.packages(env)],
      success: P.uploaded,
      onSuccess: () => {
        setUploadOpen(false);
        setFile(null);
        form.resetFields();
      },
    },
  );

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

  const handleSubmit = async () => {
    const v = await form.validateFields();
    if (!file) {
      void message.error(P.needFile);
      return;
    }
    await upload.mutateAsync({ name: v.name.trim(), version: v.version.trim(), f: file });
  };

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
            <Button
              type="primary"
              icon={<Upload size={15} />}
              onClick={() => {
                form.resetFields();
                setFile(null);
                setUploadOpen(true);
              }}
            >
              {P.upload}
            </Button>
          ) : undefined
        }
      />
      <DataTable<SoftwareArtifact>
        columns={cols}
        data={rows}
        rowKey={(r) => r.id}
        query={query}
        empty={list.filtered ? { title: P.noMatch } : { title: P.empty, description: P.emptyDesc }}
      />

      <FormDrawer
        open={uploadOpen}
        title={P.uploadTitle}
        size={480}
        submitText={P.upload}
        submitting={upload.isPending}
        onClose={() => setUploadOpen(false)}
        onSubmit={() => void handleSubmit()}
      >
        <Form form={form} layout="vertical">
          <Form.Item name="name" label={P.name} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <Form.Item name="version" label={P.version} rules={[{ required: true }]}>
            <Input />
          </Form.Item>
          <VStack gap={8}>
            <Label required>{P.file}</Label>
            <input ref={fileRef} type="file" className={s.hiddenInput} onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
            <HStack>
              <Button icon={<Upload size={14} />} onClick={() => fileRef.current?.click()}>
                {P.pickFile}
              </Button>
              {file && <Mono>{file.name}</Mono>}
            </HStack>
          </VStack>
        </Form>
      </FormDrawer>
    </Card>
  );
}
