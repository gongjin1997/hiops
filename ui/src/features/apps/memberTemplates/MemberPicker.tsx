import { useState } from "react";
import { Button, Modal } from "antd";
import { DataTable, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { HStack, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { ErrorState } from "@/components/States/States";
import { SearchInput } from "@/components/Toolbar/Toolbar";
import { msg } from "@/i18n";
import type { DeployTemplate } from "../api";
import { VersionSelect } from "../versions/VersionControls";
import { hasCommon, hasRevision, useDetail, useVersions, validVersion } from "../versions/requests";
import { selectable, useCandidates } from "./candidates";
import type { DraftMember } from "./draft";
import M from "./messages.json";
import s from "./memberTemplates.module.css";

interface Props {
  env: string;
  member: DraftMember;
  cancel: () => void;
  confirm: (selected: DeployTemplate) => void;
}

type Choice = { row: DeployTemplate; version: string; revision?: string };

export function MemberPicker({ env, member, cancel, confirm }: Props) {
  const [q, setQ] = useState("");
  const [page, setPage] = useState(1);
  const [pageSize, setPageSize] = useState(20);
  const [choice, setChoice] = useState<Choice>();
  const query = useCandidates(env, page, pageSize, q);
  const data = query.isSuccess ? query.data : undefined;
  const row = choice?.row;
  const versions = useVersions(env, row?.id);
  const visible = data?.items.find(t => t.id === row?.id);
  const selected = versions.data?.items.find(item => item.version === choice?.version);
  // 旧选择只认原版本。版本表或修订变化时请用户重选，不回退到当前版。
  const eligible = row && selected && !versions.isFetching && !versions.isError &&
    typeof selected.version === "string" && validVersion(selected.version) && hasRevision(selected.revision) &&
    versions.data?.currentVersion === row.version && versions.data.revision === row.revision &&
    (!choice?.revision || selected.revision === choice.revision);
  const detail = useDetail(env, eligible ? row.id : undefined,
    { version: selected?.version, revision: selected?.revision });
  const ready = eligible && data && !query.isFetching &&
    (!visible || (visible.version === row.version && visible.revision === row.revision)) &&
    detail.isSuccess && !detail.isFetching && !hasCommon(detail.data.steps);
  const choose = (item: DeployTemplate) => {
    if (choice?.row.id === item.id && choice.row.revision === item.revision) return;
    const prior = member.templateId === item.id && member.templateVersion;
    setChoice({ row: item, version: prior || item.version, revision: prior ? member.revision : item.revision });
  };
  const reset = (next = "") => {
    setQ(next.trim());
    setPage(1);
  };
  const columns: Column<DeployTemplate>[] = [
    { key: "name", title: msg.apps.templates.cols.name, render: (_, t) => <span title={t.name}>{t.name}</span> },
    { key: "version", title: M.current, width: 156, priority: 1, render: (_, t) => <Mono>{t.version}</Mono> },
    { key: "ops", width: 100, title: msg.apps.templates.cols.actions, render: (_, t) =>
      <Button size="small" disabled={!selectable(t) || query.isFetching} onClick={() => choose(t)}
        title={selectable(t) ? undefined : M.unavailable} aria-pressed={visible === t}>
        {visible === t ? M.selected : M.select}
      </Button> },
  ];

  return <Modal open title={M.title} width={744} centered onCancel={cancel} cancelText={msg.common.cancel}
    okText={M.apply} okButtonProps={{ disabled: !ready }}
    onOk={() => { if (ready) confirm(detail.data); }}>
    <VStack gap={12}>
      <HStack justify="between">
        <SearchInput value={q} onChange={reset} placeholder={M.search} />
        <Button onClick={() => void query.refetch()} loading={query.isFetching}>
          {msg.common.refresh}
        </Button>
      </HStack>
      {data && data.total === undefined && <Notice action={page > 1 &&
        <Button size="small" onClick={() => reset(q)}>{M.first}</Button>}>{M.limited}</Notice>}
      <div className={s.list}>
        <DataTable key={JSON.stringify([page, pageSize, q])} columns={columns} rowKey={t => t.id}
          query={query} data={data?.items} page={page} pageSize={pageSize} total={data?.total}
          noFoot={data?.total === undefined} density="compact"
          onPageChange={(p, size) => { setPage(p); setPageSize(size); }}
          empty={{ title: M.none, action: page > 1 && <Button onClick={() => reset(q)}>{M.first}</Button> }}
          noMatch={!!q && { title: M.noMatch, onClear: () => reset() }} />
      </div>
      {!choice ? <span className="hi-hint">{M.hint}</span> :
        <div className={s.selection}>
          <span className={s.name} title={choice.row.name}>{choice.row.name}</span>
          <VersionSelect list={versions} version={choice.version} label={M.version}
            onChange={version => setChoice({ row: choice.row, version,
              revision: versions.data?.items.find(v => v.version === version)?.revision })} />
          <span role="status" className="hi-hint">
            {ready ? M.confirmed : query.isFetching || versions.isFetching || detail.isFetching ? M.loading : M.changed}
          </span>
        </div>}
      {row && versions.error && <ErrorState error={versions.error} onRetry={() => void versions.refetch()} />}
      {eligible && detail.error && <ErrorState error={detail.error} onRetry={() => void detail.refetch()} />}
    </VStack>
  </Modal>;
}
