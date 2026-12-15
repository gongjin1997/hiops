import { useState } from "react";
import { Button } from "antd";
import { Layers } from "lucide-react";
import { formatTime } from "@/lib/format";
import type { DeployTemplate } from "../api";
import { VersionSelect } from "../versions/VersionControls";
import { hasRevision, type useVersions } from "../versions/requests";
import { StackTemplateDrawer } from "./StackTemplateDrawer";
import type { StackChoice } from "./requests";
import M from "./messages.json";
import s from "./stackTemplates.module.css";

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
    <div className={s.picked}>
      <span className={s.tile}><Layers size={19} aria-hidden /></span>
      <div className={s.text}>
        <div className={s.name} title={template?.name}>{template?.name ?? placeholder}</div>
        {template && <div className={s.meta}>
          {M.ordinary} · {template.steps.length} {M.steps} · {M.updated} {template.updatedAt ? formatTime(template.updatedAt) : M.unknown}
        </div>}
      </div>
      <div className={s.actions}>
        {id && <VersionSelect list={versions} version={version} disabled={busy || versions.isFetching} onChange={selectVersion} />}
        <Button disabled={busy} aria-label={id ? M.changeLabel : M.choose} onClick={() => setOpen(true)}>
          {id ? M.switch : M.choose}
        </Button>
      </div>
    </div>
    {open && !busy && <StackTemplateDrawer bound={versions} env={env} id={id} version={version} manual={manual}
      close={() => setOpen(false)} apply={choice => { setOpen(false); change(choice); }} />}
  </>;
}
