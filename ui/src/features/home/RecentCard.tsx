import { useState, type ReactNode } from "react";
import { Link } from "react-router";
import { Tooltip } from "antd";
import { Info } from "lucide-react";
import { Card, CardHead } from "@/components/Card/Card";
import { DataTable, NameLink, TIME_WIDTH } from "@/components/DataTable/DataTable";
import { Time } from "@/components/Display/Display";
import { ForbiddenState } from "@/components/States/States";
import { StatusDot } from "@/components/Status/Status";
import { LocalTabs } from "@/components/Tabs/Tabs";
import { RefreshButton, UpdatedAt } from "@/components/Toolbar/Toolbar";
import { msg } from "@/i18n";
import { useNavigation } from "@/lib/auth";
import { envHref, useCurrentEnvironment } from "@/lib/env";
import { isApiError } from "@/lib/request/errors";
import { useRecentDeployments } from "./recentDeployments";
import M from "./deploymentMessages.json";
import s from "./home.module.css";

const P = msg.home.projects;
const cols = msg.apps.stacks.cols;
type Props = { env: string; actor: string; canDelivery: boolean; refresh?: ReactNode; children: ReactNode };

export function RecentCard(props: Props) {
  const { env, actor, canDelivery, children } = props;
  const nav = useNavigation(env);
  const authorized =
    actor && !nav.error && nav.data?.environmentId === env && nav.data.permissions.includes("deploy.stack:read");
  const all = canDelivery && (
    <>
    {props.refresh}
    <Link to={envHref(env, "delivery/projects")} className={s.link}>
      {P.viewAll}
    </Link>
    </>
  );
  if (!authorized)
    return (
      <Card fill>
        <CardHead title={P.title} extra={all} line />
        {children}
      </Card>
    );
  return <WithDeployments key={JSON.stringify([env, actor])} {...props} all={all} />;
}

function WithDeployments({ env, actor, canDelivery, children, all }: Props & { all: ReactNode }) {
  const [tab, setTab] = useState("projects");
  const active = !canDelivery || tab === "deployments";
  const current = useCurrentEnvironment();
  const query = useRecentDeployments(env, actor, current.env?.appId, active && !current.loading);
  const denied = isApiError(query.error) && [401, 403].includes(query.error.status);
  const extra = active
    ? !denied && (
        <>
          <Tooltip title={M.scope}>
            <span className="hi-hint" tabIndex={0} aria-label={M.scope}>
              <Info size={14} aria-hidden />
            </span>
          </Tooltip>
          {!query.error && <UpdatedAt at={query.dataUpdatedAt} />}
          <RefreshButton onRefresh={() => void query.refetch()} refreshing={query.isFetching} />
          <Link to={envHref(env, "apps/stacks")} className={s.link}>
            {M.list}
          </Link>
        </>
      )
    : all;
  return (
    <Card fill aria-label={M.recent}>
      {canDelivery ? (
        <LocalTabs
          label={M.recent}
          items={[
            { key: "projects", label: P.title },
            { key: "deployments", label: M.title },
          ]}
          active={tab}
          onChange={setTab}
          extra={extra}
        />
      ) : (
        <CardHead title={M.title} line extra={extra} />
      )}
      {!active ? (
        children
      ) : denied ? (
        <ForbiddenState />
      ) : (
        <DataTable
          inset
          noFoot
          ariaLabel={M.title}
          rowKey={(r) => r.key}
          query={query}
          data={query.error ? undefined : query.data?.rows}
          columns={[
            { key: "name", title: cols.name, render: (_, r) => <NameLink to={r.to}>{r.title}</NameLink> },
            { key: "kind", title: M.kind, width: 120, dataIndex: "kind" },
            { key: "service", title: cols.service, width: 120, dataIndex: "service", priority: 3 },
            {
              key: "status",
              title: cols.status,
              width: 136,
              priority: 1,
              render: (_, r) => <StatusDot tone={r.tone}>{r.label}</StatusDot>,
            },
            {
              key: "start",
              title: M.started,
              width: TIME_WIDTH,
              keepWidth: true,
              priority: 1,
              render: (_, r) => <Time value={r.at} />,
            },
          ]}
          empty={{
            title: query.data?.hasStacks ? M.missing : M.empty,
            description: query.data?.hasStacks ? M.scope : undefined,
          }}
        />
      )}
    </Card>
  );
}
