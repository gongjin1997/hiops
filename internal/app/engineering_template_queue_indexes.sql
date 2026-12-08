CREATE INDEX liveops_engineering_template_active_order ON liveops_engineering_template_work(created, entry_key)
 WHERE state IN ('queued','snapshot_queued','running','snapshot_running');
CREATE INDEX liveops_engineering_template_queued_order ON liveops_engineering_template_work(created, entry_key)
 WHERE state IN ('queued','snapshot_queued');
