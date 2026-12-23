// 操作记录：谁在什么时候做了什么，新的在前。
import { useEffect, useState } from "react";
import { useInfiniteQuery } from "@tanstack/react-query";
import { Button, Table } from "antd";
import { api } from "@/lib/api";
import { useTime } from "@/lib/format";
import type { Event } from "@/lib/types";
import { Loaded, Panel, SearchBox } from "@/app/ui";

const page = 100;

export function EventsPage() {
  const [typed, setTyped] = useState("");
  const [search, setSearch] = useState("");
  useEffect(() => { const t = window.setTimeout(() => setSearch(typed.trim()), 300); return () => window.clearTimeout(t); }, [typed]);
  const time = useTime();
  const query = useInfiniteQuery({
    queryKey: ["events", search], initialPageParam: 0,
    queryFn: ({ pageParam, signal }) => api.get<Event[]>(`/events?search=${encodeURIComponent(search)}&before=${pageParam}`, signal),
    getNextPageParam: (last) => (last.length < page ? undefined : last[last.length - 1].id),
  });
  return (
    <Panel fill flush className="hi-table-card" extra={
      <SearchBox hint="搜用户、操作、对象" onChange={setTyped} />
    }>
      <Loaded query={query}>
        {(data) => (
          <Table<Event> rowKey="id" dataSource={data.pages.flat()} sticky size="middle" pagination={false} locale={{ emptyText: search ? "没有找到" : "还没有记录" }}
            footer={query.hasNextPage ? () => <Button block type="text" loading={query.isFetchingNextPage} onClick={() => void query.fetchNextPage()}>再看更早的</Button> : undefined}
            columns={[
              { title: "时间", key: "at", width: 200, render: (_, e) => <span className="hi-num">{time(e.at, true)}</span> },
              { title: "用户", dataIndex: "user", width: 160 },
              { title: "操作", dataIndex: "action", width: 160 },
              { title: "对象", dataIndex: "target", width: 260 },
              { title: "说明", dataIndex: "detail" },
            ]} />
        )}
      </Loaded>
    </Panel>
  );
}
