import { useState } from "react";
import { Button } from "@/kit";
import { formatTime } from "@/lib/format";
import type { DeployTemplate } from "../api";
import { VersionSelect } from "../versions/VersionControls";
import { hasRevision, type useVersions } from "../versions/requests";
import { StackTemplateDrawer } from "./StackTemplateDrawer";
import type { StackChoice } from "./requests";
import M from "./messages.json";

type Props = {
  env: string;
  id: string;
  version?: string;
  template?: DeployTemplate;
  versions: ReturnType<typeof useVersions>;
  manual: boolean;
  busy: boolean;
  loading: boolean;
  change: (choice: StackChoice) => void;
};

export function StackTemplateCard({ env, id, version, template, versions, manual, busy, loading, change }: Props) {
  const [open, setOpen] = useState(false);
  const placeholder = !id ? M.empty : loading ? M.verify : manual && !version ? M.manual : M.unavailable;
  const selectVersion = (value: string) => {
    const row = versions.data?.items.find(v => v.version === value);
    if (row && hasRevision(row.revision)) change({ id, version: value, revision: row.revision });
  };

  return <>
    <div className="flex items-center flex-wrap gap-3 min-h-8">
      <div className="flex-[1_1_14rem] min-w-0">
        <div className="font-semibold truncate" title={template?.name}>{template?.name ?? placeholder}</div>
        {template && <div className="text-muted-foreground text-13 [overflow-wrap:anywhere]">
          {M.ordinary} · {template.steps.length} {M.steps} · {M.updated} {template.updatedAt ? formatTime(template.updatedAt) : M.unknown}
        </div>}
      </div>
      <div className="flex flex-wrap gap-2 items-center">
        {id && <VersionSelect list={versions} version={version} disabled={busy || versions.isFetching} onChange={selectVersion} />}
        <Button variant="outline" disabled={busy} aria-label={id ? M.changeLabel : M.choose} onClick={() => setOpen(true)}>
          {id ? M.switch : M.choose}
        </Button>
      </div>
    </div>
    {open && !busy && <StackTemplateDrawer bound={versions} env={env} id={id} version={version} manual={manual}
      close={() => setOpen(false)} apply={choice => { setOpen(false); change(choice); }} />}
  </>;
}
