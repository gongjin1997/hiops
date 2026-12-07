-- Column management and this one-time migration both write the central menu.
LOCK TABLE liveops_menu_item IN SHARE ROW EXCLUSIVE MODE;

WITH RECURSIVE
 node_documents(path) AS (VALUES
  ('nodemanage'), ('./nodemanage'), ('/liveops/nodemanage'),
  ('nodemanage/index.html'), ('./nodemanage/index.html'), ('/liveops/nodemanage/index.html')
 ),
 items AS (
  SELECT m.*, rtrim(split_part(split_part(m.url,'#',1),'?',1),'/') AS document
  FROM liveops_menu_item m
 ),
 node_roots AS (
  SELECT m.* FROM items m JOIN node_documents d ON d.path=m.document WHERE m.parent_id IS NULL
 ),
 installed_root AS (
  SELECT m.menu_item_id,m.permission FROM node_roots m
  WHERE m.menu_item_id=339 AND m.i18n_key='liveopsnodemanage'
    AND m.created_by='installation' AND m.created_date=timestamp '2021-04-08 14:48:45.000'
    AND NOT EXISTS (SELECT 1 FROM node_roots other WHERE other.menu_item_id<>m.menu_item_id)
 ),
 node_children AS (
  SELECT menu_item_id,url,document FROM items WHERE parent_id=339
  UNION
  SELECT m.menu_item_id,m.url,m.document FROM items m JOIN node_children p ON m.parent_id=p.menu_item_id
 ),
 node_pages AS (
  SELECT c.menu_item_id,rtrim(split_part(CASE WHEN c.document='' OR d.path IS NOT NULL
    THEN split_part(c.url,'#',2) ELSE c.url END,'?',1),'/') AS page
  FROM node_children c LEFT JOIN node_documents d ON d.path=c.document
 ),
 -- Match every stored attribute of the v81 seeds. Even an update that kept the same
 -- enabled flag records a new updater or timestamp through column management.
 factory AS (
  SELECT m.menu_item_id
  FROM liveops_menu_item m JOIN (VALUES
   (339,'节点平台','nodemanage/','box-plot','liveopsnodemanage',NULL::integer,'common.default.search',0,91,NULL::text,timestamp '2023-09-09 18:40:18.172','installation','installation',timestamp '2021-04-08 14:48:45.000'),
   (345,'插件管理','/nodemanage/plug','block','menu.node.plug',339,'common.default.search',1,4,NULL,timestamp '2021-04-29 11:22:06.000','installation','installation',timestamp '2021-04-08 14:55:51.000'),
   (349,'mqtt管理','/nodemanage/mqtt','block','menu.node.mqtt',339,'common.default.search',1,6,NULL,timestamp '2021-04-29 11:21:55.000','installation','installation',timestamp '2021-04-08 14:58:03.000'),
   (220,'纳管主机','/nodemanage/ipconfig','block','menu.node.ipconfig',339,'common.default.search',1,8,NULL,timestamp '2022-04-25 10:39:58.000','installation','installation',timestamp '2020-03-04 17:45:15.000')
  ) AS seed(id,name,url,icon,locale,parent,permission,enabled,position,description,updated,updater,creator,created)
  ON m.menu_item_id=seed.id AND m IS NOT DISTINCT FROM ROW(seed.*)::liveops_menu_item
 ),
 repaired AS (
  UPDATE liveops_menu_item m
  SET enabled=CASE
   WHEN m.menu_item_id=339 THEN 1
   WHEN m.menu_item_id IN (220,349) THEN 0
   WHEN EXISTS (
    SELECT 1 FROM node_pages p WHERE p.menu_item_id<>345 AND p.page IN ('/nodemanage/plug','/nodemanage/pluginModel')
   ) THEN 0
   ELSE m.enabled END,
  url=CASE WHEN m.menu_item_id=345 THEN '/nodemanage/pluginModel' ELSE m.url END
  FROM factory f
  WHERE m.menu_item_id=f.menu_item_id
    AND (m.menu_item_id<>339 OR EXISTS (SELECT 1 FROM installed_root))
 )
INSERT INTO liveops_menu_item(name,url,url_type,parent_id,permission,enabled,show_order,last_updated_date,last_updated_by,created_by,created_date)
SELECT item.name,item.page,'block',root.menu_item_id,root.permission,1,item.position,now(),'installation','installation',now()
FROM installed_root root
CROSS JOIN (VALUES ('Agent 列表','/nodemanage/agent',1), ('Router 列表','/nodemanage/router',2)) AS item(name,page,position)
WHERE NOT EXISTS (SELECT 1 FROM node_pages old WHERE old.page=item.page);
