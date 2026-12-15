import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { Notice } from "@/components/Notice/Notice";
import { EmptyState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { msg } from "@/i18n";
import type { VersionDiff } from "../api";
import { diffActionTone } from "../util";
import L from "../versionScriptDiff.json";

const V = msg.delivery.versions;
type Change = { key: string; service: string; action: keyof typeof L.action };
const columns: Column<Change>[] = [
  { key: "key", title: V.scriptCols.name, render: (_, row) => <Mono>{row.key}</Mono> },
  { key: "service", title: V.diffCols.service, priority: 1, dataIndex: "service" },
  {
    key: "change", title: V.diffCols.action, priority: 1, width: 110,
    render: (_, row) => <StatusDot tone={diffActionTone(row.action)}>{L.action[row.action]}</StatusDot>,
  },
];

export function VersionScriptDiff({ scripts }: { scripts?: VersionDiff["scripts"] | null }) {
  if (scripts === undefined) return <Notice type="warning">{L.missing}</Notice>;
  // CompareVersions 的空切片会编码为 null。只有完整的未变化列表才能确认脚本相同。
  if (scripts === null || (Array.isArray(scripts) && !scripts.length)) return <EmptyState title={L.empty} />;
  if (!Array.isArray(scripts)) return <Notice type="warning">{L.incomplete}</Notice>;

  const changes: Change[] = [];
  let incomplete = false;
  for (const item of scripts) {
    const { key, service, action } = item ?? {};
    if (typeof key !== "string" || !key.trim() || (service != null && typeof service !== "string") ||
      (action !== "added" && action !== "changed" && action !== "removed" && action !== "unchanged")) {
      incomplete = true;
    } else if (action !== "unchanged") {
      // 只取脚本名、服务和变化类型，忽略自由文本及脚本内容。
      changes.push({ key, service: service?.trim() || L.noService, action });
    }
  }
  if (!changes.length && !incomplete) return <EmptyState title={L.unchanged} />;
  return <>
    {incomplete && <Notice type="warning">{L.incomplete}</Notice>}
    {changes.length > 0 && <DataTable inset noFoot ariaLabel={V.diffSections.scripts} columns={columns}
      data={changes} empty={{ title: L.unchanged }} rowKey={row => JSON.stringify([row.service, row.key])} query={LOADED} />}
  </>;
}
