CREATE INDEX IF NOT EXISTS legacy_service_specification_key ON legacy_deploy_service_specification
    (service_name, app_id, template_match, parameter_name);
