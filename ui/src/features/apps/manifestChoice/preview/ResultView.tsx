import { msg } from "@/i18n";
import M from "../../stepMessages.json";
import type { Output } from "@/components/ManifestCandidates/result";
import L from "@/components/ManifestCandidates/messages.json";
import s from "./preview.module.css";
import { DataTable, Hint, LOADED, Notice, PathText } from "@/foundation";
import { Flex } from "antd";

type Row = Output["objects"][number] & { index: number };

export function ResultView({ result }: { result: Output }) {
  return <Flex vertical gap={12}>
    <Flex vertical gap={4}>
      <strong>{L.digest}</strong>
      <code className={s.digest}>{result.digest}</code>
    </Flex>
    {result.unmatched && <Notice type="warning">{L.unmatched}</Notice>}
    {result.other > 0 && <Notice type="warning">{L.warnings}{msg.common.colon}{result.other}</Notice>}
    <strong>{L.objects} ({result.objects.length})</strong>
    {!result.objects.length ? <Hint>{L.noObjects}</Hint> :
      <DataTable<Row> variant="inset" noFoot density="compact" ariaLabel={L.objects} query={LOADED}
        data={result.objects.map((obj, index) => ({ ...obj, index }))} rowKey={r => String(r.index)} empty={{ title: L.noObjects }}
        columns={[
          { key: "kind", title: L.kind, width: 140, render: (_, r) => r.kind },
          { key: "name", title: L.name, width: 180, render: (_, r) => r.name },
          { key: "namespace", title: M.namespace, width: 140, render: (_, r) => r.namespace || msg.common.empty },
          { key: "replicas", title: M.replicas, width: 88, render: (_, r) => r.replicas ?? msg.common.empty },
          { key: "images", title: L.images, render: (_, r) => r.images.length ? <Flex vertical gap={4}>{r.images.map((image, i) => <PathText key={i} value={image} />)}</Flex> : msg.common.empty },
        ]} />}
  </Flex>;
}
