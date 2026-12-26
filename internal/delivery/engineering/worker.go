package engineering

import (
	"hiops/internal/httpx"
)

// ReliabilitySchema adds configurable service deploy timeout, the "unconfirmed"
// ("待核对") engineering item state, and per-item error isolation columns
// (Migration v142, Issues 25 & 27).
const ReliabilitySchema = `
ALTER TABLE delivery_services ADD COLUMN IF NOT EXISTS deploy_timeout integer;

DO $$
DECLARE c record;
BEGIN
  FOR c IN
    SELECT conname
    FROM pg_constraint
    WHERE conrelid = 'delivery_engineering_items'::regclass
      AND contype = 'c'
      AND pg_get_constraintdef(oid) LIKE '%state%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_engineering_items DROP CONSTRAINT %I', c.conname);
  END LOOP;
END $$;

ALTER TABLE delivery_engineering_items
  ADD CONSTRAINT delivery_engineering_items_state_check
  CHECK (state IN ('waiting','dispatch','watch','unconfirmed','held','success','fail','cancel'));

ALTER TABLE delivery_engineering_items ADD COLUMN IF NOT EXISTS error_count integer NOT NULL DEFAULT 0;
ALTER TABLE delivery_engineering_items ADD COLUMN IF NOT EXISTS last_error text NOT NULL DEFAULT '';

DO $$
DECLARE idx record;
BEGIN
  FOR idx IN
    SELECT i.relname
    FROM pg_index x
    JOIN pg_class i ON i.oid = x.indexrelid
    JOIN pg_class t ON t.oid = x.indrelid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE n.nspname = current_schema()
      AND t.relname = 'delivery_engineering_items'
      AND NOT x.indisprimary
      AND x.indpred IS NOT NULL
  LOOP
    EXECUTE format('DROP INDEX IF EXISTS %I', idx.relname);
  END LOOP;
END $$;

CREATE UNIQUE INDEX IF NOT EXISTS delivery_engineering_service_active
  ON delivery_engineering_items(service)
  WHERE state IN ('waiting','dispatch','watch','unconfirmed','held');

CREATE INDEX IF NOT EXISTS delivery_engineering_due
  ON delivery_engineering_items(due, run_id, position)
  WHERE state IN ('waiting','dispatch','watch','unconfirmed');
`

func mapField(row httpx.PortalInput, key string) httpx.PortalInput {
	v, _ := row[key].(map[string]any)
	return v
}
