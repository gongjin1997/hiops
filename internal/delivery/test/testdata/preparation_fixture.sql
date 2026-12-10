INSERT INTO deploy_project(id,name,version,type) VALUES
('prep-fixture','阶段计划','v1','deploy'),('prep-incomplete','准备缺失','v1','deploy'),('prep-other','另一工程','v1','deploy');
INSERT INTO deploy_progress(id,deploy_preparation) VALUES
('prep-fixture','{"9":{"templateList":[{"id":"deploy-b","name":"Template-B","appid":"app-fixture","deployType":"iac","version":"v1.2.0","deployLevel":"M2","batch":4,"serviceName":"应用B","mapping":"stack-b"},{"id":"deploy-a","name":"Template-A","appid":"app-fixture","deployType":"iac","version":"v1.2.0","deployLevel":"M1","serviceName":"应用A","mapping":"stack-a"},{"id":"script-a","name":"Check-A","appid":"app-fixture","deployType":"appDeploy","templateType":"model","version":"TEST-1","deployLevel":"M1","serviceName":"应用A","mapping":"stack-a"}]}}'),
('prep-incomplete','{}');
INSERT INTO deploy_config(id,pid,type,key_name,value) VALUES
('fixture-prefix','0','text','test.script.version.prefix','test-'),('fixture-label','0','text','M1.Template-A.start.label','青,CORE');
INSERT INTO deploy_service_list(id,service_name,service_level,app_id,template_match,deploy_type,test_type,start_delay,test_maxtime) VALUES
('service-A','应用A','1','app-fixture','stack-a','CONTAINER','HTTP',0,4),('service-B','应用B','2','app-fixture','stack-b','CONTAINER','SCRIPT',4,8);
INSERT INTO deploy_service_specification(id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply) VALUES
('spec-fixture','应用A','app-fixture','stack-a','Resource','1','2','512Mi','1Gi',3);
INSERT INTO deploy_parameter_version(id,key_name,key_value,parameter_type,appid,mapping,version_tag,version_time,last_updated_time) VALUES
('param-replica','spec@ResourceReplicas','9','service','app-fixture','stack-a','last',10,'2025-01-01'),
('param-note','note','enabled','service','app-fixture','STACK-A','last',10,'2025-01-02');
INSERT INTO deploy_service_log(id,project_id,service_id,app_id,deploy_type,batch_id,status,service_name,template_name,created_time,stage,deploy_level,deploy_result) VALUES
('prep-a','prep-fixture','deploy-a','app-fixture','iac',7,'fail','旧显示','旧名称','2025-01-01','test','M1','{"status":"history"}'),
('prep-b','prep-fixture','obsolete','app-fixture','iac',7,'fail','已移除','Old','2025-01-01','deploy','M3','{}'),
('prep-c','prep-other','independent','app-fixture','iac',7,'inplan','独立','Other','2025-01-01','deploy','M1','{}');
INSERT INTO deploy_service_history(id,project_id,service_id,status,deploy_history,created_time) VALUES
('history-a','prep-fixture','prep-a','fail','{"result":"history"}','2025-01-01');
