import { useState } from "react";
import { Button, Checkbox, Input, Segmented, Select, Flex } from "antd";
import { msg } from "@/i18n";
import { isValidSha256 } from "../util";
import { Picker } from "./Picker";
import { selectTargets, type Scope, type Target } from "./scope";
import type { FileCheck } from "./requests";
import { useScope, type Access } from "./useScope";
import L from "./messages.json";
import { Field, FormModal, Hint, Notice } from "@/foundation";

type Props = Access & { onClose: () => void; onRun: (targets: Target[], file?: FileCheck) => void };
type Method = "manual" | "rule";

export function validPath(path: string) {
  const root = "/opt/hiops/files/";
  return path.startsWith(root) && path.length <= 512 &&
    path.slice(root.length).split("/").every(s => /^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$/.test(s));
}

export function Setup({ env, allowed, onClose, onRun }: Props) {
  const scope = useScope({ env, allowed });
  const [mode, setMode] = useState<Scope>("all");
  const [channel, setChannel] = useState("");
  const [marked, setMarked] = useState(new Set<string>());
  const [picking, pick] = useState(false);
  const [method, setMethod] = useState<Method>();
  const [rule, setRule] = useState<string>();
  const [path, setPath] = useState("");
  const [sha, setSha] = useState("");
  const [error, setError] = useState<string>();
  const hosts = scope.hosts ?? [];
  const chosen = selectTargets(hosts, mode, channel, marked);
  const ready = chosen.filter(h => h.binding);
  const salt = ready.filter(h => h.master);
  const owner = salt.length === 1 ? salt[0] : undefined;
  const blocked = chosen.length - ready.length;
  const files = scope.files;

  function changeFile(next?: Method) {
    setError(undefined);
    setMethod(next);
    setRule(undefined);
    if (next === "rule" && owner) void scope.loadFiles(owner.id);
    else scope.resetFiles();
  }

  function reset(next: Scope) {
    changeFile();
    setMode(next);
    setChannel("");
    setMarked(new Set());
    if (channel || scope.error) void scope.load();
  }

  function submit() {
    if (!allowed() || picking || scope.loading || scope.error || !hosts.length) return;
    if (mode === "channel" && !channel) return setError(L.noChannel);
    if (!chosen.length) return setError(L.nothing);
    if (method === "manual") {
      if (!validPath(path)) return setError(L.pathError);
      if (!sha.startsWith("sha256:") || sha.length !== 71 || !isValidSha256(sha.slice(7))) return setError(L.shaError);
      return onRun(chosen, { path, sha256: sha.toLowerCase() });
    }
    if (method === "rule") {
      if (!owner || !rule || !files.items?.some(r => r.assetId === owner.id && r.ruleVersion === rule)) return setError(L.noChoice);
      return onRun(chosen, { ruleVersion: rule, assetId: owner.id });
    }
    onRun(chosen);
  }

  return <FormModal open title={L.start} onClose={onClose} onSubmit={submit}
    readOnly={!!scope.loading || !!scope.error || !hosts.length}
    submitText={chosen.length && !ready.length ? L.blockedSubmit : L.submit} error={scope.error ? undefined : error}>
    <Flex vertical gap={16}>
      {scope.error ? <Flex vertical gap={8}>
        <Notice type="error">{scope.error}</Notice>
        <Button onClick={() => reset("all")}>{L.scopeRefresh}</Button>
      </Flex> : <>
        <Field label={L.scope} required>
          <Segmented<Scope> block value={mode} onChange={reset}
            options={[{ value: "all", label: L.all }, { value: "channel", label: L.channel }, { value: "selected", label: L.selected }]} />
          {mode === "channel" && <Select aria-label={L.channelName} placeholder={L.chooseChannel} value={channel || undefined}
            showSearch={{ optionFilterProp: "label" }} options={scope.options} onChange={v => {
              changeFile();
              setChannel(v);
              void scope.load(v);
            }} />}
          {mode === "selected" && <Button disabled={!hosts.length} onClick={() => pick(true)}>
            {L.choose} {marked.size || ""}
          </Button>}
        </Field>
        {scope.loading ? <span role="status">{scope.loading}</span> :
          !hosts.length ? <Notice>{mode === "channel" ? L.noMatch : L.none}</Notice> :
          <Flex vertical gap={4}>
            <Flex gap={8} wrap align="center"><strong>{L.planCount} {chosen.length} {L.count}</strong>
              <Hint>{L.targetsReady} {ready.length} {L.count}</Hint>
              {!!blocked && <Hint>{L.unconfirmed} {blocked} {L.count}</Hint>}
            </Flex>
            {!!blocked && <Hint>{L.blockedHint}</Hint>}
          </Flex>}
        {!!ready.length && <Field label={L.check} required>
          <Flex gap={8} wrap align="center"><Checkbox checked disabled>{L.reply}</Checkbox>
            <Checkbox checked={!!method} disabled={!salt.length} onChange={e => changeFile(e.target.checked ? "manual" : undefined)}>{L.digest}</Checkbox>
          </Flex>
          <Hint>{salt.length ? L.digestHint : L.noSalt}</Hint>
        </Field>}
        {method && !!salt.length && <Flex vertical gap={8}>
          <Segmented<Method> block value={method} onChange={changeFile}
            options={[{ value: "manual", label: L.manual }, { value: "rule", label: L.rule, disabled: !owner }]} />
          {!owner && <Hint>{L.ruleHint}</Hint>}
          {method === "manual" ? <>
            <Field label={L.filePath} required><Input aria-label={L.filePath} value={path} placeholder={L.pathLabel}
              onChange={e => { setPath(e.target.value); setError(undefined); }} /></Field>
            <Field label={L.sha} required><Input aria-label={L.sha} value={sha} placeholder={L.checksumLabel}
              onChange={e => { setSha(e.target.value); setError(undefined); }} /></Field>
          </> : owner && <>
            <Hint><span title={owner.id}>{owner.name} · {owner.address}</span></Hint>
            {files.loading && <span role="status">{L.loadingRules}</span>}
            {files.error && <Flex gap={8} wrap align="center"><Notice type="error">{files.error}</Notice>
              <Button onClick={() => changeFile("rule")}>{msg.common.retry}</Button></Flex>}
            {files.items && (files.items.length ? <>
              <Select aria-label={L.rule} value={rule} placeholder={L.noChoice} onChange={v => { setRule(v); setError(undefined); }}
                options={files.items.map(r => ({ value: r.ruleVersion, label: r.destination }))} />
              {files.items.length === 200 && <Hint>{L.limitRules}</Hint>}
            </> : <Notice>{L.noRule}</Notice>)}
          </>}
        </Flex>}
        <Hint>{L.plan}</Hint>
      </>}
    </Flex>
    {picking && !scope.error && <Picker hosts={hosts} value={marked} onClose={() => pick(false)}
      onConfirm={ids => { setMarked(ids); changeFile(); pick(false); }} />}
  </FormModal>;
}
