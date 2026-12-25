const s={product:"运维平台",productFull:"汉得基础架构运维平台",productEn:"Hand Infra OPS",titleSep:" · ",empty:"—",yes:"是",no:"否",loading:"正在读取…",stillLoading:"仍在读取…",saving:"正在保存…",ok:"确定",cancel:"取消",close:"关闭",closeWindow:"关闭窗口",save:"保存",saveChanges:"保存修改",edit:"编辑",delete:"删除",remove:"移除",create:"新建",add:"添加",more:"更多",moreOf:e=>`${e}的更多操作`,moreActions:"更多操作",batchActions:"批量操作",refresh:"刷新",retry:"重试",reset:"重置",search:"搜索",copy:"复制",copied:"已复制",clear:"清除",showPassword:"显示密码",hidePassword:"隐藏密码",download:"下载",upload:"上传",file:{choose:"选择文件",change:"更换文件",none:"未选择文件",remove:"移除文件"},export:"导出",import:"导入",view:"查看",detail:"详情",back:"返回",prev:"上一步",next:"下一步",submit:"提交",enable:"启用",disable:"停用",enabled:"已启用",disabled:"已停用",fullscreen:"全屏",exitFullscreen:"退出全屏",expand:"展开",collapse:"收起",clearFilters:"清除筛选",moreFilters:"更多筛选",filter:"筛选",filterDone:"查看结果",pageActions:"页面操作",sortLabel:"排序",sortDefault:"默认顺序",sortOption:(e,t)=>`${e}，${t?"从大到小":"从小到大"}`,selectRow:"选择这一行",selectPage:"全选本页",moreFields:e=>`另有 ${e} 项`,collapseFields:"收起",expandDetail:"展开详情",collapseDetail:"收起详情",columns:"列",density:"密度",densityStandard:"标准",densityCompact:"紧凑",restoreDefault:"恢复默认",densityLoose:"宽松",rowHeight:"行高",columnSettings:"列设置",columnsShown:(e,t)=>`显示 ${e} / ${t} 列`,columnFixed:"固定",columnMoveHint:"拖动或按 Alt+↑/↓ 调整顺序",select:{more:"加载更多",loadingMore:"正在加载更多…",expired:"翻页已失效",restart:"从头读取",clearSearch:"清除搜索",requestId:"请求编号",allShown:e=>`已显示全部 ${e} 项`,failed:"读取失败",forbidden:"没有查看这些选项的权限",unavailable:"当前选项不可用",pick:"选择",chosen:"已选择",picked:e=>`已选 ${e} 项`},all:"全部",selectAll:"全选",selectedOf:(e,t)=>`已选 ${e} / ${t} 个`,choose:"选择…",noOptions:"暂无选项",noMatch:"未找到匹配的选项",typeToConfirmBefore:"输入",typeToConfirmAfter:"以确认",typeEnvToConfirmBefore:"输入环境名称",productionTarget:e=>`生产 · ${e}`,oneTimeSecret:"一次性凭证",expired:"已过期",confirmSavedTitle:"确认已保存凭证？",confirmSavedBody:"关闭后无法再次查看。",confirmSavedOk:"已保存，关闭",leave:"离开",continueEditing:"继续编辑",leaveTitle:"离开此页？",leaveBody:"你的修改还没有保存，离开后会丢失。",unsavedChanges:"有未保存的修改",updatedAt:e=>`更新于 ${e}`,filterValue:(e,t)=>`${e}：${String(t??"")}`,withNote:(e,t)=>`${e}（${t}）`,reason:"理由",reasonPlaceholder:"写清楚为什么这样做，会记进审计日志",reasonRequired:"请填写理由",reasonMin:e=>`理由至少 ${e} 个字`,reasonOptionalPlaceholder:"可以不填；填了会记进审计日志",fieldRequired:e=>`请填写${e}`,refreshEvery:e=>`每 ${e} 秒刷新`,total:e=>`共 ${e} 条`,pageRows:e=>`本页 ${e} 条`,totalOf:(e,t)=>`共 ${e} ${t}`,selected:(e,t="条")=>`已选 ${e} ${t}`,selectedAnnounce:(e,t="条")=>`已选 ${e} ${t}，可以批量操作`,selectAllOf:e=>`选择全部 ${e} 条`,clearSelection:"取消选择",stageOf:(e,t,n)=>`第 ${e} 阶段，共 ${t} 阶段${n?"："+n:""}`,listSep:"、",itemSep:"；",codePlaceholder:"在此输入内容",scriptPlaceholder:"在此输入脚本内容",logSearch:"查找日志",logWrap:"自动换行",logFollow:"跟随最新",logDownload:"下载全部",logEarlier:"加载更早的日志",logEmpty:"暂无日志",chartEmpty:"暂无数据",time:"时间",range:{label:"时间",today:"今天",d7:"近 7 天",d30:"近 30 天",d90:"近 90 天",all:"全部时间",custom:"自定义范围…",now:"现在",from:"开始",to:"结束",reversed:"开始时间不能晚于结束时间",customValue:(e,t)=>`${e} 至 ${t}`},syntaxError:"语法错误",colon:"：",validate:{default:"${label}填写有误",required:"请填写${label}",whitespace:"${label}不能只有空格",enum:"${label}不在可选范围内",types:{email:"请填写正确的邮箱",url:"请填写正确的地址",number:"${label}要填数字",integer:"${label}要填整数"},string:{len:"${label}要正好 ${len} 个字符",min:"${label}至少 ${min} 个字符",max:"${label}最多 ${max} 个字符",range:"${label}要在 ${min} 到 ${max} 个字符之间"},number:{len:"${label}要等于 ${len}",min:"${label}不能小于 ${min}",max:"${label}不能大于 ${max}",range:"${label}要在 ${min} 到 ${max} 之间"},array:{min:"${label}至少选 ${min} 个",max:"${label}最多选 ${max} 个"},pattern:{mismatch:"${label}格式不正确"}},toastRegion:"提示消息",steps:{back:e=>`回到第 ${e} 步`,at:e=>`第 ${e} 步`,done:"，已完成",failed:"，出错",active:"，进行中"},legend:"图例",unitHost:"台",hexGroupSummary:(e,t,n,a)=>`${e}，${t} ${n}，异常 ${a}`,hexUseTable:"。逐台浏览请切换到表格视图",hexHint:"点击查看详情，Shift 加选",hexCellLabel:(e,t,n)=>`${e}，${t}，${n}`,stepTodoReason:"完成前面的步骤后可进入",stepState:{done:"已完成",running:"进行中",failed:"失败",todo:"未开始",available:""},selectedPrefix:"已选",defaultUnit:"条",pages:"分页",pageSizeLabel:"每页条数",pageSize:e=>`${e} 条/页`,jumpTo:"跳至",pageOf:e=>`第 ${e} 页`,prevPage:"上一页",nextPage:"下一页",siteTimeChanged:"现场时区已变化，请刷新后重新核对日期。",localTime:(e,t)=>`本机时间 ${e}（${t}）`,justNow:"刚刚",minutesAgo:e=>`${e} 分钟前`,todayAt:e=>`今天 ${e}`,yesterdayAt:e=>`昨天 ${e}`,duration:{s:e=>`${e} 秒`,ms:(e,t)=>`${e} 分 ${t} 秒`,m:e=>`${e} 分`,hm:(e,t)=>`${e} 小时 ${t} 分`,h:e=>`${e} 小时`,dh:(e,t)=>`${e} 天 ${t} 小时`,d:e=>`${e} 天`},password:{ruleLength:e=>`12–128 个字符（已输入 ${e} 个）`,ruleClasses:"至少包含大写字母、小写字母、数字、符号中的三类",ruleHistory:"不能与最近 5 次用过的密码相同（保存时检查）",met:"，已满足",notMet:"，未满足",checkedOnSave:"，保存时检查",show:"显示密码",hide:"隐藏密码"},errors:{operationFailed:e=>`操作未完成（${e}），请稍后重试`,internal:"操作未完成，请稍后重试",invalidRequestId:"操作未完成，请稍后重试。请求编号格式异常，无法复制。",requestFailed:e=>`操作未完成（编号 ${e}），请稍后重试或把编号发给管理员`,fullRequestId:"完整请求编号",copyRequestId:"复制请求编号",copying:"正在复制…",manualCopy:"无法自动复制，请手动复制完整请求编号。",network:"网络连接失败，请检查网络后重试",readFailed:"读取失败",serviceUnavailable:e=>`服务暂时不可用（${e}）`,conflict:"数据已被其他人修改",sessionEnded:"会话已结束，请重新登录"}},o={host:"主机",agent:"Go Agent",salt:"Salt",none:"未接入",business:"业务",set:"集群",module:"模块",enterprise:"企业",region:"区域",zone:"安全域",process:"进程",group:"动态分组",model:"资产模型",service:"服务",link:"关联",other:"其他"},i={importTitle:e=>`导入${e}`,exportAll:"导出",exportPicked:"导出所选",exported:(e,t)=>`已导出 ${e} ${t}`,exportEmpty:"没有可以导出的内容",template:"下载模板",templateFile:e=>`${e}导入模板.xlsx`,pick:"选择文件",repick:"换一个文件",drop:"把表格拖到这里，或",dropHere:"松开就读取",accept:"支持 .xlsx 和 .csv，一次最多 2000 行",oneFile:"一次只能导入一个文件",rules:["导出的表格改完可以直接导入。","按名称认：平台里没有的新增，已经有的修改。","空着的格子不改动；要清空就填一个减号“-”。"],reading:"正在核对每一行…",readFailed:"文件没有读成",ignored:e=>`这些列平台不认识，已跳过：${e.join("、")}`,blocked:e=>`有 ${e} 行不对，整份都没有导入。改好后重新选择文件。`,nothing:"表格和平台里的内容一样，没有要导入的。",stale:"核对之后数据又变了，已经重新核对，请再看一遍。",cols:{row:"行",name:"名称",action:"处理",detail:"内容"},change:(e,t,n)=>`${e}：${t||"空"} → ${n||"空"}`,noRows:"没有这一类的行",problems:"下载出错的行",problemFile:e=>`${e}导入问题.csv`,problemHead:["行","名称","列","问题"],submit:e=>`导入 ${e} 行`,done:(e,t)=>`导入完成：新增 ${e}，修改 ${t}`,announce:(e,t,n,a)=>`核对完：新增 ${e} 行，修改 ${t} 行，不变 ${n} 行，有错 ${a} 行`},r={nav:{home:"运维总览",delivery:"交付管理","delivery.projects":"交付工程","delivery.ledger":"交付台账","delivery.versions":"产品版本","delivery.params":"工程参数","delivery.rules":"制品规则","delivery.catalog":"服务目录",release:"发布管理","release.releases":"发布记录","release.changes":"变更管理","release.workflows":"编排流程","release.schedules":"定时任务",apps:"应用部署","apps.templates":"部署模板","apps.runGroups":"运行分组","apps.components":"组件模板","apps.stacks":"部署堆栈",assets:"资产管理","assets.hosts":"主机资产","assets.nodes":"执行节点","assets.topology":"业务拓扑","assets.processes":"进程管理","assets.groups":"动态分组","assets.models":"资产模型",config:"配置管理","config.items":"配置中心","config.files":"配置文件","config.masterdata":"基础数据","config.dictionary":"数据字典",ops:"运维作业","ops.dispatch":"文件分发","ops.collect":"文件收集","ops.commands":"命令执行","ops.runs":"执行记录","ops.scripts":"脚本仓库","ops.packages":"软件仓库","ops.accounts":"执行账号",api:"接口管理","api.apis":"接口列表","api.routes":"接口路由","api.upstreams":"上游服务","api.calls":"调用记录",monitor:"监控告警","monitor.alerts":"告警事件","monitor.metrics":"运行指标","monitor.checks":"服务检查",audit:"审计日志",admin:"系统管理","admin.environments":"环境管理","admin.users":"用户管理","admin.tokens":"访问令牌","admin.navigation":"菜单管理","admin.integrations":"集成配置","admin.operationLog":"操作日志","admin.upgrade":"平台升级",account:"个人账号",components:"组件总览"},aliases:{home:["运维门户","工作台","首页","各模块首页"],"delivery.projects":["工程列表","部署交付","交付首页"],"delivery.ledger":["验收台账","交付历史","交付记录"],"delivery.versions":["齐套版本","版本包"],"delivery.params":["规格容量","规格参数","部署规格历史","环境参数","服务参数","证书"],"delivery.rules":["路径规则","制品路径规则"],"delivery.catalog":["服务配置","服务列表"],"release.releases":["主机软件","软件发布"],"release.changes":["变更单","灰度发布"],"release.workflows":["工作流","编排运行"],"release.schedules":["计划任务"],"apps.templates":["我的模板","模板管理"],"apps.runGroups":["运行组","运行组编排"],"apps.components":["组件管理","组件与模型版本"],"apps.stacks":["我的堆栈","堆栈运维","堆栈日志"],"assets.hosts":["资源管理","资源看板","主机列表","接入主机"],"assets.nodes":["salt管理","Salt Minion 归属","节点巡检","Go Agent"],"assets.topology":["业务管理","资源分组","区域规则"],"assets.processes":["进程列表"],"assets.groups":["主机组"],"assets.models":["模型","模型拓补","业务模型","关联类型"],"config.items":["参数组","配置项"],"config.files":["应用配置","配置快照","容器清单"],"config.masterdata":["企业","区域","安全域"],"config.dictionary":["业务字典"],"ops.dispatch":["普通文件分发"],"ops.collect":["远程下载"],"ops.commands":["脚本执行","执行命令"],"ops.runs":["执行日志"],"ops.scripts":["脚本管理"],"ops.packages":["文件管理","制品库"],"ops.accounts":["用户配置"],"api.apis":["API管理","接口规则"],"api.upstreams":["上游"],"api.calls":["调用日志"],"monitor.alerts":["告警"],"monitor.checks":["拨测"],audit:["操作审计"],"admin.environments":["环境设置","环境权限","应用权限","集成与存储配置","角色管理","权限管理","成员管理"],"admin.users":["用户组","服务账号"],"admin.navigation":["栏目管理","导航菜单"],"admin.integrations":["集成状态","单点登录"],"admin.operationLog":["操作日志管理"],"admin.upgrade":["系统升级"]},site:{title:"现场信息",name:"现场名称",zone:"现场时区",browser:"浏览器时区",unnamed:"未命名现场",loading:"正在读取现场",missing:"未返回现场信息",failed:"现场读取失败",stale:"刷新失败，显示上次读取的现场信息。",invalid:"时区待核对",invalidHint:"浏览器无法识别现场时区，请联系管理员核对。",defaultZone:"默认",hint:"现场信息由所有环境共享。切换环境不会更改现场时区。"},header:{toggleNav:"折叠或展开导航",openNav:"打开导航",tabs:{label:"主导航",home:"总览",menu:"菜单",search:"搜索",account:"我的"},home:"回到运维总览",breadcrumb:"当前位置",search:"搜索",searchShortcut:"Ctrl K",searchShortcutMac:"⌘ K",global:"全局",globalHint:"系统管理和个人账号不属于任何环境",help:"帮助",manual:"使用手册",shortcuts:"键盘快捷键",whatsNew:"改了什么",about:"版本信息",account:"账号",accountCenter:"个人账号",logout:"退出登录",theme:"外观",themes:{light:"浅色",dark:"深色",system:"跟随系统"},mainNav:"主导航",skipToMain:"跳到主要内容"},envClass:{production:"生产",staging:"预发布",development:"开发",custom:"自定义"},envRole:{admin:"环境管理员",manage:"环境管理员",operator:"环境操作员",operate:"环境操作员",viewer:"只读成员",read:"只读成员",auditor:"环境审计员",owner:"环境管理员"},envPanel:{title:"切换环境",search:"搜索环境",stayHere:e=>`切换后停留在“${e}”`,goHome:"切换后进入该环境的运维总览",manage:"管理环境",empty:"你还没有可访问的环境",noMatch:"未找到匹配的环境",onlyOne:"目前只有这一个环境。",create:"新建环境",rememberFailed:"已切换，但没能记住这次的选择，下次登录仍进入原来的环境"},searchPanel:{placeholder:"搜索页面，也可以输入旧菜单名",pages:"页面",recent:"最近访问",common:"常用页面",oldName:e=>`原名：${e}`,noResult:e=>`未找到“${e}”`,noResultHint:"换个说法试试，例如“主机”“模板”“发布”",hintSelect:"↑ ↓ 选择",hintOpen:"Enter 打开",hintClose:"Esc 关闭",hintOld:"也可以输入旧菜单名",esc:"Esc"},shortcuts:{title:"键盘快捷键",items:[["Ctrl / ⌘ + K","打开搜索面板"],["Esc","关闭最上层的弹层"],["Ctrl / ⌘ + S","在编排器和编辑器里保存"],["Ctrl / ⌘ + F","在代码编辑器和日志里查找"],["Alt + ↑ / ↓","在编排器里移动选中的步骤"],["↑ ↓ ← →","在树、菜单、列表框、单选组、分段控制器里移动"]]},about:{title:"版本信息",version:"版本号",buildTime:"构建时间"},whatsNew:{title:"改了什么",intro:"导航按工作对象重新分组，菜单名都改成了四个字。下面是各分组的新位置和改名：",formerly:e=>`：原来叫${e.join("、")}`},manual:{intro:"从目录选择章节，或用菜单名、旧名称和关键词搜索。",tocLabel:"手册目录",searchPlaceholder:"搜索菜单名、旧菜单名或关键字",emptySearch:"未找到匹配的章节",emptySearchHint:"换个关键字试试，例如“主机”“上游服务”“回滚”“拨测”。",clearSearch:"清除搜索",searchResultSummary:(e,t)=>`共匹配 ${e} / ${t} 个章节`,prevSection:e=>`上一章：${e}`,nextSection:e=>`下一章：${e}`,scopeEnv:"环境内",scopePlatform:"平台级",aliasesLine:e=>`曾用名：${e.join("、")}`,offlineDocLabel:e=>`配套文档 docs/${e}`,offlineHint:"手册已随平台安装，无需访问外网。",shortcutsTitle:"常用快捷键",sections:[{title:"环境与平台范围",items:["业务功能按环境隔离，页面地址始终带有环境编号；切换环境后默认停留在当前列表页，对象详情页会自动返回所属列表。","“系统管理”与“个人账号”属于平台级范围，顶栏环境按钮显示“全局”，不带具体环境上下文。","生产环境页头底部显示红色警示线；非生产环境与平台级页面不显示该警示线。"]},{title:"导航与全局搜索",items:["左侧栏按业务分组排列，平台级“系统管理”与环境内菜单以分隔线区分；中等视口默认折叠但可手动展开，窄屏收进抽屉，手机端使用底部导航切换总览、菜单、搜索与我的。","按快捷键或点击顶栏搜索框可打开全局搜索面板，支持按现菜单名与历史旧名检索，并保留当前账号在当前环境下的最近访问（最多 5 条）。","焦点位于输入框内时，除退出弹层与保存外不触发全局快捷键。"]},{title:"权限与菜单管理",items:["侧栏、搜索与最近访问仅展示当前账号有权进入且已启用的页面；权限调整或环境成员变动后会自动同步，无权页面会即时切换为无权限或不可访问状态。","“系统管理 › 菜单管理”只调整显示名称、启用状态与排序，不控制或放宽权限。"]}]},states:{forbiddenPageTitle:"没有权限访问此页面",forbiddenPageBody:"需要相应的角色，请联系环境管理员开通。",forbiddenBlockTitle:"没有权限查看",backHome:"回到运维总览",notFoundTitle:"页面不存在",notFoundBody:"地址可能已经变更。",envGoneTitle:"此环境已不可访问",envGoneBody:"你已不是该环境的成员，或环境已被删除。",switchEnv:"切换环境",noEnvTitle:"尚未分配环境",noEnvBody:"你的账号还没有任何环境的权限。请联系平台管理员把你加为环境成员。",crashTitle:"页面出错了",crashBody:"可以复制错误编号给管理员。",reload:"刷新页面",objectGone:e=>`${e}不存在或已被删除`,backToList:e=>`返回${e}`,loadFailedTitle:"读取失败",copyErrorId:"复制错误编号",wipTitle:"这个页面正在重写",wipBody:"按新的设计重写中，完成后会出现在这里。"}},l={title:"组件总览",intro:"页面用到的公共组件和它们的各种状态。改组件以后在这里看一遍浅色和深色。",sections:{color:"颜色",kinds:"对象图标和分类色",objects:"统计、用量和对象摘要",file:"拖入文件",type:"字体和标志",actions:"按钮和操作",fields:"输入",status:"状态",data:"数据格式",table:"表格",overlay:"弹层和提示",states:"空、错误和读取",charts:"图形"},colors:{background:"页面",card:"卡片",muted:"浅底",border:"分隔线",primary:"主色",foreground:"正文","muted-foreground":"次要文字",success:"正常",info:"进行中",warning:"注意",destructive:"异常"},typeSample:"发布到 6 台主机 · Release 2026.12",codeSample:"systemctl status hiops-agent",logoTitle:"运维平台",buttons:{primary:"新建工程",outline:"导出",ghost:"取消",danger:"删除",loading:"保存中",disabled:"不可用",more:"更多操作"},disabledReason:"没有写权限",fields:{name:"工程名称",namePlaceholder:"例如 门户升级",product:"产品",hosts:"主机",count:"并发数",countUnit:"台",start:"计划时间",kind:"方式",enabled:"启用",notify:"完成后通知我",secret:"密钥",remark:"说明",error:"名称不能为空"},products:["门户","主数据","工作流"],kinds:{once:"一次",daily:"每天",weekly:"每周"},tones:{success:"已成功",processing:"执行中",warning:"待确认",error:"已失败",neutral:"未开始"},table:{host:"主机",status:"状态",owner:"负责人",updated:"更新时间",actions:"操作",log:"日志",restart:"重启",retire:"退役",empty:"还没有主机",owner1:"王敏",owner2:"李强"},overlay:{modal:"对话框",drawer:"抽屉",confirm:"确认框",toast:"提示条",confirmTitle:"删除这个工程？",confirmBody:"删除后不能恢复，已经完成的执行记录会保留。",confirmed:"已删除",saved:"已保存",body:"内容自己滚动，操作在底边。"},states:{empty:"还没有交付工程",emptyDesc:"新建一个工程，选好产品版本和目标主机。",noMatch:"没有符合条件的工程",error:"连接超时"},objects:{hosts:"主机",mine:"我登记的",unit:"台",sub:"比昨天多 1 台",online:"在线",offline:"离线",unknown:"状态未知",toneNote:"点表示状态，颜色表示种类，两件事分开看。",node:"业务节点",module:"交易网关",region:"区域",east:"华东",edit:"编辑",editor:"抽屉表单",name:"名称",required:"请填写名称",saved:"已保存"},charts:{cpu:"CPU 使用率",hosts:"主机分布",group:"应用 {n}",line:"节点 {n}"}},c={project:{create:"未开始",preparation:"准备中",deploy:"部署中",check:"调测中",sucess:"成功",success:"成功",fail:"失败",draft:"未开始",planned:"已计划",approved:"已计划",running:"执行中",paused:"已暂停",stopped:"已停止",verifying:"验证中",verify_failed:"验证失败",pending_acceptance:"待验收",accepted:"已验收",failed:"失败",abandoned:"已放弃"},projectStep:{pending:"未开始",active:"进行中",done:"已完成",blocked:"未满足条件",skipped:"已跳过",failed:"失败",waived:"已豁免"},projectService:{suspend:"未开始",inplan:"已计划",create:"已创建",run:"执行中",success:"成功",fail:"失败",cancel:"已取消",skipped:"已跳过",skipped_dependency:"因依赖失败跳过",dependency_failed:"因依赖失败跳过"},projectItem:{waiting:"等待",dispatch:"派发中",watch:"执行中",held:"等待继续",success:"成功",fail:"失败",cancel:"已取消"},execution:{pending:"待执行",queued:"排队中",running:"执行中",paused:"已暂停",succeeded:"成功",success:"成功",succeeded_with_warnings:"有告警的成功",failed:"失败",unconfirmed:"待核对",manual_intervention:"需人工处理",pending_manual_confirm:"待人工确认",held:"等待继续",waived:"已豁免",skipped:"已跳过",dependency_failed:"因依赖失败跳过",cancelled:"已取消",canceled:"已取消",cancelling:"终止中",timeout:"超时",timed_out:"超时"},stack:{running:"执行中",success:"成功",fail:"失败",timeout:"超时",stop:"已终止",create:"已创建",dispatching:"派发中",unconfirmed:"结果待确认",waiting:"等待"},sqlStep:{success:"执行成功",skipped:"版本已执行，已跳过",fail:"失败"},opsJob:{running:"执行中",success:"成功",fail:"失败",queued:"排队中",canceled:"已取消",cancelled:"已取消"},stackCommandJob:{queued:"排队中",running:"执行中",success:"成功",fail:"失败",canceled:"已取消",timeout:"超时",unknown:"未知"},stackCheck:{missing:"没有结果",running:"检查中",passed:"通过",failed:"失败",timeout:"超时",unknown:"未知"},scriptNodeSync:{included:"含当前摘要",missing:"未含当前摘要",stale:"回执已过期",unknown:"无有效回执"},release:{queued:"排队中",running:"执行中",succeeded:"成功",failed:"失败",cancelled:"已取消",cancelling:"终止中",pending:"等待中",waiting:"等待放行",skipped:"已跳过",uncertain:"结果待确认"},change:{submitted:"待审批",approved:"已批准",paused:"等待下一批",review:"待验收",running:"执行中",accepted:"已验收",rejected:"已驳回",failed:"失败",cancelled:"已取消",ready:"待执行",pending:"未开始",succeeded:"成功"},workflowRun:{pending:"未开始",queued:"排队中",running:"执行中",waiting:"待通过",cancelling:"终止中",succeeded:"成功",failed:"失败",cancelled:"已取消"},workflowStep:{pending:"未开始",skipped:"已跳过",running:"执行中",waiting:"待通过",cancelling:"终止中",succeeded:"成功",failed:"失败",cancelled:"已取消"},schedule:{active:"启用中",paused:"已暂停",completed:"已完成",cancelled:"已取消"},scheduleOccurrence:{started:"已启动",skipped:"已跳过",blocked:"已阻断",pending:"未开始",failed:"失败"},nodeJob:{queued:"等待节点领取",leased:"节点执行中",succeeded:"已完成",failed:"失败",unknown:"结果待确认",expired:"未领取已过期",rolled_back:"已回退"},nodeMaintenance:{queued:"等待节点领取",leased:"节点执行中",succeeded:"已完成",failed:"失败",rolled_back:"已回退到旧版本",expired:"超时未回执"},managedFile:{present:"文件齐全",absent:"还没有装过",unavailable:"文件不完整"},serviceUnit:{active:"运行中",inactive:"已停止",activating:"启动中",deactivating:"停止中",failed:"失败",reloading:"重载中",maintenance:"维护中"},schedulerFailure:{queued:"等待重试",running:"重试中",done:"后来成功",failed:"重试用完",reconcile:"待核对"},peerProbe:{queued:"等待节点领取",leased:"节点检查中",reachable:"可达",unreachable:"不可达",refused:"节点本地未许可",expired:"超时未回执"},enrollment:{issued:"待接入",claimed:"待启动",online:"已确认",revoked:"已撤销",expired:"已过期"},agent:{registered:"已登记未上报",online:"在线",offline:"离线",disabled:"已停用",maintenance:"维护中",retired:"已退服"},saltMaster:{ok:"正常",online:"在线",running:"运行中",active:"正常",success:"正常",configured:"已登记",unknown:"未知",fail:"异常",failed:"异常",offline:"离线",stopped:"已停止"},process:{running:"在运行",missing:"没有找到",unknown:"未知"},importRow:{create:"新增",update:"修改",same:"不变",error:"有错"},hostLifecycle:{planned:"规划中",active:"使用中",maintenance:"维护中",retired:"已退役"},inspectionOutcome:{ok:"正常",timeout:"无应答",unregistered:"未登记",rejected:"已拒绝",disabled:"已停用",denied:"已禁止",forbidden:"无权限",duplicateReg:"重复登记",registered:"已登记",pending:"未检查",working:"检查中",failed:"读取失败",missing:"未返回",unchecked:"未检查"},upgrade:{pending:"等待确认",waiting:"等待确认",queued:"排队",installing:"安装中",running:"安装中",succeeded:"成功",success:"成功",failed:"失败",fail:"失败"},resourceRequest:{requested:"待审批",assigned:"使用中",returned:"已归还",withdrawn:"已撤回",rejected:"已驳回"},account:{active:"正常",must_change:"须改密",pending:"须改密",locked:"已锁定",disabled:"已停用"},tokenHealth:{active:"有效",expiring:"即将到期",expired:"已过期",revoked:"已吊销"},integration:{configured_tested:"已配置并测试通过",configured_untested:"已配置未测试",test_failed:"测试失败",unconfigured:"未配置"},cert:{valid:"有效",ok:"有效",expiring:"即将到期",expiring_soon:"即将到期",expired:"已过期"},check:{passed:"通过",warning:"警告",failed:"不通过",pending:"待配置",unconfigured:"待配置",unchecked:"未检查",skipped:"未调测",running:"检查中",error:"检查出错",waived:"已豁免"},checkVerdict:{pass:"通过",passed:"通过",succeeded:"通过",fail:"失败",failed:"失败",error:"异常",timeout:"超时",pending:"待运行",pending_config:"待配置",running:"运行中"},precheck:{passed:"通过",warning:"警告",failed:"不通过",waived:"已豁免",pending:"未检查"},alert:{open:"待处理",acknowledged:"处理中",resolved:"已恢复",closed:"已关闭",silenced:"已静默"},auditOutcome:{success:"成功",failure:"失败",failed:"失败",denied:"已拒绝"},auditSign:{verified:"签名有效",unsigned:"未签名",invalid:"签名无效"},gatewayCall:{success:"成功",fail:"失败",error:"错误",denied:"已拒绝",rate_limited:"触发限流"},script:{draft:"草稿",unconfirmed:"待核对",pending_approval:"待登记",approved:"已登记",rejected:"已驳回",revoked:"已停用",unregistered:"未登记"},diffAction:{added:"新增",changed:"变化",removed:"删除",unchanged:"未变"},manifestRevision:{active:"当前生效",pending:"待确认提议",superseded:"历史修订",ignored:"已忽略"},sourceVerification:{verified:"已核实",inferred:"推断",reconciled:"已核对"},toggle:{enabled:"已启用",disabled:"已停用"},online:{online:"在线",offline:"离线",unknown:"未知"}},d={sections:{profile:"基本资料",security:"安全",sessions:"登录设备",tokens:"访问令牌"},navLabel:"个人账号分区",platformRole:"平台角色",platformAdmin:"平台管理员",member:"环境成员",environments:"所在环境",envName:"环境",envClass:"类型",envLevel:"我的级别",noEnvironments:"还没有加入任何环境",level:{admin:"管理",operator:"实施",auditor:"只读",viewer:"只读",manage:"管理",operate:"实施",read:"只读"},password:"修改密码",passwordDesc:"保存后所有设备上的登录同时失效，需要用新密码重新登录。",currentPassword:"当前密码",newPassword:"新密码",confirmPassword:"确认新密码",savePassword:"保存新密码",passwordChanged:"密码已更新，请用新密码登录",expiringSoon:e=>`密码将在 ${e} 天后过期，请及时更换。`,mfa:"双因素认证",mfaOn:"已开启",mfaOff:"未开启",mfaRequired:"平台要求开启",mfaDesc:"开启后，登录时除了密码还要输入验证器应用生成的 6 位验证码。",mfaRecovery:"恢复码",mfaRecoveryLeft:e=>`剩余 ${e} 个`,mfaVerifiedAt:"开启时间",mfaEnable:"开启双因素认证",mfaDisable:"停用",mfaSetupTitle:"开启双因素认证",mfaStep1:"在验证器应用里添加账号：扫描不了二维码时，手工输入下面的密钥。",mfaSecret:"密钥",mfaUri:"链接",mfaStep2:"输入验证器应用显示的 6 位验证码完成开启。",mfaCode:"验证码",mfaCodeInvalid:"请输入 6 位验证码",mfaConfirm:"验证并开启",mfaEnabled:"双因素认证已开启",recoveryTitle:"保存恢复码",recoveryWarn:"恢复码只显示这一次。手机丢失时用它登录，每个只能用一次。请下载或抄写后妥善保存。",recoveryDone:"已保存，关闭",mfaDisableTitle:"停用双因素认证",mfaDisableDesc:"停用后登录只需要密码。请输入当前密码和验证码（或一个恢复码）确认。",mfaDisableNeedCode:"请输入 6 位验证码或一个恢复码",mfaRecoveryCode:"恢复码（没有验证码时填写）",mfaDisabled:"双因素认证已停用",sessionsSearch:"搜索设备或来源地址",cols:{device:"设备",ip:"来源地址",createdAt:"登录时间",lastSeenAt:"最近活动",expiresAt:"到期时间",actions:"操作",name:"名称",prefix:"令牌前缀",tokenCreated:"创建时间",tokenExpires:"有效期至",lastUsed:"最后使用",status:"状态"},current:"当前设备",revokeSession:"退出",revokeSessionTitle:"退出这台设备？",revokeSessionBody:"该设备上的登录立即失效，需要重新登录。",revokeOthers:"退出其他全部设备",revokeOthersTitle:"退出其他全部设备？",revokeOthersBody:e=>`除当前设备外的 ${e} 个登录将立即失效。`,revokedOthers:e=>`已退出 ${e} 个设备`,sessionRevoked:"已退出该设备",sessionsEmpty:"没有其他登录",unknownDevice:"未知设备",tokensEmpty:"还没有访问令牌",tokensEmptyDesc:"调用平台接口或在流水线里使用平台时，用访问令牌代替密码。令牌继承你的权限。",newToken:"新建令牌",tokenName:"名称",tokenNameRequired:"请输入令牌名称",tokenNameHelp:"写明用途，如“流水线发布”",tokenExpiry:"有效期",tokenExpiryHelp:"最长一年；到期后自动失效",dayUnit:"天",tokenInherit:"令牌继承你的权限：你能在哪些环境做什么，令牌就能做什么。",tokenCreated:"令牌已创建",tokenWarn:e=>`令牌只显示这一次，有效至 ${e}。请立即保存，丢失后只能吊销并重新创建。`,tokenDone:"已保存，关闭",revoke:"吊销",revokeTitle:e=>`吊销令牌“${e}”？`,revokeBody:"使用这个令牌的程序会立即无法访问平台，吊销后不能恢复。",revoked:"令牌已吊销",tokenStatus:{active:"有效",expiring:"即将到期",expired:"已过期",revoked:"已吊销"},never:"从未使用",usedFrom:e=>`来自 ${e}`},p={stage:{label:"从沟通资源到服务用户：搭建底层环境，部署汉得产品",overview:"工程师和客户逐项确认服务器、网络、存储和证书，搭好容器平台、数据库、缓存、消息队列、DevOps 和监控，再部署汇联易、H-ZERO、飞搭等 11 个汉得产品，最后用户用上这些产品。",play:"播放动画",pause:"暂停动画",replay:"重新播放",list:"资源清单",resources:["服务器","网络与端口","存储空间","域名与证书"],base:"服务器 · 网络 · 存储",cluster:"容器平台 · 云原生",services:["数据库","缓存","消息队列","DevOps","监控"],products:["H-ZERO","飞搭","H-AI","H-ONE","集星獭","零衍","HMDP","海马汇","鲲苍","行狼"]},subtitle:"汉得基础架构中心",username:"登录名",password:"密码",usernameRequired:"请输入登录名",passwordRequired:"请输入密码",login:"登录",or:"或",sso:"使用单点登录",ssoNamed:e=>`使用${e}登录`,ldapMode:"目录账号登录",localMode:"返回本地账号登录",ssoErrors:{cancelled:"已取消单点登录，可以重试或使用本地账号登录",not_enabled:"单点登录尚未启用，请使用本地账号登录或联系平台管理员",invalid_state:"单点登录状态已过期，请重新发起单点登录",not_provisioned:"账号尚未由管理员开通，请联系平台管理员",account_disabled:"账号已被停用，请联系平台管理员",identity_conflict:"该账号已关联其他外部身份，请联系平台管理员",provider_unavailable:"单点登录服务暂时不可用，请稍后重试或使用本地账号登录",auth_failed:"单点登录未通过验证，请重试或使用本地账号登录"},ssoErrorFallback:"单点登录未能完成，请重试或使用本地账号登录",badCredentials:"登录名或密码不正确",badCredentialsLeft:e=>`登录名或密码不正确，还可以再试 ${e} 次`,locked:"尝试次数过多，请 15 分钟后再试，或联系平台管理员解锁",tempExpired:"临时密码已过期，请联系平台管理员重设密码",rateLimited:"登录次数过多，请稍后再试",checking:"正在检查登录状态…",mfaTitle:"输入验证码",mfaDesc:"打开验证器应用，输入为本平台生成的 6 位验证码。",mfaCode:"验证码",mfaCodeRequired:"请输入 6 位验证码",recoveryTitle:"输入恢复码",recoveryDesc:"每个恢复码只能用一次。",recoveryCode:"恢复码",recoveryRequired:"请输入恢复码",verify:"验证",useRecovery:"使用恢复码",useTotp:"使用验证码",backToLogin:"返回",mfaInvalid:"验证码不正确或已过期",setTitle:"设置新密码",expiredTitle:"密码已过期",setDesc:e=>["账号 ",e," 正在用临时密码登录。","设置新密码后才能进入平台，临时密码随即失效。"],expiredDesc:e=>["账号 ",e," 的密码已超过密码策略规定的更换周期。","设置新密码后才能继续使用平台。"],tempPassword:"临时密码",currentPassword:"当前密码",newPassword:"新密码",confirmPassword:"确认新密码",currentRequired:"请输入当前密码",newInvalid:"新密码不满足规则",sameAsCurrent:"新密码不能与当前密码相同",confirmMismatch:"两次输入的新密码不一致",saveNew:"保存新密码",afterSave:"保存后请用新密码重新登录，所有设备上的登录同时失效。",notYou:"不是你的账号？",logout:"退出登录",changed:"密码已更新，请用新密码登录",wrongCurrent:"临时密码不正确"},m={stats:{runningProjects:"进行中的工程",projectsSub:e=>`本环境共 ${e} 个交付工程`,attentionMine:"待我处理",attentionReadOnly:"需要关注",attentionSub:(e,t,n)=>`清单 ${e} · 下线 ${t} · 其他 ${n}`,focusSub:(e,t,n)=>`异常执行 ${e} · 预检 ${t} · 告警 ${n}`,failed7d:"近 7 天失败执行",failedCompare:e=>e>0?`较前 7 天增加 ${e} 次`:e<0?`较前 7 天减少 ${Math.abs(e)} 次`:"与前 7 天持平",abnormalHosts:"异常主机",hostsSub:(e,t,n)=>`失联 ${e} · 告警 ${t} · 共 ${n} 台`,unitItem:"项",unitCount:"次",unitHost:"台",unitProject:"个"},attention:{titleMine:"待我处理",titleReadOnly:"需要关注",viewAll:"查看全部",handle:"去处理",view:"查看",kindIncident:"告警事件",kindExecution:"待核对执行",kindManual:"需人工处理",kindPrecheck:"预检未通过",precheckTitle:(e,t)=>`${e} 预检未通过（${t} 项）`,emptyTitle:"当前没有需要处理的事项",emptyDesc:"执行、预检、告警及有权处理的清单与下线事项会汇总在这里。",removalTitle:(e,t,n)=>`${e} · ${t} · ${n}`,manifests:"待确认清单",removals:"待确认下线",runs:"异常执行",prechecks:"失败预检",incidents:"开放告警",more:"加载更多",outdated:"事项状态或权限已变化，已重新读取列表。",loadError:"部分事项读取失败，请重试。",invalid:"待办数据与当前环境不符，请刷新重试。",openError:"暂时无法核实事项状态，请稍后重试。",all:e=>`共 ${e} 项`},projects:{title:"最近的工程",viewAll:"查看全部",create:"新建工程",cols:{name:"工程名称",scenario:"场景",stage:"阶段",status:"状态",updatedAt:"更新时间"},statuses:{draft:"草稿",planning:"规划中",prechecking:"预检中",ready:"就绪",running:"执行中",verifying:"验证中",awaiting_acceptance:"待验收",accepted:"已验收",failed:"失败",abandoned:"已放弃",cancelled:"已取消"},emptyTitle:"还没有交付工程",emptyDesc:"从产品版本创建全量部署、补丁升级、扩容或调测工程。"},trend:{title:"近 14 天执行次数",summary:(e,t)=>`共 ${e} 次，成功 ${t} 次`,aria:"近 14 天执行次数趋势",emptyTitle:"近 14 天暂无执行记录"},nodes:{title:"节点健康",sub:e=>`${e} 台，按业务节点分组`,viewAll:"查看全部",addHost:"添加主机",ungrouped:"未分组",hint:"点击格子查看主机详情",badLabel:"失联",warnLabel:"告警",states:{ok:"正常",warn:"告警",err:"失联",idle:"未接入"},whyOk:"执行通道在线且无未恢复告警",whyWarn:"执行通道在线，但存在未恢复告警",whyErr:"执行通道离线或失联",whyIdle:"尚未登记执行通道",emptyTitle:"还没有纳管主机",emptyDesc:"添加主机并接入执行节点后，此处将以蜂窝图展示全环境节点健康。",aria:"环境节点健康蜂窝图"}},u={scenario:{deploy:"全量部署",upgrade:"补丁升级",scaleOut:"规格扩容",dialingTest:"服务调测",rollback:"回滚"},scenarioDesc:{deploy:"基于齐套制品，按向导完成新站点的全量部署",upgrade:"对已有服务做日常维护和补丁升级",scaleOut:"不需要制品，调整服务的规格和实例数",dialingTest:"快速检查各服务的运行状态",rollback:"把服务实例回到现网台账里的上一个版本"},status:{draft:"未开始",planned:"已生成计划",approved:"已生成计划",running:"执行中",stopped:"已停止",verifying:"验证中",verify_failed:"验证失败",pending_acceptance:"待验收",accepted:"已验收",failed:"失败",abandoned:"已放弃"},list:{search:"搜索工程名称或版本",scenario:"场景",status:"状态",newProject:"新建工程",cols:{name:"工程名称",product:"产品",scenario:"场景",version:"版本",stage:"阶段",status:"状态",creator:"创建人",createdAt:"创建时间",actions:"操作"},view:"查看",exportReport:"验收报告",abandon:"放弃工程",abandonTitle:e=>`放弃工程“${e}”？`,abandonBody:"放弃后工程只读，不能再发起执行；已经执行的结果保留在现网台账里。",abandonReason:"放弃原因",abandoned:"工程已放弃",empty:"还没有交付工程",emptyDesc:"交付工程把一个产品版本部署、升级或回滚到本环境，按步骤完成准备、执行和验收。",noMatch:"未找到匹配的工程"},ledger:{search:"搜索产品或版本",scope:"范围",scopeEnv:"本环境",scopeAll:"全部环境",cols:{product:"产品",version:"版本",scenario:"场景",project:"工程",env:"环境",acceptedBy:"验收人",acceptedAt:"验收时间",report:"报告摘要",signed:"签收"},signedBy:e=>`已签收 · ${e}`,notSigned:"未签收",empty:"还没有已验收的交付",emptyDesc:"工程验收后，这里按产品和版本列出交付记录，可以导出验收报告。"},create:{notice:"目标版本从产品版本库里选：只列已引入并校验通过的版本。版本库里没有时，先到“交付管理 › 产品版本”引入。",name:"工程名称",nameRequired:"请输入工程名称",nameTooLong:"工程名称不能超过 256 个字",scenario:"场景",version:"目标版本",versionRequired:"请选择目标版本",versionPlaceholder:"搜索版本号",versionFromLedger:"使用现网台账里的版本",versionRollback:"回滚不选目标版本：回到哪个版本在场景确认里按服务决定，默认是现网台账里的上一个版本。",signed:"已签名",unsigned:"未签名",importedAt:e=>`引入于 ${e}`,cannotUpgrade:"不能从现网版本升级",cannotUpgradeReason:e=>`可升级来源不含现网版本 ${e}`,importVersion:"引入版本",description:"描述",submit:"创建工程",created:"工程已创建",noVersions:"版本库里还没有可用的版本",product:"产品",flowTitle:"工程会经过这些步骤",flowNote:"步骤由场景决定；每一步做完、检查通过后才能进入下一步。",flow:{deploy:[["场景确认",""],["部署前准备","齐套制品、工程参数、部署模板、部署前检查"],["部署与调测","M1、M2、M3 依次部署，再做服务全量调测"],["验收","导出验收报告"]],upgrade:[["场景确认",""],["升级前准备","齐套制品、工程参数、部署模板、升级前检查"],["升级与调测","服务升级部署，再做服务调测"],["验收","导出验收报告"]],scaleOut:[["场景确认",""],["扩容前准备","规格确认、模板加载、模板检查"],["执行与调测","服务扩容部署，再做服务调测"],["验收","导出验收报告"]],dialingTest:[["场景确认",""],["服务调测","按服务目录里的检查项逐个检查"],["验收","导出验收报告"]],rollback:[["场景确认","选择要回滚的服务实例，显示现网版本和回滚到的版本"],["回滚前检查",""],["回滚与调测","服务回滚部署，再做服务调测"],["验收","导出验收报告"]]},versionTitle:"目标版本",versionPick:"在左边选择目标版本后，这里显示版本里的服务、制品和参数。",versionFacts:{product:"产品",version:"版本",signature:"签名",importedAt:"引入时间",services:"服务",artifacts:"制品",params:"参数"},tierCount:(e,t)=>`${e} ${t} 个`,countOf:e=>`${e} 个`,versionSourceTitle:"版本来源"},detail:{stepsLabel:"工程步骤",more:"更多",updated:"更新于",prev:"上一步",next:"下一步",nextBlocked:"本步骤全部成功后才能进入下一步",readOnlyNote:"工程已结束，只读",wrongProject:"返回的数据与当前环境或工程不符，请刷新后重试。",reviewNote:"已完成的步骤，只能查看。",facts:{name:"工程名称",version:"版本",creator:"创建人",createdAt:"创建时间",scenario:"场景",status:"状态",product:"产品",paramSnapshot:"参数快照"},paramSnapshotFrozen:"已冻结",gate:e=>e,stepProgress:(e,t)=>`${e} / ${t}`,actions:{plan:"生成计划",replan:"重新规划",start:"开始执行",verify:"执行调测",next:"下一步",retry:"重试失败项",skip:"跳过",waive:"豁免","confirm-removed":"确认已下线",reconcile:"核对状态","confirm-succeeded":"确认成功","abandon-item":"放弃处理",stop:"停止执行",cancel:"放弃工程",abandon:"放弃工程",accept:"验收"},actionDone:{plan:"计划已生成",replan:"已按当前现网状态重新规划",start:"已开始执行",verify:"已开始调测",next:"已进入下一步",retry:"已重试失败项",skip:"已跳过",waive:"已豁免","confirm-removed":"已确认下线并从台账移除",reconcile:"已完成状态核对","confirm-succeeded":"已人工确认成功","abandon-item":"已标记放弃处理",stop:"已请求停止执行",cancel:"工程已放弃",abandon:"工程已放弃",accept:"工程已验收"},reconcileTitle:(e,t)=>`核对 ${e}（${t}）节点实际结果？`,reconcileBody:"将实时查询节点作业回执并回写结果；若节点实际已成功，将自动更新现网台账而不再重复下发。",confirmSucceededTitle:(e,t)=>`人工确认 ${e}（${t}）已成功？`,confirmSucceededBody:"仅在已在目标主机人工核实执行结果成功时使用，确认后将更新现网台账并继续后续步骤。",abandonItemTitle:(e,t)=>`放弃处理待核对项 ${e}（${t}）？`,abandonItemBody:"将把该待核对项标为失败以便后续重试或跳过，操作理由记入审计。",attemptsAction:"尝试历史",attemptsTitle:(e,t)=>`${e}（${t}）尝试历史`,attemptCols:{no:"次序",status:"结果",startedAt:"开始时间",finishedAt:"结束时间",message:"节点输出摘要"},attemptNoLabel:e=>`第 ${e} 次`,stopTitle:e=>`停止执行“${e}”？`,stopBody:"未下发的计划项将立即取消；已在节点运行的脚本会收到停止信号，等待节点确认后更新状态。停止后可重试、重新规划或放弃工程。",replanTitle:e=>`重新规划工程“${e}”？`,replanBody:"将保留已成功项作为历史，丢弃未成功项，并按最新现网台账与现场规划重新生成待执行计划。",startTitle:e=>`开始执行“${e}”？`,startBody:e=>`将按计划执行 ${e} 个服务。执行开始后计划冻结，同一服务同时只有一次执行。`,overallTimeoutLabel:"整体超时上限（秒）",overallTimeoutHelp:(e,t)=>`按当前计划层级与分批自动估算为 ${e} 秒（约 ${t}），允许调整（60 至 86400 秒），调整后的值会记入执行事件。`,batchSizeLabel:"每批主机数（留空按服务策略）",maxConcurrencyLabel:"单步最大并发（留空按服务策略）",failureToleranceLabel:"失败容错百分比（留空按服务策略）",retryTitle:"重试失败项？",retryBody:(e,t)=>`将重新执行 ${e} 个计划项（${t}）。`,retryParts:{failed:e=>`失败 ${e} 项`,cancelled:e=>`已取消 ${e} 项`,pending:e=>`待执行 ${e} 项`},retryEmpty:"当前计划项中没有可重试的失败、已取消或待执行项。",retryIncomplete:"当前计划项明细不全，无法统计准确数量；确认后将由服务端按规则重试失败、已取消及待执行计划项。",retryBlockedUnconfirmed:e=>e?`存在 ${e} 个待核对计划项，请先完成核对、确认成功或放弃后再重试。`:"存在待核对计划项，请先完成核对、确认成功或放弃后再重试。",retryUseLatestParams:"使用最新现场参数重新生成快照",retryUseLatestParamsHelp:"默认沿用首次执行时冻结的参数快照；仅在已修正现场参数时勾选此项。",running:"正在执行，完成后可重试",reason:"理由",reasonRequired:"请写明理由",skipTitle:e=>`跳过服务“${e}”？`,skipBody:"跳过后该计划项不再执行，理由记入审计记录。",skipDownstreamWarn:e=>`以下下游服务依赖该服务，跳过后将被标记警告“依赖的服务已跳过”：${e.join("、")}`,waiveTitle:e=>`豁免服务“${e}”？`,confirmRemovedTitle:(e,t)=>`确认 ${e}（${t}）已在主机手工下线？`,confirmRemovedBody:"确认后将从现网台账中移除该实例，操作理由写入台账历史与审计记录。",reinstallNotice:(e,t)=>`将重装 ${e} 个已在运行的实例：${t.join("、")}`,waiveBody:"豁免后这一项按通过计入验收，理由记入审计和验收报告。"},scene:{intro:"确认后按所选服务生成后面的步骤；之后回来修改，已加载的制品和参数需要重新确认。",services:"应用服务",selectAll:"全选",selected:(e,t)=>`已选 ${e} / ${t} 个`,search:"搜索服务名称",tierDesc:{M1:"基础服务，最先部署",M2:"核心业务服务",M3:"外围与报表服务"},consequence:e=>`将为 ${e} 个服务加载制品和参数`,saved:"服务选择已保存",save:"保存选择",noServices:"目标版本里没有服务",rollbackIntro:"核对各实例的现网版本和回滚目标。未指定目标时，默认回滚到各实例在现网台账里的上一版本。实际动作以计划预览为准。",rollbackCols:{service:"服务",current:"现网版本",target:"回滚到"},rollbackNone:"现网台账里没有可回滚的上一个版本"},scripts:{intro:"版本里的脚本随版本引入自动登记到脚本仓库，执行时按摘要校验；这里只列出登记情况。",cols:{name:"脚本",service:"服务",type:"类型",digest:"摘要",status:"登记状态"},type:{shell:"Shell",sh:"Shell",bash:"Shell",python:"Python",py:"Python",sql:"SQL"},status:{approved:"已登记",pending_approval:"待登记",rejected:"已驳回"},reused:"沿用",changed:"有变化",registerAll:"一键登记全部脚本",registeredAll:"脚本已批量登记",registerArtifacts:"登记制品到软件仓库",registeredArtifacts:"制品已登记到软件仓库"},sitePlan:{intro:"核对服务到主机的映射、实例规格与必填参数取值。部署规划和参数在“工程参数”里维护，这里只核对。",openParams:"去工程参数修改",errors:"下列问题需要先处理",cols:{service:"服务",target:"目标",hosts:"目标主机",replicas:"实例数",spec:"规格",port:"端口"},noBinding:"未规划",bindingHosts:{more:e=>` 等 ${e} 台`,group:(e,t)=>`${e} · ${t} 台`,none:"这个分组现在没有命中主机，部署前检查会拦下",missing:"动态分组已被删除，请重新选",help:"分组命中的主机和上面选的主机合在一起，每次部署前按条件重新算",now:(e,t)=>`现在命中 ${e} 台：${t}。和上面选的主机合在一起，每次部署前按条件重新算`},allGood:"部署规划和参数都已就绪"},precheck:{intro:"先生成执行计划再检查；不通过的项修复后重查，证书、数据库连通、端口三类可以逐项豁免，要写理由。",notCheckedNote:"未检查：磁盘、内存、端口占用（规划中）",run:"执行检查",rerun:"重新检查",ran:"检查已完成",planPreview:"计划预览",rolloutTitle:"服务滚动分批策略",rollbackSkippedDBs:e=>`回滚不会回退以下数据库：${e.join("、")}`,results:"检查结果",versionResults:(e,t,n)=>`检查结果 · 目标版本 ${e||"—"}${n>1?`（${t}/${n}）`:""}`,lastRun:"上次检查",historyOnly:"上次结果未满足当前执行条件",noItems:"本次检查没有明细",noTargets:"当前计划没有待检查的回滚目标。",missingVersion:e=>`${e.join("、")} 缺少有效的回滚目标版本编号，无法执行，请重新规划。`,wrongRun:"检查记录与当前环境或目标版本不符，请重新读取。",viewTable:"表格",viewHex:"蜂窝",noRun:"还没有执行部署前检查",noRunDesc:"执行检查后，这里逐主机列出检查结果。",summary:(e,t,n,a)=>`通过 ${e}、警告 ${t}、不通过 ${n}、已豁免 ${a}`,cols:{host:"主机",service:"服务",category:"检查项",status:"结果",message:"说明",actions:"操作"},status:{passed:"通过",warning:"警告",failed:"不通过",waived:"已豁免",pending:"未检查"},category:{node_online:"节点在线",exec_channel:"执行通道",host_resources:"主机资源",port_check:"端口",connectivity_db:"数据库连通",connectivity_store:"对象存储连通",scripts_approved:"脚本登记",params_valid:"参数",cert_expiry:"证书",certificate_expiry:"证书",deploy_mode:"部署方式",k8s_cluster:"容器集群",k8s_manifest:"容器清单",planning_hosts:"规划主机"},waive:"豁免",nonWaivable:"不可豁免",waiveTitle:e=>`豁免检查项“${e}”？`,waiveBody:"只豁免本次检查的这一项。理由将写入审计记录。",waived:"已豁免",planCols:{seq:"顺序",tier:"层级",service:"服务",depends:"层内依赖",target:"目标",action:"动作",diff:"版本差异",script:"执行脚本",template:"模板",artifact:"制品摘要",from:"现网版本",to:"目标版本",version:"版本",reason:"说明"},versionChange:(e,t)=>`${e} → ${t}`,scriptNote:e=>`执行脚本 ${e}`,planIssue:e=>`不能执行：${e}`,planIssueNotice:e=>`${e} 个计划项不能执行，修好后重新规划，或跳过这些计划项后才能启动。`,rollout:"分批策略",planEmpty:"还没有生成计划",planEmptyDesc:"执行检查前先生成计划：按场景、目标版本、现网台账和部署规划算出每个服务的动作。",digest:"计划摘要",frozen:"已冻结",executable:"计划执行"},run:{located:(e,t)=>`已定位待确认下线项 · ${e}（${t}）`,itemGone:"此下线事项已失效、状态已变化或不属于当前工程。",itemDenied:"当前仅可查看工程，无法处理该下线事项。",backHome:"返回运维总览",clearLocation:"取消定位",itemCheckError:"暂时无法核实下线事项，请重试。",intro:{M1:"按依赖顺序逐个部署 M1 层的服务：一个服务失败，后面的服务全部取消；处理后点“重试失败项”从失败的服务继续。",M2:"按依赖顺序逐个部署 M2 层的服务：一个服务失败，后面的服务全部取消；处理后点“重试失败项”从失败的服务继续。",M3:"M3 层并行部署，每个服务等它依赖的服务成功后开始；一个失败只跳过依赖它的服务，其余照常。"},mode:{serial:"逐个执行，失败即停",parallel:"并行执行"},facts:{mode:"执行方式",digest:"计划摘要",items:"计划项",attempts:"执行次数"},tier:e=>`${e} 服务部署`,allTiers:"全部",cols:{seq:"顺序",service:"服务名称",serviceTarget:"服务与目标",depends:"层内依赖",target:"目标",action:"动作",exec:"部署状态",check:"调测状态",attempts:"执行次数",duration:"耗时",remark:"说明与错误",actions:"操作"},parallel:"并行",exec:{pending:"未开始",queued:"排队中",running:"执行中",succeeded:"成功",success:"成功",failed:"失败",skipped:"已跳过",cancelled:"已取消",canceled:"已取消",held:"等待继续",waived:"已豁免",unconfirmed:"待核对",pending_manual_confirm:"待人工确认",dependency_failed:"因依赖失败跳过"},check:{pending:"未调测",passed:"通过",failed:"不通过",running:"调测中",unconfigured:"待配置",skipped:"未调测",warning:"警告",waived:"已豁免"},action:{install:"安装",upgrade:"升级",skip:"不变",scale_out:"扩容",check:"检查",rollback:"回滚",remove:"下线"},noAutoRollback:"数据库不自动回退",removeSource:(e,t,n)=>`现网版本 ${e}${t?` · 卸载脚本 ${t}`:n?" · 无卸载脚本，需手工下线":""}`,log:"日志",retry:"重试",legend:{ok:"成功",fail:"失败",run:"执行中",cancel:"已取消",pending:"未开始"},lastError:"错误",empty:"还没有执行计划",emptyDesc:"先在部署前检查里生成计划。",configureChecks:"去服务目录配置"},verify:{intro:"检查项在服务目录里配置（HTTP、TCP、进程、登记脚本）；没有配置检查项的服务显示“待配置”，不判失败。",passRate:"通过率",details:"检查明细"},accept:{summary:{total:"计划项",succeeded:"成功",failed:"失败",skipped:"跳过",waived:"豁免",running:"执行中",unconfirmed:"待核对",checksPassed:"调测通过",checksFailed:"调测不通过",checksPending:"未调测",checksUnconfigured:"检查项待配置"},accept:"验收",acceptTitle:e=>`验收工程“${e}”？`,acceptBody:"验收后生成不可变的验收报告，工程变为只读。",blocker:e=>e,report:"验收报告",reportVersion:"验收版本",manifestDigest:"清单摘要",planDigest:"计划摘要",reportDigest:"报告摘要",executor:"执行人",approver:"复核人",acceptedBy:"验收人",acceptedAt:"验收时间",signoff:"记录签收",signedBy:"签收人",signedAt:"签收时间",signedByRequired:"请输入签收人",signoffNote:"签收说明",signed:"已记录签收",export:"导出报告",exportJson:"导出 JSON",exportXlsx:"导出工作簿",exportPdf:"导出 PDF",snapshotItems:"服务部署与检查明细",executionId:"执行编号",openProject:"查看交付工程",openLedger:"查看交付台账",openCatalog:"查看现网实例",waivers:"豁免记录",waiverCols:{step:"步骤",item:"计划项",reason:"理由",actor:"操作人",at:"时间"}},versions:{search:"搜索版本号或产品",import:"引入版本",cols:{version:"版本号",product:"产品",signature:"签名",services:"服务数",upgradeFrom:"可升级来源",creator:"引入人",createdAt:"引入时间",scope:"来源",actions:"操作"},signed:"已签名",unsigned:"未签名",scope:{platform:"平台版本库",env_local:"本环境"},empty:"版本库里还没有产品版本",emptyDesc:"产品版本是交付的依据：引入后不可变，工程从这里选目标版本。",noMatch:"未找到匹配的版本",tabs:{services:"服务与依赖",params:"参数定义",scripts:"脚本",artifacts:"制品",diff:"版本差异"},facts:{product:"产品",version:"版本号",signature:"签名",digest:"清单摘要",creator:"引入人",createdAt:"引入时间",upgradeFrom:"可升级来源"},serviceCols:{name:"服务",tier:"层级",depends:"层内依赖",mode:"部署形态",template:"模板",artifacts:"制品"},mode:{template:"模板部署",release:"原生发布",container:"容器",none:"无需部署"},paramCols:{key:"参数",scope:"范围",type:"类型",required:"必填",default:"缺省值",description:"说明"},paramScope:{environment:"环境参数",service:"服务参数"},paramType:{string:"文本",text:"文本",int:"整数",integer:"整数",number:"数值",bool:"开关",boolean:"开关",host_list:"主机列表",secret:"密文",jdbc:"数据库连接",url:"地址",port:"端口",json:"结构化"},scriptCols:{name:"脚本",service:"服务",type:"类型",path:"路径",digest:"摘要",status:"本环境登记"},artifactCols:{name:"制品",service:"服务",type:"类型",version:"版本",digest:"摘要",size:"大小",transferred:"已搬运"},artifactType:{package:"软件包",file:"文件",sql:"SQL 脚本","docker-image":"容器镜像","base-image":"基础镜像",image:"镜像",config:"配置",template:"模板",archive:"归档包",binary:"二进制"},filesTitle:"版本文件（SQL 与容器清单）",filesEmpty:"本版本未附带独立 SQL 或容器清单文件",fileCols:{service:"服务",kind:"文件类型",path:"相对路径",digest:"摘要",size:"大小"},fileKind:{sql:"SQL 脚本",sql_rollback:"SQL 回退脚本",container_manifest:"容器清单"},diffWith:"对比版本",diffPick:"选择另一个版本",diffAction:{added:"新增",removed:"删除",changed:"变化",unchanged:"未变"},diffSections:{services:"服务",artifacts:"制品",scripts:"脚本",parameters:"参数定义"},diffCols:{key:"名称",service:"服务",action:"变化",category:"差异类别",detail:"说明与摘要"},diffNone:"两个版本没有差异",diffHint:"选择另一个版本，按服务、制品、模板、脚本、参数定义列出新增、删除和变化。",importTitle:"引入产品版本",importSource:"来源",importFromStore:"对象存储路径",importUpload:"上传文件",importUploadUnavailable:"平台暂不支持直接上传版本包，请先把版本包放到交付存储，再按路径引入。",manifestPath:"清单路径",manifestPathHelp:"相对交付存储根目录，例如 1.0.0/sample-erp/manifest-v2.json",manifestRequired:"请输入清单路径",publicKey:"签名公钥",publicKeyHelp:"Ed25519 公钥的 Base64；填写后校验版本签名",requireSignature:"必须带有效签名",startImport:"开始引入",imported:e=>`版本 ${e} 已引入`,immutable:"版本引入后不可变，没有编辑。",disabledTag:"已停用",disabledNotice:e=>`这个版本${e?`已由 ${e} `:"已"}停用，新建交付工程时不能再选它，已有工程不受影响。`,disable:"停用",enable:"恢复使用",disableConfirm:"停用后，新建交付工程时不能再选这个版本，已有工程照常执行。",disabledDone:"版本已停用",enabledDone:"版本已恢复使用",noPermission:"引入版本需要平台管理员"},params:{tabs:{plan:"部署规划",environment:"环境参数",service:"服务参数",spec:"规格参数",certs:"证书",history:"参数历史"},version:"产品版本",noVersionTitle:"这个环境还没有可用的产品版本",noVersionDesc:"部署规划、环境参数和服务参数都按产品版本的服务清单展开。先在“产品版本”里引入一个版本，这里就会列出它的服务。",goVersions:"去引入版本",tierUnplanned:e=>`未规划 ${e}`,planCols:{service:"服务",tier:"层级",mode:"部署形态",hosts:"目标主机",replicas:"实例数",port:"端口",workPath:"工作目录"},editBinding:"编辑规划",bindingTitle:e=>`部署规划 · ${e}`,target:"目标环境",hosts:"目标主机",group:"动态分组",replicas:"实例数",port:"端口",workPath:"工作目录",spec:"规格",saved:"已保存",validation:"下列问题需要先处理",paramCols:{key:"参数",service:"服务",value:"值",source:"来源",updatedAt:"更新时间",actions:"操作"},generated:"来自部署规划",suggested:"预填，未保存",twoStoresNote:"上面是这个产品版本的参数，交付工程用；下面是本环境自定义参数，部署模板和堆栈用。版本参数没填时，会用下面同名参数的值预填，保存后才生效。",sensitive:"已设置",notSet:"未设置",edit:"修改",editTitle:e=>`修改参数 ${e}`,value:"值",sensitiveHelp:"加密参数只写不读：留空表示不修改",search:"搜索参数",services:"服务",specCols:{service:"服务",key:"规格项",planned:"本次规格",running:"运行中"},specDiff:"与运行中不同",specCpuApply:"CPU 申请",specCpuLimit:"CPU 限制",specMemApply:"内存申请",specMemLimit:"内存限制",editSpec:"编辑规格",noRunningSpec:"现网无运行记录",unitCore:"核",unitMilli:"毫核 (m)",certCols:{name:"证书名称",service:"服务",subject:"主题",expiresAt:"有效期至",days:"剩余天数",status:"状态",updatedAt:"更新时间"},certStatus:{ok:"有效",expiring_soon:"即将到期",expired:"已过期"},addCert:"登记证书",certName:"证书名称",certSubject:"主题",certExpires:"有效期至",certService:"服务",certSaved:"证书已登记",certExpiresPick:"选择有效期",empty:"这个版本没有定义参数",addParam:"新增参数",addGlobalTitle:"新增环境参数",addServiceTitle:"新增服务参数",editGlobalTitle:e=>`编辑环境参数 ${e}`,editServiceTitle:e=>`编辑服务参数 ${e}`,paramKey:"参数名",paramScopeApp:"适用范围",scopeCurrentEnv:"本环境",scopeAllEnvs:"全部环境",paramMapping:"所属服务或资源栈",paramDesc:"说明",paramSensitive:"加密保存",reveal:"查看明文",revealTitle:e=>`参数明文 · ${e}`,deleteParamTitle:e=>`删除参数“${e}”？`,deleteParamBody:"删除后后续部署将不再注入该参数，操作会写入参数历史。",deleted:"已删除",customSection:"本环境自定义参数",historyCols:{at:"变更时间",category:"类别",scope:"服务 / 范围",key:"参数名",action:"动作",oldValue:"变更前",newValue:"变更后",actor:"操作人"},historyCategory:{global:"环境参数",service:"服务参数",spec:"规格参数",site_plan:"现场规划"},historyAction:{create:"新增",update:"修改",delete:"删除",import:"导入"},historyEmpty:"还没有参数变更记录",historyEmptyDesc:"新增、修改或删除部署规划、环境、服务和规格参数后，变更记录会按时间顺序保存在这里。"},rules:{search:"搜索规则组",setsLabel:"制品规则组",noSet:"还没有规则组",noSetMatch:"没有匹配的规则组",ruleSearch:"搜索规则名称或路径",noRuleMatch:"没有匹配的规则",newSet:"新建规则组",editSet:"编辑规则组",selectSet:"选择左侧规则组查看规则",setCols:{name:"规则组",description:"说明",rules:"规则数",updatedAt:"更新时间",actions:"操作"},ruleCols:{name:"规则名称",storePath:"对象存储路径规则",registryPath:"镜像仓库路径规则",replace:"参数替换",actions:"操作"},newRule:"新建规则",editRule:"编辑规则",name:"名称",nameEn:"规则编码",nameCn:"规则名称",builtinNames:{"Container Image":"镜像","Base Image":"基础镜像","Kitting Model":"交付清单","Deploy Template":"部署模板","Deploy Package":"部署包","Env Params":"环境参数","K8S ARM Image":"容器镜像（ARM）"},vars:"替换变量",varsHelp:"按变量项填写占位变量名、映射字段和可选取值规则；不需要替换变量时保持空列表即可。",varEmpty:"暂未配置替换变量，可直接保存，或按需添加。",varGroupTitle:(e,t)=>t?`变量 ${e} · ${t}`:`变量 ${e}`,varAdd:"添加变量",varRemove:(e,t)=>t?`删除变量 ${e} · ${t}`:`删除变量 ${e}`,varName:"变量名",varNamePlaceholder:"例如 deploy_version",varMapField:"映射字段",varMapFieldPlaceholder:"例如 version",varSplitRule:"取值规则",varSplitRulePlaceholder:"可选，例如 /,0 或 :,1",varScope:"来源范围",varScopePlaceholder:"可选",varScopes:{version:"产品版本",project:"交付项目",package:"制品包",entity:"制品实体",pack:"构建包",result:"解析结果",customize:"内置映射"},varLabels:{deploy_version:"部署版本",orga:"镜像组织",repo:"镜像仓库",image_name:"镜像名称",image_version:"镜像版本",service_name:"服务名称",service:"服务名称",architecture:"系统架构",directory:"目录路径",dir1:"一级目录",dir2:"二级目录",dir3:"三级目录",dir4:"四级目录",schema:"模式名称"},varCustom:"自定义变量",varCustomCount:e=>`另 ${e} 项自定义`,varCustomOnlyCount:e=>`自定义变量（${e} 项）`,description:"说明",storePath:"对象存储路径规则",registryPath:"镜像仓库路径规则",replace:"参数替换",unresolved:"有未配置的变量",unresolvedTitle:e=>`有未配置的变量：${e.join("、")}`,deleteSetTitle:e=>`删除规则组“${e}”？`,deleteRuleTitle:e=>`删除规则“${e}”？`,deleteBody:"删除后不能恢复。",saved:"已保存",deleted:"已删除",empty:"还没有制品规则",emptyDesc:"制品规则把齐套清单里的制品对应到对象存储和镜像仓库里的路径。",rulesEmpty:"这个规则组还没有规则"},catalog:{search:"搜索服务名称",listLabel:"服务清单",version:"产品版本",noVersionShort:"还没有产品版本",goVersions:"去导入产品版本",noMatch:"没有匹配的服务",emptyDesc:"服务清单来自产品版本里的交付模型。",cols:{name:"服务名称",tier:"服务层级",depends:"层内依赖",app:"应用标识",mode:"部署形态",live:"现网版本",checks:"检查项",instances:"现网实例"},tabs:{basic:"基本",deps:"层级与依赖",mode:"部署形态",checks:"检查项",instances:"现网实例"},noVersion:"先选择产品版本：服务目录的缺省值来自产品版本。",empty:"这个版本没有服务",checkCols:{name:"名称",kind:"类型",execution:"执行位置",target:"目标",expect:"期望",retries:"次数",interval:"间隔",timeout:"超时"},checkKind:{http:"HTTP",tcp:"TCP",process:"进程",script:"登记脚本",workload:"工作负载"},execution:{platform:"平台侧",node:"节点侧"},checksEmpty:"这个服务还没有检查项",instanceCols:{target:"主机或工作负载",kind:"形态",version:"版本",previousVersion:"上一版本",template:"模板版本",artifact:"制品摘要",params:"参数快照",lastExecution:"最近执行",lastCheck:"最近检查",lastCheckAt:"检查时间",source:"来源",actions:"操作"},viewExecution:"执行记录",source:{verified:"已核实",inferred:"推断",reconciled:"已核对"},externalChangesBadge:"台账外有操作",externalSource:{release:"软件发布",deploy_stack:"部署堆栈",ops_job:"运维作业",stack_ops:"堆栈命令",k8s_drift:"容器集群漂移"},externalEventLine:(e,t,n)=>`${e} · ${t} · ${n}`,acknowledgeExternal:"已核对",acknowledgedExternal:"已标记为已核对",acknowledgeExternalTitle:e=>`确认已核对主机 ${e} 的台账外操作？`,confirm:"确认",confirmed:"已确认",confirmTitle:(e,t)=>`确认 ${e}（${t}）的现网记录？`,bootstrap:"从历史记录推断",bootstrapped:(e,t)=>t?`已推断 ${e} 条现网记录，${t} 个服务的历史记录里没有主机，未写入`:`已推断 ${e} 条现网记录`,driftCheck:"漂移检查",driftResult:(e,t)=>`检查 ${e} 个实例，${t} 个有漂移`,k8sDriftCheck:"容器漂移检查",k8sDriftResult:(e,t)=>`已比对 ${e} 个集群对象，发现 ${t} 处漂移`,instancesEmpty:"现网台账里还没有这个服务的实例",live:{action:"读集群规格",title:e=>`集群里的运行规格 · ${e}`,intro:"直接向本环境登记的容器集群读取这个工作负载，和现网台账记录的副本数、规格对照。只读，不改集群也不改台账。",name:"工作负载名称",nameRequired:"请填写工作负载名称",kind:"类型",namespace:"命名空间",namespaceHint:"留空用集群的默认命名空间",read:"读取",workload:"工作负载",replicas:"副本",replicasValue:(e,t)=>`就绪 ${e} / 期望 ${t}`,images:"镜像",cpu:"CPU 请求 / 上限",memory:"内存请求 / 上限",pair:(e,t)=>`${e} / ${t}`,ledger:e=>`台账：${e}`,differs:"与台账不同",same:"与台账一致"},kind:{host:"主机",container:"容器",k8s:"容器",database:"数据库",external:"外部"},timing:"启动时控",timingValue:(e,t,n)=>`延迟 ${e} 秒、间隔 ${t} 秒、超时 ${n} 秒`,facts:{name:"服务",app:"应用标识",tier:"层级",mode:"部署形态",template:"模板",replicas:"默认实例数",timeout:"部署超时",failure:"失败策略"},seconds:e=>`${e} 秒`}},g={status:{queued:"排队中",running:"执行中",succeeded:"成功",failed:"失败",cancelled:"已终止",cancelling:"终止中",pending:"等待中",waiting:"等待放行",skipped:"已跳过"},changeState:{submitted:"待审批",approved:"已批准",running:"执行中",paused:"等待下一批",review:"待验收",accepted:"已验收",rejected:"已驳回",cancelled:"已取消",failed:"失败"},scheduleState:{active:"启用中",paused:"已暂停",completed:"已完成"},occState:{started:"已启动",skipped:"已跳过",blocked:"已阻断"},eventKinds:{deploy:"发布",rollback:"回滚",retry:"重试",release:"发布","release.status":"发布状态","release.cancel_requested":"取消发布","release.targets_skipped":"跳过节点",task:"节点任务","task.claimed":"节点领取","task.queued":"任务排队","task.running":"节点执行","task.succeeded":"节点完成","task.failed":"节点失败","task.cancelled":"任务取消"},releases:{search:"搜索发布名称、应用或制品",create:"新建发布",createTitle:"发起应用发布",cols:{name:"发布名称",app:"应用",targetEnv:"部署目标",artifact:"制品与版本",op:"类型",nodes:"节点数",status:"状态",createdAt:"发起时间",actions:"操作"},op:{deploy:"部署",retry:"重试",rollback:"回滚"},name:"发布名称",app:"应用标识",appHelp:"字母或数字开头，仅含字母、数字、下划线和连字符",targetEnv:"目标部署标识",artifact:"软件包制品",config:"配置文件",configVersion:"配置版本",nameHint:"留空时按“应用标识 制品版本”自动生成",pickNodes:"对哪些节点执行",pickNodesAll:(e,t)=>`全选（${e} / ${t}）`,pickNodesRequired:"请至少选择一个节点",retryPickTitle:e=>`重试发布“${e}”？`,retryPickBody:"只会重新下发到下面勾选的失败或已取消节点。",configHint:"留空时沿用这个应用在该部署目标上次成功发布的配置；首次发布需要选择",nodes:"目标执行节点",maxDownloads:"最大并发下载节点数",maxInstalls:"最大并发安装节点数",submit:"发起发布",created:"发布任务已创建",cancel:"终止",retry:"重试",rollback:"回滚",cancelTitle:e=>`终止发布“${e}”？`,cancelBody:"终止后尚未执行的节点将取消，已执行完成的节点不会自动回滚。",rollbackTitle:e=>`回滚发布“${e}”？`,rollbackBody:"将基于此次发布创建一条回滚发布任务，把目标节点恢复到上一版本。",prodConfirmTitle:e=>`在生产环境发起发布“${e}”？`,prodConfirmBody:"该发布将向生产环境目标节点下发软件包并生效。",prodRetryTitle:e=>`在生产环境重试发布“${e}”？`,prodRetryBody:"将基于此次发布创建重试任务，向生产环境节点重新下发软件包。",prodRollbackTitle:e=>`在生产环境回滚发布“${e}”？`,prodRollbackBody:"将基于此次发布创建回滚任务，把生产环境节点恢复到上一版本。",cancelled:"已发送终止指令",retried:"已创建重试发布",rolledBack:"已创建回滚发布",empty:"还没有发布记录",emptyDesc:"选择软件包、配置版本与目标执行节点即可发起一次受控发布。",noMatch:"未找到匹配的发布记录",invalidSlug:"标识需以字母或数字开头，仅含字母、数字、下划线和连字符",needNodes:"请至少选择一个目标执行节点",detailPage:{nodesTitle:"节点执行明细",progressTitle:"发布进度",logsTitle:"发布事件日志",facts:{app:"应用",targetEnv:"部署目标",artifact:"制品",op:"类型",createdAt:"发起时间"},nodeCols:{node:"节点",status:"状态",progress:"进度",attempt:"尝试次数",message:"说明",updatedAt:"更新时间"},uncertain:"结果待核对",noEvents:"暂无发布事件输出"}},changes:{search:"搜索变更名称或应用",cols:{name:"变更名称",app:"应用",targetEnv:"部署目标",batches:"批次进度",state:"状态",requester:"发起人",createdAt:"创建时间",actions:"操作"},batchLabel:e=>`第 ${e+1} 批节点`,detail:"查看",empty:"还没有历史变更记录",emptyDesc:"这里只读展示历史分批变更；新的发布请到“发布记录”或“交付工程”。",noMatch:"未找到匹配的变更记录",detailPage:{batchesTitle:"发布批次",historyTitle:"操作记录",facts:{app:"应用",targetEnv:"部署目标",requester:"发起人",revision:"修订",createdAt:"创建时间"},batchCols:{index:"批次",release:"关联发布",state:"状态",actions:"操作"},openRelease:"查看发布",gone:"变更记录",backList:"变更管理",noBatches:"暂无关联发布批次",noHistory:"暂无操作记录"}},workflows:{search:"搜索编排名称",noMatch:"未找到匹配的编排模板",runs:"运行记录",runsTitle:e=>`运行记录 · ${e}`,neverRun:"未运行",createTemplate:"新建编排模板",editTemplate:"新建修订",startRun:"启动运行",tplCols:{name:"模板名称",revision:"最新修订",steps:"步骤数",lastRun:"最近运行",createdAt:"修订时间",actions:"操作"},runCols:{id:"运行编号",revision:"修订",state:"状态",owner:"发起人",createdAt:"开始时间",duration:"耗时"},name:"模板名称",stepTitle:(e,t)=>t?`步骤 ${e} · ${t}`:`步骤 ${e}`,removeStep:(e,t)=>t?`删除步骤 ${e} · ${t}`:`删除步骤 ${e}`,addStep:"添加步骤",stepKey:"步骤标识",stepKind:"步骤类型",stepAfter:"前置步骤",stepKinds:{deploy:"应用发布",delivery_plan:"交付工程计划",checkpoint:"人工确认点",change:"分批变更"},eventActions:{submit:"提交运行",start:"启动运行",trigger:"手动触发",approve:"通过检查点",reject:"拒绝检查点",retry:"重试失败步骤",resume:"从失败处续跑",cancel:"终止运行",pending:"等待中",waiting:"等待确认",running:"执行中",succeeded:"成功",failed:"失败",skipped:"已跳过",cancelled:"已终止"},deliveryProject:"交付工程",cycleError:"步骤依赖存在循环，请修正后再保存",needStep:"编排模板至少需要一个步骤",needDeliveryProject:"“交付工程计划”步骤要选择交付工程",saved:"编排模板已保存",started:"编排运行已启动",selectRevision:"模板修订",revisionOption:(e,t,n)=>n?`v${e}（最新）· ${t} 步`:`v${e} · ${t} 步`,startChooseTitle:e=>`启动编排“${e}”`,startTitle:(e,t)=>`启动编排“${e}” (v${t})`,prodStartBody:"该编排将在生产环境按步骤自动推进执行，请核对目标后再确认。",startConfirm:"启动运行",startBound:"带参数启动",startBoundTitle:(e,t)=>`带参数启动编排“${e}” (v${t})`,startBoundHint:"勾选要覆盖的项，只对这一次运行生效，模板本身不变。",emptyTemplates:"还没有编排模板",emptyTemplatesDesc:"编排模板把发布、交付计划与人工确认点连成有向无环图，按依赖自动推进。",emptyRuns:"这个模板还没有运行过",emptyRunsDesc:"启动一次运行后，这里列出每次运行；点开始时间看每一步的进度与事件日志。",detailPage:{stepsTitle:"步骤状态",eventsTitle:"运行事件日志",workflowScope:"编排",systemActor:"系统调度",facts:{state:"状态",revision:"模板修订",owner:"发起人",createdAt:"开始时间"},stepCols:{key:"步骤标识",kind:"类型",state:"状态",ref:"关联任务",reason:"说明"},retry:"重试失败步骤",resume:"从失败处续跑",cancel:"终止运行",prodActionTitle:(e,t)=>`在生产环境执行“${e}”：${t}？`,prodActionBody:"该操作将在生产环境继续推进编排步骤执行。",reasonLabel:"操作依据",actionDone:"编排操作已提交",noEvents:"暂无运行事件"}},schedules:{search:"搜索定时任务名称或模板",create:"新建定时任务",createTitle:"新建定时任务",editTitle:e=>`修改定时任务“${e}”`,edit:"修改",edited:"定时任务已修改",editHint:"保存后会按新设置建立同名计划，原计划的触发记录仍可在历史里查看。",editPausedHint:"这个定时任务正在暂停，保存后仍保持暂停，需要时在列表里恢复。",cols:{name:"任务名称",template:"编排模板",rule:"执行规则",timezone:"计划时区",nextRun:"下次执行（现场时间）",state:"状态",actions:"操作"},kind:{once:"执行一次",daily:"每日执行",weekly:"每周执行"},missed:{skip:"跳过错过窗口",latest:"补跑最近一次"},name:"任务名称",template:"编排模板",ruleKind:"调度频次",timezone:"时区",localStart:"首次执行当地时间",localStartHelp:"按所选时区填写，首次执行时间须晚于当前时间。",weekdays:["周日","周一","周二","周三","周四","周五","周六"],weekday:"执行日",weeklyRule:(e,t)=>`每${e} ${t}`,dailyRule:e=>`每日 ${e}`,onceRule:e=>`一次 ${e}`,weeklyHelp:(e,t)=>`按${t}，从首次执行日起，${e} 执行。`,firstAt:(e,t)=>`首次执行 ${e}（${t}）`,siteAt:e=>`现场时区 · ${e}`,planAt:e=>`计划时区 · ${e}`,plannedTime:e=>`当地时间 ${e}`,zoneOption:(e,t)=>e===t?t:`${e}（${t}）`,zoneNames:{"Asia/Shanghai":"北京时间","Asia/Hong_Kong":"香港时间","Asia/Singapore":"新加坡时间","Asia/Tokyo":"东京时间","Europe/London":"伦敦时间","Europe/Berlin":"柏林时间","America/New_York":"纽约时间","America/Los_Angeles":"美国太平洋时间",UTC:"协调世界时"},utcScheduledAt:"计划时间（UTC）",utcNextRun:"下次执行（UTC）",timezonePending:"正在读取现场时区，也可以直接选择时区。",timezoneError:"未能读取现场时区，请手动选择时区。",timezoneInvalid:"无法识别这个时区，请重新选择。",futureStart:"首次执行时间须晚于所选时区的当前时间。",nameRequired:"请输入任务名称",templateRequired:"请选择编排模板",templateMissing:"需要先创建编排模板。",goTemplates:"前往编排流程",missingReceipt:"未收到有效的创建回执，请刷新列表核对任务。",zonePlaceholder:"选择时区",triggerUnconfirmed:"本次执行未获受理，请查看触发记录。",replayedWithBlocked:(e,t)=>`${e}（原受阻原因：${t}）`,priorBlocked:e=>`原受阻原因：${e}`,skipped:"已跳过的时段可另行手动执行一次。",fixedRevision:(e,t)=>`${e} · 修订 ${t}`,localStartPlaceholder:"选择日期和时间",timezones:{"Asia/Shanghai":"北京时间（UTC+8）","Asia/Hong_Kong":"香港时间（UTC+8）","Asia/Singapore":"新加坡时间（UTC+8）","Asia/Tokyo":"东京时间（UTC+9）",UTC:"协调世界时（UTC+0）","Europe/London":"伦敦时间（UTC+0）","America/New_York":"纽约时间（UTC-5）"},missedPolicy:"错过窗口策略",created:"定时任务已创建",pause:"暂停",resume:"恢复",runNow:"立即执行",history:"触发记录",replay:"重放",paused:"定时任务已暂停",resumed:"定时任务已恢复",cancel:"取消任务",cancelTitle:e=>`取消定时任务“${e}”？`,cancelContent:"取消后不再触发，任务从列表中移除。已触发的运行、触发记录和通知设置都保留，任务名称可以再用。取消后不能恢复。",cancelKeep:"保留任务",cancelled:"定时任务已取消",cancelUnconfirmed:"没有收到取消回执，请刷新后确认任务状态",triggered:"已手动触发一次运行",replayed:"已重放此次触发",triggerReason:"触发说明",historyTitle:e=>`触发记录 · ${e}`,occCols:{trigger:"触发方式",scheduledAt:"计划时间（现场时间）",state:"状态",run:"编排运行",reason:"说明",createdAt:"创建时间",actions:"操作"},triggerKind:{scheduled:"定时触发",manual:"手动触发"},empty:"还没有定时任务",emptyDesc:"定时任务按指定时区和频次自动触发编排模板运行，支持暂停、恢复、取消与手动重放。",noMatch:"未找到匹配的定时任务",noOccs:"还没有触发记录"}},v={status:{pending:"等待中",running:"执行中",succeeded:"成功",succeeded_with_warnings:"成功（有警告）",failed:"失败",unconfirmed:"待核对",manual_intervention:"待人工处理",skipped:"已跳过",cancelled:"已终止"},templates:{search:"搜索模板名称或版本",searchGroup:"搜索运行组名称",add:"新建模板",addGroup:"新建运行组",import:"导入模板",cols:{name:"模板名称",version:"版本",source:"来源",steps:"步骤数",params:"参数数",updatedAt:"更新时间",actions:"操作"},groupCols:{name:"运行组名称",version:"当前版本",members:"成员数",description:"说明",updatedAt:"更新时间",actions:"操作"},sourceVersion:"产品版本只读",sourceLocal:"环境本地",deploy:"部署",edit:"编辑",view:"查看",saveAs:"另存为",export:"导出",execute:"启动执行",saveAsTitle:e=>`将模板“${e}”另存为本地副本`,saveAsName:"新模板名称",saveAsVersion:"版本号",saveAsDesc:"说明",savedAs:"已另存为环境本地模板",imported:"模板已导入",importTitle:"导入部署模板",importHint:"请选择从本平台导出的模板文件（.json）。",importPick:"选择模板文件",importInvalid:"所选文件不是有效的部署模板文件",empty:"还没有部署模板",emptyDesc:"部署模板编排一组可重复执行的部署步骤，创建堆栈时直接选用。",groupEmpty:"还没有运行组",groupEmptyDesc:"运行组把多个部署模板按依赖编排在一起，作为一次组合执行启动。",noMatch:"未找到匹配的模板",groupTitle:"新建运行组",groupName:"运行组名称",groupDesc:"说明",groupMembers:"模板成员",groupAddMember:"添加成员",groupMemberKey:"成员标识",groupMemberTemplate:"部署模板",groupMemberVersion:"模板版本",groupMemberDepends:"前置成员",memberTitle:(e,t)=>t?`成员 ${e} · ${t}`:`成员 ${e}`,removeMember:(e,t)=>t?`删除成员 ${e} · ${t}`:`删除成员 ${e}`,groupNeedMember:"至少添加一个模板成员",groupCycleError:"运行组成员依赖存在循环，请调整后再保存",groupCreated:"运行组已创建",groupExecuted:"运行组已启动执行",execGroupTitle:e=>`启动运行组“${e}”`,execStackName:"堆栈名称",execServiceName:"服务名称",execParams:"运行参数",execParamsHint:"合并各成员模板版本声明的参数，同名参数只填一次；不填的用模板默认值。",execParamsEmpty:"成员模板没有声明参数，可直接启动。",execParamFrom:e=>`来自 ${e.join("、")}`,execParamConflict:e=>`成员模板对这个参数声明了不同的类型（${e.join("与")}），请先统一模板后再启动`,execConflicts:"有参数在成员模板里类型不一致，不能启动",execVersion:"运行组版本",execVersionHint:"默认当前版本。选历史版本时，编排图和运行参数按那个版本的成员显示。",editGroupTitle:(e,t)=>`编辑运行组 · ${e}${t?" · "+t:""}`,groupSaved:"运行组已保存",groupOverwriteTitle:(e,t)=>`保存运行组“${e}”的 ${t}`,groupOverwrite:"保存会覆盖当前版本的成员和说明，其他版本不变；已创建的堆栈不受影响。要保留原内容，请用“另存为新版本”。",groupBranched:"已另存为新版本，并切换为当前版本",groupBranchInfo:"新版本保存后切为当前版本，原版本保留，启动执行时仍可以选它。",deleteGroup:"删除",deleteGroupTitle:e=>`删除运行组“${e}”`,deleteGroupBody:"删除后，这个运行组和它的所有版本都不能再启动；已创建的堆栈和执行记录不受影响，运行组记录保留。",groupDeleted:"运行组已删除",groupVersions:"版本",groupVersionCols:{version:"版本",description:"说明",members:"成员数",count:"部署次数",by:"更新人 / 更新时间",actions:"操作"},groupVersionsEmpty:"没有版本记录",groupHistory:e=>`正在看历史版本 ${e}，只读；启动执行时可以选它。`,groupVersionsUnavailable:"无法核对运行组的版本记录，请刷新后重试。"},editor:{newTitle:"新建部署模板",editTitle:e=>`编辑模板 · ${e}`,viewTitle:e=>`查看模板 · ${e}`,readonlyNotice:"该模板归属产品版本，只读不可直接修改；点右侧“另存为”可生成可编辑的环境本地副本。",tabs:{basic:"基础信息",steps:"部署步骤",params:"模板参数",ops:"堆栈运维"},name:"模板名称",version:"版本号",description:"说明",required:e=>`请填写${e}`,save:"保存模板",saved:"模板已保存",back:"返回列表",cycleError:"步骤依赖存在循环，请修正后再保存",overview:{title:"模板概况",steps:"部署步骤",params:"模板参数",ops:"堆栈运维",source:"来源",sourceVersion:"产品版本引入（只读）",sourceLocal:"本环境创建",updatedAt:"更新时间",count:e=>`${e} 个`,unmet:e=>`${e} 个步骤缺执行条件：可以先保存模板，部署前要补齐，否则部署会在这些步骤失败。`,goSteps:"去看步骤",next:"接下来",nextSteps:"从步骤库添加步骤，或从组件模板插入一组常用步骤。",nextParams:"步骤里用到的变量在这里声明，部署时按类型生成输入框（主机、开关、密码）。",nextOps:"日常运维命令和服务状态检查，可选。"},steps:{library:"添加步骤",libraryEmpty:"当前环境暂无可用步骤类型",libraryError:"步骤类型读取失败，点此重试",unmetDefault:"本环境暂不满足这个步骤的执行条件",unmetHint:e=>`${e}，可以先编排`,unmetShort:"待配置",unmetBody:"可以先编排、保存模板；部署前要补齐，否则部署预检和执行会在这一步拦下。",goConfig:"去配置",fromComponent:"从组件插入",componentTitle:"选择要插入的组件",componentEmpty:"还没有可插入的组件模板",componentInserted:(e,t)=>`已从组件“${e}”插入 ${t} 个步骤`,empty:"还没有部署步骤",emptyDesc:"从上方步骤库添加步骤，或从组件模板插入一组常用步骤。",selectTip:"选择左侧步骤以编辑属性与执行策略",moveUp:"上移",moveDown:"下移",remove:"移除",key:"步骤标识",name:"步骤名称",type:"步骤类型",dependsOn:"前置步骤",configSection:"步骤配置",policySection:"失败与重试策略",retryCount:"失败重试次数",retryInterval:"重试间隔（秒）",timeout:"单步超时（秒）",maxConcurrency:"最大并发主机数",batchSize:"每批主机数",batchSizeHint:"填 0 表示不分批",maxConcurrencyHint:"填 0 表示不限",failureTolerance:"失败容忍比例（%）",failureToleranceHint:"失败主机占比不超过这个值时继续，默认 0",toleranceExceeded:"超过容忍比例后",cancelOthers:"取消其余主机",onFailure:"失败后行为",onFailureFail:"立即停止（默认）",onFailureContinue:"记录警告并继续",fields:{scriptId:"登记脚本标识",command:"执行命令或动作",execUser:"执行账号",sourcePath:"源路径或制品路径",targetPath:"目标路径",hosts:"目标主机",url:"请求地址",method:"请求方法",sqlFile:"脚本文件路径",sqlVersion:"脚本版本号",target:"检查目标",port:"检查端口",skipParam:"跳过条件参数名",note:"备注"},categories:{control:"流程控制",host:"主机操作",config:"配置变更",database:"数据库",container:"容器服务",external:"外部接口",deploy:"部署与发布",file:"文件与制品",script:"脚本与命令",check:"检查与等待",api:"接口与协同",other:"其他步骤"}},params:{add:"新增参数",bulkPaste:"批量粘贴",bulkTitle:"批量粘贴模板参数",bulkHint:"每行一条，格式为 键=默认值（以 # 开头的行自动忽略）。",bulkApply:"解析并加入",bulkAdded:e=>`已解析并加入 ${e} 个参数`,cols:{key:"参数名",label:"显示名称",type:"类型",defaultValue:"默认值",required:"必填",sensitive:"敏感",actions:"操作"},types:{string:"文本",host:"主机",bool:"开关",number:"数字",secret:"密文"},empty:"还没有声明模板参数",emptyDesc:"声明模板参数后，创建堆栈时会自动生成对应输入行。"},ops:{needSaveFirst:"请先保存模板，再配置堆栈运维命令与状态检查项。",saveOps:"保存运维配置",savedOps:"堆栈运维配置已保存",commandsTitle:"运维命令",addCommand:"添加命令",commandTitle:(e,t)=>t?`命令 ${e} · ${t}`:`命令 ${e}`,commandName:"命令名称",script:"绑定已登记脚本",execUser:"执行账号",timeout:"超时（秒）",checksTitle:"状态检查项",addCheck:"添加检查项",checkTitle:(e,t)=>t?`检查项 ${e} · ${t}`:`检查项 ${e}`,checkName:"检查名称",checkType:"检查类型",checkTarget:"检查目标（地址 / 端口 / 进程名）",checkTypes:{http:"HTTP",tcp:"TCP",process:"进程",script:"脚本"},emptyCommands:"还没有配置堆栈运维命令",emptyChecks:"还没有配置状态检查项"}},components:{search:"搜索组件名称或编码",code:"组件编码",revision:e=>`第 ${e} 版`,updatedBy:"更新人",state:"状态",stateHint:"停用后不能再插入，已有模板不受影响。",copyTitle:"复制组件",editTitle:"编辑组件",save:"保存组件",saved:"组件已保存",copyHint:"请填写新名称和新编码。保存后生成独立组件。",legacyHint:"此组件由旧内容转换。请核对步骤并补齐编码，保存后按步骤组维护。",readOnly:"仅可查看和导出",oldContent:"原始内容",hidden:"原始内容含敏感信息，已隐藏。",latest:"查看最新版本",conflict:"组件已变更，当前草稿已保留。请核对最新版本后重新编辑。",changed:"组件已变更或停用。当前步骤未改变，请刷新候选后重新选择。",invalid:"展开结果的来源、步骤标识或依赖不一致，未插入任何步骤。",count:e=>`${e} 步`,addSteps:"请从步骤库添加步骤，组件内不能再插入组件。",importTitle:"导入组件",importHint:"请选择平台导出的单个组件文件。导入会新建组件，同名或同编码时保留原组件。",invalidFile:"请选择有效的第 1 版组件导出文件。",imported:"组件已导入",exportTitle:"选择要导出的组件",insert:"插入",append:"追加到末尾",after:e=>`插入到第 ${e} 步之后`,independent:"保留组内依赖，不改动现有步骤的依赖。插入后可独立编辑。",origin:(e,t)=>`来自组件 ${e} 第 ${t} 版`,stepError:(e,t)=>`第 ${e} 步 · ${t}`,scriptChanged:"切换登记脚本会替换原脚本来源与固定摘要，请核对参数和账号。",sourceChanged:"更改文件来源会替换原附件、齐套来源或内联内容。",replace:"确认更换",replaceFile:"更换来源",attachment:"模板附件路径",inline:"已有内联内容",kit:"齐套文件",connection:"数据库连接",sqlText:"SQL 正文",sqlFile:"SQL 文件",sqlHint:"确认更换文件后，请重新填写文件版本并核对强制执行选项。",force:"强制执行",lockedKeys:"请在前置步骤中调整引用后再更改标识。",disabledStep:"禁用此步骤",stepOff:"已禁用",add:"新建组件",addTitle:"新建组件模板",viewTitle:e=>`组件详情 · ${e}`,cols:{name:"组件名称",category:"分组",steps:"步骤数",description:"说明",updatedAt:"更新时间",actions:"操作"},name:"组件名称",category:"分组",description:"说明",steps:"组件步骤",remove:"删除",removeTitle:e=>`删除组件“${e}”？`,removeBody:"已插入模板的步骤与组件脱钩，删除后不影响已有模板。组件记录保留，名称和编码可以再用。",created:"组件已创建",removed:"组件已删除",needStep:"组件至少需要包含一个步骤",empty:"还没有组件模板",emptyDesc:"把常用的几个步骤保存为组件，在部署模板里一键插入复用。",noMatch:"未找到匹配的组件"},stacks:{kind:"类型",memberCount:e=>`${e} 个成员`,kinds:{app:"应用堆栈","run-group":"运行组堆栈"},search:"搜索堆栈名称或服务名",create:"新建堆栈",cols:{name:"堆栈名称",template:"模板 / 运行组",service:"服务",status:"状态",creator:"创建人",createdAt:"创建时间",actions:"操作"},deployAgain:"再次部署",cancel:"终止",retry:"重试失败步骤",retryWarned:"重新执行带警告的步骤",resume:"继续执行",reconcile:"核对结果",confirmSucceeded:"确认成功",confirmFailed:"确认失败",confirmSucceededTitle:e=>`确认堆栈“${e}”待核对的目标已成功？`,confirmSucceededBody:"适用于已在主机上核实结果的情况。确认后后续步骤会继续执行。",confirmFailedTitle:e=>`确认堆栈“${e}”待核对的目标已失败？`,confirmFailedBody:"确认失败后会释放目标锁，可以再重试这些步骤。",cancelTitle:e=>`终止堆栈“${e}”？`,cancelBody:"终止后会停止尚未完成的步骤，已执行结果不会自动回滚。",prodRetryTitle:e=>`在生产环境重试堆栈“${e}”？`,prodRetryBody:"该操作将在生产环境重新执行失败的部署步骤。",prodResumeTitle:e=>`在生产环境继续执行堆栈“${e}”？`,prodResumeBody:"该操作将在生产环境继续推进当前堆栈的部署步骤。",cancelled:"已发送终止指令",retried:"已重新发起失败步骤",empty:"还没有部署堆栈",emptyDesc:"选用部署模板并填写参数即可发起一次新的堆栈部署。",noMatch:"未找到匹配的堆栈",createPage:{title:"新建部署堆栈",name:"堆栈名称",regenerate:"重新生成",template:"部署模板",templatePlaceholder:"选择要部署的模板",serviceName:"关联服务名称",paramsTitle:"模板参数",paramsEmpty:"所选模板没有声明必填参数，可直接启动部署。",missingParams:e=>`${e} 个必填参数尚未填写`,submit:"开始部署",submitted:"堆栈部署已启动",prodConfirmTitle:e=>`在生产环境启动堆栈“${e}”？`,prodConfirmBody:"该操作将在生产环境目标主机上执行部署模板步骤。",selectTemplateFirst:"请先选择一个部署模板",asideSteps:"模板会执行这些步骤",asideNoTemplate:"选择部署模板后，这里显示它会执行的步骤和目标主机。",asideNoSteps:"这个模板还没有步骤，先去模板里添加步骤。",asideHosts:"目标主机",asideTemplate:"模板",editTemplate:"编辑模板",goConfig:"去配置",unmetWarn:e=>`${e} 个步骤缺执行条件，部署会在这些步骤失败。先按提示配置好，再启动部署。`,unmetBlocked:"有步骤缺执行条件，先按右侧提示配置好",facts:{version:"版本",source:"来源",sourceVersion:"产品版本引入",sourceLocal:"本环境创建",params:"参数",updatedAt:"更新时间"},countOf:e=>`${e} 个`},detailPage:{tabs:{execution:"执行与日志",ops:"堆栈运维",params:"执行参数"},stepsTitle:"步骤列表",targetsTitle:"执行目标",logsTitle:"执行事件与日志",facts:{status:"状态",service:"关联服务",creator:"创建人",createdAt:"开始时间",runId:"执行编号"},targetCols:{target:"目标",kind:"类型",status:"状态",attempts:"尝试",message:"说明"},targetKinds:{host:"主机",container:"容器",external:"外部"},targetReadback:{showDetail:"展开目标回读",hideDetail:"收起目标回读",detailTitle:"目标回读详情",filePathLabel:"目标路径",digestLabel:"校验摘要",httpStatusLabel:"HTTP 状态码",exitCodeLabel:"退出码",digestShort:e=>`摘要 ${e}`,httpStatus:e=>`HTTP ${e}`,exitCode:e=>`退出码 ${e}`},opsStatusTitle:"服务状态检查",opsCheckNow:"立即检查",opsChecked:"状态检查已触发",opsCommandsTitle:"运维命令",opsRunCmd:e=>`执行“${e}”`,opsCmdSubmitted:e=>`运维命令“${e}”已提交执行`,opsCmdConfirm:e=>`在堆栈上执行运维命令“${e}”？`,opsNoConfig:"关联模板未配置堆栈运维命令或状态检查项",opsNewerHint:"关联模板已有更新版本的堆栈运维配置。",opsGoTemplate:"前往模板配置",opsNoScriptApproved:"绑定脚本未处于已登记状态",noLogs:"暂无执行事件输出",noParams:"此次执行未传入自定义参数",paramCols:{key:"参数名",value:"参数值"}}}},y={hostPicker:{title:"选择主机",choose:"选择主机",change:"更改",clearAll:"全部清除",removeOne:e=>`移除 ${e}`,moreCount:e=>`+${e}`,search:"搜索主机名或 IP，可粘贴多个",channel:"执行通道",agent:"Go Agent",salt:"Salt",channelNone:"未接入",noTarget:"还没有选择目标主机",unknownHost:"主机资产里找不到",targetSummary:(e,t)=>t===e?`共 ${e} 台，Go Agent 都在线`:`共 ${e} 台，${t} 台 Go Agent 在线`,moreHosts:e=>`还有 ${e} 台`,agentOnline:"Go Agent 在线（2 分钟内有心跳）",agentOffline:"Go Agent 离线",saltUnknown:"已登记 Salt Minion；是否应答以巡检结果为准",paste:"粘贴 IP 列表",pastePlaceholder:"每行一个 IP 或主机名，也可以用逗号、空格分隔",pasteApply:"按列表选中",pasteMatched:e=>`选中 ${e} 台`,pasteMissing:(e,t)=>`，${e} 个没有找到或不能选：${t}`,agentOnlyNote:"运维作业经 Go Agent 执行，没有 Go Agent 通道的主机不能选。",cols:{name:"主机名",ip:"IP 地址",node:"业务节点",channel:"执行通道",note:"说明"},group:"动态分组",pickFound:e=>`选中筛出的 ${e} 台`,retired:"已退役",maintenance:"维护中",noAgent:"没有 Go Agent 通道",selectPage:"选择本页全部主机",selectOne:e=>`选择 ${e}`,selectedCount:e=>`已选 ${e} 台`,unit:"台",empty:"本环境还没有主机",emptyDesc:"先在“资产管理 › 主机资产”添加主机。",noMatch:"未找到匹配的主机"},lifecycle:{planned:"规划中",active:"使用中",maintenance:"维护中",retired:"已退役"},channel:{agent:"Go Agent",salt:"Salt",none:"未接入"},fieldSource:{collected:"采集",manual:"手工",rule:"规则"},hosts:{treeLabel:"主机分组",treeBusiness:"业务拓扑",treeResource:"资源分组",treeSearch:"搜索业务、集群或模块",treeSearchResource:"搜索企业、区域或安全域",allHosts:"全部主机",unassigned:"未归入",treeEmpty:"还没有业务拓扑",treeEmptyResource:"还没有基础数据",search:"搜索主机名或 IP，可粘贴多个",channel:"执行通道",lifecycle:"生命周期",region:"区域",zone:"安全域",viewTable:"表格视图",viewHex:"蜂窝视图",view:"视图",more:"更多",enroll:"接入主机",reclassify:"按区域规则重新归类",add:"添加主机",cols:{name:"主机名",ip:"IP 地址",node:"业务节点",region:"区域",zone:"安全域",lifecycle:"生命周期",channel:"执行通道",os:"系统",spec:"配置",user:"使用人",actions:"操作"},spec:(e,t)=>[e?`${e} 核`:"",t].filter(Boolean).join(" · "),looseNode:"业务拓扑里没有这个节点，只记录了名称",edit:"编辑",registerUse:"登记使用",setActive:"设为使用中",setMaintenance:"设为维护中",restore:"恢复使用",retire:"退役",retireBlocked:"有未结束的使用登记，先归还再退役",retiredNote:"已退役的主机不能作为发布、作业、部署的目标；需要时可以恢复使用",emptyTitle:"还没有主机",emptyDesc:"添加主机后，可以接入执行通道、安装软件、登记使用。",noMatch:"未找到匹配的主机",unit:"台",group:"分组",groupBy:{module:"按模块",region:"按区域",zone:"按安全域",channel:"按执行通道"},badFirst:"异常优先",onlyBad:"只看异常",hexLabels:{ok:"正常",warn:"告警",err:"失联",idle:"未接入"},hexBad:"失联",hexWarn:"告警",hexAria:"主机节点状态蜂窝图",whyOnline:"Go Agent 在线，没有未恢复的告警",abnormal:"异常",healthy:"健康状态",whyWarn:e=>`Go Agent 在线，有 ${e} 条未恢复的告警`,whyOffline:"已登记 Go Agent，2 分钟内没有心跳",whySalt:"已登记 Salt Minion，应答情况以巡检结果为准",whyNone:"没有任何执行通道",whyRetired:"已退役",noGroup:"未分组",refreshNote:"每 30 秒刷新",sheet:"主机资产",retireTitle:e=>`退役主机 ${e}？`,retireBody:"退役后不能再作为发布、作业、部署的目标；资产记录保留。",retireOk:"退役",retireBatchTitle:(e,t)=>e===1?`退役主机 ${t}？`:`退役 ${e} 台主机？`,retireBatchBody:"退役后不能再作为发布、作业、部署的目标，关联的 Go Agent 节点一起退役；资产记录保留，之后可以恢复使用。",retiredBatch:e=>`已退役 ${e} 台主机`,batch:{tooMany:e=>`一次最多处理 ${e} 台，请减少勾选`,skipped:e=>`勾选的里面有 ${e} 台不需要改，跳过。`,lifecycleTitle:(e,t,n)=>e===1?`把 ${t} 设为${n}？`:`把 ${e} 台主机设为${n}？`,maintenanceBody:"维护中的主机仍然可以作为发布和作业的目标，页面上会标出来。",activeBody:"已经退役的主机会恢复，有同名或同地址的在用主机时不能恢复。",lifecycleDone:e=>`已更新 ${e} 台主机`},assign:{action:"归类",title:e=>`归类 ${e} 台主机`,intro:(e,t)=>`${e}${t>5?` 等 ${t} 台`:""}。没选的项保持不变。`,node:"业务节点",region:"区域",zone:"安全域",keep:"保持不变",clearNode:"从业务拓扑里移出",auto:"清空，按区域规则自动归类",nothing:"至少选一项要改的",submit:"归类",done:e=>e?`已归类 ${e} 台主机`:"这些主机本来就在这里，没有改动"},deleteTitle:(e,t)=>e===1?`删除主机 ${t}？`:`删除 ${e} 台主机？`,deleteBody:"删除后主机从列表、业务拓扑和执行目标里去掉，关联的 Go Agent 节点标为已退服。界面上不能恢复，记录留在库里，主机名和 IP 可以再登记。",deleteRule:"有未结束的使用登记、在途发布或作业的主机不能删除；有一台不能删时，这一批都不删除。",deleteNames:e=>e.length>10?`${e.slice(0,10).join("、")} 等 ${e.length} 台`:e.join("、"),deleteOk:"删除",deleted:e=>`已删除 ${e} 台主机`,lifecycleTitle:(e,t)=>`把 ${e} 设为${t}？`,lifecycleOk:"确定",reason:"原因",reasonPlaceholder:"写明依据，会记入审计",reasonRequired:"请填写原因",lifecycleDone:"生命周期已更新",addTitle:"添加主机",addDone:e=>`已添加主机 ${e}`,editTitle:e=>`编辑主机 ${e}`,editDone:e=>`已保存 ${e}`,form:{hostName:"主机名",locked:"主机已接入执行通道，名称和 IP 不能改",address:"IP 地址",lifecycle:"生命周期",region:"区域",zone:"安全域",business:"业务节点",belonging:"归属",more:"其他",labels:"标签",labelsHelp:"每行一个，写成“名称=值”。区域规则和动态分组可以按标签匹配。",labelsPlaceholder:"env=prod",labelLine:e=>`“${e}”要写成“名称=值”`,labelTwice:e=>`“${e}”写了两次`,labelMax:e=>`最多 ${e} 个标签`,description:"说明",required:e=>`请填写${e}`,invalidIp:"请输入有效的 IP 地址",none:"不指定",auto:"按区域规则自动归类",regionHelp:"手工选过的区域和安全域，重新归类时不会被规则覆盖",legacyNode:e=>`主机记录的业务节点“${e}”在业务拓扑里找不到，请重新选一个`}},hostDetail:{title:e=>e,tabs:{overview:"概览",services:"软件与服务",processes:"进程",runs:"执行记录",usage:"使用登记",history:"变更历史"},what:"主机",list:"主机列表",overview:{os:"系统",cpu:"CPU",unmeasured:"还没有采集到配置。接入 Go Agent 后，CPU、内存和磁盘会自动报上来。",coreUnit:"核",memory:"内存",disk:"磁盘",diskFree:e=>`还剩 ${e}`,diskUsed:(e,t)=>`已用 ${e}%，还剩 ${t}`,disks:"磁盘用量",interfaces:"网卡",noAddress:"没有地址",node:"业务节点",region:"区域",zone:"安全域",labels:"标签",description:"说明",lifecycle:"生命周期",basic:"归属与系统",channels:"执行通道",sources:{manual:"手工填写",collected:"采集",imported:"导入"}},channels:{agent:"Go Agent",salt:"Salt Minion",cols:{channel:"通道",id:"标识",status:"状态",seen:"最近心跳或应答",actions:"操作"},notEnrolled:"未接入",saltMaster:e=>`主控 ${e}`,saltStatus:"见巡检结果",enroll:"接入",rotate:"轮换凭据",checkSalt:"去巡检"},services:{cols:{app:"应用与版本",target:"部署目标",format:"包格式",last:"最近一次操作",actions:"操作"},empty:"这台主机上还没有平台安装的软件服务",emptyNoAgent:"这台主机没有 Go Agent 通道，平台不能在上面安装和启停服务",status:"查询状态",start:"启动",stop:"停止",restart:"重启",actionTitle:(e,t)=>`${e} ${t}？`,actionBody:e=>`在 ${e} 上执行，结果在“最近一次操作”里显示。`,submitted:"已提交，等待节点领取",actions:{start:"启动",stop:"停止",restart:"重启",status:"查询状态"}},processes:{cols:{name:"进程名称",state:"状态",process:"进程名",port:"端口",dir:"工作目录",seen:"最近检查"},empty:"这台主机上还没有登记进程",emptyDesc:"在“进程管理”里新建进程时选上这台主机。"},runs:{cols:{type:"类型",name:"名称",status:"状态",actor:"发起人",time:"开始时间"},empty:"最近没有涉及这台主机的执行",note:"最近 20 条。同名旧机器的记录也会列出来。"},usage:{current:"当前使用",none:"没有登记使用",purpose:"用途",user:"使用人",since:"登记时间",register:"登记使用",giveBack:"归还",withdraw:"撤回",registerTitle:"登记使用",purposeLabel:"用途",purposePlaceholder:"写明用途和预计使用到什么时候",purposeRequired:"请填写用途",registered:"已登记使用",returned:"已归还",giveBackTitle:e=>`归还 ${e}？`,giveBackBody:"归还后这台主机回到空闲状态，记录保留。",cols:{user:"使用人",purpose:"用途",state:"状态",updated:"更新时间"},records:"使用记录",empty:"还没有使用记录",giveBackReason:"使用结束"},history:{cols:{time:"时间",actor:"操作人",action:"动作",changes:"改动"},blank:"空",to:"改为",empty:"还没有修改记录"}},enroll:{title:"接入主机",step1:"填写主机",step2:"安装与接入",name:"主机名",address:"主机 IP",target:"部署目标",targetHelp:"节点接入后归属的部署目标，如 staging、production",next:"生成接入凭证",credential:"接入凭证",warning:e=>`接入凭证只显示这一次，${e} 前有效。丢失后撤销这条记录，重新生成。`,downloadAgent:"下载 Go Agent",steps:"在目标机上执行",copyCommand:"复制命令",copyFailed:"未能复制，请手动复制下方命令。",stepsNote:"确认目标机能访问凭证中的平台地址。将 hiops-agent 和 enroll-ticket.json 放在目标机的同一私有目录，在该目录执行以下命令。接入成功后删除凭证文件。",ticketUnavailable:"接入凭证不完整，请撤销该记录后重新生成。",closeTitle:"确认已保存凭证？",closeBody:"关闭后无法再次查看或下载。丢失后请先撤销该记录，再重新生成。",httpNote:"当前用明文 HTTP 访问平台，命令里带了 --allow-http，只能在可信局域网里使用。",records:"接入记录",cols:{host:"主机",address:"IP 地址",target:"部署目标",status:"状态",expires:"凭证到期",actions:"操作"},revoke:"撤销",revokeTitle:e=>`撤销 ${e} 的接入凭证？`,revokeBody:"撤销后这份凭证不能再用于接入，需要时重新生成。",revoked:"已撤销接入凭证",emptyRecords:"还没有接入记录",done:"完成",online:e=>`${e} 已接入`,invalid:"请填写有效的主机名和 IP"},nodes:{pages:{salt:"Salt 通道",inspection:"巡检"},saltIntro:"可选的执行通道：平台经登记的主控向 Minion 下发命令和文件",agents:{search:"搜索节点名称或地址",status:"状态",cols:{name:"名称",address:"地址",target:"部署目标",status:"状态",version:"Agent 版本",seen:"最近心跳",actions:"操作"},empty:"还没有 Go Agent 节点",emptyDesc:"接入主机后，节点会出现在这里。",noMatch:"未找到匹配的节点",unit:"个",hexAria:"Go Agent 节点状态蜂窝图",hexLabels:{ok:"在线",err:"离线",idle:"未上报或已停用"},why:{registered:"已登记，还没有上报心跳",disabled:"节点已停用",online:e=>`最近心跳 ${e}`,offline:e=>`2 分钟内没有心跳，最后一次 ${e}`,offlineNever:"2 分钟内没有心跳"},noTarget:"未指定",rotate:"轮换凭据",rotateTitle:e=>`轮换 ${e} 的节点凭据？`,rotateBody:"旧凭据立即失效。把新凭据写进节点并重启 Agent 后，节点才能继续执行。",rotateOk:"轮换",rotatedTitle:e=>`${e} 的新凭据`,rotatedWarning:"新凭据只显示这一次。把它写进节点的凭据文件后重启 Agent。",enable:"启用",enableTitle:e=>`启用节点 ${e}？`,enableBody:"停用时的凭据不能再用，启用会签发新凭据。把它写进节点并重启 Agent 后，节点恢复执行。",scriptKey:"轮换脚本密钥",scriptKeyTitle:e=>`轮换 ${e} 的脚本签名密钥？`,scriptKeyBody:"平台为这台节点生成新的脚本签名密钥，版本加 1。节点下次同步脚本登记时领取新密钥，只能领取一次；之前的同步回执随之过期，要重新同步后才算确认。节点丢了密钥、重装 Agent 或怀疑密钥泄露时使用。",scriptKeyOk:"轮换",scriptKeyDone:e=>`已轮换，脚本签名密钥版本 ${e}，等节点下次同步时领取`,disable:"停用",disableTitle:e=>`停用节点 ${e}？`,disableBody:"停用后不再向这个节点派发任务，凭据随即失效；有在途任务时不能停用。",disabled:"节点已停用"},detail:{what:"节点",list:"节点列表",sections:{overview:"概览",maintenance:"Agent 维护",service:"本地服务",peers:"节点间连通"},host:"主机",noHost:"没有关联的主机资产",basic:"基本信息",revision:"构建提交",noVersion:"没有上报",registeredNote:"节点登记了，还没有上报过心跳。在主机上启动 Agent 后会变成在线。",offlineNote:"2 分钟内没有心跳，新任务要等节点恢复后才会领取。",disabledNote:e=>`节点在 ${e} 停用，不再领取任务。`,files:"平台装的应用",filesNone:"节点的本地策略里没有本环境的应用。",filesStale:"最近 5 分钟没有收到节点上报，暂时不知道文件是否齐全。",artifact:"制品",config:"配置"},peer:{intro:"检查这台节点能不能连到同环境另一台节点的 TCP 端口，只看网络通不通。先授予许可再检查；授予、撤销和检查需要环境管理员。源节点只连它本机连通清单（--peer-checks-file）里登记的地址和端口，清单里没有的回执“节点本地未许可”，没有清单的节点不领取，30 秒后显示“超时未回执”。",offline:"这台节点不在线（2 分钟内没有心跳），现在发起的检查不会被领取。",permits:"探测许可",grantTitle:e=>`授予 ${e} 的探测许可`,target:"目标节点",targetPlaceholder:"同环境里其他有地址的节点",port:"端口",grant:"授予许可",granted:"已授予许可",cols:{target:"目标节点",result:"最近结果",checked:"检查时间",granted:"授予时间",actions:"操作"},check:"检查",checking:"已发起检查，等待节点回执",revoke:"撤销许可",revokeTitle:(e,t)=>`撤销到 ${e}:${t} 的许可？`,revokeBody:"撤销后不能再检查这个端口，已有的检查记录保留。需要时可以重新授予。",revoked:"已撤销许可",empty:"还没有许可",emptyDesc:"授予许可后才能检查到目标节点端口的连通性。",never:"未检查",targetRequired:"请选择目标节点",portRequired:"请输入 1 至 65535 的端口"},service:{intro:"节点本机的服务策略文件（--services-file）为本环境登记了一个服务单元时，查询状态、启动、重载和停止由节点领取后在本机执行，结果回执到下面。没有服务策略文件的节点不领取，动作 5 分钟后显示“未领取已过期”；策略里没有本环境这一项时动作失败。提交动作需要环境管理员。",disabled:"节点已停用，不能提交动作。",pending:"上一个动作还没结束，结束后才能提交新的动作。",actions:{status:"查询状态",start:"启动",reload:"重载",stop:"停止"},submitted:"已提交，等待节点领取",stopTitle:e=>`停止 ${e} 上的本地服务？`,stopBody:"节点领取后在本机停止这个服务单元，依赖它的业务会中断。之后可以再启动。",cols:{action:"动作",status:"状态",state:"服务状态",actor:"发起人",created:"提交时间",finished:"结束时间"},history:"最近动作",empty:"还没有动作",emptyDesc:"提交的动作和节点回执的结果显示在这里，保留最近 20 次。"},maintain:{actions:{install:"安装",upgrade:"升级",uninstall:"卸载"},candidates:"可用版本",candidatesHint:"主机监督器下载并校验过的发行版本。新版本起不来时，监督器自动回退到上一个能启动的版本。",noCandidates:"节点还没有上报可用的版本",noCandidatesDesc:"主机上的监督器校验过发行文件后，版本会出现在这里。",current:"运行中",cols:{version:"版本",sha256:"SHA-256",received:"上报时间",action:"动作",status:"状态",actor:"发起人",created:"提交时间",finished:"结束时间",actions:"操作"},installTitle:(e,t)=>`在 ${e} 上安装 Agent ${t}？`,installBody:"节点领取后由主机监督器安装并启动。",upgradeTitle:(e,t)=>`把 ${e} 的 Agent 升级到 ${t}？`,upgradeBody:"升级时 Agent 会重启，正在执行发布任务的节点等任务结束后才领取。",uninstall:"卸载 Agent",uninstallTitle:e=>`卸载 ${e} 上的 Agent？`,uninstallBody:"卸载后这台主机不能再经 Go Agent 执行，需要时可以重新安装。",submitted:"已提交，等待节点领取",pending:"上一次维护还没结束，结束后才能提交新的。",running:"节点正在运行这个版本。",history:"最近维护",noHistory:"还没有维护记录"},salt:{sections:{masters:"主控",bindings:"Minion 归属",files:"受管文件"},masters:{cols:{endpoint:"API 地址",address:"主控 IP",user:"账号",status:"运行状态",updated:"最近更新",actions:"操作"},add:"登记主控",addTitle:"登记 Salt 主控",endpoint:"API 地址",endpointHelp:"Salt API 的 HTTPS 地址，例如 https://10.0.0.5:8000",address:"主控 IP",username:"账号",password:"密码",passwordHelp:"加密保存，只写不读",empty:"还没有登记 Salt 主控",emptyDesc:"登记主控后，可以把主机的 Minion 归属到它。",remove:"删除",removeTitle:e=>`删除主控 ${e}？`,removeBody:"删除后，归属到这个主控的主机不能再经 Salt 执行。",removed:"已删除主控",added:"已登记主控"},bindings:{cols:{host:"主机",ip:"IP 地址",master:"主控",minion:"Minion ID",updated:"更新时间",actions:"操作"},add:"登记归属",addTitle:"登记 Minion 归属",editTitle:"编辑 Minion 归属",host:"主机",master:"主控",minion:"Minion ID",minionHelp:"主控上这台主机的 Minion ID；巡检按这张表决定问哪个主控",invalidMinion:"Minion ID 须为 1 至 128 位英文字母、数字、下划线、点或短横线",edit:"编辑",remove:"解除",removeTitle:e=>`解除 ${e} 的 Minion 归属？`,removeBody:"解除后这台主机不能再经 Salt 执行，受管文件规则一并失效。",removed:"已解除归属",saved:"已保存归属",empty:"还没有登记 Minion 归属",emptyDesc:"先登记主控，再把主机归属到主控。",noMasters:"先登记 Salt 主控",search:"搜索主机、IP、Minion ID",noMatch:"未找到匹配的归属"},files:{cols:{host:"主机",source:"来源文件",destination:"目标路径",sha256:"SHA-256",version:"规则版本",actions:"操作"},add:"新建规则",addTitle:"新建受管文件规则",host:"主机",hostHelp:"只能选已登记 Minion 归属的主机",source:"来源文件",destination:"目标路径",pathHelp:"只能在受管目录 /opt/hiops/files/ 下",sha256:"SHA-256",sha256Help:"来源文件的 64 位十六进制摘要",remove:"删除",removeTitle:e=>`删除规则 ${e}？`,removeBody:"删除后平台不再分发和核对这个文件，主机上已有的文件不动。",removed:"已删除规则",saved:"已保存规则",empty:"还没有受管文件规则",search:"搜索主机、文件或路径",noMatch:"未找到匹配的规则",unmatchedHost:"未匹配主机",invalidSource:"来源文件必须在 salt://file/ 下，每段仅限英文字母、数字、下划线、点或短横线，且不能以点或短横线开头",invalidPath:"目标路径必须在 /opt/hiops/files/ 下，每段仅限英文字母、数字、下划线、点或短横线，且不能以点或短横线开头",invalidSha:"请输入 64 位十六进制摘要"}},inspection:{start:"开始巡检",running:"正在巡检…",intro:"巡检按执行通道检查：Go Agent 节点看是否登记、是否停用、最近 2 分钟有没有心跳；Salt 主控看登记和运行状态。只读，不改任何东西。",empty:"还没有巡检结果",emptyDesc:"点“开始巡检”检查本环境的执行通道。",inspectedAt:e=>`巡检于 ${e}`,stats:{nodes:"Go Agent 节点",online:"在线",masters:"Salt 主控",bindings:"Minion 归属",files:"受管文件"},nodeSub:(e,t)=>`在线 ${e} / ${t}`,nodesTitle:"Go Agent 节点",mastersTitle:"Salt 主控",onlyBad:"只看异常",cols:{name:"名称",address:"地址",target:"部署目标",status:"状态",detail:"说明",endpoint:"API 地址",running:"运行状态"},status:{online:"在线",offline:"无应答",disabled:"已停用",retired:"已退服"},export:"导出",exportFile:"巡检结果.csv",allGood:"所有节点都在线",noMasters:"本环境没有登记 Salt 主控"}},topology:{tabs:{business:"业务树",resource:"资源分组",rules:"区域规则"},business:{search:"搜索业务、集群或模块",noMatch:"没有匹配的节点",add:"新建节点",addChild:"新建下级",addTitle:"新建业务节点",addChildTitle:e=>`在 ${e} 下新建节点`,addHosts:"归入主机",addHostsTitle:e=>`把主机归到 ${e}`,addHostsHelp:"已经归在别的节点的主机会移过来。",addHostsNone:"请选择主机",addHostsMax:e=>`一次最多 ${e} 台`,addHostsDone:(e,t)=>`已把 ${e} 台主机归到 ${t}`,manage:"管理节点",edit:"编辑",editTitle:e=>`编辑 ${e}`,saved:"已保存节点",required:"请填写名称",show:"查看内容",searchChildren:"搜索下级节点",unit:"个",hostUnit:"台",name:"名称",level:"层级",levels:{business:"业务",cluster:"集群",module:"模块"},noLevel:"未分层",description:"说明",removeTitle:e=>`删除节点 ${e}？`,removeBody:"删除后不能恢复。节点下面还有节点、主机，或者被动态分组、区域规则引用时不能删除，要先移走。",removed:"已删除节点",added:"已新建节点",empty:"还没有业务拓扑",emptyDesc:"按“业务 › 集群 › 模块”建立业务树，主机按模块归入。",hostCount:e=>`${e} 台`,noHosts:"这个节点下还没有主机",facts:{level:"层级",parent:"上级",host:"主机",hosts:"选择主机",children:"下级节点"},root:"顶层"},resource:{search:"搜索企业、区域或安全域",noMatch:"没有匹配的分组",empty:"还没有基础数据",emptyDesc:"企业、区域、安全域在“配置管理 › 基础数据”维护。",levels:{enterprise:"企业",region:"区域",zone:"安全域",other:"其他"},code:"编码"},rules:{cols:{priority:"顺序",name:"规则名称",match:"条件",target:"归类到",enabled:"状态",updated:"更新时间",actions:"操作"},add:"新建规则",addTitle:"新建区域规则",editTitle:"编辑区域规则",reclassify:"重新归类",name:"规则名称",priority:"顺序",priorityHelp:"数字小的先匹配，命中第一条就停",priorityRange:"顺序是 1 到 100000 之间的整数",required:"请填写规则名称",condition:"匹配条件",conditionHelp:"写了的几种条件要同时满足：网段、主机名各有一行对上，标签全部对上。",cidrs:"网段",cidrsHelp:"每行一个，例如 10.18.0.0/16",patterns:"主机名通配",patternsHelp:"每行一个，例如 hd-prod-*",region:"区域",zone:"安全域",node:"业务节点",description:"说明",enabled:"启用",labels:"标签",labelsHelp:"每行一个，写成 名称=值，例如 env=prod",keep:"不改",more:e=>`还有 ${e} 条`,enable:"启用",disable:"停用",enabledDone:"已启用规则",disabledDone:"已停用规则",edit:"编辑",remove:"删除",removeTitle:e=>`删除规则 ${e}？`,removeBody:"删除后不影响已经归类的主机。",removed:"已删除规则",saved:"已保存规则",empty:"还没有区域规则",emptyDesc:"按网段、主机名把主机自动归到区域、安全域和业务节点。",needCondition:"网段、主机名通配、标签至少填一项",needTarget:"区域、安全域、业务节点至少选一项",previewTitle:"重新归类",previewIntro:(e,t,n)=>`共 ${e} 台主机，命中规则 ${t} 台，将改变 ${n} 台。手工修改过的字段不会被覆盖。`,previewCols:{host:"主机",rule:"命中规则",before:"现在",after:"归类后"},previewEmpty:"没有主机需要改变",apply:"应用",applied:e=>`已重新归类 ${e} 台主机`,skipped:e=>`手工值保留：${e}`,blank:"空",fields:{region_code:{label:"区域",kind:"region"},security_area:{label:"安全域",kind:"zone"},topology_node:{label:"业务节点",kind:"module"}}}},processes:{search:"搜索进程名称、进程名或主机",sheet:"进程",unit:"个",cols:{name:"进程名称",process:"进程名",port:"端口",dir:"工作目录",hosts:"运行情况",updated:"更新时间",actions:"操作"},state:"运行情况",add:"新建进程",addTitle:"新建进程",editTitle:"编辑进程",name:"进程名称",process:"进程名",processHelp:"用于匹配主机上的进程，例如 java、nginx",port:"端口",dir:"工作目录",hosts:"主机",noHosts:"没有选主机",required:"请填写进程名称",portRange:"端口是 1 到 65535 之间的整数，不监听端口时留空",hostsTitle:e=>`${e} 在各台主机上的情况`,hostCols:{host:"主机",ip:"IP 地址",state:"状态",seen:"最近检查"},hostsNote:"来自 Go Agent 最近一次检查；没有接入 Go Agent 的主机显示“未知”。",edit:"编辑",remove:"删除",removeTitle:e=>`删除进程 ${e}？`,removeBody:"删除登记，不影响主机上实际运行的进程。",removed:"已删除进程",saved:"已保存进程",empty:"还没有登记进程",emptyDesc:"登记以后，这里和主机详情会显示进程在每台主机上有没有运行。",noMatch:"未找到匹配的进程"},groups:{search:"搜索分组名称",cols:{name:"分组名称",condition:"条件",matched:"命中主机",description:"说明",actions:"操作"},add:"新建分组",addTitle:"新建动态分组",editTitle:"编辑动态分组",name:"分组名称",required:"请填写分组名称",conditions:"条件",conditionsHelp:"要同时满足；一个条件都没有时，圈定全部在用的主机。",addCondition:"添加条件",removeCondition:e=>`删除第 ${e} 个条件`,rowTitle:e=>`条件 ${e}`,field:"字段",fields:{hostName:"主机名",address:"IP 地址",region:"区域",securityZone:"安全域",topologyNode:"业务节点",lifecycleStatus:"生命周期",channelType:"执行通道",label:"标签"},key:"标签名称",keyRequired:"请填写标签名称",op:"比较方式",ops:{contains:"包含",equals:"是",notEquals:"不是"},pattern:"值",valueRequired:"请填写要比较的值",description:"说明",preview:"现在会圈定",previewCount:e=>`${e} 台`,previewMore:e=>`还有 ${e} 台`,previewEmpty:"没有命中的主机",previewWait:"条件填完整后显示命中的主机",condition:(e,t,n)=>`${e} ${t} ${n||"空"}`,labelField:e=>`标签 ${e}`,conditionAll:"全部在用主机",matched:e=>`${e} 台`,edit:"编辑",remove:"删除",removeTitle:e=>`删除分组 ${e}？`,removeBody:"还在被部署规划或参数引用的分组不能删除，要先改用别的分组。",removed:"已删除分组",saved:"已保存分组",empty:"还没有动态分组",emptyDesc:"按条件自动圈定主机，部署规划和作业可以直接选分组。",noMatch:"未找到匹配的分组",hostsTitle:e=>`${e} 命中的主机`},models:{search:"搜索模型名称或编码",cols:{name:"模型名称",code:"编码",group:"分组",instances:"实例数",description:"说明",updated:"更新时间",actions:"操作"},builtin:"内置",protected:"系统维护",count:e=>`${e} 个`,noInstances:"自定义模型只记录定义，没有实例",fields:"字段",fieldCols:{name:"名称",key:"字段名"},noFields:"自定义模型没有字段定义",relations:"关系",add:"新建模型",addTitle:"新建资产模型",editTitle:"编辑资产模型",name:"模型名称",code:"编码",codeHelp:"字母开头，只用字母、数字和下划线",group:"分组",description:"说明",edit:"编辑",remove:"删除",removeTitle:e=>`删除模型 ${e}？`,removeBody:"只删除模型定义，不影响已经登记的资产。",removed:"已删除模型",saved:"已保存模型",empty:"还没有资产模型",emptyDesc:"资产模型说明平台记录哪几类资产、每类有哪些字段。",noMatch:"未找到匹配的模型",required:e=>`请填写${e}`,invalidCode:"编码只能用字母、数字和下划线，字母开头"}},h={tabs:{items:"配置项",groups:"配置分组"},items:{search:"搜索键或说明",group:"标签",allGroups:"全部标签",defaultGroup:"默认标签",create:"新建配置项",cols:{key:"键",group:"标签",attrs:"属性",value:"值",app:"应用",updatedAt:"更新时间",updatedBy:"更新人",actions:"操作"},encrypted:"已加密",plain:"明文",secretMask:"••••••••",hasValue:"已设置",noValue:"未设置",emptyTitle:"还没有配置项",emptyDesc:"配置项按键保存，每次修改生成一条不可变的修订。",noMatch:"未找到匹配的配置项",deleteTitle:e=>`删除配置项 ${e}？`,deleteBody:"删除后引用它的模板和脚本读不到这个值；修订历史保留在审计里。",deleted:"配置项已删除",saved:"配置项已保存",created:"配置项已创建"},itemForm:{newTitle:"新建配置项",editTitle:e=>`编辑 ${e}`,group:"标签",groupHint:"不选时放在默认标签",key:"键",keyPlaceholder:"如 datasource.max_idle",keyRequired:"请输入配置键",sensitive:"敏感",sensitiveHint:"敏感值只写不读，列表和修订中仅显示设置状态。",value:"值",valueKeep:"加密内容留空表示不修改",description:"说明",save:"保存",create:"创建",summary:"摘要",summaryHint:"保存后生成新的修订；加密内容不进入修订正文。",revisionOf:e=>`保存后生成 ${e}；加密内容不进入修订正文`},itemDetail:{value:"当前内容",revisions:"修订历史",revisionCol:"修订",revision:e=>`V${e}`,current:"当前",compare:"对比当前",comparing:e=>`V${e} 与当前内容的差异`,noRevisions:"还没有修订",secretInRevision:"加密内容不在修订里保存",edit:"编辑",delete:"删除",facts:{group:"标签",updatedAt:"更新时间",updatedBy:"更新人"},gone:"配置项",backList:"配置中心"},groups:{search:"搜索分组名称",create:"新建标签",deleteLabel:"删除标签",cols:{name:"标签名称",environment:"部署目标",description:"说明",items:"配置项",updatedAt:"更新时间",actions:"操作"},emptyTitle:"还没有配置标签",emptyDesc:"标签用来归类配置项，例如按服务或部署目标。",noMatch:"未找到匹配的标签",formTitle:"新建标签",name:"标签名称",nameRequired:"请输入标签名称",environment:"部署目标",environmentHint:"可选，选择该标签关联的部署目标",description:"说明",created:"标签已创建",deleteTitle:e=>`删除标签 ${e}？`,deleteBody:"标签里的配置项不会删除，会归入默认标签。",deleted:"标签已删除"},paste:{action:"批量粘贴",title:e=>`批量粘贴到“${e}”`,hint:"每行一条 键=值，空行和以 # 开头的注释行会自动忽略；保存前先预览差异。",placeholder:`datasource.host=10.0.0.10
datasource.port=5432`,required:"请先输入格式正确的配置项。",incomplete:"列表已达读取上限，无法确认新增键是否已存在。请单独新建配置项。",badLines:e=>`第 ${e} 行格式不正确，请使用 键=值 格式。`,preview:"预览差异",backEdit:"返回修改",summary:(e,t)=>`将新增 ${e} 项、更新 ${t} 项。`,noChanges:"没有需要新增或修改的配置项。",secretWillReplace:"••••••••（将替换敏感值）",secretKept:e=>`另有 ${e} 项敏感配置值为空，将保留原值不变。`,sensitiveWarn:e=>`本次将替换 ${e} 项敏感配置的值，替换后无法从修订中恢复。`,sensitiveConfirmTitle:e=>`确认替换 ${e} 项敏感配置值？`,sensitiveConfirmBody:"保存后所涉及的敏感值会被新内容覆盖，原敏感值无法从修订历史中恢复。",sensitiveConfirmOk:"确认替换并保存",conflict:"配置项在预览后已被其他人修改，已停止后续写入，请关闭后重新核对。",partialSaved:(e,t)=>`已写入新增 ${e} 项、更新 ${t} 项，后续项保存失败，已刷新列表。`,confirm:e=>e>0?`确认保存（${e} 项变更）`:"关闭",applied:(e,t)=>`已保存：新增 ${e} 项，更新 ${t} 项`},files:{listLabel:"配置文件",search:"搜索文件名",create:"新建文件",target:"部署目标",emptyTitle:"还没有配置文件",emptyDesc:"配置文件按部署目标保存，第一次保存是 V1，内容变化生成下一修订。",noMatch:"未找到匹配的文件",pick:"选择左侧的文件查看内容和修订",revisions:"修订",revision:e=>`V${e}`,revisionCurrent:e=>`V${e} · 当前`,current:"当前",viewRevision:"查看",compare:"对比当前",restore:"选回此修订",restoreTitle:e=>`选回 V${e}？`,restoreBody:"会把这份内容保存为新的修订，旧修订保留。",edit:"编辑",cancelEdit:"放弃修改",save:"保存修订",diffTitle:"当前修改差异",diffBody:"确认后生成新的修订。",noChange:"内容没有变化",saved:e=>`已保存为 V${e}`,created:"配置文件已创建",conflict:"文件已被其他人更新，请重新核对最新修订。",retryLatest:"重新读取最新修订",conflictWithLatest:(e,t)=>`当前草稿基于 V${e}，文件已更新到 V${t}；草稿已保留，请先对比最新修订再继续编辑或放弃修改。`,compareLatest:"对比最新修订",compareLatestTitle:e=>`最新修订 V${e} 与当前草稿的差异`,rebaseLatest:e=>`基于 V${e} 继续编辑`,restoreSameContent:"与当前修订内容一致，无需重复选回",revMissing:"未找到指定的历史修订，已展示当前修订。",viewing:e=>`正在查看 V${e}`,backCurrent:"回到当前修订",formTitle:"新建配置文件",name:"文件名",namePlaceholder:"如 application.yaml",nameRequired:"请输入文件名",nameRule:"支持 .properties、.yaml、.yml",targetRequired:"请选择部署目标",application:"绑定应用",applicationAny:"不绑定",applicationHint:"不绑定时，同一部署目标下的应用都能用这个文件。创建后不能更改。",content:"内容",contentRequired:"请输入内容",sizeLimit:"内容最多 1 MiB",targetOption:(e,t)=>`${e}（${t}）`,sections:{files:"配置文件",manifests:"容器清单"},sectionLabel:"配置文件类别",manifests:{listLabel:"容器清单",search:"搜索容器服务",create:"新建容器清单",emptyTitle:"还没有容器清单",emptyDesc:"容器清单按环境和服务维护修订；产品版本引入时会生成待确认提议，由环境采用或忽略。",noMatch:"未找到匹配的容器服务",pick:"选择左侧的容器服务查看清单修订与待确认提议",pendingBadge:e=>`${e} 条待确认`,status:{active:"当前生效",pending:"待确认提议",superseded:"历史修订",ignored:"已忽略"},source:{manual:"手工保存",version_baseline:"版本基线",rollback:"回滚"},revLabel:e=>`R${e}`,statusCol:"状态",sourceCol:"来源",versionCol:"产品版本",createdCol:"创建时间",actionsCol:"操作",adopt:"采用修订",ignore:"忽略提议",adopted:"已采用为当前生效容器清单",ignored:"已忽略该版本基线提议",adoptTitle:e=>`采用修订 R${e} 为当前生效清单？`,adoptBody:"后续交付工程将使用该修订渲染并部署。",ignoreTitle:e=>`忽略版本提议 R${e}？`,ignoreBody:"忽略后将继续保留当前环境生效修订，不再阻断预检。",saved:e=>`已保存为 R${e}`,serviceName:"容器服务名称",servicePlaceholder:"搜索本环境的容器服务",serviceRequired:"请选择容器服务",chooseVersion:"选择产品版本",version:"产品版本",versionHint:"按版本查找服务，清单按环境和服务保存。",noVersion:"本环境暂无可用的产品版本",noService:"此版本没有容器服务，请选择其他版本。",catalog:"查看服务目录",duplicate:"此服务已有清单，请在原清单中编辑。",openExisting:"打开清单",invalidService:"服务已不可用，请重新选择本环境的容器服务。",clusterLoading:"正在读取本环境的集群状态",clusterError:"无法确认本环境的集群状态",clusterDenied:"没有读取本环境集群状态的权限",clusterMissing:"本环境未登记容器集群，已返回配置文件。",clusterDisabled:"本环境的容器集群未启用，已返回配置文件。",clusterFailed:"集群上次连接测试失败，仍可在本地渲染预览。",manageCluster:"管理集群",content:"清单内容",preview:"渲染预览",revision:"已存修订",noRevision:"未找到指定的清单修订，请重新选择。",noPreview:"预览需要交付工程和工程参数读取权限。",parameters:"工程参数",current:"当前参数",snapshot:e=>`快照 · ${e}`,namespace:"命名空间",namespaceDefault:"使用环境默认值",previewHint:"请选择已存修订、产品版本和工程参数。预览不会保存变更或访问集群。",previewStart:"预览",previewBusy:"正在渲染清单",invalidResult:"预览结果缺少有效的渲染摘要，请重试。",wrongVersion:"此版本不包含当前容器服务，请选择其他版本。",missing:(e,t)=>`原文第 ${e} 行，第 ${t} 列`,editParameters:"查看工程参数",objectCount:e=>`渲染对象（${e}）`,kind:"种类",objectName:"名称",replicas:"副本数",images:"镜像",unmatched:"未匹配制品",warningCount:e=>`有 ${e} 条镜像警告，请核对对应的制品。`,spec:"生效规格",digest:"渲染摘要",yaml:"查看脱敏清单",mask:"已脱敏",reenter:"Secret 已脱敏。请重新填写完整内容，不能保存脱敏标记。",secretReview:"本次内容包含 Secret。为保护敏感值，此处不展示修改差异。请确认已完整填写后再保存。",summary:"变更说明",summaryPlaceholder:"可选，说明本次容器清单变更内容",contentHint:"仅支持命名空间级白名单对象（Deployment、StatefulSet、DaemonSet、Job、CronJob、Service、ConfigMap、Secret、Ingress、PVC、ServiceAccount、HPA），支持 ${参数名} 占位符",pendingNotice:e=>`当前服务有 ${e} 条版本基线提议尚未处理；处理前部署前检查不会通过。`}},masterData:{search:"搜索名称或编码",type:"层级",types:{enterprise:"企业",region:"区域",security_domain:"安全域"},create:"新建企业",addChild:"新增下级",copy:"复制",edit:"编辑",delete:"删除",cols:{name:"名称",type:"层级",code:"编码",description:"说明",actions:"操作"},emptyTitle:"还没有基础数据",emptyDesc:"基础数据是企业、区域、安全域的唯一来源，主机和区域规则直接引用。",noMatch:"未找到匹配的基础数据",formNew:e=>`新建${e}`,formEdit:e=>`编辑 ${e}`,formChild:(e,t)=>`在 ${t} 下新建${e}`,name:"名称",nameRequired:"请输入名称",code:"编码",parent:"上级",description:"说明",saved:"基础数据已保存",deleteTitle:e=>`删除 ${e}？`,deleteBody:"删除后无法恢复。有子节点或仍被引用时，系统会拒绝删除。",incomplete:"基础数据分页不完整或已发生变化，请刷新后重试。",builtin:"系统内置节点不能删除。",deleteChildren:e=>`它下面还有 ${e} 个子节点，请先删除子节点。`,deleteReferenced:e=>`它仍被 ${e} 处引用，请先解除引用后再删除。`,deleteChildrenAndRefs:(e,t)=>`它下面还有 ${e} 个子节点且仍被 ${t} 处引用，请先清理后再删除。`,refBadge:e=>`${e} 处引用`,orphan:"上级缺失",orphanFallback:"上级节点不存在或不在当前环境",deleted:"基础数据已删除",copySuffix:"（副本）"},dictionary:{spaces:{platform:"平台空间",delivery:"交付空间"},spaceLabel:"字典空间",categories:"分类",categoryEmpty:"这个空间还没有分类",pickCategory:"选择左侧的分类查看字典项",search:"搜索编码或内容",createCategory:"新建分类",createItem:"新建字典项",cols:{code:"编码",name:"内容",value:"取值",description:"描述",ext:"扩展字段",order:"排序",actions:"操作"},emptyTitle:"这个分类还没有字典项",noMatch:"未找到匹配的字典项",riskNotice:"高危脚本规则会影响所有模板和命令执行的保存校验，修改前请确认规则无误。",formCategory:"新建分类",formItem:"新建字典项",formEdit:e=>`编辑 ${e}`,code:"编码",codeRequired:"请输入编码",codeImmutable:"编辑时编码不可修改",name:"内容",value:"取值",description:"描述",orderNum:"排序",ext:e=>`扩展字段 ${e}`,saved:"字典项已保存",deleteTitle:e=>`删除字典项 ${e}？`,deleteBody:"引用这个编码的下拉选项会失去这一项。",deleteCategoryTitle:e=>`删除分类 ${e}？`,deleteCategoryBody:"只删除分类本身；分类下的字典项需要先逐项删除。",deleteCategory:"删除分类",deleteCategoryBlocked:e=>`分类下还有 ${e} 个字典项，先逐项删除`,deleted:"已删除",categoryCount:e=>`${e} 项`},common:{edit:"编辑",delete:"删除",more:"更多"}},f={execStatus:{queued:"待执行",pending:"待执行",running:"执行中",paused:"已暂停",unconfirmed:"待核对",manual_intervention:"需人工处理",succeeded:"成功",succeeded_with_warnings:"成功（有警告）",failed:"失败",skipped:"已跳过",cancelled:"已取消"},execType:{ops_job:"运维作业",deploy_stack:"部署堆栈",release:"发布记录",engineering_run:"交付工程执行",workflow_run:"编排运行"},scriptStatus:{draft:"草稿",unconfirmed:"待核对",pending_approval:"待登记",approved:"已登记",revoked:"已停用"},accountChoice:{placeholder:"选择本环境执行账号",bound:"脚本已指定此账号，不能在这里更改。",owner:"所选用户名用于设置目标文件属主。",empty:"本环境还没有执行账号",manage:"去登记",contact:"请联系管理成员登记",noMatch:"未找到匹配的账号",clearSearch:"清除搜索",denied:"没有读取本环境执行账号的权限",missing:"当前环境无法提供账号候选",invalid:"原账号已失效，请重新选择或恢复默认。",restore:"恢复默认",failed:"无法读取执行账号，请重试",expired:"翻页已失效",restart:"从头读取",changed:"表单已变更，请重新核对",requestId:"请求编号"},dispatch:{title:"文件分发",name:"作业名称",hosts:"目标主机",path:"目标绝对路径",pathHelp:"例如 /etc/app/config.ini 或 /opt/app/env.sh",account:"执行账号",owner:"目标文件属主",group:"目标属组",mode:"文件权限模式",content:"文件内容",loadFile:"从本地文件读入文本",asideRun:"将要分发",asideNoPath:"还没有填写目标路径",defaultAccount:"未指定属主",defaultGroup:"未指定属组",size:"内容大小",sizeValue:(e,t)=>`${e} 行，${t} 字节`,emptyContent:"空文件",overwriteNote:"目标路径的同名普通文件将被覆盖，请先确认已备份。",confirmTitle:e=>`确认分发到 ${e}？`,submit:"发起分发",submitted:"文件分发作业已提交",needHosts:"请至少选择一台目标主机",needPath:"请填写有效的绝对路径（以 / 开头）",prodConfirmTitle:e=>`在生产环境分发文件到 ${e}？`,prodConfirmBody:"该操作将写入目标生产主机的指定路径。"},collect:{title:"文件收集",intro:"从多台在线主机反向拉取指定路径的日志或配置文件，结果归档到执行记录中。",name:"作业名称",hosts:"目标主机",path:"待收集绝对路径",pathHelp:"例如 /var/log/app/error.log",asideRun:"将要收集",asideNoPath:"还没有填写收集路径",result:"结果去向",resultValue:"每台主机的文件归档到这次执行记录里，可以逐台下载。",submit:"发起收集",submitted:"文件收集作业已提交",needHosts:"请至少选择一台目标主机",needPath:"请填写有效的绝对路径（以 / 开头）",prodConfirmTitle:e=>`从生产环境收集 ${e}？`,prodConfirmBody:"将从所选生产主机读取并拉取该路径文件。"},commands:{title:"命令执行",intro:"只能执行脚本仓库里已登记的脚本。",name:"作业名称",script:"已登记脚本",scriptPlaceholder:"选择脚本仓库中已登记的脚本",noScripts:"脚本仓库中还没有已登记的脚本，请先前往“脚本仓库”登记。",goScripts:"去脚本仓库",hosts:"目标主机",account:"执行账号",timeout:"超时时间（秒）",precheck:"执行前预检",precheckRun:"预检",precheckAgain:"重新预检",precheckNeed:"选好脚本和目标主机后可以预检：检查每台主机是否已同步这个脚本、摘要是否一致。",precheckIdle:"还没有预检。执行前建议先预检，没通过的主机会在这里列出来。",precheckReady:"预检通过：所有目标主机已同步该脚本",precheckNotReady:e=>e?`预检未通过：${e}`:"预检未通过",missingNodes:e=>`未就绪的主机：${e}`,asideRun:"将要执行",asideNoScript:"先在左边选择一个已登记脚本。",asideContent:"脚本内容",scriptType:"语言",digest:"SHA-256 摘要",defaultAccount:"脚本默认账号",seconds:e=>`${e} 秒`,submit:"执行脚本",submitted:"命令执行作业已提交",needScript:"请选择一个已登记脚本",needHosts:"请至少选择一台目标主机",prodConfirmTitle:e=>`在生产环境执行脚本“${e}”？`,prodConfirmBody:"脚本将按摘要校验后下发到所选生产主机执行。"},runs:{search:"搜索执行名称、对象或操作人",type:"类型",status:"状态",cols:{name:"执行名称",type:"来源类型",object:"目标对象",status:"状态",actor:"执行人",startedAt:"开始时间",finishedAt:"结束时间",actions:"操作"},empty:"还没有执行记录",emptyDesc:"运维作业、应用堆栈、发布、交付与编排的所有运行记录统一汇总在这里。",noMatch:"未找到匹配的执行记录",detailPage:{progressTitle:"执行进度",targetsTitle:"目标",facts:{kind:"类型",status:"状态",actor:"执行人",createdAt:"创建时间",finishedAt:"结束时间",runId:"执行编号"},kinds:{template:"部署堆栈",delivery_plan:"交付工程执行",delivery_verify:"交付验收检查",release:"发布",workflow:"编排运行",ops_job:"运维作业",service_check:"服务检查",container_deploy:"容器部署"},jobKinds:{script:"命令执行",sendFile:"文件分发",opsFileCollect:"文件收集"},targetCols:{target:"目标",kind:"类型",status:"状态",step:"步骤",exitCode:"退出码",attempts:"尝试",message:"说明"},targetKinds:{host:"主机",container:"容器",database:"数据库",external:"外部服务"},segments:{success:"成功",processing:"执行中",warning:"待核对",error:"失败",neutral:"未开始或已取消"},outputTitle:"输出",outputRunning:"执行中，还没有输出",noOutput:"这个目标没有输出",noTargets:"这次执行还没有目标",exitCode:e=>`退出码 ${e}`,targetUnconfirmed:"这个目标的结果不确定：先核对实际状态，再决定确认成功或放弃。",actions:{cancel:"终止",retry:"重试失败项",reconcile:"重新核对结果",confirmSucceeded:"人工确认为成功",abandon:"人工标记放弃"},rationaleTitle:e=>`${e} · 填写核对依据`,rationaleLabel:"处理依据（将记入审计日志）",actionDone:"执行控制命令已生效",unconfirmedHint:"部分目标存在网络中断或结果不确定，请先核对实际状态再决定重试、确认成功或放弃。"}},scripts:{search:"搜索脚本名称或说明",status:"状态",add:"新建脚本",addTitle:"新建运维脚本",editTitle:e=>`编辑脚本 · ${e}`,cols:{name:"脚本名称",type:"语言",digest:"SHA-256 摘要",execUser:"执行账号",status:"状态",updatedAt:"更新时间",actions:"操作"},name:"脚本名称",description:"说明",type:"脚本语言",execUser:"默认执行账号",content:"脚本内容",types:{shell:"Shell",python:"Python"},edit:"编辑",revoke:"停用",run:"去执行",saved:"脚本已保存并登记",revoked:"脚本已停用",revokeTitle:e=>`停用脚本“${e}”？`,revokeBody:"停用后，该脚本不能再被命令执行或模板堆栈运维调用。",empty:"脚本仓库还是空的",emptyDesc:"运维脚本保存后即按 SHA-256 摘要登记并同步到执行节点，停用后不可再执行。",noMatch:"未找到匹配的脚本"},packages:{search:"搜索软件名称、版本或文件名",upload:"上传软件包",uploadTitle:"上传软件包到仓库",cols:{name:"软件名称",version:"版本",filename:"文件名",digest:"SHA-256 摘要",size:"大小",actions:"操作"},name:"软件名称",version:"版本号",file:"软件包文件",pickFile:"选择软件包文件（不超过 128 MiB）",needFile:"请选择要上传的软件包文件",uploaded:"软件包已上传",download:"下载",empty:"软件仓库里还没有软件包",emptyDesc:"上传后的发布软件包不可覆盖，可直接用于应用发布与分批变更。",noMatch:"未找到匹配的软件包"},accounts:{search:"搜索账号名称或系统用户名",add:"新建执行账号",addTitle:"新建执行账号",detail:"执行账号详情",id:"账号编号",gone:"执行账号已删除或不可访问",cols:{name:"账号名称",username:"系统用户名",authKind:"凭据类型",secret:"凭据状态",description:"说明",updatedAt:"更新时间",actions:"操作"},authKinds:{os_user:"系统用户切换",password:"口令凭据",ssh_key:"SSH 私钥"},name:"账号名称",username:"系统用户名",authKind:"凭据类型",secret:"凭据内容（只写不读）",secretHelp:"加密存储后不再回显",osUserOnly:"执行时节点代理切换到这个系统用户运行，不需要填写口令或私钥。以前登记的口令和私钥不参与执行。",description:"说明",hasSecret:"已加密保存",noSecret:"无附加凭据",created:"执行账号已创建",removed:"执行账号已删除",remove:"删除",removeTitle:e=>`删除执行账号“${e}”？`,removeBody:"删除后引用该账号的新作业需要重新选择执行账号；保存的凭据会一并清掉。账号记录保留，名称可以再用。",empty:"还没有执行账号",emptyDesc:"登记主机上用于执行脚本和分发文件的系统账号，执行时节点代理切换到这个用户运行。",noMatch:"未找到匹配的执行账号"}},$={common:{edit:"编辑",delete:"删除",detail:"查看",save:"保存",create:"创建",enabled:"已启用",disabled:"已停用",yes:"是",no:"否"},rules:{allGroups:"全部接口",ungrouped:"未分组",groupsLabel:"上游分组",search:"搜索名称、路由或路径",method:"请求方法",create:"新建接口",edit:e=>`编辑 ${e}`,cols:{name:"接口名称",method:"方法",path:"请求路径",upstream:"上游服务",limit:"流控限额",auth:"鉴权",status:"状态",updatedAt:"更新时间",actions:"操作"},authRequired:"需授权",authOpen:"免授权",limitOff:"不限流",limitText:e=>`${e} 次/分`,emptyTitle:"还没有接口规则",emptyDesc:"将已登记的上游服务包装为受控接口，支持参数映射、流控与调用审计。",noMatch:"未找到匹配的接口规则",created:"接口规则已创建",saved:"接口规则已保存",deleted:"接口规则已删除",deleteTitle:e=>`删除接口 ${e}？`,deleteBody:"删除后通过该接口的转发请求会立即失败，历史调用记录保留。",form:{secBasic:"基本配置",secParams:"参数映射与查询键",secLimit:"流量控制",secAuth:"访问权限",name:"接口名称",nameRequired:"请输入接口名称",app:"所属应用",appPlaceholder:"选择所属应用",upstream:"上游服务",upstreamPlaceholder:"选择已登记的上游服务",upstreamEmptyHint:"接口只能转发到登记过的上游服务，现在一个都没有。",upstreamEmptyLink:"去登记上游服务",router:"关联路由",routerPlaceholder:"选择路由",method:"请求方法",path:"固定请求路径",pathPlaceholder:"如 /v1/orders/query",pathRequired:"请输入以 / 开头的固定请求路径",enabled:"启用接口",description:"说明",queryKeys:"允许透传的查询键",queryKeysPlaceholder:"输入键名后回车添加，最多 32 个",strictQuery:"严格校验查询键（拒绝未声明的查询参数）",addParam:"添加参数映射",paramSource:"请求参数名",paramTarget:"后端参数名",paramType:"类型",paramTypes:{query:"查询参数",header:"请求头",static:"静态附加"},paramValue:"静态取值",isLimit:"启用流控",perMinute:"每分钟限额",perHour:"每小时限额",perDay:"每天限额",needAuthorize:"需要授权后方可调用",needUpstreamOrRouter:"请至少选择一个上游服务或关联路由"}},detail:{gone:"接口规则",backList:"接口列表",tabs:{overview:"概览",auth:"授权",monitor:"监控",test:"测试"},facts:{method:"请求方法",upstream:"上游服务",path:"请求路径",router:"关联路由",revision:"修订版本",updatedAt:"更新时间"},overview:{basic:"基础信息",params:"参数映射",limits:"流控配置",noParams:"未配置额外参数映射，按允许的查询键转发。",queryKeys:"允许的查询键",strictQuery:"严格模式"},auth:{needAuthorize:"开启调用授权",needAuthorizeHint:"开启后仅下方授权的应用可调用该接口；关闭时本环境成员可直接调用。",apps:"已授权应用",appsPlaceholder:"选择允许调用该接口的应用",noApps:"当前环境尚未配置应用，可在系统管理 › 环境管理 › 应用中维护。",save:"保存授权",saved:"接口授权已更新"},monitor:{callCount:"调用数",successCount:"成功数",failureCount:"失败数",avgElapsed:"平均耗时",noElapsed:"没有耗时记录",noResult:e=>`其中 ${e} 次没有结果`,samples:e=>`按 ${e} 次有耗时的调用计算`,daily:"每日调用",dailyElapsed:"每日平均耗时",zone:e=>`按现场时区 ${e} 分日`,asTable:"数据表",asChart:"图表",unit:"次",ms:"ms"},test:{hint:"用当前登录的账号向接口真实发起一次请求，转发到上游的会写入调用记录。",paramsTitle:"请求参数",addField:"添加字段",fieldKey:"字段名",fieldValue:"取值",fieldType:"类型",fieldTypes:{string:"文本",number:"数字",boolean:"布尔"},send:"发起测试",resultTitle:"响应结果",status:"状态码",elapsed:"耗时",ms:e=>`${e} ms`,callId:"调用编号",noCall:"平台未转发，没有调用记录",noResponse:"没有收到完整的 HTTP 响应",noBody:"没有响应正文",responseBody:"响应内容（只读）"}},routes:{routers:{search:"搜索路由名称或域名",create:"新建路由",edit:e=>`编辑路由 ${e}`,cols:{name:"路由名称",domain:"目标地址",isDefault:"默认路由",status:"状态",updatedAt:"更新时间",actions:"操作"},emptyTitle:"还没有接口路由",emptyDesc:"路由定义统一的协议和域名地址，供多条接口规则复用。",noMatch:"未找到匹配的路由",name:"路由名称",nameRequired:"请输入路由名称",urlType:"协议类型",domain:"域名与端口",domainPlaceholder:"如 api.internal.example.com",domainRequired:"请输入有效的域名地址",isDefault:"设为默认路由",created:"路由已创建",saved:"路由已保存",deleted:"路由已删除",deleteTitle:e=>`删除路由 ${e}？`,deleteBody:"若仍有接口规则引用该路由，删除会被拒绝。"},upstreams:{search:"搜索上游名称、别名或地址",create:"登记上游",edit:e=>`编辑上游 ${e}`,cols:{name:"上游名称",alias:"别名",baseUrl:"基础地址",timeout:"超时",healthPath:"健康检查路径",status:"状态",actions:"操作"},emptyTitle:"还没有上游服务",emptyDesc:"接口规则只能转发到此处登记的固定 HTTPS 上游地址（受出站安全策略约束）。",noMatch:"未找到匹配的上游服务",alias:"服务别名",aliasHint:"仅支持字母、数字、下划线和连字符，创建后建议保持不变",aliasRequired:"请输入服务别名",name:"上游名称",nameRequired:"请输入上游名称",baseUrl:"基础地址",baseUrlPlaceholder:"如 https://orders.internal.example.com",baseUrlRequired:"请输入固定的 HTTPS 基础地址",timeoutMs:"请求超时（毫秒）",healthCheckPath:"健康检查路径",healthPlaceholder:"可选，如 /healthz",description:"说明",enabled:"启用上游",created:"上游服务已登记",saved:"上游服务已更新",deleted:"上游服务已删除",updateConfirmTitle:e=>`确认修改上游 ${e}？`,updateConfirmBody:"修改上游地址或超时会立即影响所有转发到该上游的接口规则。",deleteTitle:e=>`删除上游 ${e}？`,deleteBody:"删除后指向该别名的接口规则将无法继续转发。"}},calls:{search:"搜索调用方",rule:"接口规则",outcome:"调用结果",cols:{time:"时间",rule:"接口",caller:"调用方",method:"方法",status:"状态码",elapsed:"耗时",outcome:"结果",actions:"操作"},emptyTitle:"近 7 天没有调用记录",emptyDesc:"通过接口管理转发的外部和试调请求会按时间记录在此，敏感字段已脱敏。更早的记录在时间筛选里选更长的范围查看。",noMatch:"未找到匹配的调用记录",drawerTitle:"调用记录详情",callId:"调用编号",notFound:"调用记录不存在",notFoundDesc:e=>`当前环境里没有编号为 ${e} 的调用记录。`,cursorExpired:"这一页的翻页位置已失效，请回到第一页重新读取。",fromStart:"回到第一页",requestPath:"请求路径",upstreamStatus:"上游状态码",callerType:"调用方类型",callerTypes:{user:"用户",personal_token:"访问令牌",service_account:"外部应用"},limitInfo:"流控触发详情",responseInfo:"响应摘要（已脱敏，只读）",ms:e=>`${e} ms`}},b={common:{detail:"查看",edit:"编辑",delete:"删除",save:"保存",create:"创建",asTable:"数据表",asChart:"图表"},alerts:{search:"搜索告警对象或名称",kind:"来源类型",state:"状态",kinds:{node:"节点失联",job:"作业失败",release:"发布失败",uncertain:"待核对执行",workflow:"编排失败",api:"接口异常",service_check:"服务检查失败"},states:{open:"待处理",acknowledged:"处理中",resolved:"已恢复",closed:"已关闭"},cols:{name:"告警事件",kind:"来源",state:"状态",firstSeen:"首次发生",lastSeen:"最近发生",resolvedAt:"恢复时间",actions:"操作"},ack:"接手",close:"关闭",ackTitle:e=>`接手告警：${e}`,closeTitle:e=>`关闭告警：${e}`,reasonLabel:"处置说明",reasonPlaceholder:"填写接手说明或关闭原因",reasonRequired:"请填写处置说明",acked:"已接手告警",closed:"告警已关闭",drawerTitle:"告警事件详情",timeline:"处置时间线",historyActions:{ack:"接手处理",close:"关闭告警",resolve:"系统检测到恢复"},historyEntry:(e,t,n)=>n?`${e}（${t}）：${n}`:`${e}（${t}）`,emptyTitle:"当前没有告警事件",emptyDesc:"当节点失联、作业失败、接口错误或服务检查连续失败时，会在此汇总。",noMatch:"未找到匹配的告警事件"},metrics:{hoursLabel:"统计窗口",hoursOptions:{6:"近 6 小时",24:"近 24 小时",72:"近 3 天",168:"近 7 天"},statOnline:"在线节点",statQueue:"执行队列",statAttention:"待人工处理",statAlerts:"活跃告警",queueSub:(e,t,n)=>[e&&`执行中 ${e}`,t&&`待推进 ${t}，最长等 ${n} 秒`].filter(Boolean).join(" · ")||"没有排队的执行",attentionSub:(e,t,n)=>[e&&`待核对 ${e}`,t&&`人工 ${t}`,n&&`预检 ${n}`].filter(Boolean).join(" · ")||"没有要处理的",onlineSub:(e,t)=>`制品 ${e} · 配置文件 ${t}`,unitCount:"项",unitNode:"台",unitCall:"次",chartApiTitle:"接口调用量与服务端错误趋势",chartCalls:"调用次数",chartErrors:"服务端错误",chartReleaseTitle:"近 14 天发布与执行趋势",chartTotal:"总次数",chartDone:"成功",chartFailed:"失败",routesTitle:"接口路由统计",routeCols:{route:"接口路由",calls:"调用量",clientErrors:"客户端错误",serverErrors:"服务端错误",averageMs:"平均耗时",maxMs:"最大耗时"},versionsTitle:"现网服务版本分布",versionCols:{product:"产品",service:"服务",version:"版本",kind:"部署形态",instances:"实例数",replicas:"副本数"},targetKinds:{host:"主机",k8s:"容器",container:"容器"},routeMethods:{GET:"查询",POST:"提交",PUT:"更新",PATCH:"修改",DELETE:"删除"},routeFallback:"平台接口",routeResources:{bootstrap:"启动配置",navigation:"导航菜单",overview:"运行概览",auth:"身份认证",users:"用户管理",tokens:"访问令牌",environments:"环境管理",executions:"执行记录",audit:"审计日志",oplogs:"操作日志","audit-logs":"审计日志","check-runs":"检查记录","check-metrics":"检查指标","flows/runs":"编排运行","metrics/business":"业务指标","operation-logs":"操作日志","delivery/ledger":"交付台账","delivery/projects":"交付工程","delivery/params":"参数模板","delivery/rules":"制品规则","delivery/versions":"产品版本","delivery/catalog":"服务目录","site/prechecks":"现场预检","gateway/calls":"接口调用记录","gateway/routes":"接口路由","gateway/apis":"接口定义","gateway/upstreams":"上游服务","gateway/rules":"接口规则","gateway/monitor":"接口监控",releases:"发布记录",changes:"变更记录",artifacts:"制品管理",configs:"配置文件",dictionaries:"数据字典",hosts:"主机资产",nodes:"执行节点",topology:"业务拓扑",models:"资产模型",alerts:"告警事件",incidents:"告警事件",metrics:"运行指标",telemetry:"接口遥测",checks:"服务检查",workflows:"编排流程",schedules:"定时任务","ops/scripts":"脚本仓库","ops/commands":"命令执行","ops/packages":"软件仓库","ops/accounts":"执行账号","ops/collect":"文件收集",stacks:"应用堆栈",templates:"应用模板",integrations:"集成配置",upgrade:"平台升级",notifications:"通知渠道"},emptyRoutes:"统计窗口内暂无接口调用统计",emptyVersions:"当前环境暂无现网服务版本记录",ms:e=>`${e} ms`},checks:{search:"搜索检查名称或目标",type:"检查类型",executor:"执行位置",types:{http:"HTTP",tcp:"TCP",process:"进程",script:"脚本"},executors:{platform:"平台侧",node:"节点侧"},statuses:{active:"已启用",disabled:"已停用",pending_config:"待配置"},verdicts:{pass:"通过",fail:"失败",error:"异常",pending:"待运行"},create:"新建检查",edit:e=>`编辑检查 ${e}`,runNow:"试运行",runsHistory:"运行记录",cols:{name:"检查名称",type:"类型",executor:"执行位置",target:"检查目标",period:"周期",verdict:"最近结果",failures:"连续失败 / 阈值",lastRun:"最近运行",actions:"操作"},periodSec:e=>e>0?`每 ${e} 秒`:"仅手动",failurePair:(e,t)=>`${e} / ${t}`,emptyTitle:"还没有服务检查",emptyDesc:"配置周期性 HTTP、TCP、进程或脚本检查，连续失败达到阈值自动生成告警事件。",noMatch:"未找到匹配的服务检查",created:"服务检查已创建",saved:"服务检查已保存",deleted:"服务检查已删除",runTriggered:e=>e?`试运行完成：${e}`:"试运行完成",deleteTitle:e=>`删除服务检查 ${e}？`,deleteBody:"删除后不再执行该项周期检查，历史运行记录保留。",form:{name:"检查名称",nameRequired:"请输入检查名称",checkType:"检查类型",executor:"执行位置",status:"状态",url:"请求地址",urlPlaceholder:"如 https://app.internal.example.com/healthz",urlRequired:"请输入检查地址",method:"请求方法",expectMin:"期望最小状态码",expectMax:"期望最大状态码",expectBody:"响应正文须包含",host:"目标主机地址",hostPlaceholder:"如 10.0.0.12",hostRequired:"请输入目标地址",secBasic:"基本信息",secTarget:"检查内容",secRun:"运行与告警",port:"目标端口",processName:"进程名称",processPattern:"命令行匹配规则",minInstances:"最少进程数",scriptName:"已登记脚本名称",executeUser:"执行账号",periodSeconds:"周期（秒，0 为仅手动）",attempts:"单次尝试次数",intervalSeconds:"重试间隔（秒）",timeoutSeconds:"单次超时（秒）",alertAfterFailures:"连续失败告警阈值",passThreshold:"通过率阈值（%）"},runsDrawerTitle:e=>`${e} · 运行记录`,runCols:{startedAt:"开始时间",trigger:"触发方式",status:"状态",passRate:"通过率",summary:"摘要"},triggers:{manual:"手动",periodic:"定时",engineering:"交付工程"},noRuns:"还没有运行记录"}},k={search:"搜索操作人、动作或对象",outcome:"结果",actionPlaceholder:"按动作筛选",outcomes:{success:"成功",failure:"失败",denied:"拒绝"},actorType:{user:"用户",personal_token:"访问令牌",service_account:"外部应用",system:"系统"},signStatus:{verified:"已验签",unsigned:"未签名",invalid:"签名无效"},cols:{time:"时间",actor:"主体",action:"动作",object:"对象",outcome:"结果",source:"来源地址",actions:"操作"},detail:"详情",drawerTitle:e=>`审计记录 · ${e}`,requestId:"请求编号",sign:"签名校验",data:"操作数据",redactedNote:"敏感字段已脱敏。",noData:"这次操作没有附带数据",emptyTitle:"当前环境还没有审计记录",emptyDesc:"环境内的交付、部署、发布、资产、配置与运维写操作都会按时间记录在此。",noMatch:"未找到匹配的审计记录",initialAdmin:"初始管理员",actions:{"auth.login":"登录平台","auth.logout":"退出登录","auth.mfa.verify":"双因素校验","auth.mfa.enable":"启用双因素","auth.mfa.disable":"关闭双因素","auth.mfa.admin_reset":"重置双因素","auth.mfa.recovery_used":"使用恢复码登录","auth.account.locked":"账号锁定","auth.account.unlock":"解锁账号","admin.init":"初始化管理员","admin.reset_password":"重置账号密码","account.create":"新建用户","account.update":"更新用户","account.disable":"停用用户","account.enable":"启用用户","account.delete":"删除用户","credential.change":"修改密码","credential.reset":"重置密码","session.revoke":"注销会话","session.revoke_all":"注销全部会话","session.admin_revoke":"强制注销会话","session.admin_revoke_all":"强制注销全部会话","environment.member.set":"设置环境成员","environment.member.remove":"移除环境成员","system.auth.settings.update":"更新认证设置","system.menu.update":"更新菜单配置","audit.partition.purge":"清理审计分区","node.salt.inspect":"节点 Salt 巡检","cmdb.host.create":"新建主机","cmdb.host.retire":"退役主机","cmdb.host.unretire":"恢复使用主机","cmdb.host.delete":"删除主机","cmdb.host.lifecycle.planned":"主机设为规划中","cmdb.host.lifecycle.active":"主机设为使用中","cmdb.host.lifecycle.maintenance":"主机设为维护中","cmdb.host.usage.register":"登记使用主机","cmdb.host.usage.return":"归还主机","cmdb.host.update":"编辑主机","cmdb.host.assign":"归类主机","cmdb.host.import":"导入主机","cmdb.topology.create":"新建业务节点","cmdb.topology.update":"编辑业务节点","cmdb.topology.rename":"重命名业务节点","cmdb.topology.delete":"删除业务节点","cmdb.region_rule.create":"新建区域规则","cmdb.region_rule.update":"编辑区域规则","cmdb.region_rule.delete":"删除区域规则","cmdb.region_rule.reclassify":"按区域规则重新归类主机","cmdb.process.save":"保存进程","cmdb.process.delete":"删除进程","cmdb.process.import":"导入进程","cmdb.model.save":"保存资产模型","cmdb.model.delete":"删除资产模型","cmdb.dynamic_group.save":"保存动态分组","cmdb.dynamic_group.delete":"删除动态分组","ops.command.execute":"执行运维命令","config.create":"新建配置","config.update":"更新配置","config.delete":"删除配置","config.dictionary.create":"新建字典项","config.dictionary.update":"更新字典项","config.dictionary.delete":"删除字典项","config.dictionary.import":"导入数据字典","config.item.save":"保存配置项","config.item.delete":"删除配置项","config.item.reveal":"查看敏感配置","config.label.create":"新建配置标签","config.label.delete":"删除配置标签","config.master_data.save":"保存基础数据","config.master_data.delete":"删除基础数据","system.upgrade.start":"发起平台升级","system.upgrade.confirm":"确认平台升级","system.upgrade.clear":"清理升级状态","system.upgrade.from_previous":"迁移旧版升级数据","system.upgrade.leftover.resolve":"处理升级遗留项","system.settings.site.update":"更新站点设置","system.settings.security.update":"更新安全设置","system.settings.retention.update":"更新留存设置","system.settings.runtime.update":"更新运行参数","system.settings.salt.update":"更新 Salt 设置","notification.binding.update":"更新通知绑定","notification.channel.test":"测试通知渠道","software.release.record":"登记软件版本","workflow.version":"保存编排修订","workflow.run":"启动编排运行","workflow.approve":"通过编排检查点","workflow.reject":"拒绝编排检查点","workflow.cancel":"终止编排运行","workflow.retry":"重试编排步骤","workflow.resume":"续跑编排运行","workflow.succeeded":"编排运行成功","workflow.failed":"编排运行失败","workflow.cancelled":"编排运行已终止","observe.check.run":"试运行服务检查","schedule.replay":"补跑定时任务","gateway.rule.auth":"更新接口授权","node.create":"登记节点","node.offline":"停用节点","node.rotate":"轮换节点密钥","node.enrollment.issue":"签发节点接入令牌","node.enrollment.revoke":"作废节点接入令牌","node.enrollment.claimed":"节点领取接入令牌","node.enrollment.online":"节点完成接入","node.peer.permit.POST":"授予节点探测许可","node.peer.permit.DELETE":"撤销节点探测许可","node.provision.install":"安装 Go Agent","node.provision.upgrade":"升级 Go Agent","node.provision.uninstall":"卸载 Go Agent","node.salt.master.create":"登记 Salt 主控","node.salt.master.update":"编辑 Salt 主控","node.salt.master.delete":"删除 Salt 主控","node.salt.master.scan":"检测 Salt 主控","node.salt.binding.save":"绑定 Salt Minion","node.salt.binding.delete":"解绑 Salt Minion","node.salt.managed_file.save":"保存 Salt 受管文件","node.salt.managed_file.delete":"删除 Salt 受管文件","node.salt.managed_file.backup":"备份 Salt 受管文件","node.salt.managed_file.submit":"下发 Salt 受管文件","node.salt.managed_file.succeeded":"Salt 受管文件下发成功","node.salt.managed_file.failed":"Salt 受管文件下发失败","node.salt.managed_file.unknown":"Salt 受管文件下发结果未知","ops.script.rotate_node_key":"轮换节点脚本密钥","script.register.from_version":"从产品版本登记脚本","product_version.import":"引入产品版本","product_version.import_v1":"引入产品版本","product_version.register_artifacts":"登记产品版本的制品","product_version.post_import_sync_failed":"产品版本引入后同步未完成","delivery.archive.image.publish":"推送交付镜像","delivery.service.deploy_mode.update":"更新服务的部署方式","environment.registry.update":"更新环境镜像仓库","deploy.stack.command.run":"执行堆栈运维命令","deploy.stack.status.check":"检查堆栈状态","site.plan.save":"保存部署规划","site.precheck.run":"执行交付预检","site.precheck.waive":"豁免预检项","site.inventory.confirm":"确认推断的现网台账","site.inventory.bootstrap_inferred":"从历史部署推断现网台账","site.inventory.acknowledge_external":"确认平台外变更"},actionSegments:{auth:"认证",admin:"平台管理",user:"用户",users:"用户",token:"访问令牌",tokens:"访问令牌",env:"环境",environment:"环境",member:"成员",credential:"登录凭据",session:"登录会话",policy:"权限策略",system:"系统",settings:"设置",integration:"集成配置",store:"文件存储",audit:"审计日志",oplog:"操作日志",cmdb:"资产",host:"主机",hosts:"主机",node:"节点",nodes:"节点",salt:"Salt",account:"执行账号",model:"资产模型",process:"进程",topology:"拓扑",dynamic_group:"动态分组",region_rule:"区域规则",usage:"使用登记",config:"配置",dictionary:"数据字典",item:"配置项",label:"标签",master_data:"基础数据",delivery:"交付",project:"交付工程",plan:"部署计划",param:"参数",global:"全局",service:"服务",spec:"规格",file:"交付文件",report:"报告",schedule:"定时任务",task:"任务","artifact-rule":"制品规则","artifact-ruleset":"规则集",deploy:"部署",component:"组件",stack:"应用堆栈",template:"应用模板",api_call_rule:"调用规则",release:"发布",change:"变更",artifact:"制品",workflow:"编排流程",flow:"编排与定时",ops:"运维",command:"命令",script:"脚本",file_collect:"文件收集",directory:"目录",gateway:"接口",api:"接口",route:"路由",rule:"规则",upstream:"上游",batch:"批量",observe:"监控",alert:"告警",check:"服务检查",notification:"通知",channel:"渠道",binding:"绑定",inventory:"清单",software:"软件仓库",upgrade:"平台升级",leftover:"遗留项",execution:"执行记录",router:"路由",retention:"留存清理",managed_file:"托管文件",master:"主控",certificate:"证书",product_version:"产品版本",version:"版本"},actionVerbs:{create:"新建",update:"更新",save:"保存",delete:"删除",remove:"移除",removed:"移除",added:"新增",import:"导入",export:"导出",execute:"执行",start:"启动",stop:"停止",pause:"暂停",resume:"恢复",cancel:"取消",retry:"重试",rollback:"回滚",verify:"校验",accept:"验收",abandon:"放弃",reconcile:"核对",reconcile_abandon:"放弃核对",confirm:"确认",confirm_succeeded:"确认成功",confirm_removed:"确认移除",replace:"替换",rename:"重命名",retire:"退役",register:"登记",return:"归还",reclassify:"重新归类",reveal:"查看密文",inspect:"巡检",download:"下载",expire:"过期处理",enable:"启用",disable:"停用",select:"切换",test:"测试",login:"登录",logout:"退出",unlock:"解锁",locked:"锁定",reset:"重置",reset_password:"重置密码",purge:"清理",clear:"清理",resolve:"处理",generate:"生成",replan:"重排",signoff:"签收",control:"控制",record:"登记",set:"设置",change:"修改",revoke:"注销"},resourceTypes:{auth:"账号会话",credential:"登录凭据",session:"登录会话",user:"用户",token:"访问令牌",env:"环境",environment:"环境",audit:"审计日志",oplog:"操作日志",salt:"Salt 节点",node:"节点",host:"主机",cmdb:"资产",config:"配置",dictionary:"数据字典",ops:"运维作业",ops_job:"运维作业",execution:"执行记录",release:"发布记录",change:"变更记录",artifact:"制品",workflow:"编排流程",flow:"编排与定时",observe:"监控告警",system:"系统管理",delivery:"交付管理",nodes:"节点",iam:"账号与权限",schedule:"定时任务",delivery_project:"交付工程","delivery.service":"交付服务","delivery.param":"交付参数","delivery.artifact_rule":"制品规则","delivery.artifact_ruleset":"制品规则集",product_version:"产品版本",site_plan:"现场计划",deploy:"应用部署",stack:"应用堆栈",k8s_manifest:"容器清单","gateway.rule":"接口规则",gateway:"接口管理",integration:"集成配置",notification_channel:"通知渠道",retention:"留存策略",system_settings:"系统设置","system.settings.site":"站点设置",upgrade:"平台升级",platform_upgrade:"平台升级",upgrade_leftover:"升级遗留","software.release":"软件版本"}},T={common:{save:"保存",saving:"保存中…",create:"新建",edit:"编辑",detail:"详情",delete:"删除",remove:"移除",cancel:"取消",close:"关闭",refresh:"刷新",test:"测试连接",testing:"测试中…",testPassed:"连接测试通过",testFailed:"连接测试失败",testResultLine:(e,t,n)=>`${e?"连接测试通过":"连接测试失败"}：${t}（${n} ms）`,sourceTag:(e,t)=>`${e}：${t}`,enabled:"已启用",disabled:"已停用",configured:"已设置",unconfigured:"未设置",yes:"是",no:"否",advanced:"高级设置",secretHint:"留空表示不修改已保存的凭据",saved:"保存成功",deleted:"已删除",updatedBy:"更新人",updatedAt:"更新时间",lastTestedAt:"最近测试",lastTestMessage:"最近测试结果",actions:"操作",more:"更多",all:"全部",resetOverride:"恢复平台默认",resetOverrideConfirm:"移除本环境的覆盖配置后，将回退使用平台默认连接。",sourceLabels:{platform:"平台默认",environment:"本环境配置",installation:"部署时配置",unset:"未配置",unconfigured:"未配置"},statusLabels:{configured_tested:"已配置并测试通过",configured_untested:"已配置未测试",test_failed:"测试失败",unconfigured:"未配置"},levels:{admin:"管理",operator:"实施",viewer:"只读",auditor:"只读"},levelHints:{admin:"可管理环境设置与成员、查看审计日志并执行业务操作",operator:"可执行发布、部署与运维作业，不可修改环境设置或成员",viewer:"可查看环境内的业务数据，不能修改或执行操作"}},opLog:{search:"搜索动作、对象或操作人",outcome:"结果",outcomes:{success:"成功",failure:"失败",denied:"已拒绝"},cols:{time:"时间",actor:"主体",action:"动作",object:"对象",outcome:"结果",source:"来源地址",actions:"操作"},detail:"详情",drawerTitle:e=>`操作日志 · ${e}`,emptyTitle:"暂无操作日志",emptyDesc:"平台上的系统操作、登录与账号事件会记录在这里。",noMatch:"未找到匹配的操作日志",requestId:"请求编号",sign:"签名校验",signStatus:{verified:"签名有效",unsigned:"未签名",invalid:"签名无效"},signAlgorithm:"签名算法",data:"操作数据",redactedNote:"敏感字段已脱敏。",noData:"这次操作没有附带数据",actorType:{user:"用户",service_account:"服务账号",personal_token:"个人令牌",system:"系统",node:"节点"},totalCapped:e=>`超过 ${e} 条`,export:"导出"},env:{search:"搜索环境名称或说明",classFilter:"环境类型",classes:{production:"生产",staging:"预发布",development:"开发",custom:"自定义"},create:"新建环境",editTitle:e=>`编辑环境 · ${e}`,cols:{name:"环境名称",class:"类型",myRole:"我的角色",paramMode:"新部署参数来源",load:"运行情况",description:"说明",actions:"操作"},load:{idle:"空闲",queue:(e,t)=>`待推进 ${e} · 执行中 ${t}`,unconfirmed:e=>`待核对 ${e}`,manual:e=>`需人工处理 ${e}`,precheck:e=>`预检未通过 ${e}`,maxWait:e=>`最长已等 ${e}`},currentDefault:"当前默认",setDefault:"设为默认环境",defaultSwitched:e=>`已将默认环境切换为 ${e}`,deleteAction:"删除",deleteTitle:e=>`删除环境“${e}”`,deleteBody:"删除后，环境从列表和环境切换里移除，成员不能再进入，定时任务不再触发，界面上无法恢复。环境里的记录仍保留在数据库中，已执行的部署不受影响。",deleteOk:"删除环境",deleted:e=>`已删除环境 ${e}`,builtinNoDelete:"安装时创建的环境不能删除",membersAction:"成员",paramLocal:"本环境参数库",paramTemplate:"模板默认值",emptyTitle:"还没有环境",emptyDesc:"新建环境以隔离不同阶段的资产、配置、发布与部署记录。",noMatch:"未找到匹配的环境",form:{name:"环境名称",namePlaceholder:"如 生产环境、联调测试环境",nameRequired:"请输入环境名称",class:"环境类型",classHelp:"类型为“生产”的环境在执行发布、部署和运维作业时会要求输入环境名称确认。",description:"环境说明",descriptionPlaceholder:"说明环境用途、负责人或维护窗口",localParams:"新部署默认使用本环境参数库",localParamsHelp:"开启后，新建部署优先读取本环境参数库；关闭时使用模板默认值。"},created:"环境已创建",updated:"环境信息已更新",navLabel:"环境配置分区",groups:{release:"发布",resource:"资源"},sections:{basic:"基本信息",members:"成员",targets:"部署目标",apps:"应用",registry:"镜像仓库",storage:"对象存储",database:"数据库连接",apicall:"接口调用",k8s:"容器集群",files:"交付文件"},facts:{class:"类型",myRole:"我的级别",id:"环境标识"},basic:{title:"环境基本信息",description:"环境说明",paramMode:"新部署参数来源",defaultTarget:"默认部署目标",stageRoot:"制品暂存根目录",prodHint:"此环境类型为“生产”，执行发布、部署与高风险运维动作时需输入环境名称确认。"},members:{selfBlocked:"不能调整或移除自己，请让本环境的另一位管理员处理",search:"搜索姓名或登录名",add:"添加成员",addTitle:"添加环境成员",cols:{name:"姓名与登录名",level:"环境级别",status:"账号状态",actions:"操作"},accountStatus:{active:"正常",pending:"待改密",disabled:"已停用"},lookupLabel:"按登录名查找",lookupPlaceholder:"输入完整的本地登录名",lookupBtn:"查找账号",lookupFound:(e,t)=>`已找到：${e}（${t}）`,selectUser:"选择用户",selectUserPlaceholder:"选择要加入本环境的用户",levelLabel:"环境级别",added:"成员已添加",levelUpdated:"成员级别已更新",removed:"已移除环境成员",removeTitle:e=>`将 ${e} 移出本环境？`,removeDesc:"移除后该用户将失去本环境内的全部访问权限，活跃会话会被清理。",adjustLevel:"调整级别",adjustTitle:e=>`调整 ${e} 的环境级别`,selfTip:"不可调整自己的环境级别",emptyTitle:"本环境暂无成员",emptyDesc:"为成员分配管理、实施或只读级别，控制其在本环境内的操作范围。"},targets:{title:"部署目标",add:"新建部署目标",editTitle:e=>`编辑部署目标 · ${e}`,cols:{name:"名称",slug:"目标标识",revision:"版本",actions:"操作"},nameLabel:"目标名称",nameRequired:"请输入部署目标名称",slugLabel:"目标标识",slugPlaceholder:"如 staging、production、canary",slugRequired:"请输入目标标识（字母、数字、连字符或下划线）",saved:"部署目标已保存",emptyTitle:"暂无部署目标"},apps:{title:"应用清单",add:"新建应用",editTitle:e=>`编辑应用 · ${e}`,cols:{name:"应用名称",slug:"应用标识",status:"状态",description:"说明",actions:"操作"},active:"启用",archived:"已归档",archive:"归档",unarchive:"恢复启用",archiveConfirm:e=>`确定归档应用 ${e}？`,archiveDesc:"归档后该应用不可用于新建发布或部署；存在在途发布时无法归档。",nameLabel:"应用名称",nameRequired:"请输入应用名称",slugLabel:"应用标识",slugPlaceholder:"如 core-api、portal-web",slugRequired:"请输入应用标识",descLabel:"说明",saved:"应用已保存",emptyTitle:"暂无应用"},registry:{title:"镜像仓库",url:"仓库地址",urlPlaceholder:"如 https://registry.internal.example.com",urlRequired:"请输入镜像仓库地址",namespace:"默认命名空间",namespacePlaceholder:"如 hiops",tokenRealm:"令牌认证地址",tokenRealmPlaceholder:"使用自定义 Token Realm 时填写",mode:"认证方式",modes:{anonymous:"匿名访问",basic:"账号密码",bearer:"Bearer 令牌"},username:"用户名",password:"密码",token:"访问令牌",caCert:"私有根证书（PEM）",caCertPlaceholder:"粘贴 -----BEGIN CERTIFICATE----- 开头的内容",allowHttp:"允许局域网 HTTP 访问",allowHttpHelp:"仅在受控内网镜像仓库未启用 HTTPS 时开启。",credHint:"修改仓库地址、命名空间或认证方式后须重新填写凭据。",saved:"镜像仓库配置已保存",sourceLabel:"当前配置来源"},storage:{title:"对象存储",endpoint:"服务端点",endpointPlaceholder:"如 https://minio.internal.example.com:9000",endpointRequired:"请输入对象存储端点地址",bucket:"默认桶名称",bucketPlaceholder:"如 hiops-artifacts",bucketRequired:"请输入默认桶名称",region:"区域",regionPlaceholder:"如 us-east-1",accessKey:"访问键（Access Key）",secretKey:"密钥（Secret Key）",signatureVersion:"签名版本",sigV4:"SigV4（推荐，自建 MinIO 及现代 S3 兼容存储）",sigV2:"SigV2（仅老版本存储兼容用）",sigHint:"默认使用 SigV4，只有老版本存储才需要改为 SigV2。",saved:"对象存储配置已保存"},database:{title:"数据库连接"},apicall:{title:"接口调用规则",add:"新建规则",editTitle:e=>`编辑规则 · ${e}`,desc:"应用部署的 API 调用步骤只能请求以它开头的地址。",cols:{name:"规则名称",prefix:"HTTPS 地址前缀",auth:"认证方式",creds:"凭据",updated:"更新时间",actions:"操作"},authTypes:{none:"无认证",bearer:"Bearer 令牌",basic:"基本认证",hmac_sha256:"HMAC-SHA256 签名"},nameLabel:"规则名称",nameRequired:"请输入规则名称",prefixLabel:"HTTPS 地址前缀",prefixPlaceholder:"如 https://api.internal.example.com/v1/",prefixRequired:"请输入固定 HTTPS 地址前缀",authLabel:"认证方式",tokenLabel:"Bearer 令牌",usernameLabel:"用户名",passwordLabel:"密码",secretLabel:"HMAC 签名密钥",deleteTitle:e=>`删除接口调用规则 ${e}？`,deleteBody:"删除后，使用该规则前缀的部署步骤将无法继续调用对应上游地址。保存的凭据会一并清掉；规则记录保留，名称可以再用。",saved:"接口调用规则已保存",emptyTitle:"暂无接口调用规则",emptyDesc:"应用部署的 API 调用步骤只能请求这里登记过的 HTTPS 地址前缀。"},k8s:{title:"容器集群",desc:"按环境登记 Kubernetes 集群，由平台服务端直连集群（受平台出站白名单约束）。未登记时该环境不展示容器部署能力。",inputMode:"配置方式",modeKubeconfig:"粘贴或上传 kubeconfig",modeManual:"手动填写连接参数",uploadKubeconfig:"选择 kubeconfig 文件",kubeconfigLabel:"kubeconfig 内容（只写不读）",kubeconfigPlaceholder:"粘贴集群 kubeconfig YAML，保存后只显示已设置状态",apiServer:"API Server 地址",apiServerPlaceholder:"如 https://k8s.internal.example.com:6443",namespace:"默认命名空间",namespacePlaceholder:"如 default",imageRegistryHost:"镜像仓库改写主机",imageRegistryHostPlaceholder:"如 registry.internal.example.com",rolloutTimeout:"滚动发布等待上限（秒）",bearerToken:"Bearer 令牌（只写不读）",caCert:"集群 CA 证书（PEM）",allowInsecure:"跳过 TLS 证书校验（仅内网测试）",removeTitle:"移除本环境容器集群配置？",removeBody:"移除后本环境将停用容器部署与集群连通检查。",saved:"容器集群配置已保存"},files:{title:"交付文件库",rootDir:"根目录",upload:"上传文件",uploadTitle:"上传新交付文件",replace:"替换",replaceTitle:e=>`替换交付文件 · ${e}`,download:"下载",deleteTitle:e=>`删除交付文件 ${e}？`,deleteBody:"删除后该文件将从内置交付文件库永久移除，请确认没有未完成的交付工程依赖此文件。",pathLabel:"文件路径",pathPlaceholder:"如 releases/app-1.0.0.tar.gz",pathRequired:"请输入文件路径",fileLabel:"选择本地文件",fileRequired:"请选择要上传的文件",uploaded:"交付文件已上传",replaced:"交付文件已替换",deleted:"交付文件已删除",cols:{name:"名称",size:"大小",modified:"修改时间",sha:"校验摘要",actions:"操作"},externalTitle:"交付文件由外部来源提供",externalMode:e=>`来源是 ${e||"外部存储"}，请到那里维护文件。`,unavailableMode:"当前环境的内置交付文件库不可用。",maxSize:e=>`单文件大小上限 ${e}`,emptyTitle:"当前目录为空",emptyDesc:"上传交付所需的制品包或清单文件。"}},users:{search:"搜索姓名或登录名",statusFilter:"账号状态",roleFilter:"平台角色",statuses:{active:"正常",pending:"待设密码",locked:"已锁定",disabled:"已停用"},sources:{local:"本地",sso:"单点登录"},platformAdmin:"平台管理员",member:"普通用户",create:"新建用户",editTitle:e=>`编辑用户 · ${e}`,cols:{name:"姓名",username:"登录名",status:"状态",source:"来源",isAdmin:"平台管理员",lastLogin:"最近登录",createdAt:"创建时间",actions:"操作"},mustChangeTag:"须改密",tempExpiredTag:"临时密码已过期",resetPwd:"重设密码",unlock:"解锁",disable:"停用",enable:"启用",revokeSessions:"吊销会话",resetMfa:"重置双因素",selfBlocked:"不能对自己的账号做这项操作，请让另一位平台管理员处理",resetDisabledBlocked:"账号已停用，先启用再重设密码",form:{username:"登录名",usernamePlaceholder:"3–32 位字母、数字、下划线或短横线",usernameRequired:"请输入登录名",name:"姓名",namePlaceholder:"显示在页面与审计日志里的姓名",nameRequired:"请输入姓名",email:"邮箱",emailPlaceholder:"如 user@example.com",isAdmin:"授予平台管理员权限",isAdminHelp:"平台管理员可管理全部环境、用户、集成与平台升级。",tempNotice:"创建后平台生成一个临时密码，只显示一次，24 小时内有效。请线下交给本人；本人用它登录后必须先设置新密码。"},tempSecretTitle:e=>`${e} 的临时密码`,tempSecretWarning:e=>`临时密码只显示这一次，${e} 前有效。请线下交给本人；本人用它登录后必须先设置新密码。丢失或过期后重设密码即可。`,tempSecretDone:"已交给本人，关闭",resetTitle:e=>`重设 ${e} 的密码？`,resetBody:"平台生成新的临时密码，原密码立即失效，该账号在所有设备上的登录随即退出。",resetOk:"重设密码",disableTitle:e=>`停用账号 ${e}？`,disableBody:"停用后该账号将无法登录平台，现有会话立即失效。",enableTitle:e=>`重新启用账号 ${e}？`,enableBody:"启用后该账号恢复正常登录权限。",revokeTitle:e=>`吊销 ${e} 的全部登录会话？`,revokeBody:"该用户在所有浏览器和设备上的登录状态会立即失效。",resetMfaTitle:e=>`重置 ${e} 的双因素认证？`,resetMfaBody:"重置后该用户原有验证码和恢复码失效，下次登录需按策略重新绑定。",created:"用户已创建",updated:"用户信息已更新",unlocked:"账号已解锁",disabledMsg:"账号已停用",enabledMsg:"账号已启用",sessionsRevoked:"已吊销全部会话",mfaReset:"已重置双因素认证",emptyTitle:"暂无用户",noMatch:"未找到匹配的用户",navLabel:"用户详情分区",sections:{profile:"基本资料",sessions:"活跃会话",tokens:"访问令牌"},sessionCols:{device:"设备与客户端",ip:"来源地址",createdAt:"登录时间",lastSeenAt:"最近活跃",expiresAt:"到期时间",actions:"操作"},revokeOne:"下线",revokeOneDone:"会话已下线",noSessions:"当前没有活跃会话",noTokens:"该用户暂无访问令牌",envHint:"环境与级别在“系统管理 › 环境管理 › 成员”中统一维护。"},tokens:{search:"搜索令牌名称、所有者或前缀",statusFilter:"令牌状态",statuses:{active:"有效",expiring:"即将到期",expired:"已过期",revoked:"已吊销"},cols:{name:"令牌名称",owner:"所有者",prefix:"令牌前缀",createdAt:"创建时间",expiresAt:"有效期至",lastUsed:"最近使用",status:"状态",actions:"操作"},revoke:"吊销",revokeTitle:e=>`吊销访问令牌 ${e}？`,revokeBody:"吊销后使用该令牌的自动化脚本或接口调用会立即失败，且不可恢复。",revoked:"令牌已吊销",neverUsed:"尚未使用",emptyTitle:"暂无访问令牌",emptyDesc:"个人访问令牌由用户在“个人账号 › 访问令牌”中自行创建。",noMatch:"未找到匹配的访问令牌"},nav:{title:"菜单管理",desc:"调整侧栏菜单的显示名称（不超过 4 个汉字）、启用状态和同级顺序。菜单可见性完全由权限模型决定，此处不设权限开关。",cols:{defaultName:"默认名称",displayName:"显示名称",scope:"范围",path:"页面地址",enabled:"启用",order:"排序"},scopes:{environment:"环境内",platform:"平台级"},moveUp:"上移",moveDown:"下移",save:"保存菜单设置",restore:"恢复默认",unsaved:"有未保存的修改",nameTooLong:"菜单显示名称不能超过 4 个字",saved:"菜单设置已保存并立即生效"},integrations:{tabs:{storage:"对象存储",registry:"镜像仓库",delivery:"交付存储",salt:"执行通道",upstreams:"上游服务",sso:"单点登录",security:"安全策略",runtime:"运行与保留"},storage:{defaultTitle:"平台默认对象存储",defaultDesc:"未单独覆盖对象存储的环境，默认使用此连接保存制品、配置文件与交付附件。",softwareTitle:"软件仓库对象存储",softwareDesc:"当软件仓库需要独立于默认对象存储时配置。",sources:"允许来源名称（每行一个）"},registry:{title:"平台默认镜像仓库",desc:"未单独配置镜像仓库的环境，默认使用此仓库推送与拉取齐套容器镜像。"},delivery:{title:"交付存储与导入扫描设置",desc:"配置齐套来源桶、模板导出目录及导入工程时的路径扫描规则。",sourceBucket:"齐套来源桶",templateTargetBucket:"模板目标桶",templateTargetDir:"模板目标目录",parameterSourceId:"工程参数来源标识",importPathKeyword:"导入工程路径关键字",importDayCount:"导入工程扫描天数"},salt:{title:"Salt 错误识别关键字",desc:"平台执行 Salt 作业时，当返回输出命中以下关键字即判定为执行失败。Salt 主控按环境在“资产管理 › 执行节点”中维护。",keywords:"错误关键字（每行一个）",keywordsPlaceholder:"每行输入一条关键字，如 Traceback、Permission denied"},upstreams:{title:"平台默认上游服务模板",desc:"登记常用的上游服务，各环境新建上游时可以直接选用。",baseUrlHelp:"只支持固定的 HTTPS 地址，本机回环可以用 HTTP。",add:"添加上游模板",editTitle:e=>`编辑上游模板 · ${e}`,cols:{alias:"别名",name:"名称",baseUrl:"基础地址",timeout:"超时（毫秒）",health:"健康检查路径",enabled:"启用",actions:"操作"},aliasLabel:"上游别名",aliasPlaceholder:"如 billing-api",aliasRequired:"请输入上游别名（字母、数字、下划线或短横线）",nameLabel:"显示名称",baseUrlLabel:"基础地址",baseUrlPlaceholder:"如 https://billing.internal.example.com",baseUrlRequired:"请输入基础地址",timeoutLabel:"超时时间（毫秒）",healthLabel:"健康检查路径",healthPlaceholder:"如 /healthz",descLabel:"说明",emptyTitle:"暂无默认上游服务模板"},sso:{title:"单点登录（OIDC / LDAP）",desc:"OIDC 与 LDAP 二选一或都停用；启用其中一种时，另一种会自动停用。",oidc:"OIDC 单点登录",ldap:"LDAP 目录认证",enabled:"启用此登录方式",name:"登录按钮显示名称",autoProvision:"首次登录自动创建本地用户",issuer:"签发者地址（Issuer）",clientId:"客户端标识（Client ID）",redirectUri:"回调地址（Redirect URI）",authEndpoint:"授权端点（留空自动发现）",tokenEndpoint:"令牌端点（留空自动发现）",jwksUri:"JWKS 地址（留空自动发现）",signingAlg:"ID Token 签名算法",clientSecret:"客户端密钥（只写不读）",ldapUrl:"LDAP 服务器地址",ldapUrlPlaceholder:"如 ldaps://ldap.internal.example.com:636",baseDn:"基础 DN（Base DN）",userDnTemplate:"用户 DN 模板",bindDn:"绑定账号 DN",bindPassword:"绑定密码（只写不读）",userFilter:"用户过滤条件",saved:"单点登录配置已保存"},security:{baseline:"平台安全基线",baselineDesc:"下面几项由平台内置，不能在这里关闭。",sshDisabled:"SSH 密码直连已禁用",logRedacted:"操作日志敏感字段自动脱敏",aesEnabled:"凭据加密密钥已就绪",aesMissing:"凭据加密密钥未配置",outboundTitle:"出站安全与日志脱敏",outboundStrict:"启用严格出站模式",outboundStrictHelp:"开启后，除已登记集成和下方白名单外的内网与外网目标一律拦截。",allowlist:"出站地址白名单（每行一条主机名、IP 或网段）",allowlistPlaceholder:`如 10.20.0.0/16
api.internal.example.com`,sensitiveWords:"日志敏感脱敏词（每行一个）",auditDays:"审计日志保留天数（合规下限 180 天）",authTitle:"登录与会话安全策略",enforceMfa:"强制平台管理员开启双因素认证",pwdExpiry:"密码有效期（天）",pwdNotice:"到期前提醒（天）",maxSessions:"单账号最大并发会话数",idleTimeout:"会话空闲超时（分钟）",absTimeout:"会话绝对有效期（小时）"},runtime:{siteTitle:"现场信息",siteName:"现场名称",siteNamePlaceholder:"如 华东生产现场",siteTimezone:"现场时区",siteTimezoneHelp:"定时任务默认按现场时区计算执行时间",runtimeTitle:"平台运行设置",externalUrl:"平台对外访问地址",externalUrlPlaceholder:"如 https://ops.example.com",manualUpload:"允许软件仓库手工上传制品包",paramArchive:"工程参数归档月数（0 为不自动归档）",timezone:"维护窗口时区",opLogDays:"历史操作日志保留天数",retentionTitle:"业务数据保留策略",auditDays:"审计日志保留天数（不少于 180 天）",execDays:"执行日志保留天数",gatewayDays:"接口调用记录保留天数",checkDays:"服务检查运行记录保留天数",webhookDays:"Webhook 投递记录保留天数",snapshotDays:"资产快照保留天数",notifDays:"站内通知保留天数",uploadTimeout:"未完成分片上传清理超时（小时）"}},upgrade:{currentTitle:"当前平台版本",currentBuild:"当前程序版本",schemaVersion:"数据库结构版本",currentDigest:"程序摘要",candidate:"离线升级候选包",candidateReady:e=>`检测到可用离线升级包：${e}`,checkNow:"重新检测",start:"开始升级",startTitle:e=>`启动平台升级至 ${e}？`,startBody:"启动升级将校验离线包并创建升级任务；确认安装后会替换平台二进制并短暂中断服务。",started:"升级任务已创建，请核对后确认安装",confirmInstall:"确认安装",confirmInstallTitle:e=>`确认安装平台升级包 ${e}？`,confirmInstallBody:"确认后将进入安装队列，升级器会替换程序并执行就绪检查。",confirmed:"已确认安装，正在排队推进",clear:"清理记录",clearTitle:e=>`清理升级记录 ${e}？`,clearBody:"仅隐藏已完成的升级记录，不影响平台当前版本和数据库结构。",cleared:"升级记录已清理",historyTitle:"升级历史",cols:{version:"目标版本",stage:"阶段",status:"状态",schema:"结构版本",createdAt:"发起时间",finishedAt:"结束时间",message:"说明",actions:"操作"},stages:{manualConfirm:"等待人工确认",install:"安装与切换",end:"已完成"},statuses:{waiting:"待确认",queued:"排队安装",running:"安装中",success:"成功",fail:"失败"},detailTitle:e=>`升级任务详情 · ${e}`,logsTitle:"阶段日志",noLogs:"暂无阶段日志",emptyHistory:"暂无平台升级记录",leftovers:{title:e=>`升级遗留待处理（${e} 项）`,desc:"以下事项来自历史版本升级迁移，需要人工核对或补充配置，处理完成后标记即可。",showResolved:"显示已处理",cols:{category:"分类",source:"来源",itemKey:"对象标识",reason:"待处理说明",recordedAt:"记录时间",status:"状态",actions:"操作"},categories:{iam_membership_conflict:"环境成员角色冲突",api_call_auth:"API 调用步骤待重配认证",legacy_builtin:"旧内置数据引用",kitting_format:"齐套记录格式不兼容",pending_account:"待激活历史账号",version_table_rename:"目标库版本表待改名",general:"其他迁移遗留"},unresolved:"待处理",resolved:"已处理",resolve:"标记已处理",resolveTitle:"标记升级遗留已处理",noteLabel:"处理说明",notePlaceholder:"记录处理方式或核对结论",resolvedMsg:"已标记为处理完成"}}},S={common:s,status:c,kinds:o,sheet:i,shell:r,showcase:l,home:m,delivery:u,release:g,apps:v,assets:y,config:h,ops:f,api:$,monitor:b,audit:k,admin:T,account:d,auth:p},w=`# Hand Infra OPS 用户手册

> 适用于 Hand Infra OPS（汉得基础架构运维平台，控制台简称“运维平台”）的最终用户与现场实施、运维、管理人员。本文与控制台“帮助 › 使用手册”（\`/console/help\`）共用同一份正文，支持在完全离线环境下查阅。

## 快速入门与通用操作

### 登录与首次改密

- **入口地址**：\`/login\`（浏览器访问平台根地址或任意受保护页面且未登录时会自动跳转到登录页）。
- **适用方式**：
  1. **本地账号登录**：输入平台管理员分配的“登录名”与“密码”，点击“登录”。
  2. **单点登录（OIDC / LDAP）**：当平台管理员已在“系统管理 › 集成配置 › 单点登录”启用对应方式时，登录页会展示“使用单点登录”（或自定义名称按钮）或“目录账号登录”切换入口。
- **双因素认证（MFA）**：
  - 若账号已开启双因素认证，密码校验通过后需输入验证器应用生成的 6 位验证码。
  - 若手机丢失或无法获取动态码，点击“使用恢复码”输入未曾使用过的一次性恢复码完成登录；每个恢复码仅可使用一次。
- **首次登录改密与密码过期**：
  - 使用平台管理员发放的 24 小时临时密码首次登录，或密码超过安全策略有效期时，系统会自动进入“设置新密码”或“密码已过期”界面，须先设置满足规则的新密码（不能与当前密码相同）才能进入控制台。
  - 保存新密码后，所有设备上的旧会话立即失效，需使用新密码重新登录。
- **常见阻塞与处理**：
  - **连续输错密码被锁定**：提示“尝试次数过多，请 15 分钟后再试”，等待 15 分钟自动解除或联系平台管理员在“用户管理”中解锁。
  - **临时密码已过期**：联系平台管理员在“用户管理”中执行“重设密码”获取新的临时密码。
  - **单点登录提示账号未开通或已停用**：联系平台管理员确认本地用户状态或单点登录自动建号策略。
  - **登录页左侧的动画**：可以暂停和重播；系统开启“减少动效”时只显示静止画面，不影响登录。

### 环境与平台范围

- **环境隔离**：除“系统管理”和“个人账号”外，所有业务功能均按环境严格隔离，页面地址形如 \`/console/env/{env}/...\`。不同环境的主机资产、配置、部署堆栈、交付工程、执行记录与审计日志互不干扰。
- **切换环境**：点击顶栏最左侧的环境名称打开环境切换面板，可按名称搜索并切换有权限访问的环境。切换后默认停留在当前业务列表页；若当前处于某个具体对象的详情页，切换后会自动返回对应列表页，避免跨环境误读。
- **平台级范围（全局）**：进入“系统管理”“个人账号”或“使用手册”时，顶栏环境按钮显示“全局”，表示当前操作属于平台级范围，不绑定单个业务环境。
- **生产环境防误操作**：
  - 类型设为“生产”的环境，顶栏顶边始终显示红色警示线并带有“生产”标识，用于视觉提醒；非生产环境与平台级页面不显示该警示线。
  - 在生产环境中执行交付部署、发布、重试、回滚、编排启动、堆栈执行、运维作业、删除上游等高影响操作时，确认框会要求**手动输入当前环境名称**方可继续，这是防误点保护机制，并非额外审批流程。
- **环境不可访问与零环境提示**：若当前账号尚未被加入任何环境，页面会提示“尚未分配环境”；若所在环境已被删除或权限被移除，页面会提示“此环境已不可访问”，点击“切换环境”可进入其他有权访问的环境。

### 导航、全局搜索与快捷键

- **左侧主导航**：
  - 控制台共有 **11 个一级菜单**、**45 个二级菜单**（其中“运维总览”和“审计日志”直接作为一级页面打开，其余 9 个分组展开二级页面，共 **47 个业务与管理页面**）。
  - 环境内业务菜单与平台级“系统管理”之间以分隔线区分。
  - 宽屏下可点击侧栏底部账号旁的按钮折叠或展开侧栏（偏好自动保存在本机浏览器）；中等屏幕默认折叠且可临时展开；窄屏收进左侧抽屉；手机端底部提供“总览 / 菜单 / 搜索 / 我的”固定导航栏。
  - 点击侧栏底部的账号可打开个人账号各页、退出登录，并在“外观”里选择浅色、深色或跟随系统（保存在本机浏览器）。
- **全局搜索（\`Ctrl / ⌘ + K\`）**：
  - 按快捷键或点击顶栏搜索框打开搜索面板，支持按**现行菜单名称**及**历史旧名称**（如输入“拨测”可定位“服务检查”，输入“主机组”可定位“动态分组”，输入“参数组”可定位“配置中心”，输入“上游”可定位“上游服务”）即时检索。
  - 搜索面板记录当前账号在当前环境下的**最近访问**（最多 5 条），仅显示当前账号有权进入且已启用的页面。
- **页头帮助菜单**：点击顶栏右侧帮助图标（\`?\`）可打开：
  - **使用手册**：在同源新标签页打开 \`/console/help\`，离线阅读本手册完整内容，支持目录分组定位与关键词检索。
  - **键盘快捷键**：查看全局与编辑器快捷键清单。
  - **改了什么**：查看导航分组与旧名称对照说明。
  - **版本信息**：查看当前平台版本号与构建时间。
- **常用快捷键**：

| 快捷键 | 适用位置与作用 |
|---|---|
| \`Ctrl / ⌘ + K\` | 打开全局搜索面板（光标在输入框内时不触发） |
| \`Esc\` | 关闭当前最上层的弹窗、抽屉或下拉菜单，并将焦点退回触发按钮 |
| \`Ctrl / ⌘ + S\` | 在部署模板编排器与代码/配置编辑器中保存当前内容 |
| \`Ctrl / ⌘ + F\` | 在代码编辑器和执行日志视图内查找文本 |
| \`Alt + ↑ / ↓\` | 在模板步骤编排器中上下移动选中的步骤 |
| \`↑ ↓ ← →\` | 在菜单、树形目录、列表框与单选分段控件中移动焦点 |

### 权限级别说明

平台采用简化的四级权限模型（不设自定义角色、用户组、服务账号或审批流）：

| 权限级别 | 归属范围 | 典型能力与可见菜单差异 |
|---|---|---|
| **平台管理员** | 平台级 | 拥有全部“系统管理”菜单权限（环境、用户、全平台令牌、菜单、集成、操作日志、平台升级），同时拥有全部环境的管理权限与产品版本引入权限 |
| **管理** | 环境级 | 可查看并操作该环境全部业务功能，且专享环境设置与成员管理、**审计日志查看**、查看加密工程参数/配置项明文、执行账号维护、执行节点管理（凭据/脚本密钥轮换、Agent 维护、节点间连通、本地服务、停用）、Salt 通道配置、上游服务维护、资产模型维护、区域规则维护 |
| **实施** | 环境级 | 可查看并执行交付工程、发布记录、编排流程、定时任务、部署模板/运行分组/组件模板/部署堆栈、主机维护与使用登记、配置项/配置文件/基础数据/数据字典维护、**文件分发 / 文件收集 / 命令执行**、脚本/软件仓库、接口规则与路由、服务检查与告警处置 |
| **只读** | 环境级 | 可查看环境内业务列表与详情，不能发起修改或执行；侧栏自动隐藏仅实施级可见的“文件分发 / 文件收集 / 命令执行”以及仅管理级可见的“审计日志” |

- **实时权限同步**：管理员调整账号级别、移除环境成员或停用账号后，前端在路由切换、环境切换或窗口切回时会自动同步最新权限；失权页面会即时切换为无权限或不可访问状态，不保留旧账号缓存数据。
- **菜单可见性原则**：“系统管理 › 菜单管理”只控制显示名称、启用状态与排序，不会向无权账号放宽访问权限。

### 个人账号

- **入口**：点击顶栏最右侧的个人姓名/账号菜单，可直接进入四个分区，或点击“退出登录”结束当前会话。
- **四个分区**：
  1. **基本资料**（\`/account/profile\`）：查看个人姓名、登录名、账号来源（本地账号或单点登录）、平台角色（平台管理员或环境成员）以及已加入的环境列表与对应环境级别。
  2. **安全**（\`/account/security\`）：
     - **修改密码**：输入当前密码与两次新密码并点击“保存新密码”。保存后所有设备上的会话立即退出，需用新密码重新登录。密码快到期时顶部会显示剩余天数提醒。
     - **双因素认证**：点击“开启双因素认证”，使用验证器应用扫描或手动录入密钥后输入 6 位验证码完成绑定；绑定成功后系统仅显示一次**恢复码**，请立即下载或抄写妥善保存。停用双因素认证需输入当前密码与验证码（或恢复码）。
  3. **登录设备**（\`/account/sessions\`）：查看当前账号在各浏览器/终端的活跃会话（设备、来源地址、登录时间、最近活动、到期时间），可搜索筛选、单独点击“退出”踢出某台设备，或点击“退出其他全部设备”一键下线除当前设备外的全部会话。
  4. **访问令牌**（\`/account/tokens\`）：
     - 用于自动化脚本或外部程序调用平台接口，令牌完全继承本人权限。
     - 点击“新建令牌”，填写用途名称与有效期（最长 365 天），创建后令牌明文仅显示一次，需立即复制保存并确认关闭。
     - 令牌丢失或不再使用时点击“吊销”，吊销后立即失效且不可恢复。

---

## 典型场景：从纳管主机到交付部署、验证与回滚

以下以一个典型的现场交付闭环（假设目标环境为“预发布环境”，部署目标标识为 \`staging\`，目标主机 \`app-01\` 地址 \`10.20.1.11\`，产品 \`sample-erp\` 从 \`1.0.0\` 全量部署后升级至 \`1.0.1\` 并演示回滚）为例，串联平台核心操作路径。

### 第一步：准备环境与基础集成（平台管理员）

1. 进入**系统管理 › 集成配置**，依次配置并点击“测试连接”确认通过：
   - **对象存储**：填写对象存储端点、默认桶名称与访问凭据（推荐使用 SigV4 签名）。
   - **镜像仓库**：若包含容器服务，填写仓库地址、命名空间与认证凭据。
   - **交付存储**：确认齐套来源桶与模板目标目录。
   - **安全策略**与**运行与保留**：核对出站地址白名单与现场时区（例如 \`Asia/Shanghai\`）。
2. 进入**系统管理 › 环境管理**，点击“新建环境”创建“预发布环境”（类型选“预发布”），进入详情依次完成：
   - **成员**：点击“添加成员”，为实施人员分配“实施”级别、为环境负责人分配“管理”级别。
   - **部署目标**：新建部署目标（名称如“预发布集群”，标识 \`staging\`）。
   - **容器集群 / 数据库连接**（按需）：若涉及容器服务或数据库脚本步骤，在对应分区登记集群或数据库连接并测试连通。
3. 切换到“预发布环境”，进入**配置管理 › 基础数据**，建立“企业 › 区域 › 安全域”层级树（主机资产和区域规则会直接引用）。

### 第二步：添加主机并接入执行节点（管理 / 实施）

1. 进入**资产管理 › 主机资产**，点击“添加主机”，填写主机名 \`app-01\`、IP \`10.20.1.11\`、生命周期“使用中”及所属区域/安全域。
2. 点击页面工具栏“接入主机”（需环境“管理”级别）：
   - 第 1 步填写主机名 \`app-01\`、主机 IP \`10.20.1.11\`、部署目标 \`staging\`，点击“生成接入凭证”。
   - 第 2 步立即下载或保存一次性凭证文件 \`enroll-ticket.json\` 与 \`hiops-agent\` 程序（凭证仅显示这一次，超时前有效）。
   - 在目标主机 \`10.20.1.11\` 的私有目录放置程序与凭证文件，执行页面给出的接入命令；接入成功后删除凭证文件。
3. 进入**资产管理 › 执行节点**，确认 \`app-01\` 状态显示“在线”（2 分钟内有心跳）；可点击工具栏“巡检 › 开始巡检”一键核验全环境执行通道状态。
4. 若脚本需要特定系统用户执行，进入**运维作业 › 执行账号**（管理级别），登记目标主机上真实存在的系统账号（如 \`appuser\`）。

### 第三步：引入产品版本并核对差异（平台管理员引入，环境成员查看）

1. 进入**交付管理 › 产品版本**，点击“引入版本”（需平台管理员）：
   - 选择“对象存储路径”，输入相对交付存储根目录的清单路径（例如 \`1.0.0/sample-erp/manifest-v2.json\`）；若版本已签名，可填写 Ed25519 公钥校验签名。
   - 点击“开始引入”，版本校验通过后入库且不可修改，版本附带的脚本会自动登记到脚本仓库。
2. 点开 \`1.0.0\` 版本详情，核对以下页签：
   - **服务与依赖**：确认各服务所属层级（M1 基础服务、M2 核心业务服务、M3 外围服务）、层内依赖与部署形态。
   - **参数定义 / 脚本 / 制品**：核对必填参数清单、登记脚本与制品摘要。
3. 后续需要补丁升级到 \`1.0.1\` 时，同样先引入 \`1.0.1\`，在 \`1.0.1\` 详情切换到**版本差异**页签，选择对比版本 \`1.0.0\`，按“从对比版本到当前版本”的方向核对服务、制品、登记脚本和参数定义的新增、变更与移除。

### 第四步：配置部署规划与工程参数（实施 / 管理）

1. 进入**交付管理 › 工程参数**，在顶部选择产品版本 \`1.0.0\`：
   - **部署规划**：逐服务点击“编辑规划”，为每个服务指定目标主机（如 \`app-01\`）或动态分组、实例数、端口与工作目录并保存。
   - **环境参数 / 服务参数**：填写版本定义的必填参数；若某版本参数尚未保存但本环境自定义参数中有同名非敏感参数，系统会标为“预填，未保存”，核对后点击“修改”保存即可生效；加密参数仅写不读。
   - **规格参数 / 证书**：按需核对容器或服务规格，并登记将要使用的 TLS 证书及有效期。
2. 如版本包含容器服务，进入**配置管理 › 配置文件**切换到“容器清单”，审核版本带来的基线提议，点击“采用修订”或“忽略提议”，并可用“渲染预览”在不触碰集群的情况下校验 \`\${参数名}\` 替换结果与渲染摘要。

### 第五步：发起全量部署交付工程、预检与验收（实施 / 管理）

1. 进入**交付管理 › 交付工程**，点击“新建工程”：
   - 填写工程名称（如 \`预发布-sample-erp-1.0.0 全量部署\`），场景选“全量部署”，目标版本选 \`1.0.0\`，点击“创建工程”。
2. 按工程左侧步骤树依次推进（每步满足门控后进入下一步）：
   - **场景确认**：核对需要部署的应用服务（支持全选或按层勾选），点击“保存选择”进入下一步。
   - **部署前准备**：依次核对制品登记/搬运、脚本登记、部署规划与参数完整性。
   - **部署前检查**：先点击“生成计划”，预览各服务按 M1 → M2 → M3 的执行顺序与版本变化；随后点击“执行检查”，逐主机检查节点在线、执行通道、脚本登记、参数、证书、数据库连接、对象存储与容器清单。若存在不通过项，先修复后点击“重新检查”；仅证书、数据库连通、端口三类允许按实际依据逐项“豁免”（需填写理由，记入审计）。
   - **分层部署与调测**：点击“开始执行”（计划与参数快照同步冻结，生产环境需输入环境名确认）。M1、M2 层按依赖串行执行，任一失败即停；M3 层并行执行，仅跳过受失败上游影响的下游服务。部署完成后点击“执行调测”，按服务目录中的检查项逐项验证。
   - **验收**：所有计划项与调测项通过（或已写理由豁免）后点击“验收”，生成不可变验收报告，可导出 JSON / 工作簿 / PDF 并点击“记录签收”归档签收人信息。验收记录同步进入**交付管理 › 交付台账**，各服务实例版本写入**交付管理 › 服务目录 › 现网实例**。

### 第六步：日常验证、监控与异常处置

1. **周期巡检与服务检查**：进入**监控告警 › 服务检查**，对已配置检查项点击“试运行”确认健康；连续失败达到阈值时会自动在**监控告警 › 告警事件**生成事件，值班人员点击“接手”填写处置说明，恢复或排障后“关闭”。
2. **统一查日志与处理待核对项**：所有交付工程、堆栈、发布、编排与运维作业都会汇总到**运维作业 › 执行记录**。若因网络抖动出现“待核对”状态，**切勿盲目重复下发**：先点击“核对状态”向节点拉取真实回执；确认节点已成功时可按依据点击“人工确认为成功”，确需重跑时再“人工标记放弃”并点击“重试失败项”。

### 第七步：版本升级与回滚

- **补丁升级**：引入 \`1.0.1\` 后新建场景为“补丁升级”的交付工程，系统会基于现网台账仅对版本有变化的服务生成升级计划，按依赖顺序升级并调测验收。
- **交付工程回滚**：
  1. 在**交付管理 › 交付工程**点击“新建工程”，场景选择“回滚”（无需选目标版本）。
  2. 在“场景确认”步骤核对各服务实例当前的现网版本及默认回滚目标（现网台账中的上一版本），点击“生成计划”并完成“回滚前检查”。
  3. 点击“开始执行”，系统按倒序（M3 → M2 → M1，依赖反序）将服务实例恢复至上一版本，再执行服务调测与验收。
- **单次应用发布回滚**：若通过**发布管理 › 发布记录**发起过独立软件包发布，可在该发布记录上点击“回滚”，创建回滚任务将目标节点恢复到上一版本。
- **重要边界**：**平台回滚不会自动回退数据库结构或业务数据**。涉及数据库变更的回滚，预览计划时会明确列出不自动回退的数据库清单，须按现场数据库回退预案另行处理。

---

## 运维总览

### 运维总览

- **菜单路径与所需权限**：\`/console/env/{env}/home\`；任何具有本环境任意只读及以上权限的成员均可进入（只读成员看到“需要关注”，有写权限成员看到“待我处理”）。
- **适用场景与前置条件**：进入某个环境后的默认首页，用于快速掌握当前环境的在途交付、待处置事项、近期执行稳定性与主机健康全貌。
- **核心操作步骤**：
  1. 查看顶部 4 项关键统计：进行中的工程、待我处理（或需要关注）、近 7 天失败执行（含较前 7 天增减对比）、异常主机（失联与告警计数）。
  2. 在“待我处理 / 需要关注”卡片中，直接点击对应事项的“去处理”或“查看”，快速跳转至待确认容器清单、待确认下线项、异常执行、失败预检或开放告警。
  3. 在“最近的工程”卡片查看最新工程状态，点击“新建工程”快速发起交付，或点击“查看全部”进入工程列表。
  4. 在“近 14 天执行次数”趋势图观察总执行与成功趋势；在“节点健康”蜂窝图中按业务/模块查看节点状态（绿正常、黄告警、红失联、白未接入），点击任意蜂窝格子直达该主机详情。
- **期望结果与成功判断**：统计数字、待处理队列与节点蜂窝正常加载，点击任意卡片入口均可定位到对应详情页。
- **常见阻塞与排查处理**：
  - **节点健康为空**：本环境尚未登记主机，点击卡片内的“添加主机”进入主机资产页面纳管。
  - **点击待处理事项提示“事项状态或权限已变化”**：说明该事项已被他人处理或权限变更，页面会自动刷新最新列表。

---

## 交付管理

### 交付工程

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/projects\`；查看需“只读”，新建、规划、执行、重试、豁免、停止、验收、放弃需“实施”及以上（生产环境执行需输入环境名确认）。
- **适用场景与前置条件**：按标准向导将产品版本以“全量部署 / 补丁升级 / 规格扩容 / 服务调测 / 回滚”五种场景落地到当前环境。前置条件：已引入可用产品版本（回滚场景需现网台账存在上一版本）、已纳管主机并配置部署规划与必填参数。
- **核心操作步骤**：
  1. 列表页支持按工程名称/版本搜索、按场景与状态筛选；点击“新建工程”选择场景与目标版本（系统会校验升级来源版本是否匹配现网版本）。
  2. 进入工程详情后，按左侧步骤树逐步操作：“场景确认”保存服务清单 → 准备步骤核对制品/脚本/参数 → “生成计划”并“执行检查” → “开始执行”（可调整整体超时上限 60–86400 秒、分批大小、最大并发与失败容错比例）→ “执行调测” → “验收”。
  3. 遇到执行中断或单服务失败时，可查看日志和“尝试历史”，按需执行“停止执行”“重试失败项”（可选择沿用冻结参数快照或勾选“使用最新现场参数重新生成快照”）、“重新规划”、“跳过”（含下游依赖警告提示）、“豁免”或“放弃工程”。
  4. 若版本移除了旧服务且无卸载脚本，手工在主机下线后点击“确认已下线”同步清理现网台账。
  5. 验收完成后，在验收页或列表操作列点击“验收报告”，支持导出 JSON / 工作簿 / PDF 并填写签收信息。
- **期望结果与成功判断**：所有计划项成功或合规豁免、调测通过，工程状态变为“已验收”，验收报告与交付台账自动落盘且不可篡改。
- **常见阻塞与排查处理**：
  - **“下一步”置灰或门控拦截**：检查当前步骤是否存在未通过的检查项、缺失参数或未处理的待核对项；提示原因会直接显示在步骤顶部或卡片脚部。
  - **待确认容器清单提议提示**：未处理的容器清单版本基线提议会显示警告提醒，建议前往“配置管理 › 配置文件 › 容器清单”确认采用或忽略，避免预期外配置偏差。
  - **存在待核对计划项无法重试**：先对“待核对”项执行“核对状态”，或按现场核实结果执行“确认成功”或“放弃处理”，解除待核对后再重试。
  - **停止执行报错**：当取消指令未能成功送达执行内核时，系统会显式报错提示，请刷新核对节点真实状态后再次操作。

### 交付台账

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/ledger\`；查看与导出需“只读”及以上。
- **适用场景与前置条件**：集中回溯本环境或本实例全部环境已验收的交付工程记录与签收状态，便于审计报送与交付复盘。前置条件：至少有一个交付工程完成验收。
- **核心操作步骤**：
  1. 在工具栏切换范围（“本环境”或“全部环境”），或按产品名称、版本号搜索过滤。
  2. 查看每条交付记录的产品、版本、场景、关联工程、验收人、验收时间、报告摘要与签收状态。
  3. 点击关联工程进入详情，查看完整不可变验收报告或导出归档。
- **期望结果与成功判断**：已验收的工程准确出现在台账中，签收人与签收时间与工程验收页保持一致。
- **常见阻塞与排查处理**：
  - **刚执行的工程未出现在台账**：仅状态为“已验收”的工程进入交付台账；请回到“交付工程”确认是否已完成最后一步“验收”。

### 产品版本

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/versions\`；查看与对比需“只读”及以上，**“引入版本”需平台管理员**。
- **适用场景与前置条件**：管理平台级不可变的产品交付版本清单（一个现场实例内多环境共享），作为交付工程、部署规划和服务目录的唯一模型来源。前置条件：版本清单与制品包已按交付清单格式规范（源码仓库 \`docs/交付清单格式.md\`）放至交付存储。
- **核心操作步骤**：
  1. 平台管理员点击“引入版本”，填写相对交付存储根目录的清单路径（如 \`1.0.0/sample-erp/manifest-v2.json\`），按需填写 Ed25519 公钥并勾选“必须带有效签名”，点击“开始引入”。
  2. 点击任意版本进入详情，上方查看**本环境部署情况**（已部署服务数/总服务数与当前状态），下方切换 5 个页签：
     - **服务与依赖**：查看层级（M1/M2/M3）、层内依赖、部署形态与模板。
     - **参数定义**：查看环境参数与服务参数的类型、必填性与缺省值。
     - **脚本**：查看版本自带脚本及其在本环境的登记状态与摘要。
     - **制品**：查看软件包、镜像、SQL 与容器清单文件的摘要、大小及搬运状态。
     - **版本差异**：选择另一个对比版本，按“从对比版本到当前版本”的方向逐类查看服务、制品、登记脚本和参数定义的新增、变更与移除。
- **期望结果与成功判断**：引入后版本出现在列表中且标记签名状态；引入后版本内容锁定不可修改，可在新建交付工程时选中。
- **常见阻塞与排查处理**：
  - **看不到“引入版本”按钮或提示无权限**：引入产品版本属于平台级操作，需联系平台管理员执行。
  - **引入失败报依赖环或跨层依赖**：清单中服务依赖指向了更晚层级或存在循环依赖，请按错误提示修正版本清单后重新引入。
  - **平台不支持直接上传版本包**：请先将制品包与清单文件上传到交付存储或对象存储，再按路径引入。

### 工程参数

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/params\`；查看需“只读”，修改规划/参数/规格/证书需“实施”及以上，**查看加密参数明文需“管理”级别**。
- **适用场景与前置条件**：维护当前环境的部署规划（服务到主机的映射）、交付工程使用的版本参数、部署模板与堆栈使用的环境自定义参数、服务规格与 TLS 证书，并全程记录参数变更历史。前置条件：版本库已有可用产品版本（可在顶部切换版本）。
- **核心操作步骤**：
  1. 在页面顶部选择要维护的产品版本，按 6 个页签分别配置：
     - **部署规划**：按服务点击“编辑规划”，配置目标主机（或动态分组）、实例数、端口与工作目录；顶部会提示“未规划”服务数量。
     - **环境参数 / 服务参数**：上方展示当前产品版本声明的参数（交付工程使用），下方展示本环境自定义参数（部署模板与堆栈使用）。当版本参数尚未保存且下方存在同名非敏感参数时，系统会显示“预填，未保存”，点击“修改”保存后才正式生效；加密参数可勾选“加密保存”，编辑时留空表示不修改原值，环境管理员可点击“查看明文”。
     - **规格参数**：按服务配置 CPU/内存的申请值与限制值，并与现网运行中规格并排对比（差异项高亮标注）。
     - **证书**：点击“登记证书”，录入证书名称、所属服务、主题与有效期，系统自动标记“有效 / 即将到期 / 已过期”。
     - **参数历史**：按时间顺序追溯所有部署规划、环境/服务/规格参数的新增、修改、删除记录及变更前后值。
- **期望结果与成功判断**：所有服务均完成规划且无红色校验错误，交付工程中的“部署规划与参数”核对提示“部署规划和参数都已就绪”。
- **常见阻塞与排查处理**：
  - **页面提示“没有可用的产品版本”**：先请平台管理员在“产品版本”中引入版本。
  - **修改了下方自定义参数，但交付工程仍提示缺少参数**：版本参数与自定义参数分属不同用途，需在上方版本参数区确认保存“预填，未保存”的值。

### 制品规则

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/artifact-rules\`；查看需“只读”，新建/编辑/删除规则组与规则需“实施”及以上。
- **适用场景与前置条件**：定义齐套清单中各类制品（容器镜像、基础镜像、交付清单、部署模板、部署包等）如何映射到对象存储路径和镜像仓库路径，以及路径模板中的变量替换规则。
- **核心操作步骤**：
  1. 在左栏“制品规则组”中搜索选择已有规则组，或点击“新建规则组”创建分组。
  2. 在右栏点击“新建规则”或编辑已有规则，填写规则名称、对象存储路径规则、镜像仓库路径规则。
  3. 按需在“替换变量”区点击“添加变量”，配置变量名（如 \`deploy_version\`）、映射字段、可选取值规则（如 \`/,0\`）与来源范围。
- **期望结果与成功判断**：规则保存后无“有未配置的变量”警告，交付工程搬运制品时可正确解析对象存储与镜像仓库路径。
- **常见阻塞与排查处理**：
  - **提示“有未配置的变量”**：路径模板中引用了某个占位变量但未在替换变量列表中声明，按提示补齐对应变量项或修正路径占位名。

### 服务目录

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/service-catalog\`；查看需“只读”，配置检查项、确认现网记录、推断与漂移检查需“实施”及以上。
- **适用场景与前置条件**：按产品版本查看本环境所有服务的标准元数据、启动时控、调测检查项及**现网实例台账**（记录每个服务在各主机或工作负载实际运行的版本、上一版本与最近检查状态）。
- **核心操作步骤**：
  1. 在左栏选择产品版本并搜索选中目标服务。
  2. 在右侧依次切换 5 个页签：
     - **基本 / 层级与依赖 / 部署形态**：核对服务应用标识、层级、依赖、模板、默认实例数、部署超时、失败策略与启动时控。
     - **检查项**：查看或维护该服务的调测检查项（HTTP、TCP、进程、登记脚本、工作负载）及平台侧/节点侧执行位置。
     - **现网实例**：查看现网运行记录（来源分为“已核实 / 推断 / 已核对”）。对首次建账环境可点击“从历史记录推断”生成初始推断记录，人工核实后点击“确认”；当实例出现“台账外有操作”标记（如经运维作业或堆栈命令变更）时，核对实际版本后点击“已核对”；可运行“漂移检查”或“容器漂移检查”，容器服务还可点击“读集群规格”只读比对集群当前副本数、镜像及 CPU/内存与台账是否一致。
- **期望结果与成功判断**：现网实例准确反映实际版本与上一版本，无未核实的漂移或台账外操作，后续补丁升级与回滚工程可准确生成计划。
- **常见阻塞与排查处理**：
  - **交付工程调测显示“待配置”**：说明该服务在服务目录中尚未配置检查项，可从工程页直接点击“去服务目录配置”补齐。
  - **回滚工程提示“没有可回滚的上一个版本”**：该实例尚未经历过成功升级，或历史推断记录缺少上一版本信息。

---

## 发布管理

### 发布记录

- **菜单路径与所需权限**：\`/console/env/{env}/release/releases\`；查看需“只读”，新建发布、重试、回滚、终止需“实施”及以上（生产环境需输入环境名确认）。
- **适用场景与前置条件**：直接向一组在线 Go Agent 执行节点下发软件仓库中的软件包及配置文件，控制并发下载与安装节奏。前置条件：已在“软件仓库”上传软件包、目标主机已接入在线 Go Agent，首次发布须在“配置文件”中备好配置。
- **核心操作步骤**：
  1. 点击“新建发布”，填写应用标识、目标部署标识、选择软件包制品、配置文件与配置版本（非首次发布留空配置文件时沿用上次成功配置）、选择目标执行节点，并可设置最大并发下载节点数与最大并发安装节点数，点击“发起发布”。
  2. 点击发布名称进入详情页，实时查看发布进度、各节点执行状态/尝试次数与发布事件日志。
  3. 同一节点队列中，尚未到达重试时间或受发布并发上限限制的任务不会阻塞其他应用的发布领取；同一应用的发布仍按入队顺序依次执行，单节点同一时刻只运行一个发布任务。
  4. 异常处置：执行中可点击“终止”；部分节点失败或取消时点击“重试”并勾选需要重发的失败/已取消节点；需要退回上一版本时点击“回滚”生成回滚发布任务。
- **期望结果与成功判断**：所有目标节点状态转为“成功”，主机详情的“软件与服务”显示新版本。
- **常见阻塞与排查处理**：
  - **节点长时间处于“排队中”**：检查目标节点 Go Agent 是否在线（2 分钟内有心跳）、软件包格式是否与节点系统匹配，或该节点是否正忙于上一发布。
  - **节点显示“结果待核对”**：节点上报中断导致结果不确定，切勿盲目并发重复发布，请核实主机实际软件状态后再决定重试或回滚。

### 变更管理

- **菜单路径与所需权限**：\`/console/env/{env}/release/changes\`；查看需“只读”及以上。
- **适用场景与前置条件**：**只读查询历史分批发布变更记录**。平台已取消复杂的变更单审批流程，页面不再提供新建或审批入口；所有新的应用发布请使用“发布记录”，成套产品部署与升级请使用“交付工程”。
- **核心操作步骤**：
  1. 在列表中按变更名称或应用搜索历史变更记录，查看部署目标、批次进度、状态、发起人与创建时间。
  2. 点击“查看”或变更名称进入详情页，查看“发布批次”（可点击“查看发布”跳往关联发布记录）与“操作记录”。
- **期望结果与成功判断**：可完整回溯历史变更单的批次明细与操作记录，保障历史审计可查。
- **常见阻塞与排查处理**：
  - **列表为空或找不到新建按钮**：属于正常设计行为；新发布任务请前往“发布管理 › 发布记录”或“交付管理 › 交付工程”发起。

### 编排流程

- **菜单路径与所需权限**：\`/console/env/{env}/release/workflows\`；查看需“只读”，新建/修订模板、启动、通过/拒绝人工确认点、重试/续跑、终止需“实施”及以上（生产环境启动或推进需输入环境名确认）。
- **适用场景与前置条件**：将多个“应用发布”“交付工程计划”和“人工确认点”按依赖关系组织为有向无环图（DAG），按依赖自动推进执行。
- **核心操作步骤**：
  1. 列表页统一展示编排模板及其最新修订、步骤数和最近运行状态；点击“新建编排模板”（或对已有模板点击“新建修订”）添加步骤，指定步骤标识、步骤类型（应用发布 / 交付工程计划 / 人工确认点）和前置步骤。
  2. 点击“启动运行”选择模板修订直接启动，或点击“带参数启动”仅对本次运行覆盖特定参数（不改模板本身）。
  3. 点击运行记录的开始时间进入运行详情页，实时查看各步骤状态与运行事件日志；遇到“人工确认点”等待确认时，核对无误后点击通过或拒绝并填写依据。
  4. **失败恢复**：运行详情页提供“重试失败步骤”与“从失败处续跑”两个入口，底层已统一合并为重试动作（运行事件记为 \`retry\`，环境审计记为 \`workflow.retry\`），会自动从失败步骤继续推进；运行中如关联的交付工程步骤失败，编排步骤会保持等待，待工程人工处理或重试完成后继续衔接；也可点击“终止运行”中止流程。
- **期望结果与成功判断**：编排所有步骤依次到达“成功”，运行状态转为“成功”，事件日志完整记录每步推进时间与操作人。
- **常见阻塞与排查处理**：
  - **保存模板报“步骤依赖存在循环”**：检查各步骤的“前置步骤”连线，消除环形依赖后再保存。
  - **保存新模板提示“不能再加变更步骤”**：变更单已转为只读历史，新编排模板不再接受变更步骤，请改用“人工确认点”配合“应用发布”或“交付工程计划”（此前已保存的旧模板仍可照常查看和运行）。

### 定时任务

- **菜单路径与所需权限**：\`/console/env/{env}/release/schedules\`；查看需“只读”，新建、修改、暂停、恢复、取消、立即执行与重放需“实施”及以上。
- **适用场景与前置条件**：按指定时区和频次（执行一次 / 每日执行 / 每周执行）自动触发已保存的编排模板。前置条件：已创建至少一个不包含旧变更步骤的编排模板。
- **核心操作步骤**：
  1. 点击“新建定时任务”，填写任务名称、选择编排模板、调度频次（一次 / 每日 / 每周及执行日）、计划时区（默认读取现场时区）、首次执行当地时间（须晚于所选时区当前时间）以及错过窗口策略（“跳过错过窗口”或“补跑最近一次”）。
  2. 列表页显示按现场时区换算的“下次执行（现场时间）”与状态；支持随时点击“修改”（按新设置建立同名计划，历史触发记录保留）、“暂停”、“恢复”、“立即执行”或“取消任务”（取消后不再触发且不可恢复，任务名称可复用）。
  3. 点击“触发记录”查看每次定时或手动触发的结果（已启动 / 已跳过 / 已阻断）及关联编排运行，对受阻或跳过窗口可按需点击“重放”。
- **期望结果与成功判断**：任务状态为“启用中”，到达计划时间后触发记录显示“已启动”并生成对应的编排运行记录。
- **常见阻塞与排查处理**：
  - **创建时提示“首次执行时间须晚于当前时间”**：核对所选计划时区与填写的当地时间是否早于当前时刻。
  - **无法选中某旧编排模板**：包含已退役旧变更步骤的模板不允许绑定定时任务，请新建不含变更步骤的模板修订。

---

## 应用部署

### 部署模板

- **菜单路径与所需权限**：\`/console/env/{env}/apps/templates\`；查看与导出需“只读”，新建、编辑、另存为、导入、保存堆栈运维需“实施”及以上。
- **适用场景与前置条件**：编排可重复执行的标准化应用部署步骤、声明部署参数，并配置日常堆栈运维命令与状态检查项。
- **核心操作步骤**：
  1. 列表页区分“产品版本只读”模板与“环境本地”模板。产品版本带来的模板不可直接修改，点击“另存为”可复制为可编辑的环境本地模板；也支持“导入模板”（\`.json\`）与“导出”。
  2. 点击“新建模板”或“编辑”，在编辑器中维护 4 个页签：
     - **基础信息**：查看模板概况、待配置步骤提醒，填写名称、版本号与说明。
     - **部署步骤**：从“添加步骤”步骤库选择步骤类型（涵盖流程控制、主机操作、配置变更、数据库、容器服务、外部接口等），或点击“从组件插入”复用组件模板；使用 \`Alt + ↑ / ↓\` 或按钮调整步骤顺序并设置前置步骤。右侧配置具体参数与“失败与重试策略”：除失败重试次数、重试间隔、单步超时和失败后行为外，**主机上执行的步骤支持设置“每批主机数”（0 不分批）、“最大并发主机数”（0 不限）、“失败容忍比例（%）”与超过容忍比例后是否“取消其余主机”（默认勾选）**（内置主机操作不可设容忍比例，该项自动置灰）。
     - **模板参数**：逐条添加或点击“批量粘贴”（\`键=默认值\`）声明文本、主机、开关、数字、密文五类参数。
     - **堆栈运维**：先保存模板后，绑定已登记脚本作为常用运维命令，并配置 HTTP / TCP / 进程 / 脚本状态检查项。
  3. 点击“保存模板”（或按 \`Ctrl / ⌘ + S\`），列表行直接点击“部署”即可带入该模板发起堆栈部署。
- **期望结果与成功判断**：模板保存无循环依赖报错；若存在标注“待配置”的步骤，按提示补齐对应集成（如数据库连接、容器集群或接口调用规则）后即可顺利部署。
- **常见阻塞与排查处理**：
  - **提示“步骤缺执行条件，可以先编排”**：允许先保存模板草稿，但真正创建堆栈部署前必须点击提示中的“去配置”补齐缺少的环境依赖，否则部署预检会拦截。
  - **无法修改产品版本模板**：产品版本模板为只读契约，请使用“另存为”生成环境本地副本后再修改。

### 运行分组

- **菜单路径与所需权限**：\`/console/env/{env}/apps/run-groups\`；查看需“只读”，新建、编辑、另存为新版本、启动执行与删除需“实施”及以上（生产环境启动需输入环境名确认）。
- **适用场景与前置条件**：将多个部署模板按依赖关系组合为一个运行分组，一次启动按拓扑顺序编排多个服务的部署堆栈。前置条件：已存在至少一个部署模板。
- **核心操作步骤**：
  1. 点击“新建运行组”，填写运行组名称与说明，逐个“添加成员”，指定成员标识、部署模板、模板版本及前置成员依赖，保存创建。
  2. 编辑已有运行组时，可直接覆盖当前版本，或使用“另存为新版本”保留历史版本；点击“版本”可查看历史版本成员与部署次数（启动执行时可选任意历史版本）。
  3. 点击“启动执行”，填写堆栈名称、服务名称、选择运行组版本并填写合并后的运行参数（各成员同名参数只需填一次），确认启动。
  4. 不再需要时点击“删除”（软删除，保留历史记录且不影响已创建的堆栈，名称可复用）。
- **期望结果与成功判断**：运行组启动后在“部署堆栈”列表生成“运行组堆栈”记录，各成员按依赖依次推进。
- **常见阻塞与排查处理**：
  - **启动前提示“参数在成员模板里类型不一致，不能启动”**：两个成员模板声明了同名但类型不同的参数（例如文本与数字冲突），请先到“部署模板”统一参数类型后再启动。
  - **保存报成员依赖循环**：调整成员的前置成员配置，消除环路。

### 组件模板

- **菜单路径与所需权限**：\`/console/env/{env}/apps/components\`；查看与导出需“只读”，新建、编辑、复制、导入、停用与删除需“实施”及以上。
- **适用场景与前置条件**：将多个模板中反复出现的标准步骤组合沉淀为可复用组件（支持版本计数与分组管理），供部署模板一键插入复用。
- **核心操作步骤**：
  1. 点击“新建组件”，填写组件名称、唯一组件编码、分组与说明，从步骤库添加步骤并设置组内依赖（组件内部不允许嵌套插入组件）。
  2. 支持对已有组件执行“编辑”（保存后版本号递增）、“复制组件”（另存为独立新组件）、“导入组件”与“导出”。
  3. 停用组件后不能再插入新模板，已插入到部署模板中的步骤早已作为独立副本脱钩，不受组件修改、停用或删除影响；删除为软删除，名称和编码可复用。
- **期望结果与成功判断**：组件保存后可在部署模板编辑器的“从组件插入”弹窗中被选中，并可选择追加末尾或插入到指定步骤之后。
- **常见阻塞与排查处理**：
  - **保存提示“组件已变更，当前草稿已保留”**：说明有他人在编辑期间更新了组件，请点击“查看最新版本”核对差异后再保存，避免覆盖他人改动。

### 部署堆栈

- **菜单路径与所需权限**：\`/console/env/{env}/apps/stacks\`；查看需“只读”，新建堆栈、再次部署、重试、继续执行、核对结果、终止与执行堆栈运维命令需“实施”及以上（生产环境需输入环境名确认）。
- **适用场景与前置条件**：基于部署模板或运行分组发起实际部署执行，并在部署完成后持续执行日常服务状态检查与堆栈运维命令。
- **核心操作步骤**：
  1. 点击“新建堆栈”，填写堆栈名称（可点击“重新生成”）、选择部署模板与关联服务名称，右侧预览将要执行的步骤和目标主机，填写所有必填模板参数后点击“开始部署”。
  2. 列表支持按“应用堆栈 / 运行组堆栈”类型筛选，点击堆栈名称进入详情页查看 3 个页签：
     - **执行与日志**：查看步骤列表、逐目标状态与退出码（支持“展开目标回读”查看目标路径、校验摘要、HTTP 状态码与退出码）及实时执行日志；失败时可点击“重试失败步骤”，带警告成功时可“重新执行带警告的步骤”，待核对时可“核对结果”“确认成功”或“确认失败”。
     - **堆栈运维**：点击“立即检查”触发状态检查，或点击已绑定的运维命令按钮（如重启、清缓存等）执行日常运维动作；若关联模板更新了运维配置，顶部会提示“前往模板配置”核对。
     - **执行参数**：只读查看本次执行实际传入的参数快照。
  3. 列表行点击“再次部署”可基于同一模板快速发起新一轮部署。
- **期望结果与成功判断**：所有步骤与目标到达“成功”，堆栈运维页状态检查返回通过。
- **常见阻塞与排查处理**：
  - **创建堆栈时“开始部署”被拦截**：右侧提示某些步骤缺少执行条件（如未配置容器集群、数据库连接或接口调用规则），按提示补齐后重试。
  - **堆栈运维命令不可执行提示脚本未登记**：关联脚本已被停用或未完成登记，请前往“运维作业 › 脚本仓库”核对脚本状态。

---

## 资产管理

平台里有哪些机器、归谁、能不能连，都在这里维护。交付、发布、部署、作业选主机时用的是同一份数据。

### 主机资产

- **菜单路径与所需权限**：\`/console/env/{env}/assets/hosts\`；查看与导出需“只读”；添加、编辑、归类、导入、使用登记、退役、恢复、删除需“实施”；**接入主机、按区域规则重新归类需“管理”**。
- **适用场景与前置条件**：管理本环境的全部主机。想让主机自动归到区域和业务节点，先配好区域规则（见“业务拓扑”）。
- **核心操作步骤**：
  1. **找主机**：左栏切换“业务拓扑”和“资源分组”，点节点只看它下面的主机。搜索框认主机名和 IP，可以粘贴一批。右上角切换表格和蜂窝视图，蜂窝视图能只看异常。
  2. **添加主机**：点“添加主机”，填主机名、IP 等资料。区域和安全域不填时按区域规则自动归类；手工填的不会被规则覆盖。
  3. **接入主机**：点“接入主机”，填主机名、IP、部署目标，生成接入凭证（\`enroll-ticket.json\`，只显示一次），按页面给的命令在目标机执行。接入后主机名和 IP 不能再改，CPU、内存、磁盘由 Go Agent 采集。
  4. **批量处理**：勾选主机后可以归类（一起改业务节点、区域、安全域）、改生命周期、退役、删除、导出所选，一次最多 100 台。
  5. **批量添加和修改**：在“更多”里选“导入”，下载模板填好再拖进来，或者把导出的表改完直接导入。先逐行核对，写明每一行是新增、修改、不变还是有错；有一行不对，整份都不写入。空着的格子不改动，填减号“-”才是清空。一次最多 2000 行。要改主机名时，保留“主机编号”这一列。
  6. **看一台主机**：点主机名进详情，有概览、软件与服务、进程、执行记录、使用登记、变更历史六个分区。
- **期望结果与成功判断**：主机显示“使用中”，执行通道显示 Go Agent 或 Salt，蜂窝视图里是绿色。
- **常见阻塞与排查处理**：
  - **不能退役或删除**：还有没归还的使用登记，或者有正在跑的发布和作业。先归还，或等任务结束。批量删除时有一台不能删，这一批都不删。
  - **退役和删除有什么区别**：退役的主机留在列表里，之后可以“恢复使用”；删除的从列表、拓扑和执行目标里去掉，界面上不能恢复。两种情况下，新机器都可以用原来的主机名和 IP。
  - **不能启停服务**：这台主机还没有接入 Go Agent。
  - **蜂窝视图显示“未确认”**：当前账号看不到告警，或告警没有读出来。

### 执行节点

- **菜单路径与所需权限**：\`/console/env/{env}/assets/nodes\`；查看需“只读”，发起巡检需“实施”，**其余操作需“管理”**。
- **适用场景与前置条件**：管理装了 Go Agent 的节点，和可选的 Salt 通道。
- **核心操作步骤**：
  1. 列表写明每个节点的地址、部署目标、状态、Agent 版本和最近心跳。2 分钟内有心跳算在线。
  2. 点节点名称进详情：
     - **概览**：关联的主机、版本，平台在这台上装的应用。
     - **Agent 维护**：从监督器已经下载并校验过的版本里选一个安装或升级，也能卸载；下面是最近几次维护的结果。升级失败时自动退回上一个能启动的版本。
     - **本地服务**：查询、启动、重载、停止这台机器自己登记过的服务。
     - **节点间连通**：先授许可，再检查这台能不能连到另一台的某个端口。
  3. **轮换凭据**：旧凭据立刻失效，新凭据只显示一次，写进节点的凭据文件后重启 Agent。**轮换脚本密钥**：节点下次同步时自动领取。
  4. **停用**后不再派任务。**启用**会签发新凭据，写进节点、重启 Agent 后恢复。
  5. **Salt 通道**：登记 Salt 主控、每台主机归哪个主控、主控上的文件分发到主机的哪里。目标路径必须在 \`/opt/hiops/files/\` 下，摘要是 64 位 SHA-256。
  6. **巡检**：选范围，点“开始巡检”，逐台检查执行通道能不能用。只读，不改任何东西；结果能导出，离开页面就没有了。
- **期望结果与成功判断**：巡检结果全部“正常”。
- **常见阻塞与排查处理**：
  - **不能停用节点**：还有在途任务，等它结束。
  - **节点间连通或本地服务没有回执**：看节点是不是在线，以及启动 \`hiops-agent\` 时有没有带对应的清单或策略文件。
  - **没有可用版本**：目标机上的监督器还没有上报校验过的发行文件。

### 业务拓扑

- **菜单路径与所需权限**：\`/console/env/{env}/assets/topology\`；查看需“只读”，改节点需“实施”，**改区域规则和重新归类需“管理”**。
- **适用场景与前置条件**：按“业务 › 集群 › 模块”把主机归好类。
- **核心操作步骤**：
  1. 点“新建节点”建业务，选中后再建下级。名称、层级、说明、上级之后都能改，改名不影响已经归进来的主机。
  2. 选中节点，右边列出它的下级和主机，可以把主机归进来。
  3. **资源分组**来自“配置管理 › 基础数据”的企业、区域、安全域，这里只看。
  4. **区域规则**：按网段（如 \`10.20.0.0/16\`）、主机名（如 \`hd-prod-*\`）或标签，把主机归到区域、安全域和业务节点。数字小的先匹配，命中第一条就停。点“重新归类”先列出每台从什么变成什么，确认以后才改。
- **期望结果与成功判断**：新加的主机自动出现在对应的节点下。
- **常见阻塞与排查处理**：
  - **节点删不掉**：下面还有下级或主机，或者被动态分组、区域规则引用。提示里写明是谁在用。
  - **资源分组是空的**：先去“配置管理 › 基础数据”建企业、区域、安全域。
  - **重新归类后有的主机没变**：这些主机的区域、安全域或业务节点是手工填的，规则不覆盖。

### 进程管理

- **菜单路径与所需权限**：\`/console/env/{env}/assets/processes\`；查看与导出需“只读”，其余需“实施”。
- **适用场景与前置条件**：登记主机上该有哪些进程，平台告诉你它在不在跑。主机要接入 Go Agent 才有结果。
- **核心操作步骤**：
  1. 点“新建进程”，填进程名称、要匹配的进程名（如 \`java\`、\`nginx\`）、端口、工作目录，选主机。
  2. 列表显示它在每台主机上有没有运行，来自 Go Agent 最近一次检查。
  3. 要登记很多条时，用“更多”里的导入，规则和主机资产一样。
- **期望结果与成功判断**：每台主机都显示“在运行”。
- **常见阻塞与排查处理**：
  - **显示“未知”**：主机没有接入 Go Agent，或者还没有检查过。
  - **显示“没有找到”，实际在跑**：填的进程名和主机上的不一样。

### 动态分组

- **菜单路径与所需权限**：\`/console/env/{env}/assets/groups\`；查看需“只读”，**新建、编辑、删除需“管理”**。
- **适用场景与前置条件**：按条件圈一批主机。部署规划可以直接用分组当目标，选主机时也能按分组筛。
- **核心操作步骤**：
  1. 点“新建分组”，填名称和条件。条件是“字段 包含 / 是 / 不是 值”，最多 10 条，都满足才算。字段有主机名、IP 地址、区域、安全域、业务节点、生命周期、执行通道、标签。
  2. 改条件时，下面实时列出命中的主机，核对以后保存。
- **期望结果与成功判断**：命中的主机和预期一样。主机的资料变了，命中的主机跟着变。
- **常见阻塞与排查处理**：
  - **分组删不掉**：还有部署规划或参数在用它，先改成别的分组或主机。

### 资产模型

- **菜单路径与所需权限**：\`/console/env/{env}/assets/models\`；查看需“只读”，**新建、编辑、删除需“管理”**。
- **适用场景与前置条件**：看平台里有哪些种类的资产、有什么字段、彼此怎么关联；登记现场自己的模型。
- **核心操作步骤**：
  1. 点模型名称，看它的字段、关联和实例数。
  2. 点“新建模型”，填名称、编码、分组和说明。编码以字母开头，只能用字母、数字和下划线，保存后不能改。
- **期望结果与成功判断**：模型出现在列表里。
- **常见阻塞与排查处理**：
  - **内置模型不能改也不能删**：平台自己要用。自定义模型只记录定义，不能登记实例。

---

## 配置管理

### 配置中心

- **菜单路径与所需权限**：\`/console/env/{env}/config/items\`；查看需“只读”，新建/编辑/批量粘贴/删除配置项与标签需“实施”及以上，**查看敏感配置明文需“管理”级别**。
- **适用场景与前置条件**：以标签分组维护环境内的键值对配置（支持明文与敏感加密项），每次修改自动生成不可变修订记录供审计与差异对比。
- **核心操作步骤**：
  1. 左栏按“标签”筛选或点击“新建标签”归类配置项（删除标签不会删除其下配置项，原配置项自动归入默认标签）。
  2. 点击“新建配置项”填写键名（如 \`datasource.max_idle\`）、标签、是否敏感、值与说明；也可点击“批量粘贴”，按每行 \`键=值\`（忽略空行和 \`#\` 注释行）批量录入，先点击“预览差异”确认新增与更新条目（若涉及覆盖敏感项会有二次确认提醒）再保存。
  3. 点击配置键进入详情页查看当前内容与修订历史（\`V1\`、\`V2\`…），点击“对比当前”查看任意历史修订与当前版本的差异（加密内容不进入修订正文）。
- **期望结果与成功判断**：保存后修订号递增，敏感项在列表与历史中始终掩码展示。
- **常见阻塞与排查处理**：
  - **批量粘贴提示“已被其他人修改”**：并发冲突保护已中断写入，关闭预览刷新列表重新核对后再提交。
  - **修改敏感项时留空值**：编辑已有敏感项时，值框留空表示保留原加密值不变。

### 配置文件

- **菜单路径与所需权限**：\`/console/env/{env}/config/files\`；查看需“只读”，新建/编辑/选回修订、维护容器清单及采用/忽略提议需“实施”及以上（预览容器清单渲染需具备交付工程与工程参数读取权限）。
- **适用场景与前置条件**：在一个页面内通过左栏分段切换管理两类文件：
  1. **配置文件**（\`.properties\`、\`.yaml\`、\`.yml\`，单文件上限 1 MiB）：按部署目标（及可选绑定应用）管理版本化文本配置，供“发布记录”引用。
  2. **容器清单**（当环境已登记并启用容器集群时可用）：按环境与容器服务管理 Kubernetes 命名空间级工作负载 YAML（支持 Deployment、StatefulSet、DaemonSet、Job、CronJob、Service、ConfigMap、Secret、Ingress、PVC、ServiceAccount、HPA 及 \`\${参数名}\` 占位符）。
- **核心操作步骤**：
  1. **维护配置文件**：点击“新建文件”指定文件名、部署目标、绑定应用（创建后不可更改）与内容保存为 \`V1\`；后续点“编辑”保存前可查看“当前修改差异”；可随时查看历史修订、“对比当前”或“选回此修订”（生成新修订，旧修订保留）。若编辑期间他人已提交新修订，系统会保留你的草稿并提供“对比最新修订”与“基于最新修订继续编辑”。
  2. **维护容器清单**：选择容器服务查看修订（\`R1\`、\`R2\`…）与产品版本引入时自动生成的“待确认提议”。点击“采用修订”使新基线生效，或点击“忽略提议”维持环境当前生效修订；点击“渲染预览”选择已存修订、产品版本与工程参数，在不触碰集群的前提下预览渲染对象、镜像匹配状态与渲染摘要。
- **期望结果与成功判断**：配置文件修订号递增无冲突；容器清单渲染预览无缺失参数与未匹配制品警告。
- **常见阻塞与排查处理**：
  - **切换到容器清单自动返回配置文件**：当前环境尚未登记或未启用容器集群，请前往“系统管理 › 环境管理 › 容器集群”配置。
  - **包含 Secret 的容器清单保存提示脱敏**：Secret 回显内容已脱敏，编辑保存前必须重新填写完整明文内容，禁止直接保存脱敏占位符。
  - **提交集群级 Kubernetes 对象被拒**：容器清单仅接收命名空间级白名单对象，集群级资源无法在此保存。

### 基础数据

- **菜单路径与所需权限**：\`/console/env/{env}/config/master-data\`；查看需“只读”，新建、复制、编辑与删除需“实施”及以上。
- **适用场景与前置条件**：作为“企业 › 区域 › 安全域”层级树的唯一数据来源，供“主机资产”“业务拓扑 › 资源分组”和“区域规则”直接引用。
- **核心操作步骤**：
  1. 点击“新建企业”建立顶层节点，再在节点行操作中点击“新增下级”依次建立区域和安全域。
  2. 支持按名称或编码搜索、按层级筛选、编辑、复制（生成副本）与删除。
- **期望结果与成功判断**：树形结构清晰保存，添加主机或配置区域规则时下拉框可直接选中对应区域与安全域。
- **常见阻塞与排查处理**：
  - **删除节点被拒绝**：系统内置节点不可删除；若节点下仍有子节点或仍被主机/区域规则引用（行内会显示引用数），须先删除子节点并解除引用后再删除。

### 数据字典

- **菜单路径与所需权限**：\`/console/env/{env}/config/dictionary\`；查看需“只读”，新建、编辑与删除分类及字典项需“实施”及以上。
- **适用场景与前置条件**：分“平台空间”与“交付空间”维护下拉枚举与校验字典（包含影响脚本保存校验的高危脚本规则）。
- **核心操作步骤**：
  1. 在左栏顶部切换“平台空间”或“交付空间”，选择已有分类或点击“新建分类”。
  2. 在右侧点击“新建字典项”，填写不可变更的编码、内容、取值、描述、排序及扩展字段。
  3. 编辑或删除字典项后即时生效；修改“高危脚本规则”分类前须仔细核对，避免影响全环境模板与命令执行的保存校验。
- **期望结果与成功判断**：字典项保存后立即在对应业务页面的候选下拉中生效。
- **常见阻塞与排查处理**：
  - **无法删除分类**：分类下仍存在字典项时不能直接删除分类，须先逐项删除该分类下的字典项。

---

## 运维作业

### 文件分发

- **菜单路径与所需权限**：\`/console/env/{env}/ops/dispatch\`；**需“实施”及以上级别**（只读成员不可见此菜单；生产环境需输入环境名确认）。
- **适用场景与前置条件**：向一台或多台在线 Go Agent 主机下发文本配置文件或脚本到主机任意绝对路径。前置条件：目标主机必须已接入在线 Go Agent（仅 Salt 通道主机不能选中）。
- **核心操作步骤**：
  1. 填写作业名称、点击“选择主机”勾选在线 Go Agent 主机（支持粘贴 IP 列表批量选中）。
  2. 填写目标绝对路径（如 \`/etc/app/config.ini\`；发往 \`/opt/hiops/files/\` 的路径会落在节点收发目录；若路径经过符号链接，节点会自动跟随写入实际目标目录；缺少的上级目录自动以 \`0755\` 创建）。
  3. 按需选择目标文件属主（来自执行账号）、属组、文件权限模式，输入文件内容或点击“从本地文件读入文本”。
  4. 核对右侧摘要后点击“发起分发”并确认（同名普通文件将被覆盖，请先做好备份）。
- **期望结果与成功判断**：提交后自动跳转或可在“执行记录”查看逐台主机结果，目标主机文件已按校验摘要原子替换。
- **常见阻塞与排查处理**：
  - **主机选择器中部分主机不可选**：运维作业仅支持 Go Agent 通道，无 Go Agent 通道或已退役主机无法选中。
  - **执行报没有写权限**：普通账号运行的节点程序只能写入自身有权限的路径；写系统受保护目录需节点程序以对应权限运行。
  - **执行报符号链接指向不存在位置**：检查目标绝对路径中的软链接是否悬空。

### 文件收集

- **菜单路径与所需权限**：\`/console/env/{env}/ops/collect\`；**需“实施”及以上级别**（只读成员不可见；生产环境需输入环境名确认）。
- **适用场景与前置条件**：从多台在线 Go Agent 主机反向拉取日志或配置文件，统一归档到本次执行记录中供逐台下载排查。
- **核心操作步骤**：
  1. 填写作业名称、选择在线 Go Agent 目标主机、输入待收集的绝对路径（如 \`/var/log/app/error.log\`）。
  2. 核对右侧“结果去向”提示后点击“发起收集”。
  3. 进入对应的“执行记录”详情，按主机逐台下载已收集的归档文件。
- **期望结果与成功判断**：执行记录中各目标状态为“成功”，每台主机均可正常下载对应收集文件。
- **常见阻塞与排查处理**：
  - **收集失败提示文件不存在或无读权限**：确认目标路径在对应主机上真实存在且节点运行账号具备读取权限。

### 命令执行

- **菜单路径与所需权限**：\`/console/env/{env}/ops/commands\`；**需“实施”及以上级别**（只读成员不可见；生产环境需输入环境名确认）。
- **适用场景与前置条件**：在多台在线 Go Agent 主机上安全执行**脚本仓库中已登记的脚本**（平台禁止下发未登记的临时任意命令）。前置条件：已在“脚本仓库”保存并登记目标脚本。
- **核心操作步骤**：
  1. 填写作业名称，从“已登记脚本”下拉选择目标脚本（右侧同步展示脚本语言、SHA-256 摘要、默认账号与脚本正文）。
  2. 选择目标主机与执行账号（执行账号优先级为：**脚本已指定的默认账号 > 本次作业所选账号 > 节点自身运行账号**；若脚本已绑定默认账号则此处锁定不可改），设置超时时间（秒）。
  3. 强烈建议点击“预检”检查所有目标主机是否已同步该脚本且 SHA-256 摘要一致。
  4. 预检通过后点击“执行脚本”提交作业。
- **期望结果与成功判断**：预检显示“所有目标主机已同步该脚本”，提交后在“执行记录”中可见各主机退出码 \`0\` 与标准输出。
- **常见阻塞与排查处理**：
  - **预检提示部分主机未就绪**：等待在线节点完成最新一轮脚本登记同步后点击“重新预检”，或检查未就绪主机 Agent 是否离线。
  - **执行失败报“节点上没有执行账号”或“只能用 X 执行”**：以 root 运行的节点才能切换到其他执行账号；普通账号运行的节点只能用自身账号执行，且目标主机操作系统中必须存在该用户名。

### 执行记录

- **菜单路径与所需权限**：\`/console/env/{env}/ops/runs\`；查看需“只读”，终止、重试失败项、重新核对、人工确认成功与人工标记放弃需“实施”及以上。
- **适用场景与前置条件**：统一汇总当前环境内所有执行来源（运维作业、部署堆栈、发布记录、交付工程执行、编排运行、服务检查、容器部署）的实时进度与历史日志。
- **核心操作步骤**：
  1. 在列表中按执行名称、对象、操作人搜索，或按来源类型与状态筛选。
  2. 点击任意记录进入执行详情页，查看分段进度条、逐目标状态/步骤/退出码/尝试次数，点击左侧任意目标在右侧查看完整输出日志（支持 \`Ctrl / ⌘ + F\` 日志内搜索）。
  3. 异常控制：运行中可点击“终止”；失败可点击“重试失败项”；遇到“待核对”目标时，点击“重新核对结果”拉取节点回执，或按实际核查情况填写依据（记入审计）后点击“人工确认为成功”或“人工标记放弃”。
- **期望结果与成功判断**：所有目标退出码正常、状态为“成功”，日志输出完整可追溯。
- **常见阻塞与排查处理**：
  - **页面提示“部分目标存在网络中断或结果不确定”**：不要直接重跑，先用“重新核对结果”确认节点是否其实已执行完成，避免重复执行造成副作用。

### 脚本仓库

- **菜单路径与所需权限**：\`/console/env/{env}/ops/scripts\`；查看需“只读”，新建、编辑与停用需“实施”及以上。
- **适用场景与前置条件**：集中维护运维作业与部署模板堆栈运维所调用的 Shell / Python 脚本。平台已取消额外脚本审批步骤，保存即按内容 SHA-256 摘要登记并同步至执行节点（执行时节点仍严格校验签名与摘要）。
- **核心操作步骤**：
  1. 点击“新建脚本”，填写脚本名称、说明、脚本语言（Shell / Python）、可选默认执行账号与脚本内容，保存即登记。
  2. 在列表可按名称、说明或状态筛选；对已登记脚本可直接点击“去执行”跳至“命令执行”，或点击“编辑”修改内容（修改后自动更新 SHA-256 摘要并重新同步）。
  3. 废弃脚本点击“停用”，停用后不可再被命令执行或模板堆栈运维调用。
- **期望结果与成功判断**：脚本状态显示“已登记”且生成 64 位 SHA-256 摘要，命令执行页可正常选取。
- **常见阻塞与排查处理**：
  - **保存脚本被高危规则拦截**：脚本内容命中了“配置管理 › 数据字典”中配置的高危脚本规则，请按提示检查并调整危险指令。

### 软件仓库

- **菜单路径与所需权限**：\`/console/env/{env}/ops/packages\`；查看与下载需“只读”，上传软件包需“实施”及以上（且需平台集成配置开启手工上传开关）。
- **适用场景与前置条件**：集中存储与分发应用发布使用的软件包（单文件不超过 128 MiB），上传后生成不可变的 SHA-256 摘要且不可覆盖。
- **核心操作步骤**：
  1. 点击“上传软件包”，填写软件名称、版本号并选择本地软件包文件，上传入库。
  2. 在列表按软件名称、版本或文件名检索，核对 SHA-256 摘要与大小，按需点击“下载”。
- **期望结果与成功判断**：软件包出现在仓库列表中，可在“发布管理 › 发布记录”发起发布时选中。
- **常见阻塞与排查处理**：
  - **上传失败提示版本已存在或超过大小限制**：软件包按名称与版本不可覆盖，请递增版本号后上传，并确保文件不超过 128 MiB。
  - **无法手工上传**：检查“系统管理 › 集成配置 › 运行与保留”中“允许软件仓库手工上传制品包”开关是否已启用。

### 执行账号

- **菜单路径与所需权限**：\`/console/env/{env}/ops/accounts\`；查看需“只读”，**新建与删除需“管理”级别**。
- **适用场景与前置条件**：预先登记目标主机上供命令执行、文件分发和脚本仓库引用的系统账号。执行时节点代理切换到这个系统用户运行，不需要口令或私钥；以前登记的口令和私钥不参与执行，列表里仍显示原来的凭据类型。
- **核心操作步骤**：
  1. 环境管理员点击“新建执行账号”，填写账号名称、主机真实系统用户名与说明。
  2. 不再使用的账号点击“删除”（软删除，保留历史记录并立即清空已保存加密凭据，名称可复用）。
- **期望结果与成功判断**：账号创建成功并出现在“命令执行”“文件分发”“脚本仓库”的执行账号候选下拉中。
- **常见阻塞与排查处理**：
  - **删除账号后新作业无法提交**：引用该账号的新作业需重新选择其他有效执行账号，已有历史执行记录不受影响。

---

## 接口管理

### 接口列表

- **菜单路径与所需权限**：\`/console/env/{env}/api/apis\`；查看需“只读”，新建、编辑、删除、修改授权与发起测试需“实施”及以上。
- **适用场景与前置条件**：将已登记的上游服务包装为受控平台转发接口，统一提供参数映射、查询键白名单、流控限额、应用授权、调用监控与在线测试。前置条件：已在“上游服务”登记至少一个启用状态的上游（或在“接口路由”建好路由）。
- **核心操作步骤**：
  1. 左侧按上游分组筛选接口，点击“新建接口”配置 4 块信息：基本配置（名称、所属应用、上游服务/关联路由、HTTP 方法、以 \`/\` 开头的固定请求路径、启用开关）、参数映射与查询键（允许透传的查询键最多 32 个，可开严格校验拒绝未声明参数，并可映射查询参数/请求头/静态附加值）、流量控制（每分钟/每小时/每天限额）、访问权限（是否需要授权）。
  2. 点击接口名称进入详情查看 4 个页签：
     - **概览**：查看基础配置、参数映射与流控规则。
     - **授权**：开启调用授权后，勾选允许调用该接口的应用列表并点击“保存授权”（关闭授权时本环境成员可直接调用）。
     - **监控**：查看调用数、成功数、失败数、平均耗时及按现场时区分日的每日调用/耗时趋势（可切换图表与数据表）。
     - **测试**：填写结构化请求参数字段（文本/数字/布尔），点击“发起测试”使用当前登录账号向接口发起真实请求，查看状态码、耗时、调用编号与只读响应正文（成功转发到上游的测试会同步写入调用记录）。
- **期望结果与成功判断**：在线测试返回预期上游 HTTP 状态码与响应内容，监控与“调用记录”同步留痕。
- **常见阻塞与排查处理**：
  - **新建接口提示“没有登记过的上游服务”**：点击提示中的“去登记上游服务”联系环境管理员在“上游服务”菜单先登记。
  - **授权页没有可选应用**：先到“系统管理 › 环境管理 › 应用”维护当前环境的应用清单。
  - **调用被拒提示未声明查询参数或触发流控**：检查是否开启了“严格校验查询键”或超出分钟/小时/天限额。

### 接口路由

- **菜单路径与所需权限**：\`/console/env/{env}/api/routes\`；查看需“只读”，新建、编辑与删除需“实施”及以上。
- **适用场景与前置条件**：统一定义复用的协议类型与域名端口地址，供多条接口规则关联使用，并可指定一条默认路由。
- **核心操作步骤**：
  1. 点击“新建路由”，填写路由名称、协议类型、域名与端口（如 \`api.internal.example.com\`），按需勾选“设为默认路由”。
  2. 在列表搜索检索已有路由，支持编辑与删除。
- **期望结果与成功判断**：路由保存并启用后，可在“接口列表”新建或编辑接口时关联选用。
- **常见阻塞与排查处理**：
  - **删除路由被拒绝**：仍有接口规则正在引用该路由，请先在“接口列表”修改或删除关联接口后再删除路由。

### 上游服务

- **菜单路径与所需权限**：\`/console/env/{env}/api/upstreams\`；查看需“只读”，**登记、编辑与删除需“管理”级别**（生产环境删除需输入上游名称确认）。
- **适用场景与前置条件**：独立管理本环境允许接口规则转发的目标上游服务（固定 HTTPS 基础地址、唯一服务别名、超时时间与可选健康检查路径）。接口规则只能转发到此处已登记且启用的上游地址，并受平台出站安全策略约束。
- **核心操作步骤**：
  1. 环境管理员点击“登记上游”，填写上游名称、服务别名（仅含字母、数字、下划线和连字符，创建后建议保持不变）、固定的 HTTPS 基础地址（如 \`https://orders.internal.example.com\`）、请求超时（毫秒）、可选健康检查路径（如 \`/healthz\`）、说明及启用状态。
  2. 修改已有上游地址或超时前需二次确认，保存后立即影响所有转发到该上游的接口规则；删除前需确认无现网调用依赖。
- **期望结果与成功判断**：上游服务状态为“已启用”，在“接口列表”中可选用且转发请求正常到达上游。
- **常见阻塞与排查处理**：
  - **保存或调用被出站策略拦截**：严格出站模式下，环境级登记的上游地址必须位于“系统管理 › 集成配置 › 安全策略”的出站白名单中，且任何模式下均禁止访问云厂商元数据地址或未放行的回环地址。
  - **转发失败提示缺少上游登记**：检查接口绑定的上游别名是否已被停用或删除。

### 调用记录

- **菜单路径与所需权限**：\`/console/env/{env}/api/calls\`；查看需“只读”及以上。
- **适用场景与前置条件**：按时间倒序游标翻页查询本环境内经接口管理转发的外部调用与在线测试记录（默认展示近 7 天，敏感字段已在服务端脱敏）。
- **核心操作步骤**：
  1. 使用工具栏按调用方搜索，并按接口规则、调用结果与时间范围筛选；使用“上一页 / 下一页”游标翻页浏览。
  2. 点击任意记录查看右侧抽屉详情：核对调用编号、请求路径、上游状态码、调用方类型（用户 / 访问令牌 / 外部应用）、耗时、流控触发详情与脱敏响应摘要。
- **期望结果与成功判断**：每次转发请求均可按调用编号精确定位状态码、耗时与错误原因。
- **常见阻塞与排查处理**：
  - **看不到更早的历史记录**：默认筛选近 7 天，请在时间筛选中选择更长时间范围（超期记录按集成配置中的保留天数自动清理）。
  - **翻页提示游标已失效**：点击“回到第一页”重新拉取最新记录。

---

## 监控告警

### 告警事件

- **菜单路径与所需权限**：\`/console/env/{env}/monitor/alerts\`；查看需“只读”，接手与关闭需“实施”及以上。
- **适用场景与前置条件**：集中汇总 7 类环境异常告警（节点失联、作业失败、发布失败、待核对执行、编排失败、接口异常、服务检查失败），提供接手、关闭与处置时间线追溯。
- **核心操作步骤**：
  1. 按告警对象/名称搜索，或按来源类型与状态（待处理 / 处理中 / 已恢复 / 已关闭）筛选。
  2. 值班人员点击“接手”，填写处置说明，告警状态转为“处理中”；定位并修复根因后点击“关闭”并填写关闭原因；系统检测到源故障恢复时也会自动记录恢复时间并转为“已恢复”。
  3. 点击告警行查看详情抽屉与完整“处置时间线”。
- **期望结果与成功判断**：所有开放告警均有明确跟进人与处置说明，异常消除后状态闭合。
- **常见阻塞与排查处理**：
  - **同源告警反复出现**：说明底层故障（如节点离线、服务检查持续失败）尚未彻底消除，请通过告警详情跳转排查对应主机或检查项。

### 运行指标

- **菜单路径与所需权限**：\`/console/env/{env}/monitor/metrics\`；查看需“只读”及以上。
- **适用场景与前置条件**：从运行态势视角观测本环境在线节点、执行队列积压、待人工处理数、活跃告警、接口调用与服务端错误趋势、近 14 天执行趋势、接口路由耗时统计及现网服务版本分布。
- **核心操作步骤**：
  1. 在顶部切换统计窗口（近 6 小时 / 近 24 小时 / 近 3 天 / 近 7 天）。
  2. 查看顶部 4 项指标卡片（在线节点、执行队列待推进数与最长等待秒数、待人工处理数、活跃告警）。
  3. 浏览“接口调用量与服务端错误趋势”和“近 14 天发布与执行趋势”（均支持在图表与数据表视图间切换）。
  4. 查阅下方“接口路由统计”（调用量、客户端/服务端错误、平均与最大耗时）与“现网服务版本分布”（按产品、服务、版本、部署形态汇总实例数与副本数）。
- **期望结果与成功判断**：执行队列无异常积压、服务端错误率为零、现网版本分布与交付台账一致。
- **常见阻塞与排查处理**：
  - **接口路由统计为空**：选定时间窗口内该环境暂无接口调用流量，可放宽统计窗口再查。

### 服务检查

- **菜单路径与所需权限**：\`/console/env/{env}/monitor/checks\`；查看需“只读”，新建、编辑、删除与试运行需“实施”及以上。
- **适用场景与前置条件**：配置周期性或手动的业务健康探活检查，替代外部拨测工具，连续失败达到阈值时自动触发告警事件，同时可被交付工程调测复用。
- **核心操作步骤**：
  1. 点击“新建检查”，填写检查名称、选择检查类型与执行位置：
     - **HTTP**：配置请求地址、方法、期望状态码范围与响应正文包含关键字（受出站安全策略约束）。
     - **TCP**：配置目标主机地址与端口。
     - **进程** / **脚本**（节点侧）：配置进程名与最少实例数，或绑定脚本仓库中已登记的脚本与执行账号。
  2. 设置检查周期（秒，\`0\` 表示仅手动）、单次尝试次数、重试间隔、单次超时、连续失败告警阈值与通过率阈值（%）。
  3. 保存后点击“试运行”立即验证配置是否准确；点击“运行记录”查看历次定时/手动/交付工程触发的通过率与摘要。
- **期望结果与成功判断**：试运行返回“通过”，列表中“最近结果”为通过且“连续失败 / 阈值”归零。
- **常见阻塞与排查处理**：
  - **平台侧 HTTP 检查被拦截**：目标地址未命中“安全策略”出站白名单，请核对目标地址或联系平台管理员放行白名单。
  - **节点侧检查持续超时**：确认目标主机 Go Agent 在线，且脚本检查绑定的脚本处于已登记状态。

---

## 审计日志

### 审计日志

- **菜单路径与所需权限**：\`/console/env/{env}/audit\`；**仅环境“管理”级别与平台管理员可见可查**（只读与实施成员不可访问）。
- **适用场景与前置条件**：按时间倒序游标翻页检索本环境内全部业务写操作审计（交付、部署、发布、编排、资产、配置、运维作业、接口与监控变更等），记录不可修改或删除，合规留存不少于 180 天。
- **核心操作步骤**：
  1. 在工具栏按操作人、动作或对象搜索，可按结果（成功 / 失败 / 拒绝）、动作类型与时间范围组合过滤。
  2. 点击任意记录的“详情”，在抽屉中查看请求编号、主体类型（用户 / 访问令牌 / 外部应用 / 系统）、来源地址、HMAC 签名校验状态（已验签 / 未签名 / 签名无效）及已脱敏的操作数据。
- **期望结果与成功判断**：任意业务变更均可按时间、操作人或请求编号完整溯源，签名校验显示“已验签”。
- **常见阻塞与排查处理**：
  - **侧栏看不到“审计日志”**：当前账号在本环境的级别低于“管理”，请联系平台管理员或环境管理员确认级别。
  - **发现“签名无效”记录**：可能涉及审计签名密钥配置或数据异常，请立即联系运维人员参照[运维手册](运维手册.md)使用校验命令排查。

---

## 系统管理

> “系统管理”属于平台级范围，顶栏环境显示“全局”，仅**平台管理员**可见（部分环境成员与部署目标页签允许对应环境管理员从环境切换器快捷入口直达）。

### 环境管理

- **菜单路径与所需权限**：\`/console/admin/environments\`；平台管理员管理全部环境（对应环境的环境管理员也可直达该环境的成员、部署目标、应用等授权分区）。
- **适用场景与前置条件**：创建并维护平台内的业务环境隔离单元，集中管理每个环境的成员权限、发布目标与基础设施覆盖连接。
- **核心操作步骤**：
  1. 在列表查看各环境类型（生产 / 预发布 / 开发 / 自定义）、运行队列/待核对/预检负载及参数来源模式；点击“新建环境”创建新环境，可将常用环境“设为默认环境”。
  2. 点击环境名称进入详情，按左栏 10 个分区维护：
     - **基本信息**：维护名称、类型（设为“生产”启用输入环境名防误确认）、说明与“新部署默认使用本环境参数库”开关。
     - **成员**：按用户或登录名添加成员并分配“管理 / 实施 / 只读”级别，随时调整级别或移出成员（不可调整或移出自己；移出后该用户在本环境的活跃会话会被清理）。
     - **部署目标**与**应用**：维护发布目标（如 \`staging\`、\`production\`）及应用清单（支持归档与恢复启用，存在在途发布的应用不可归档）。
     - **镜像仓库 / 对象存储 / 数据库连接 / 接口调用 / 容器集群 / 交付文件**：按需为本环境配置独立覆盖连接（未覆盖时自动沿用“集成配置”中的平台默认连接；可点击“恢复平台默认”清除覆盖），并支持“测试连接”。容器集群支持粘贴/上传 kubeconfig 或手动填写 API Server 与凭据，未登记时不展示容器部署能力；接口调用规则用于登记部署模板 API 调用步骤允许访问的 HTTPS 地址前缀及加密认证方式（无认证 / Bearer / 基本认证 / HMAC-SHA256，签名规则见源码仓库 \`docs/接口调用签名规范.md\`）。
  3. 停用环境可点击“删除”（软删除，移除列表与环境切换、停用定时任务、保留库内历史记录且界面不可恢复；安装时创建的内置环境不可删除，存在在途执行的环境不可删除）。
- **期望结果与成功判断**：环境各项连接“测试连接”通过，成员登录后可在环境切换器看到该环境并进入对应权限页面。
- **常见阻塞与排查处理**：
  - **修改了镜像仓库/对象存储地址但测试失败**：更改连接地址、命名空间或认证方式后，出于安全防泄露原则必须重新填写凭据，不会沿用旧凭据。
  - **无法删除环境**：核对是否为安装初始环境，或检查是否有正在执行的交付工程/堆栈/发布任务。

### 用户管理

- **菜单路径与所需权限**：\`/console/admin/users\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：管理平台全部本地与单点登录用户账号的创建、资料维护、密码重置、解锁、启停、会话强制下线与双因素重置（环境权限在“环境管理 › 成员”中维护）。
- **核心操作步骤**：
  1. 点击“新建用户”，填写登录名（3–32 位字母、数字、下划线或短横线）、姓名、可选邮箱及是否授予平台管理员权限。创建后系统生成 **24 小时有效的一次性临时密码**（仅显示一次），线下交给本人用于首次登录并强制改密。
  2. 列表页支持按姓名/登录名搜索及按账号状态（正常 / 待设密码 / 已锁定 / 已停用）和平台角色筛选；行操作支持“重设密码”“解锁”“停用 / 启用”“吊销会话”“重置双因素”（为防误锁，所有针对账号状态的管控动作均**不允许对自己账号执行**）。
  3. 点击用户姓名进入详情页，可查看“基本资料”“活跃会话”（支持逐条下线）与“访问令牌”。
- **期望结果与成功判断**：新用户凭临时密码可完成首次改密登录；停用或吊销会话后目标账号所有终端立即下线。
- **常见阻塞与排查处理**：
  - **“重设密码”提示账号已停用**：须先点击“启用”恢复账号状态，再执行“重设密码”。
  - **尝试停用或取消自己的管理员身份被拒**：须由另一位平台管理员操作。

### 访问令牌

- **菜单路径与所需权限**：\`/console/admin/tokens\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：从平台全局视角审计所有用户创建的个人访问令牌（名称、所有者、前缀、创建时间、有效期、最近使用时间与状态），并在人员离职或令牌疑似泄露时紧急吊销。个人令牌的创建由用户本人在“个人账号 › 访问令牌”完成。
- **核心操作步骤**：
  1. 按令牌名称、所有者或前缀搜索，按状态（有效 / 即将到期 / 已过期 / 已吊销）筛选。
  2. 对存在风险的令牌点击“吊销”并确认。
- **期望结果与成功判断**：令牌状态立即变为“已吊销”，持有该令牌的所有脚本或接口调用立即返回认证失败。
- **常见阻塞与排查处理**：
  - **页面没有新建按钮**：本页仅用于平台管理员集中检索与紧急吊销；创建令牌请点击侧栏底部的账号进入“访问令牌”。

### 菜单管理

- **菜单路径与所需权限**：\`/console/admin/navigation\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：自定义侧栏菜单的显示名称、启用状态与同级展示顺序，以贴合现场术语习惯。
- **核心操作步骤**：
  1. 在列表中查看所有 11 个一级菜单与 45 个二级菜单的默认名称、范围与路径。
  2. 修改“显示名称”（不得超过 4 个汉字）、切换“启用”开关或使用“上移 / 下移”调整同级排序。
  3. 点击“保存菜单设置”立即生效（顶部提示“有未保存的修改”直至保存）；如需还原可点击“恢复默认”。
- **期望结果与成功判断**：保存后左侧栏、面包屑、页面标题、全局搜索与环境切换提示同步刷新为新名称与顺序。
- **常见阻塞与排查处理**：
  - **禁用某菜单后仍有权限要求或启用后普通成员看不到**：菜单管理只管展示名称、启用与排序，绝不替代权限校验；成员仍需具备对应环境或平台权限才能看到已启用的菜单。

### 集成配置

- **菜单路径与所需权限**：\`/console/admin/integrations\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：集中维护平台级默认外部连接、单点登录、出站与登录安全策略、现场信息及各类业务数据保留天数（修改后立即生效并写入平台操作日志，无需重启服务）。
- **核心操作步骤**：按左栏 8 个分区逐项维护并点击“保存”（连接类分区提供“测试连接”）：
  1. **对象存储**：配置平台默认对象存储及可选独立的软件仓库对象存储与允许来源名称。
  2. **镜像仓库**：配置平台默认 OCI 镜像仓库及认证方式（匿名 / 账号密码 / Bearer 令牌）。
  3. **交付存储**：配置齐套来源桶、模板目标桶/目录、工程参数来源标识及导入工程扫描规则。
  4. **执行通道**：维护 Salt 错误识别关键字（每行一个，命中即判 Salt 作业失败；Salt 主控按环境在“资产管理 › 执行节点”维护）。
  5. **上游服务**：维护供各环境参考复用的平台默认上游服务模板（固定 HTTPS 地址，本机回环允许 HTTP）。
  6. **单点登录**：配置 OIDC 或 LDAP 目录认证（两者互斥，启用一种自动停用另一种；支持配置登录按钮名称与是否首次登录自动创建本地用户）。
  7. **安全策略**：查看内置不可关闭的平台安全基线（禁用 SSH 密码直连、日志敏感字段自动脱敏、凭据加密密钥状态），配置严格出站模式、出站地址白名单、日志敏感脱敏词、审计日志保留天数（合规下限 180 天），以及登录与会话策略（强制平台管理员开启双因素、密码有效期与到期提醒、单账号最大并发会话数、空闲超时与绝对有效期）。
  8. **运行与保留**：维护现场名称与现场时区（全站共享，决定时间展示与定时任务默认时区）、平台对外访问地址、软件仓库手工上传开关、工程参数归档月数、维护窗口时区，以及审计、执行日志、接口调用记录、服务检查运行记录、Webhook 投递、资产快照、站内通知与未完成分片上传的保留策略。
- **期望结果与成功判断**：左栏各分区状态点显示已配置并测试通过，新创建的环境自动继承平台默认连接与安全策略。
- **常见阻塞与排查处理**：
  - **审计日志保留天数无法设为低于 180 天**：受合规留存底线约束，系统拒绝保存少于 180 天的设置。
  - **凭据加密密钥显示“未配置”**：该项属于进程启动级密钥文件设置，请运维人员参照[运维手册](运维手册.md)与源码仓库 \`docs/配置说明.md\` 检查服务端启动配置。

### 操作日志

- **菜单路径与所需权限**：\`/console/admin/operation-log\`；仅平台管理员可见可查。
- **适用场景与前置条件**：只读检索平台级账号认证、用户管理、环境增删改、成员变更、菜单与集成配置、平台升级等系统级操作记录。
- **核心操作步骤**：
  1. 按动作、对象或操作人搜索，按结果（成功 / 失败 / 已拒绝）与时间筛选，支持点击“导出”归档。
  2. 点击“详情”在抽屉中查看请求编号、签名校验状态与签名算法、脱敏后的操作数据。
- **期望结果与成功判断**：每一次登录、改密、配置保存或平台升级均有完整只读记录与有效签名。
- **常见阻塞与排查处理**：
  - **查询结果中找不到某环境内部署日志**：业务环境内的部署、配置、资产、作业记录归属环境级**审计日志**，请切回对应环境在“审计日志”查看。

### 平台升级

- **菜单路径与所需权限**：\`/console/admin/upgrade\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：查看当前服务端程序版本、数据库结构版本与程序摘要，执行离线升级包的两段确认式受控升级，并核对处理历史升级遗留事项。前置条件：运维人员已按[运维手册](运维手册.md)完成备份并将经校验的离线升级包放入服务端配置的升级包目录。
- **核心操作步骤**：
  1. 核对“当前平台版本”卡片中的程序版本、数据库结构版本与程序摘要。
  2. 点击“重新检测”发现可用的离线升级候选包。
  3. 采用两段确认执行升级：
     - 第 1 步点击“开始升级”，服务端校验离线包并创建待确认升级任务。
     - 第 2 步核对目标版本无误后点击“确认安装”，升级任务进入安装队列，由托管升级器替换程序并执行就绪检查（期间服务会有短暂中断）。
  4. 在“升级历史”中点击目标版本查看阶段日志；已完成的旧记录可按需点击“清理记录”（仅隐藏记录，不影响当前版本与数据库）。
  5. 若页面存在“升级遗留待处理”列表（如历史迁移产生的成员角色冲突、API 步骤认证待重配、旧内置数据引用等），逐项人工核对修复后点击“标记已处理”填写处理说明（可勾选“显示已处理”回看）。
- **期望结果与成功判断**：升级任务状态变为“成功”，刷新页面后“当前平台版本”更新为新版本号，平台业务正常响应。
- **常见阻塞与排查处理**：
  - **检测不到离线候选包**：检查升级包是否放置在服务端启动配置指定的升级包目录中、摘要是否与受信配置一致（详见[运维手册](运维手册.md)）。
  - **安装阶段失败**：打开升级任务详情查看阶段日志，必要时由运维人员按[运维手册](运维手册.md)使用升级前备份执行恢复。

---

## 常见阻塞与配套文档

### 高频问题速查

| 现象或报错 | 常见原因 | 处理方式 |
|---|---|---|
| 侧栏看不到某些菜单（如审计日志、命令执行、系统管理） | 权限级别不足，或菜单管理中已被停用 | 在“个人账号 › 基本资料”核对当前环境级别；联系环境管理员或平台管理员调整级别或核对“菜单管理” |
| 生产环境点击执行按钮无反应或无法确认 | 生产环境执行保护要求输入完全一致的环境名称 | 核对确认框提示的当前环境名称并完整输入后再点击确认 |
| 运维作业选择主机时某主机置灰不可选 | 该主机未接入 Go Agent（仅 Salt 或未接入）或已退役 | 在“主机资产”检查生命周期与通道状态，完成 Go Agent 接入后再发起作业 |
| 交付工程无法重试失败项 | 存在未处置的“待核对”计划项 | 先对待核对项执行“核对状态”，再按实际结果选择“确认成功”或“放弃处理”，随后重试 |
| 接口调用或平台侧 HTTP 检查被拦截 | 严格出站模式下目标地址不在白名单，或为禁止访问的元数据地址 | 由平台管理员在“系统管理 › 集成配置 › 安全策略”添加可信出站白名单，或改用已登记的上游服务 |
| 容器清单修改后交付工程仍提示存在提议 | 新引入产品版本生成了版本基线提议尚未处理 | 进入“配置管理 › 配置文件 › 容器清单”选择对应服务，点击“采用修订”或“忽略提议” |
| 编排模板或定时任务无法保存旧变更步骤 | 变更管理已转为只读历史 | 在编排模板中移除旧变更步骤，改用“人工确认点”配合“应用发布”或“交付工程计划” |
| 离线打开 \`/console/help\` 无法加载 | 会话已失效 | 重新登录后点击顶栏“帮助 › 使用手册”即可离线访问 |

### 配套文档

本手册聚焦控制台界面使用；安装部署、备份恢复、密钥轮换、接口规范与二次开发请查阅同级配套文档（位于源码仓库及离线发行包的 \`docs/\` 目录）：

- [运维手册](运维手册.md)：平台全新安装、常规升级、备份与恢复、凭据与审计密钥轮换、节点代理部署与升级运维。
- [接口文档](接口文档.md)：基于 OpenAPI 3.1 的平台接口契约、鉴权、分页、幂等与调用示例。
- [开发指南](开发指南.md)：工程目录结构、开发规范、前后端测试与本地门禁验证。

源码仓库另提供以下专项技术规范（按相对路径查阅）：

- \`docs/配置说明.md\`：\`hiops.yaml\` 常驻启动配置、环境变量与 \`hiops admin\` 运维子命令说明。
- \`docs/交付清单格式.md\`：产品版本清单第 2 版结构、服务依赖、参数与制品校验规范。
- \`docs/接口调用签名规范.md\`：模板步骤接口调用的 HMAC-SHA256 签名算法与校验约定。
`,A={application:"应用",environment:"部署目标",choose:e=>`请选择${e}`,placeholder:e=>`选择${e}`,forbidden:"没有读取环境设置的权限，请联系环境管理员",unavailable:"当前选项不可用",changed:e=>`所选${e}已失效，请重新选择`,closed:"表单已失效，请在当前环境重新打开",more:"加载更多",loadingMore:"正在加载更多…",end:e=>`已显示全部 ${e} 项`,failed:"读取失败，请重试",checkFailed:"无法核对所选项，请重试"};export{w as a,A as c,S as m};
