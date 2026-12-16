import { Sub, VStack } from "@/components/Layout/Layout";
import { Notice } from "@/components/Notice/Notice";
import { msg } from "@/i18n";
import M from "../../stepMessages.json";
import type { Output } from "@/components/ManifestCandidates/result";
import L from "@/components/ManifestCandidates/messages.json";
import s from "./preview.module.css";

export function ResultView({ result }: { result: Output }) {
  return <VStack gap={12}>
    <VStack gap={4}>
      <strong>{L.digest}</strong>
      <code className={s.digest}>{result.digest}</code>
    </VStack>
    {result.unmatched && <Notice type="warning">{L.unmatched}</Notice>}
    {result.other > 0 && <Notice type="warning">{L.warnings}{msg.common.colon}{result.other}</Notice>}
    <strong>{L.objects} ({result.objects.length})</strong>
    {!result.objects.length ? <Sub>{L.noObjects}</Sub> : <div className={s.scroll}>
      <table className={s.table} aria-label={L.objects}>
        <thead><tr><th>{L.kind}</th><th>{L.name}</th><th>{M.namespace}</th><th>{M.replicas}</th><th>{L.images}</th></tr></thead>
        <tbody>
          {result.objects.map((obj, index) => <tr key={index}>
            <td>{obj.kind}</td><td>{obj.name}</td><td>{obj.namespace || msg.common.empty}</td>
            <td>{obj.replicas ?? msg.common.empty}</td>
            <td>{obj.images.length ? obj.images.map((image, i) => <div key={i}>{image}</div>) : msg.common.empty}</td>
          </tr>)}
        </tbody>
      </table>
    </div>}
  </VStack>;
}
