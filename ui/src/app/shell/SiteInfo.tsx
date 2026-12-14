import { useId, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { Button, Popover, Tooltip } from "antd";
import { CircleAlert, MapPin, X } from "lucide-react";
import { IconButton } from "@/components/IconButton/IconButton";
import { msg } from "@/i18n";
import { useBootstrapInfo } from "@/lib/auth";
import { describeSite } from "./site";
import s from "./shell.module.css";

const T = msg.shell.site;

export function SiteInfo() {
  const { data, isPending, isError, isFetching, refetch } = useBootstrapInfo();
  const site = useMemo(() => describeSite(data?.site, isPending, isError), [data?.site, isPending, isError]);
  const [open, setOpen] = useState(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const restoreFocus = useRef(false);
  const close = useRef<HTMLButtonElement>(null);
  const id = useId();
  const label = [T.title, site.name, site.zone, site.stale && T.stale].filter(Boolean).join(" · ");
  const Icon = isError || site.invalid ? CircleAlert : MapPin;
  const dismiss = () => {
    restoreFocus.current = true;
    setOpen(false);
  };
  const onKeyDown = (event: KeyboardEvent) => {
    if (open && event.key === "Escape") {
      event.stopPropagation();
      dismiss();
    }
  };
  const details = (
    <section id={id} role="dialog" aria-label={T.title} className={s.siteDetails} onKeyDown={onKeyDown}>
      <div className={s.siteHeading}>
        <strong>{T.title}</strong>
        <IconButton ref={close} label={msg.common.close} icon={<X size={16} aria-hidden />} onClick={dismiss} />
      </div>
      <dl className={s.siteFields}>
        <dt>{T.name}</dt><dd>{site.name}</dd>
        <dt>{T.zone}</dt>
        <dd>
          {site.zone || msg.common.empty}
          {site.defaulted && <small>{T.defaultZone}</small>}
          {site.id && site.id !== site.zone && <small>{site.id}</small>}
        </dd>
        <dt>{T.browser}</dt><dd>{Intl.DateTimeFormat().resolvedOptions().timeZone || msg.common.empty}</dd>
      </dl>
      {site.invalid && <p role="status">{T.invalidHint}</p>}
      {site.stale && <p role="status">{T.stale}</p>}
      {!isPending && (isError || !data?.site) && (
        <Button size="small" loading={isFetching} onClick={() => void refetch()}>{msg.common.retry}</Button>
      )}
      <p className={s.siteHint}>{T.hint}</p>
    </section>
  );
  return (
    <Popover trigger="click" placement="bottom" arrow={false} content={details} open={open}
      onOpenChange={setOpen} afterOpenChange={(visible) => {
        if (visible && open) close.current?.focus();
        if (!visible && restoreFocus.current) {
          restoreFocus.current = false;
          trigger.current?.focus();
        }
      }}>
      <Tooltip title={open ? null : label} trigger={["hover", "focus"]} mouseEnterDelay={0.3} placement="bottom">
        <button ref={trigger} type="button" className={s.siteButton} aria-label={label} aria-expanded={open}
          aria-haspopup="dialog" aria-controls={open ? id : undefined} onKeyDown={onKeyDown}>
          <Icon size={16} aria-hidden className={isError || site.invalid ? s.siteAlert : undefined} />
          <span className={s.siteName}>{site.name}</span>
          {site.zone && <span className={s.siteZone}>{site.zone}</span>}
        </button>
      </Tooltip>
    </Popover>
  );
}
