// 使用登记：谁在用、用来做什么，和以往的登记。登记、归还在页面标题的操作里。
import { msg } from '@/i18n'
import {
  type Column,
  DataTable,
  DescriptionList,
  Notice,
  PaneSection,
  SectionTitle,
  Status,
  Time,
  TIME_WIDTH,
} from '@/kit'
import { type Host, type HostRequest, useHostRequests } from '../../api'
import M from '../../hostMessages.json'

const U = msg.assets.hostDetail.usage

export function Usage({ env, host }: { env: string; host: Host }) {
  const records = useHostRequests(env, host.id)
  // 只列这台主机的登记；多出来的不显示，也不能拿去归还
  const own = records.data?.filter(
    (r) => r.assetId === host.id || (!!host.nativeAssetId && r.assetId === host.nativeAssetId),
  )
  const active = own?.find((r) => r.state === 'assigned' || r.state === 'requested')
  const columns: Column<HostRequest>[] = [
    {
      key: 'user',
      title: U.cols.user,
      width: 140,
      ellipsis: true,
      render: (_, r) => r.requesterName || r.requester,
    },
    {
      key: 'purpose',
      title: U.cols.purpose,
      ellipsis: true,
      render: (_, r) => r.purpose || msg.common.empty,
    },
    {
      key: 'state',
      title: U.cols.state,
      width: 112,
      render: (_, r) => <Status domain="resourceRequest" value={r.state} />,
    },
    {
      key: 'since',
      title: U.since,
      width: TIME_WIDTH,
      showFrom: 900,
      render: (_, r) => <Time value={r.createdAt} />,
    },
    {
      key: 'updated',
      title: U.cols.updated,
      width: TIME_WIDTH,
      render: (_, r) => <Time value={r.updatedAt} />,
    },
  ]
  return (
    <>
      <PaneSection>
        <SectionTitle>{U.current}</SectionTitle>
        {own && own.length !== records.data?.length && <Notice type="error">{M.changed}</Notice>}
        {active ? (
          <DescriptionList
            columns={3}
            items={[
              { label: U.user, value: active.requesterName || active.requester },
              { label: U.purpose, value: active.purpose },
              { label: U.since, value: <Time value={active.createdAt} /> },
            ]}
          />
        ) : (
          own && !records.error && <span className="text-muted-foreground">{U.none}</span>
        )}
        <SectionTitle>{U.records}</SectionTitle>
      </PaneSection>
      <DataTable<HostRequest>
        variant="bare"
        noFoot
        rowKey={(r) => r.id}
        columns={columns}
        data={own}
        query={records}
        empty={{ title: U.empty }}
      />
    </>
  )
}
