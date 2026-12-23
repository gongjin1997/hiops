import { msg } from '@/i18n'
import M from '../../stepMessages.json'
import type { Output } from '@/domain/ManifestCandidates/result'
import L from '@/domain/ManifestCandidates/messages.json'
import { DataTable, Hint, LOADED, Notice, PathText } from '@/kit'

type Row = Output['objects'][number] & { index: number }

export function ResultView({ result }: { result: Output }) {
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <strong>{L.digest}</strong>
        <code className="font-mono [overflow-wrap:anywhere]">{result.digest}</code>
      </div>
      {result.unmatched && <Notice type="warning">{L.unmatched}</Notice>}
      {result.other > 0 && (
        <Notice type="warning">
          {L.warnings}
          {msg.common.colon}
          {result.other}
        </Notice>
      )}
      <strong>
        {L.objects} ({result.objects.length})
      </strong>
      {!result.objects.length ? (
        <Hint>{L.noObjects}</Hint>
      ) : (
        <DataTable<Row>
          variant="inset"
          noFoot
          density="compact"
          ariaLabel={L.objects}
          query={LOADED}
          data={result.objects.map((obj, index) => ({ ...obj, index }))}
          rowKey={(r) => String(r.index)}
          empty={{ title: L.noObjects }}
          columns={[
            { key: 'kind', title: L.kind, width: 140, render: (_, r) => r.kind },
            { key: 'name', title: L.name, width: 180, render: (_, r) => r.name },
            {
              key: 'namespace',
              title: M.namespace,
              width: 140,
              render: (_, r) => r.namespace || msg.common.empty,
            },
            {
              key: 'replicas',
              title: M.replicas,
              width: 88,
              render: (_, r) => r.replicas ?? msg.common.empty,
            },
            {
              key: 'images',
              title: L.images,
              render: (_, r) =>
                r.images.length ? (
                  <div className="flex flex-col gap-1">
                    {r.images.map((image, i) => (
                      <PathText key={i} value={image} />
                    ))}
                  </div>
                ) : (
                  msg.common.empty
                ),
            },
          ]}
        />
      )}
    </div>
  )
}
