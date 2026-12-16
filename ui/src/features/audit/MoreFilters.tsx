import { useState } from "react";
import { Badge, Button, Form, Input, Popover, Select } from "antd";
import { Filter } from "lucide-react";
import { msg } from "@/i18n";
import { IconButton } from "@/components/IconButton/IconButton";
import L from "./messages.json";

const fields = ["actor", "actorType", "resourceType", "object", "action"] as const;
type Filters = Record<string, string | undefined>;

export function MoreFilters({ values, change }: { values: Filters; change: (next: Filters) => void }) {
  const [open, setOpen] = useState(false);
  const count = fields.filter(name => values[name]).length;
  return <Popover trigger="click" placement="bottomLeft" open={open} onOpenChange={setOpen} destroyOnHidden
    content={<Form layout="vertical" initialValues={values} onKeyDown={e => { if (e.key === "Escape") setOpen(false); }}
      onFinish={data => {
        change(Object.fromEntries(fields.map(name => [name, data[name]?.trim()])));
        setOpen(false);
      }}>
      {fields.map(name => <Form.Item key={name} label={L[name]} name={name}>
        {name === "actorType" ?
          <Select allowClear options={Object.entries(msg.audit.actorType).map(([value, label]) => ({ value, label }))} /> :
          <Input allowClear placeholder={L[name]} />}
      </Form.Item>)}
      <Button htmlType="submit" type="primary">{L.apply}</Button>
    </Form>}>
    <Badge count={count}><IconButton label={L.filters} icon={<Filter size={16} aria-hidden />} active={!!count} /></Badge>
  </Popover>;
}
