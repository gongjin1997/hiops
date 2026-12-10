package migration

// History is an example migration history with the two shapes the audit
// found troublesome: a table converted to partitions after an index was
// created on it (v2, v3), and a merge that drops a table (v4).
var History = []Migration{
	{1, "audit and rules", `
CREATE TABLE audit_events (
 id bigserial PRIMARY KEY,
 occurred_at timestamptz NOT NULL DEFAULT now(),
 ref text NOT NULL,
 action text NOT NULL);
CREATE FUNCTION audit_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'audit_events 只能追加'; END $$;
CREATE TRIGGER audit_events_append_only BEFORE UPDATE OR DELETE ON audit_events
 FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();
CREATE TABLE rules (name text PRIMARY KEY, pattern text NOT NULL);
CREATE TABLE old_rules (name text PRIMARY KEY, pattern text NOT NULL);`},

	{2, "unique audit reference", `
CREATE UNIQUE INDEX IF NOT EXISTS audit_events_ref ON audit_events (ref);`},

	// Converting to partitions keeps the data, the sequence and the guard
	// trigger. A unique index on a partitioned table must contain the
	// partition key, so the uniqueness of ref moves to a side table.
	{3, "partition audit by time", `
ALTER TABLE audit_events RENAME TO audit_events_old;
ALTER TABLE audit_events_old RENAME CONSTRAINT audit_events_pkey TO audit_events_old_pkey;
ALTER INDEX audit_events_ref RENAME TO audit_events_old_ref;
CREATE TABLE audit_events (
 id bigint NOT NULL DEFAULT nextval('audit_events_id_seq'),
 occurred_at timestamptz NOT NULL DEFAULT now(),
 ref text NOT NULL,
 action text NOT NULL,
 PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE TABLE audit_events_default PARTITION OF audit_events DEFAULT;
CREATE TABLE audit_event_refs (ref text PRIMARY KEY, occurred_at timestamptz NOT NULL);
INSERT INTO audit_events (id, occurred_at, ref, action) SELECT id, occurred_at, ref, action FROM audit_events_old;
INSERT INTO audit_event_refs (ref, occurred_at) SELECT ref, occurred_at FROM audit_events_old;
-- The sequence belongs to the old table's column: hand it over before the
-- old table is dropped, or DROP TABLE takes the sequence with it.
ALTER SEQUENCE audit_events_id_seq OWNED BY audit_events.id;
DROP TABLE audit_events_old;
CREATE TRIGGER audit_events_append_only BEFORE UPDATE OR DELETE ON audit_events
 FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();`},

	// The delivery side wins a name conflict; the losing rows are kept in
	// upgrade_leftovers before old_rules is dropped.
	{4, "merge rules", `
CREATE TABLE IF NOT EXISTS upgrade_leftovers (
 id bigserial PRIMARY KEY,
 migration int NOT NULL,
 source text NOT NULL,
 item_key text NOT NULL,
 reason text NOT NULL,
 payload jsonb NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now());
INSERT INTO upgrade_leftovers (migration, source, item_key, reason, payload)
 SELECT 4, 'old_rules', o.name, '与交付侧同名规则内容不同，保留交付侧', to_jsonb(o)
 FROM old_rules o JOIN rules r ON r.name = o.name
 WHERE r.pattern IS DISTINCT FROM o.pattern;
INSERT INTO rules (name, pattern) SELECT name, pattern FROM old_rules ON CONFLICT (name) DO NOTHING;
DROP TABLE old_rules;`},
}
