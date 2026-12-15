import { useLayoutEffect, useRef, useState } from "react";
import { Modal, Radio } from "antd";
import { Field, Sub, VStack } from "@/components/Layout/Layout";
import { LinkButton } from "@/components/IconButton/IconButton";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import { isApiError } from "@/lib/request/errors";
import { errorText } from "@/lib/query/action";
import { envApi } from "@/lib/env";
import { api, enc } from "@/lib/request/client";
import type { DeployTemplate } from "../api";
import { VersionSelect } from "../versions/VersionControls";
import { hasRevision, useVersions, validVersion } from "../versions/requests";
import V from "../versions/messages.json";
import M from "./templateExportMessages.json";

type Props = { env: string; template: Pick<DeployTemplate, "id" | "name">; onClose: () => void };

export function TemplateExportDialog({ env, template, onClose }: Props) {
  const list = useVersions(env, template.id);
  const [version, setVersion] = useState<string>();
  const [pending, setPending] = useState(false);
  const [failure, setFailure] = useState<unknown>();
  const inFlight = useRef(false);
  // 取消或切换环境后，已发出的只读请求即使返回也不能触发下载。
  useLayoutEffect(
    () => () => {
      inFlight.current = false;
    },
    [],
  );
  const close = () => {
    inFlight.current = false;
    onClose();
  };
  const data = list.data;
  const selected = data?.items.find((row) => row.version === (version ?? data.currentVersion));
  const unavailable =
    !data ||
    data.templateId !== template.id ||
    !selected ||
    typeof selected.version !== "string" ||
    !validVersion(selected.version) ||
    !hasRevision(selected.revision);
  const error = list.error ?? failure;
  const denied = isApiError(error) && [401, 403].includes(error.status);
  const ready = !list.isFetching && !list.isError && !unavailable && !denied;
  const download = async () => {
    if (!ready || !selected || inFlight.current) return;
    const { version, revision } = selected;
    inFlight.current = true;
    setPending(true);
    setFailure(undefined);
    try {
      // 解析结果只用于核对元数据。原始响应中的 64 位编号不能经 JS Number 再序列化。
      const body = await api.get<Blob>(envApi(env, `/deploy/templates/${enc(template.id)}/export`), {
        query: { version, revision },
        responseType: "blob",
        expectedStatus: 200,
      });
      const bytes = await body.arrayBuffer();
      if (!inFlight.current) return;
      let file;
      try {
        file = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
      } catch {
        throw new Error(M.invalid);
      }
      const row = file?.template;
      if (
        file?.formatVersion !== 2 ||
        row?.id !== template.id ||
        row.version !== version ||
        row.revision !== revision
      ) {
        throw new Error(M.invalid);
      }
      const url = URL.createObjectURL(new Blob([bytes], { type: "application/json;charset=utf-8" }));
      try {
        const a = document.createElement("a");
        a.download = (row.name || template.name) + "-" + version + ".json";
        a.href = url;
        a.click();
      } finally {
        URL.revokeObjectURL(url);
      }
      close();
    } catch (err) {
      if (!inFlight.current) return;
      inFlight.current = false;
      setPending(false);
      setFailure(err);
    }
  };
  return (
    <Modal
      open
      title={M.title}
      width={520}
      okText={msg.apps.templates.export}
      cancelText={msg.common.cancel}
      onCancel={close}
      onOk={() => void download()}
      okButtonProps={{ loading: pending, disabled: !ready }}
    >
      <VStack gap={16}>
        <Field label={msg.apps.templates.cols.name}>{template.name}</Field>
        <Field label={V.title} required>
          <VersionSelect
            list={list}
            version={selected?.version}
            disabled={pending || list.isFetching || denied}
            onChange={(value) => {
              setVersion(value);
              setFailure(undefined);
            }}
          />
        </Field>
        <Field label={M.format}>
          <Radio.Group aria-label={M.format} value="json" options={[{ value: "json", label: M.json }]} />
          <Sub>{M.scope}</Sub>
        </Field>
        {denied ? (
          <Notice type="warning">{M.denied}</Notice>
        ) : !list.isFetching && (error || unavailable) ? (
          <Notice
            type="error"
            action={
              <LinkButton
                onClick={() => {
                  setFailure(undefined);
                  setVersion(undefined);
                  void list.refetch();
                }}
              >
                {V.retry}
              </LinkButton>
            }
          >
            {error ? errorText(error) : data?.items.length === 0 ? V.empty : V.unavailable}
          </Notice>
        ) : null}
      </VStack>
    </Modal>
  );
}
