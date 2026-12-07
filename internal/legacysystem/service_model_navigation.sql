-- The released Service Models client builds its sidebar from the central
-- menu tree. Keep a site's own module, including an explicitly disabled one.
LOCK TABLE liveops_menu_item IN SHARE ROW EXCLUSIVE MODE;
WITH added_root AS (
 INSERT INTO liveops_menu_item
 (name,url,url_type,i18n_key,permission,enabled,show_order,last_updated_date,last_updated_by,created_by,created_date)
 SELECT '服务模型','liveopsIac/','deployment-unit','liveops.serviceModels','common.default.search',1,14,
        CURRENT_TIMESTAMP,'installation','installation',CURRENT_TIMESTAMP
 WHERE NOT EXISTS (
   SELECT 1 FROM liveops_menu_item
   WHERE COALESCE(parent_id,0)=0 AND (
     name='服务模型' OR i18n_key='liveops.serviceModels' OR
     lower(trim(both '/' FROM split_part(split_part(btrim(url),'?',1),'#',1))) IN
      ('liveopsiac','./liveopsiac','liveops/liveopsiac','liveopsiac/index.html','./liveopsiac/index.html','liveops/liveopsiac/index.html')
   )
 )
 RETURNING menu_item_id
)
INSERT INTO liveops_menu_item
 (name,url,url_type,i18n_key,parent_id,permission,enabled,show_order,last_updated_date,last_updated_by,created_by,created_date)
SELECT page.name,page.url,'block',page.i18n_key,added_root.menu_item_id,'common.default.search',1,page.position,
       CURRENT_TIMESTAMP,'installation','installation',CURRENT_TIMESTAMP
FROM added_root CROSS JOIN (VALUES
 ('概览','/homePage','liveops.serviceModels.home',1),
 ('环境配置','/config/envConfig','liveops.serviceModels.environments',2),
 ('服务配置','/config/serviceConfig','liveops.serviceModels.config',3),
 ('元模型','/appmodel/metaModel','liveops.serviceModels.metadata',4),
 ('模型列表','/appmodel/modelList','liveops.serviceModels.models',5),
 ('模型部署记录','/appmodel/modelLogs','liveops.serviceModels.deployments',6)
) AS page(name,url,i18n_key,position);
