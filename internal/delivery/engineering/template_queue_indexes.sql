CREATE INDEX initial_engineering_template_active_order ON initial_engineering_template_work(created, entry_key)
 WHERE state IN ('queued','snapshot_queued','running','snapshot_running');
CREATE INDEX initial_engineering_template_queued_order ON initial_engineering_template_work(created, entry_key)
 WHERE state IN ('queued','snapshot_queued');
