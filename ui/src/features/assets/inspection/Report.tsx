import { useState } from "react";
import { Button, Segmented, Switch, Flex, Tag } from "antd";
import { useSearchParams } from "react-router";
import { HexGrid, HexLegend, hexSizeFor } from "@/components/Hex/HexGrid";
import { msg } from "@/i18n";
import { formatTime } from "@/lib/format";
import { downloadCsv } from "../util";
import { selectColumn } from "./Picker";
import { channels, filterHosts, type Target } from "./scope";
import { advice, categories, category, channelLabel, fileLabel, groupHosts, statistics, status, tone, type Category, type Row } from "./results";
import L from "./messages.json";
import { DataTable, DescriptionList, FilterSelect, FormDrawer, Hint, LOADED, Mono, NameLink, SearchInput, StatRow, StatTile, StatusDot, Time, type Column, RowActionButton } from "@/foundation";

const C = msg.common;
const labels = { ok: msg.status.check.passed, warn: msg.status.check.warning, err: msg.status.check.failed, idle: msg.status.check.unchecked };

export function exportRows(rows: Row[]) {
  downloadCsv(L.filename, [L.asset, L.host, L.address, L.channelName, L.minion, L.status, L.file, L.tip, L.checkedAt],
    rows.map(r => [r.id, r.name, r.address, channelLabel(r), r.master?.minion, status(r), fileLabel(r), advice(r),
      r.checkedAt ? formatTime(r.checkedAt) : C.empty]));
}

function Channel({ host }: { host: Target }) {
  return host.master ? <Flex vertical gap={2}><Flex gap={8} wrap align="center"><Tag>Salt</Tag></Flex><Hint>{host.master.name}</Hint></Flex> : <Tag>{L.agent}</Tag>;
}

function Summary({ rows, active, select }: { rows: Row[]; active?: Category; select: (key: Category) => void }) {
  const { counts, agents, files, reasons } = statistics(rows);
  const detail = {
    ok: "",
    timeouts: [L.agent + " " + agents, "Salt " + (counts.timeouts - agents)].join(C.titleSep),
    registration: [...reasons].map(([key, n]) => key + " " + n).join(C.titleSep),
    different: L.fileCount + " " + files + " " + L.count,
  };
  return <StatRow>
    {categories.map(key => <StatTile key={key} pressed={key === active} onClick={() => select(key)} value={counts[key]}
      label={<StatusDot tone={key === "ok" ? "success" : key === "registration" ? "warning" : "error"}>{L[key]}</StatusDot>}
      sub={detail[key] || undefined} />)}
  </StatRow>;
}

type ReportProps = { rows: Row[]; busy: boolean; recheck: (row: Row) => void };
export function Report({ rows, busy, recheck }: ReportProps) {
  const [term, setTerm] = useState("");
  const [channel, setChannel] = useState<string>();
  const [onlyBad, setOnlyBad] = useState(true);
  const [selected, mark] = useState(new Set<string>());
  const [selectedOnly, limit] = useState(false);
  const [badFirst, prioritize] = useState(false);
  const [filter, setFilter] = useState<Category>();
  const [last, setLast] = useState<string>();
  const [opened, open] = useState<string>();
  const [page, setPage] = useState(1);
  const [size, setSize] = useState(20);
  const [params, setParams] = useSearchParams();
  const hidden = (params.get("hide") ?? "").split(",").filter(Boolean);
  function change(key: string, value: string) {
    const next = new URLSearchParams(params);
    if (value) next.set(key, value);
    else next.delete(key);
    setParams(next, { replace: true });
  }
  const scoped = filterHosts(selectedOnly && selected.size ? rows.filter(r => selected.has(r.id)) : rows, term, channel);
  const matched = scoped.filter(r => filter ? category(r) === filter : !onlyBad || category(r) !== "ok");
  const candidates = filter ? matched : scoped;
  const hex = params.get("view") === "hex" && candidates.length >= 20;
  const { groups, counts } = groupHosts(candidates);
  const reviewed = !busy && last && rows.find(r => r.id === last);
  const detail = opened && rows.find(r => r.id === opened);
  const current = Math.min(page, Math.max(1, Math.ceil(matched.length / size)));
  const slice = matched.slice((current - 1) * size, current * size);
  function reset() {
    limit(false);
    setPage(1);
    setOnlyBad(false);
    setFilter(undefined);
    setChannel(undefined);
    setTerm("");
  }
  function select(key: Category) {
    limit(false);
    setPage(1);
    setTerm("");
    setChannel(undefined);
    setFilter(key === filter ? undefined : key);
    setOnlyBad(false);
  }
  function locate() {
    reset();
    limit(true);
    change("view", "");
  }
  function switchView(view: string) {
    if (view === "table" && selected.size) {
      const index = matched.findIndex(r => selected.has(r.id));
      if (index >= 0) setPage(Math.floor(index / size) + 1);
      else return locate();
    }
    change("view", view === "hex" ? "hex" : "");
  }
  function check(row: Row) {
    if (busy || !row.binding) return;
    open(undefined);
    setLast(row.id);
    recheck(row);
  }

  const columns: Column<Row>[] = [
    selectColumn(slice, selected, mark),
    { key: "name", title: L.host, render: (_, r) => <Flex vertical gap={2}><Flex gap={8} wrap align="center"><NameLink onClick={() => open(r.id)}>{r.name}</NameLink></Flex><Hint>{r.id}</Hint></Flex> },
    { key: "address", width: 144, title: L.address, render: (_, r) => <Mono>{r.address}</Mono> },
    { key: "channel", width: 164, title: L.channelName, render: (_, r) => <Channel host={r} /> },
    { key: "minion", title: L.minion, width: 124, render: (_, r) => r.master?.minion ?? C.empty },
    { key: "status", title: L.status, width: 116, render: (_, r) => <StatusDot tone={tone(r)}>{status(r)}</StatusDot> },
    { key: "file", title: L.file, width: 96, render: (_, r) => fileLabel(r) },
    { key: "tip", title: L.tip, width: 206, render: (_, r) => advice(r) },
    { key: "ops", title: L.action, width: 80, render: (_, r) =>
      <RowActionButton action={busy || !r.binding
        ? { key: "recheck", label: L.recheck, onClick: () => check(r), disabled: true, disabledReason: r.blocked ?? "" }
        : { key: "recheck", label: L.recheck, onClick: () => check(r) }} /> },
  ];
  return <Flex vertical gap={16}>
    {reviewed && <Flex gap={8} wrap align="center" role="status">
      <strong>{L.recheck} · {reviewed.name} · {reviewed.id}</strong>
      <StatusDot tone={tone(reviewed)}>{status(reviewed)}</StatusDot>
      {reviewed.master && <Hint>{L.file} · {fileLabel(reviewed)}</Hint>}
      <Button size="small" onClick={() => open(reviewed.id)}>{L.detail}</Button>
    </Flex>}
    <Summary rows={rows} active={filter} select={select} />
    <Flex gap={8} wrap align="center" justify="space-between">
      <Flex gap={8} wrap align="center">
        <SearchInput value={term} onChange={v => { setTerm(v); setPage(1); }} placeholder={L.query} width={240} />
        <FilterSelect label={L.channelName} options={channels(rows)} value={channel}
          onChange={k => { setChannel(k); setPage(1); }} width={180} />
        <Flex wrap align="center" gap={4}><Switch size="small" checked={onlyBad} aria-label={L.onlyBad}
          onChange={v => { setFilter(undefined); setOnlyBad(v); setPage(1); }} />{L.onlyBad}</Flex>
        {(term || channel || filter || onlyBad || selectedOnly) && <Button type="link" size="small" onClick={reset}>{L.showAll}</Button>}
      </Flex>
      {candidates.length >= 20 && <Segmented value={hex ? "hex" : "table"}
        options={[{ value: "table", label: msg.assets.hosts.viewTable }, { value: "hex", label: msg.assets.hosts.viewHex }]}
        onChange={switchView} />}
    </Flex>
    {!!selected.size && <Flex gap={8} wrap align="center">
      <Hint>{C.selected(String(selected.size), L.count)}</Hint>
      <Button size="small" onClick={locate}>{L.showSelection}</Button>
      <Button size="small" onClick={() => { mark(new Set()); limit(false); }}>{C.clearSelection}</Button>
    </Flex>}
    {hex ? <Flex vertical gap={12}>
      <Flex wrap align="center" gap={4}><Switch size="small" checked={badFirst} aria-label={L.badFirst} onChange={prioritize} />{L.badFirst}</Flex>
      <HexLegend mode="check" counts={counts} labels={labels} hidden={hidden}
        onToggle={key => change("hide", (hidden.includes(key) ? hidden.filter(k => k !== key) : [...hidden, key]).join(","))} />
      {/* 点击远端格子时不让外框先滚回首格，键盘仍由蜂窝本身接收焦点。 */}
      <div onMouseDown={e => {
        if (e.button === 0 && e.target instanceof Element && e.target.closest('[role="gridcell"]')) e.preventDefault();
      }}>
        <HexGrid mode="check" badFirst={badFirst} selected={selected} onSelect={mark} hint={C.hexHint} groups={groups} labels={labels} hidden={onlyBad ? [...hidden, "ok"] : hidden}
          size={hexSizeFor(candidates.length)} onOpen={item => open(item.id)} ariaLabel={L.allTargets} />
      </div>
      <Hint>{C.totalOf(String(candidates.length), L.count)}</Hint>
    </Flex> : <DataTable<Row> variant="inset" ariaLabel={L.allTargets} columns={columns} rowKey={r => r.id} query={LOADED}
      data={slice} total={matched.length} page={current} pageSize={size}
      onPageChange={(next, nextSize) => { setPage(next); setSize(nextSize); }}
      empty={{ title: onlyBad && scoped.length ? L.noProblems : L.noMatch }} />}
    {detail && <FormDrawer open readOnly title={detail.name} size={480} onClose={() => open(undefined)} onSubmit={() => open(undefined)}
      extraFooter={<Button type="primary" disabled={busy || !detail.binding} onClick={() => check(detail)}>{L.recheck}</Button>}>
      <DescriptionList columns={1} items={[
        { label: L.asset, value: <Mono>{detail.id}</Mono> },
        ...(detail.nodeId ? [{ label: L.nodeId, value: <Mono>{detail.nodeId}</Mono> }] : []),
        { label: L.address, value: <Mono>{detail.address}</Mono> },
        { label: L.channelName, value: <Channel host={detail} /> },
        { label: L.minion, value: detail.master?.minion ?? C.empty },
        { label: L.status, value: <StatusDot tone={tone(detail)}>{status(detail)}</StatusDot> },
        { label: L.file, value: fileLabel(detail) },
        { label: L.tip, value: advice(detail) },
        { label: L.checkedAt, value: <Time value={detail.checkedAt} /> },
      ]} />
    </FormDrawer>}
  </Flex>;
}
