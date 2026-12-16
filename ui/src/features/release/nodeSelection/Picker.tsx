import { useState } from "react";
import { Button, Checkbox } from "antd";
import { msg } from "@/i18n";
import { DataTable, LOADED, type Column } from "@/components/DataTable/DataTable";
import { Mono } from "@/components/Display/Display";
import { HexGrid, HexLegend } from "@/components/Hex/HexGrid";
import { HStack, Sub, VStack } from "@/components/Layout/Layout";
import { FormDrawer } from "@/components/Overlay/Forms";
import { FilterSelect, SearchInput } from "@/components/Toolbar/Toolbar";
import picker from "@/components/HostPicker/hostPicker.module.css";
import type { Artifact } from "../catalog/data";
import { canShowUpgrade, classify, predecessor, toggleSelection, type Option } from "./installation";
import { counts, versionGrid } from "./tasks";
import { useGridView } from "./view";
import T from "./text.json";
import s from "./nodes.module.css";

type Props = {
  rows: Option[]; artifact: Artifact; application: string; target: string; initial: string[];
  cancel: () => void; confirm: (ids: string[]) => void;
};
const labels = T.versions;
export function NodePicker({ rows, artifact, application, target, initial, cancel, confirm }: Props) {
  const [selected, setSelected] = useState(() => new Set(initial));
  const [q, setQ] = useState("");
  const [state, setState] = useState<string>();
  const [different, setDifferent] = useState(false);
  const [page, setPage] = useState(1);
  const [size, setSize] = useState(20);
  const [error, setError] = useState("");
  const view = useGridView(versionGrid(rows.length), labels);
  const previous = predecessor(rows, artifact.id);
  const status = (n: Option) => classify(n, artifact.id, previous);
  const filtered = rows.filter(n => (!state || status(n) === state) && (!different || canShowUpgrade(status(n))) &&
    [n.name, n.address, n.id].some(v => v?.toLowerCase().includes(q.trim().toLowerCase())));
  const items = filtered.map(n => {
    const it = n.installation;
    const known = it?.state === "known" ? it : undefined;
    return { id: n.id, state: status(n), name: n.name + " · " + n.id, ip: n.address,
      version: known?.artifactVersion, why: known ? [labels[status(n)], known.artifactName, known.artifactId, known.releaseId].join(" · ") : undefined };
  });
  const totals = counts(items);
  const pageRows = filtered.slice((page - 1) * size, page * size);
  const ids = pageRows.map(r => r.id);
  const all = !!ids.length && ids.every(id => selected.has(id));
  const change = (next?: Set<string>) => {
    if (!next || next.size > 100) { setError(T.limit); return; }
    setError("");
    setSelected(next);
  };
  const toggle = (id: string) => change(toggleSelection(selected, [id], !selected.has(id)));
  const columns: Column<Option>[] = [
    { key: "pick", title: <Checkbox aria-label={T.all} checked={all} indeterminate={!all && ids.some(id => selected.has(id))}
      onChange={e => change(toggleSelection(selected, ids, e.target.checked))} />, width: 50,
      render: (_, n) => <Checkbox aria-label={n.name + " · " + n.id} checked={selected.has(n.id)} onChange={() => toggle(n.id)} /> },
    { key: "node", title: T.name, priority: 1, render: (_, n) => <VStack gap={4}>
      <strong>{n.name}</strong><Sub>{n.id} · {n.address}</Sub></VStack> },
    { key: "state", title: T.status, priority: 1, width: 120, render: (_, n) => labels[status(n)] },
    { key: "installed", title: T.installed, priority: 1, render: (_, n) => n.installation?.state === "known"
      ? <VStack gap={4}><Mono>{n.installation.artifactName} · {n.installation.artifactVersion}</Mono><Sub>{n.installation.artifactId}</Sub></VStack>
      : msg.common.empty },
  ];
  return <FormDrawer open title={T.choose + " · " + application + " · " + target} size={720} onClose={cancel}
    submitText={msg.common.ok} error={error} onSubmit={() => {
      if (selected.size < 1 || selected.size > 100 || [...selected].some(id => !rows.some(n => n.id === id))) { setError(T.limit); return; }
      confirm([...selected]);
    }} extraFooter={<span className={picker.footCount}>{T.selected} {selected.size} / 100 {T.unit}</span>}>
    <div className={picker.drawerBody}>
      <HStack justify="between">
        <strong>{T.target} · {artifact.name} · {artifact.version} · {artifact.id}</strong>
        {view.switcher}
      </HStack>
      <Sub>{T.help}</Sub>
      <HStack>
        <SearchInput width={220} value={q} placeholder={T.find} onChange={v => { setQ(v); setPage(1); }} />
        <FilterSelect label={T.status} value={state} onChange={v => { setState(v); setPage(1); }}
          options={Object.entries(labels).map(([value, label]) => ({ value, label }))} />
        <Checkbox checked={different} onChange={e => { setDifferent(e.target.checked); setPage(1); }}>{T.different}</Checkbox>
      </HStack>
      <HStack>
        <Button disabled={!filtered.length} onClick={() => change(toggleSelection(selected, filtered.map(n => n.id), true))}>{T.add}</Button>
        <Button disabled={!selected.size} onClick={() => change(new Set())}>{T.clear}</Button>
        {(q || state || different) && <Button type="link" onClick={() => { setQ(""); setState(undefined); setDifferent(false); setPage(1); }}>{T.reset}</Button>}
        <Sub>{filtered.length} {T.unit}</Sub>
      </HStack>
      {view.hex && items.length ? <div className={s.grid}>
        <VStack gap={12}>
          <HexLegend mode="version" counts={totals} hidden={view.hidden} onToggle={view.toggle} labels={labels} />
          {!!totals.unknown && <HStack><Button size="small" aria-pressed={!view.hidden.includes("unknown")}
            onClick={() => view.toggle("unknown")}>{labels.unknown} {totals.unknown}</Button><Sub>{T.unverified}</Sub></HStack>}
          <HexGrid mode="version" ariaLabel={T.distribution} labels={labels} selected={selected} hidden={view.hidden}
            groups={[{ key: "known", name: application + " · " + target, items: items.filter(it => it.state !== "unknown") },
              { key: "unknown", name: labels.unknown, items: items.filter(it => it.state === "unknown") }].filter(g => g.items.length)}
            onSelect={change} onOpen={n => toggle(n.id)} hint={T.toggle} />
        </VStack>
      </div> : <DataTable columns={columns} data={pageRows} rowKey={n => n.id} query={LOADED} total={filtered.length}
        page={page} pageSize={size} onPageChange={(p, limit) => { setPage(p); setSize(limit); }}
        empty={{ title: T.noMatch }} ariaLabel={T.distribution} />}
    </div>
  </FormDrawer>;
}
