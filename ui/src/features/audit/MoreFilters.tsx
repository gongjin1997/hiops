import { useState } from "react";
import { Badge, Button, Form, Input, Popover, Select } from "antd";
import { ListFilter } from "lucide-react";
import { msg } from "@/i18n";
import { statusOptions } from "@/lib/status";
import L from "./messages.json";
import { IconButton } from "@/foundation";

const fields = ["actor", "actorType", "resourceType", "object", "action", "outcome"] as const;
const outcomeOptions = statusOptions("auditOutcome", ["success", "failure", "denied"]);
const actorOptions = Object.entries(msg.audit.actorType).map(([value, label]) => ({ value, label }));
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
      {fields.map(name => <Form.Item key={name} label={name === "outcome" ? msg.audit.outcome : L[name]} name={name}>
        {name === "actorType" || name === "outcome" ?
          <Select allowClear options={name === "outcome" ? outcomeOptions : actorOptions} /> :
          <Input allowClear placeholder={L[name]} />}
      </Form.Item>)}
      <Button htmlType="submit" type="primary">{L.apply}</Button>
    </Form>}>
    <Badge count={count}><IconButton label={L.filters} icon={<ListFilter size={16} aria-hidden />} active={!!count} /></Badge>
  </Popover>;
}
