import { msg } from '@/i18n'
import { CandidateSelect } from '@/domain/ManifestCandidates/CandidateSelect'
import {
  snapshotPage,
  type Page,
  type Snapshot,
  type Target,
  type Version,
} from '@/domain/ManifestCandidates/catalog'
import L from '@/domain/ManifestCandidates/messages.json'
import X from '@/domain/ManifestCandidates/candidateMessages.json'
import { Hint, Select } from '@/kit'

type Props = {
  target: Target
  version?: Version
  initial?: Page<Snapshot>
  selected?: Snapshot
  busy: boolean
  authorized: () => boolean
  choose: (source: Snapshot) => void
  reject: (error: unknown) => void
}

export function SnapshotChoice({
  target,
  version,
  initial,
  selected,
  busy,
  authorized,
  choose,
  reject,
}: Props) {
  if (busy) return <Hint>{X.snapshotLoading}</Hint>
  if (!version || !initial)
    return <Select disabled aria-label={L.source} placeholder={L.chooseSource} />
  return (
    <>
      <CandidateSelect
        key={version.id}
        label={L.source}
        placeholder={X.snapshots}
        empty={X.noSnapshots}
        noMatch={X.noSnapshots}
        initial={initial}
        value={selected}
        authorized={authorized}
        fixed={{ ref: 'current', name: L.current, product: version.product }}
        option={(s) => ({
          value: s.ref,
          label:
            s.ref === 'current' ? L.current : [L.snapshot, s.name, s.ref].join(msg.common.titleSep),
        })}
        read={(q, cursor, req) => snapshotPage(target, version, q, cursor, req)}
        choose={choose}
        reject={reject}
      />
      {!initial.items.length && !initial.nextCursor && <Hint>{L.noSnapshot}</Hint>}
    </>
  )
}
