import { useState } from "react";
import { Badge, Popover, Flex } from "antd";
import { ListFilter } from "lucide-react";
import { msg } from "@/i18n";
import type { ListStateApi } from "@/lib/list";
import L from "./messages.json";
import { FilterSelect, IconButton } from "@/foundation";

export function TagFilter({ list, tags, methods }: { list: ListStateApi; tags: string[]; methods: readonly string[] }) {
  const [open, setOpen] = useState(false);
  const count = [list.filters.tag, list.filters.method].filter(Boolean).length;
  return <Popover trigger="click" open={open} onOpenChange={setOpen} placement="bottomLeft" content={
    <Flex vertical gap={12} onKeyDown={event => { if (event.key === "Escape") setOpen(false); }}>
      <FilterSelect label={msg.api.rules.method} width={240} value={list.filters.method}
        options={methods.map(value => ({ value, label: value }))} onChange={v => list.setFilter("method", v)} />
      <FilterSelect label={L.tags} width={240} value={list.filters.tag} showSearch
        options={tags.map(value => ({ value, label: value }))} onChange={v => list.setFilter("tag", v)} />
    </Flex>
  }>
    <Badge count={count}><IconButton label={L.more} active={!!count} icon={<ListFilter size={16} aria-hidden />} /></Badge>
  </Popover>;
}
