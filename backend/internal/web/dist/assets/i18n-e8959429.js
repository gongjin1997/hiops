const i={product:"运维平台",titleSep:" · ",targetKinds:{host:"主机",container:"容器",database:"数据库",external:"外部"},envLevels:{manage:"管理",operate:"实施",read:"只读"},empty:"—",yes:"是",no:"否",loading:"正在读取…",updatedByAndTime:"更新人 / 更新时间",ok:"确定",cancel:"取消",close:"关闭",closeWindow:"关闭窗口",save:"保存",create:"创建",add:"添加",register:"登记",edit:"编辑",delete:"删除",remove:"移除",more:"更多",moreOf:e=>`${e}的更多操作`,batchActions:"批量操作",refresh:"刷新",retry:"重试",staleRows:"刷新失败，这里是上一次读到的内容",query:"查询",queryDirty:"条件已修改，点“查询”生效",reset:"重置",copy:"复制",copied:"已复制",clear:"清除",showPassword:"显示密码",hidePassword:"隐藏密码",download:"下载",file:{choose:"选择文件",change:"更换文件",none:"未选择文件",remove:"移除文件"},export:"导出",import:"导入",upload:"上传",view:"查看",failureCount:(e,n)=>e>n?`失败 ${e} 项，显示前 ${n} 项`:`失败 ${e} 项`,failureNoReason:"未提供失败原因",failureMore:e=>`另有 ${e} 项`,detail:"详情",back:"返回",disable:"停用",enable:"启用",basicInfo:"基本信息",enabled:"已启用",disabled:"已停用",fullscreen:"全屏",exitFullscreen:"退出全屏",expand:"展开",collapse:"收起",clearFilters:"清除筛选",moreFilters:"更多筛选",filter:"筛选",pageActions:"页面操作",selectRow:"选择这一行",selectPage:"全选本页",moreFields:e=>`另有 ${e} 项`,collapseFields:"收起",expandDetail:"展开详情",collapseDetail:"收起详情",densityStandard:"标准",densityCompact:"紧凑",restoreDefault:"恢复默认",densityLoose:"宽松",rowHeight:"行高",tableSettings:"表格设置",sort:"排序",sortBy:e=>`按${e}排序`,sortAsc:e=>`${e}升序`,sortDesc:e=>`${e}降序`,sortCurrent:"（现在）",columnSettings:"显示的列",columnsShown:(e,n)=>`显示 ${e} / ${n} 列`,columnFixed:"固定",columnMoveHint:"拖动或按 Alt+↑/↓ 调整顺序",select:{more:"加载更多",loadingMore:"正在加载更多…",expired:"翻页已失效",restart:"从头读取",clearSearch:"清除搜索",requestId:"请求编号",allShown:e=>`已显示全部 ${e} 项`,failed:"读取失败",forbidden:"没有查看这些选项的权限",unavailable:"当前选项不可用"},choose:"选择…",noOptions:"没有选项",noMatch:"未找到匹配的选项",typeToConfirmBefore:"输入",typeToConfirmAfter:"以确认",typeEnvToConfirmBefore:"输入环境名称",productionTarget:e=>`生产 · ${e}`,oneTimeSecret:"一次性凭证",expired:"已过期",confirmSavedTitle:"确认已保存凭证？",confirmSavedBody:"关闭后无法再次查看。",confirmSavedOk:"已保存，关闭",leave:"离开",continueEditing:"继续编辑",leaveTitle:"离开此页？",leaveBody:"你的修改还没有保存，离开后会丢失。",unsavedChanges:"有未保存的修改",updatedAt:e=>`更新于 ${e}`,withNote:(e,n)=>`${e}（${n}）`,reason:"理由",reasonPlaceholder:"写清楚为什么这样做，会记进审计日志",reasonRequired:"请填写理由",reasonMin:e=>`理由至少 ${e} 个字`,reasonOptionalPlaceholder:"可以不填；填了会记进审计日志",fieldRequired:e=>`请填写${e}`,total:e=>`共 ${e} 条`,rowsShown:(e,n)=>`第 ${e}–${n} 条，`,rowsBelow:e=>`往下滚还有 ${e} 条`,pageRows:e=>`本页 ${e} 条`,totalOf:(e,n)=>`共 ${e} ${n}`,selected:(e,n="条")=>`已选 ${e} ${n}`,selectedAnnounce:(e,n="条")=>`已选 ${e} ${n}，可以批量操作`,clearSelection:"取消选择",stageOf:(e,n,t)=>`第 ${e} 阶段，共 ${n} 阶段${t?"："+t:""}`,listSep:"、",itemSep:"；",codePlaceholder:"在此输入内容",scriptPlaceholder:"在此输入脚本内容",anyValue:"不限",logSearch:"查找日志",logWrap:"自动换行",logFollow:"跟随最新",logDownload:"下载全部",logEarlier:"加载更早的日志",logEmpty:"还没有日志",chartEmpty:"还没有数据",time:"时间",range:{label:"时间",today:"今天",d7:"近 7 天",d30:"近 30 天",d90:"近 90 天",all:"全部时间",custom:"自定义范围…",now:"现在",from:"开始",to:"结束",reversed:"开始时间不能晚于结束时间",customValue:(e,n)=>`${e} 至 ${n}`},syntaxError:"语法错误",colon:"：",validate:{default:"${label}填写有误",required:"请填写${label}",whitespace:"${label}不能只有空格",enum:"${label}不在可选范围内",types:{email:"请填写正确的邮箱",url:"请填写正确的地址",number:"${label}要填数字",integer:"${label}要填整数"},string:{len:"${label}要正好 ${len} 个字符",min:"${label}至少 ${min} 个字符",max:"${label}最多 ${max} 个字符",range:"${label}要在 ${min} 到 ${max} 个字符之间"},number:{len:"${label}要等于 ${len}",min:"${label}不能小于 ${min}",max:"${label}不能大于 ${max}",range:"${label}要在 ${min} 到 ${max} 之间"},array:{min:"${label}至少选 ${min} 个",max:"${label}最多选 ${max} 个"},pattern:{mismatch:"${label}格式不正确"}},toastRegion:"提示消息",steps:{at:e=>`第 ${e} 步`,done:"，已完成",active:"，进行中"},legend:"图例",unitHost:"台",hexGroupSummary:(e,n,t,s)=>`${e}，${n} ${t}，异常 ${s}`,hexUseTable:"。逐台浏览请切换到表格视图",hexHint:"点击查看详情，Shift 加选",hexCellLabel:(e,n,t)=>`${e}，${n}，${t}`,stepTodoReason:"完成前面的步骤后可进入",stepState:{done:"已完成",running:"进行中",failed:"失败",todo:"未开始",available:""},selectedPrefix:"已选",defaultUnit:"条",pages:"分页",pageSizeLabel:"每页条数",pageSize:e=>`${e} 条/页`,jumpTo:"跳至",jumpUnit:"页",pageOf:e=>`第 ${e} 页`,prevPage:"上一页",nextPage:"下一页",invalidList:"列表数据不完整，请重新读取。",invalidOverview:"总览数据不完整或与当前环境不符，请重新读取。",siteTimeChanged:"现场时区已变化，请刷新后重新核对日期。",localTime:(e,n)=>`本机时间 ${e}（${n}）`,justNow:"刚刚",minutesAgo:e=>`${e} 分钟前`,todayAt:e=>`今天 ${e}`,yesterdayAt:e=>`昨天 ${e}`,duration:{s:e=>`${e} 秒`,ms:(e,n)=>`${e} 分 ${n} 秒`,m:e=>`${e} 分`,hm:(e,n)=>`${e} 小时 ${n} 分`,h:e=>`${e} 小时`,dh:(e,n)=>`${e} 天 ${n} 小时`,d:e=>`${e} 天`},password:{ruleLength:e=>`12–128 个字符（已输入 ${e} 个）`,ruleClasses:"至少包含大写字母、小写字母、数字、符号中的三类",ruleHistory:"不能与最近 5 次用过的密码相同（保存时检查）",met:"，已满足",notMet:"，未满足",checkedOnSave:"，保存时检查"},errors:{operationFailed:e=>`操作未完成（${e}），请稍后重试`,internal:"操作未完成，请稍后重试",invalidRequestId:"操作未完成，请稍后重试。请求编号格式异常，无法复制。",requestFailed:e=>`操作未完成（编号 ${e}），请稍后重试或把编号发给管理员`,fullRequestId:"完整请求编号",copyRequestId:"复制请求编号",copying:"正在复制…",manualCopy:"无法自动复制，请手动复制完整请求编号。",network:"网络连接失败，请检查网络后重试",readFailed:"读取失败",serviceUnavailable:e=>`服务暂时不可用（${e}）`,conflict:"数据已被其他人修改",sessionEnded:"会话已结束，请重新登录"}},r={host:"主机",agent:"hiops-agent",none:"未接入",business:"业务",set:"集群",module:"模块",enterprise:"企业",region:"区域",zone:"安全域",process:"进程",group:"动态分组",service:"服务",link:"关联",other:"其他"},l={importTitle:e=>`导入${e}`,exportAll:"导出",exportPicked:"导出所选",exported:(e,n)=>`已导出 ${e} ${n}`,exportEmpty:"没有可以导出的内容",template:"下载模板",templateFile:e=>`${e}导入模板.xlsx`,pick:"选择文件",repick:"换一个文件",drop:"把表格拖到这里，或",dropHere:"松开就读取",accept:"支持 .xlsx 和 .csv，一次最多 2000 行",oneFile:"一次只能导入一个文件",tooLarge:"文件不能超过 64 MiB，请拆成几份",rules:["导出的表格改完可以直接导入。","按名称认：平台里没有的新增，已经有的修改。","空着的格子不改动；要清空就填一个减号“-”。"],reading:"正在核对每一行…",readFailed:"文件没有读成",ignored:e=>`这些列平台不认识，已跳过：${e.join("、")}`,blocked:e=>`有 ${e} 行不对，整份都没有导入。改好后重新选择文件。`,nothing:"表格和平台里的内容一样，没有要导入的。",stale:"核对之后数据又变了，已经重新核对，请再看一遍。",cols:{row:"行",name:"名称",action:"处理",detail:"内容"},change:(e,n,t)=>`${e}：${n||"空"} → ${t||"空"}`,noRows:"没有这一类的行",problems:"下载出错的行",problemFile:e=>`${e}导入问题.csv`,problemHead:["行","名称","列","问题"],submit:e=>`导入 ${e} 行`,done:(e,n)=>`导入完成：新增 ${e}，修改 ${n}`,announce:(e,n,t,s)=>`核对完：新增 ${e} 行，修改 ${n} 行，不变 ${t} 行，有错 ${s} 行`},c={nav:{home:"运维总览",delivery:"交付管理","delivery.projects":"交付工程","delivery.versions":"产品版本","apps.workflows":"任务编排",apps:"应用部署","apps.templates":"模板管理","apps.records":"部署记录",assets:"资产管理","assets.hosts":"主机资产","assets.nodes":"执行节点","assets.topology":"业务拓扑","assets.processes":"进程管理","assets.groups":"动态分组","assets.models":"资产模型",config:"配置中心","config.items":"参数配置","config.certificates":"证书管理","config.files":"配置文件","config.manifests":"容器清单","config.masterdata":"基础数据","config.dictionary":"数据字典",ops:"运维作业","ops.dispatch":"文件分发","ops.collect":"文件收集","ops.commands":"命令执行","ops.runs":"执行记录","ops.scripts":"脚本仓库","ops.packages":"软件仓库","ops.accounts":"执行账号",api:"接口管理","api.apis":"接口列表","api.routes":"接口路由","api.upstreams":"上游服务","api.calls":"调用记录",monitor:"监控告警","monitor.alerts":"告警事件","monitor.metrics":"运行指标","monitor.checks":"服务检查",audit:"审计日志",admin:"系统管理","admin.environments":"环境管理","admin.users":"用户管理","admin.tokens":"访问令牌","admin.navigation":"菜单管理","admin.integrations":"集成配置","admin.operationLog":"操作日志","admin.upgrade":"平台升级",account:"个人账号",components:"组件总览"},keywords:{home:["首页","待我处理"],"delivery.projects":["工程参数","部署规划","服务调测","验收报告","交付记录"],"delivery.versions":["版本包","服务目录","检查项","现网实例","JAR 部署","容器化部署"],"apps.workflows":["工作流","编排流程"],"apps.templates":["部署模板","安装数据库","安装消息队列","Java 环境","搭建 Kubernetes","搭建 K8s"],"apps.records":["部署堆栈","软件发布","发布记录","回滚"],"assets.hosts":["主机列表","接入主机"],"assets.nodes":["hiops-agent","节点巡检"],"assets.topology":["资源分组","区域规则"],"assets.processes":["进程列表"],"assets.groups":["主机组"],"assets.models":["业务模型","关联类型"],"config.items":["环境参数","服务参数","配置项"],"config.certificates":["证书","到期提醒"],"config.files":["应用配置","配置快照"],"config.manifests":["Kubernetes 清单","清单修订"],"config.masterdata":["企业","区域","安全域"],"config.dictionary":["业务字典"],"ops.collect":["远程下载"],"ops.commands":["脚本执行","执行命令"],"ops.runs":["执行日志"],"ops.scripts":["脚本管理"],"ops.packages":["制品库"],"api.apis":["接口规则"],"api.calls":["调用日志"],"monitor.checks":["拨测"],audit:["操作审计"],"admin.environments":["环境设置","成员管理","数据库连接","接入集群"],"admin.navigation":["导航菜单"],"admin.integrations":["集成状态","单点登录"],"admin.upgrade":["系统升级"]},site:{title:"现场信息",name:"现场名称",zone:"现场时区",browser:"浏览器时区",unnamed:"未命名现场",loading:"正在读取现场",missing:"未返回现场信息",failed:"现场读取失败",stale:"刷新失败，显示上次读取的现场信息。",invalid:"时区待核对",invalidHint:"浏览器无法识别现场时区，请联系管理员核对。",defaultZone:"默认",hint:"现场信息由所有环境共享。切换环境不会更改现场时区。"},header:{toggleNav:"折叠或展开导航",openNav:"打开导航",tabs:{label:"主导航",home:"总览",menu:"菜单",search:"搜索",account:"我的"},home:"回到运维总览",breadcrumb:"当前位置",search:"搜索",searchShortcut:"Ctrl K",searchShortcutMac:"⌘ K",global:"全局",globalHint:"系统管理和个人账号不属于任何环境",help:"帮助",manual:"使用手册",shortcuts:"键盘快捷键",about:"版本信息",account:"账号",logout:"退出登录",theme:"外观",themes:{light:"浅色",dark:"深色",system:"跟随系统"},mainNav:"主导航",skipToMain:"跳到主要内容"},envClass:{production:"生产",staging:"预发布",development:"开发",custom:"自定义"},maintenance:{title:"环境正在维护，现在只能查看。",body:"已经在跑的执行会继续，也可以停止；其他操作等维护结束后再做。"},envPanel:{title:"切换环境",search:"搜索环境",stayHere:e=>`切换后停留在“${e}”`,goHome:"切换后进入该环境的运维总览",manage:"管理环境",empty:"你还没有可访问的环境",noMatch:"未找到匹配的环境",onlyOne:"目前只有这一个环境。",create:"新建环境",maintenance:"维护中",rememberFailed:"已切换，但没能记住这次的选择，下次登录仍进入原来的环境"},searchPanel:{placeholder:"搜索页面、页签和操作",pages:"页面",recent:"最近访问",common:"常用入口",noResult:e=>`未找到“${e}”`,noResultHint:"换个说法试试，例如“主机”“模板”“发布”",hintSelect:"↑ ↓ 选择",hintOpen:"Enter 打开",hintClose:"Esc 关闭",hintAction:"可直接搜索操作",esc:"Esc"},shortcuts:{title:"键盘快捷键",items:[["Ctrl / ⌘ + K","打开搜索面板"],["Esc","关闭最上层的弹层"],["Ctrl / ⌘ + S","在代码编辑器里保存"],["Ctrl / ⌘ + F","在代码编辑器里查找"],["↑ ↓ ← →","在树、菜单、列表框、单选组、分段控制器里移动"]]},about:{title:"版本信息",version:"版本号",buildTime:"构建时间"},manual:{intro:"从目录选择章节，或用菜单名和关键词搜索。",tocLabel:"手册目录",searchPlaceholder:"搜索菜单名或关键词",emptySearch:"未找到匹配的章节",emptySearchHint:"换个关键字试试，例如“主机”“上游服务”“回滚”“拨测”。",clearSearch:"清除搜索",searchResultSummary:(e,n)=>`共匹配 ${e} / ${n} 个章节`,prevSection:e=>`上一章：${e}`,nextSection:e=>`下一章：${e}`,scopeEnv:"环境内",scopePlatform:"平台级",offlineDocLabel:e=>`配套文档 docs/${e}`,offlineHint:"手册已随平台安装，无需访问外网。"},states:{forbiddenPageTitle:"没有权限访问此页面",forbiddenPageBody:"需要相应的角色，请联系环境管理员开通。",forbiddenBlockTitle:"没有权限查看",backHome:"回到运维总览",notFoundTitle:"页面不存在",notFoundBody:"地址可能已经变更。",envGoneTitle:"此环境已不可访问",envGoneBody:"你已不是该环境的成员，或环境已被删除。",switchEnv:"切换环境",noEnvTitle:"尚未分配环境",noEnvBody:"你的账号还没有任何环境的权限。请联系平台管理员把你加为环境成员。",crashTitle:"页面出错了",crashBody:"可以复制错误编号给管理员。",reload:"刷新页面",objectGone:e=>`${e}不存在或已被删除`,backToList:e=>`返回${e}`,loadFailedTitle:"读取失败",copyErrorId:"复制错误编号"}},d={intro:"页面用到的公共组件和它们的各种状态。改组件以后在这里看一遍浅色和深色。",sections:{color:"颜色",kinds:"对象图标和图表颜色",categories:"分类标签",topics:"分节和选项的图标",toolbar:"工具栏",objects:"统计、用量和对象摘要",file:"拖入文件",type:"字体和标志",actions:"按钮和操作",fields:"输入",status:"状态",navigation:"分区导航",data:"数据格式",table:"表格",inset:"详情中的表格",overlay:"弹层和提示",states:"空、错误和读取",charts:"图形"},hostList:"主机列表",hostSearch:"搜索主机名",hostNote:"主机说明",splitHelp:"输入说明后缩窄窗口，再切回桌面宽度。输入会保留，选择另一台主机时清空。",panelReason:"订单服务的主机未通过部署前检查。请确认主机已接入且心跳正常，并检查服务端口、数据库连接和证书后重新执行检查。",briefReason:"主机未通过检查",showBriefReason:"显示短原因",showFullReason:"显示长原因",showReason:"显示阻止原因",hideReason:"隐藏阻止原因",connectionStatus:"显示连接状态示例",colors:{background:"页面",card:"卡片",well:"嵌进去的底",area:"总览的底",fill:"悬停的底",selected:"选中的底",border:"分隔线",control:"控件边框",check:"勾选",primary:"主色",foreground:"正文","muted-foreground":"次要文字",success:"正常",info:"进行中",warning:"注意",destructive:"异常"},typeSample:"发布到 6 台主机 · Release 2026.12",codeSample:"systemctl status hiops-agent",logoTitle:"运维平台",buttons:{primary:"新建工程",outline:"导出",ghost:"查看",quiet:"重置",dashed:"添加一行",danger:"删除",loading:"保存中",disabled:"不可用",more:"更多操作"},disabledReason:"没有写权限",fields:{name:"工程名称",namePlaceholder:"例如 门户升级",product:"产品",count:"并发数",countUnit:"台",start:"计划时间",kind:"方式",enabled:"启用",notify:"完成后通知我",secret:"密钥",remark:"说明",error:"名称不能为空"},products:["门户","主数据","工作流"],kinds:{once:"一次",daily:"每天",weekly:"每周"},tones:{success:"已成功",processing:"执行中",warning:"待确认",error:"已失败",neutral:"未开始"},table:{host:"主机",refreshDemo:"演示刷新",status:"状态",owner:"负责人",updated:"更新时间",actions:"操作",log:"日志",restart:"重启",retire:"退役",empty:"还没有主机",owner1:"王敏",owner2:"李强"},overlay:{modal:"对话框",drawer:"抽屉",tableDrawer:"分页表格抽屉",draftHelp:"填写名称后才能保存。修改名称后，取消、按 Esc 或后退时都可以选择继续编辑。",confirm:"确认框",toast:"提示条",confirmTitle:"删除这个工程？",confirmBody:"删除后不能恢复，已经完成的执行记录会保留。",confirmed:"已删除",saved:"已保存",body:"内容自己滚动，操作在底边。"},states:{pageGuard:"直接打开页面地址时也会检查权限。权限不足时，整个页面显示以下提示。",empty:"还没有交付工程",emptyDesc:"新建一个工程，选好产品版本和目标主机。",noMatch:"没有符合条件的工程",error:"连接超时"},objects:{hosts:"主机",mine:"我登记的",unit:"台",sub:"比昨天多 1 台",online:"在线",offline:"离线",toneNote:"点表示状态，颜色表示种类，两件事分开看。",node:"业务节点",module:"交易网关",region:"区域",east:"华东",edit:"编辑",editor:"抽屉表单",name:"名称",required:"请填写名称",saved:"已保存",condition:"匹配条件",schedule:"时间",scenario:"交付场景",arrowKeys:"按方向键切换，选中项跟随焦点。",search:"搜索主机名或 IP",state:"状态",owner:"负责人",add:"添加主机",applied:"现在按这些条件查："},charts:{cpu:"CPU 使用率",hosts:"主机分布",group:"应用 {n}",line:"节点 {n}",calls:"调用次数",errors:"错误次数",days:"近 14 天执行",others:"其余"}},p={project:{draft:"未开始",planned:"已生成计划",running:"执行中",stopped:"已停止",pending_verification:"待调测",verifying:"调测中",verify_failed:"调测失败",pending_acceptance:"待验收",accepted:"已验收",failed:"失败",abandoned:"已放弃"},execution:{pending:"待执行",queued:"排队中",pending_config:"待配置",running:"执行中",paused:"已暂停",succeeded:"成功",success:"成功",succeeded_with_warnings:"有告警的成功",failed:"失败",unconfirmed:"待核对",manual_intervention:"需人工处理",unavailable:"执行不可用",pending_manual_confirm:"待人工确认",held:"等待继续",waived:"已豁免",skipped:"已跳过",dependency_failed:"因依赖失败跳过",cancelled:"已取消",canceled:"已取消",cancelling:"终止中",timeout:"超时",timed_out:"超时"},stackCommandJob:{queued:"排队中",running:"执行中",success:"成功",fail:"失败",canceled:"已取消",timeout:"超时",unknown:"未知"},stackCheck:{missing:"没有结果",running:"检查中",passed:"通过",failed:"失败",timeout:"超时",unknown:"未知"},scriptNodeSync:{included:"含当前摘要",missing:"未含当前摘要",stale:"回执已过期",unknown:"无有效回执"},release:{queued:"排队中",running:"执行中",succeeded:"成功",failed:"失败",cancelled:"已取消",cancelling:"终止中",pending:"等待中",waiting:"等待放行",skipped:"已跳过",unconfirmed:"待核对"},workflowRun:{pending:"未开始",queued:"排队中",running:"执行中",waiting:"等待中",cancelling:"终止中",succeeded:"成功",failed:"失败",cancelled:"已取消"},workflowStep:{unconfirmed:"待核对",pending:"未开始",skipped:"已跳过",running:"执行中",waiting:"等待中",cancelling:"终止中",succeeded:"成功",failed:"失败",cancelled:"已取消"},switch:{active:"已启用",disabled:"已停用",pending_config:"待配置"},schedule:{active:"已启用",paused:"已暂停",completed:"已完成",cancelled:"已取消"},scheduleOccurrence:{started:"已启动",skipped:"已跳过",blocked:"已阻断",pending:"未开始",failed:"失败"},nodeJob:{queued:"等待节点领取",leased:"节点执行中",succeeded:"已完成",failed:"失败",unknown:"结果待确认",expired:"未领取已过期",rolled_back:"已回退"},nodeMaintenance:{queued:"等待节点领取",leased:"节点执行中",succeeded:"已完成",failed:"失败",rolled_back:"已回退到旧版本",expired:"超时未回执"},managedFile:{present:"文件齐全",absent:"还没有装过",unavailable:"文件不完整"},serviceUnit:{active:"运行中",inactive:"已停止",activating:"启动中",deactivating:"停止中",failed:"失败",reloading:"重载中",maintenance:"维护中"},schedulerFailure:{queued:"等待重试",running:"重试中",done:"后来成功",failed:"重试用完",reconcile:"待核对"},peerProbe:{queued:"等待节点领取",leased:"节点检查中",reachable:"可达",unreachable:"不可达",refused:"节点本地未许可",expired:"超时未回执"},enrollment:{issued:"待接入",claimed:"待启动",online:"已确认",revoked:"已撤销",expired:"已过期"},agent:{registered:"已登记未上报",online:"在线",offline:"离线",disabled:"已停用",maintenance:"维护中",retired:"已退服"},process:{running:"在运行",missing:"没有找到",unknown:"未知"},importRow:{create:"新增",update:"修改",same:"不变",error:"有错"},hostLifecycle:{planned:"规划中",active:"使用中",maintenance:"维护中",retired:"已退役"},inspection:{online:"在线",offline:"离线",none:"未接入",disabled:"已停用",gone:"已退役或删除",pending:"未检查",working:"检查中",failed:"没有读到"},inspectionFile:{match:"一致",mismatch:"不一致",missing:"文件不存在",unchecked:"未核对"},upgrade:{waiting:"待确认",queued:"排队安装",running:"安装中",success:"成功",fail:"失败",canceled:"已放弃"},hostUse:{using:"使用中",returned:"已归还"},account:{active:"正常",must_change:"须改密",pending:"须改密",locked:"已锁定",disabled:"已停用"},tokenHealth:{active:"有效",expiring:"即将到期",expired:"已过期",revoked:"已吊销"},integration:{configured_tested:"已配置并测试通过",configured_untested:"已配置未测试",test_failed:"测试失败",unconfigured:"未配置"},cert:{valid:"有效",ok:"有效",expiring:"即将到期",expiring_soon:"即将到期",expired:"已过期"},check:{passed:"通过",warning:"警告",failed:"不通过",pending:"未调测",unconfigured:"未配置检查",unchecked:"未检查",skipped:"已跳过",running:"检查中",error:"检查出错",waived:"已豁免"},checkVerdict:{pass:"通过",passed:"通过",succeeded:"通过",fail:"失败",failed:"失败",error:"异常",timeout:"超时",pending:"待运行",pending_config:"待配置",running:"运行中"},precheck:{passed:"通过",warning:"警告",failed:"不通过",waived:"已豁免",pending:"未检查"},alert:{open:"待处理",acknowledged:"处理中",resolved:"已恢复",closed:"已关闭",silenced:"已静默"},auditOutcome:{success:"成功",failure:"失败",failed:"失败",denied:"已拒绝"},auditSign:{verified:"签名有效",unsigned:"未签名",invalid:"签名无效"},gatewayCall:{success:"成功",fail:"失败",error:"错误",denied:"已拒绝",rate_limited:"触发限流"},script:{approved:"已登记",revoked:"已停用",unregistered:"未登记"},diffAction:{added:"新增",changed:"变化",removed:"删除",unchanged:"未变"},manifestRevision:{active:"当前生效",pending:"待确认提议",superseded:"历史修订",ignored:"已忽略"}},m={sections:{profile:"基本资料",security:"安全",sessions:"登录设备",tokens:"访问令牌"},navLabel:"个人账号分区",platformRole:"平台角色",platformAdmin:"平台管理员",member:"环境成员",environments:"所在环境",envName:"环境",envClass:"类型",envLevel:"我的级别",noEnvironments:"还没有加入任何环境",password:"修改密码",passwordDesc:"保存后所有设备上的登录同时失效，需要用新密码重新登录。",currentPassword:"当前密码",newPassword:"新密码",confirmPassword:"确认新密码",savePassword:"保存新密码",passwordChanged:"密码已更新，请用新密码登录",expiringSoon:e=>`密码将在 ${e} 天后过期，请及时更换。`,mfa:"双因素认证",mfaOn:"已开启",mfaOff:"未开启",mfaDesc:"开启后，登录时除了密码还要输入验证器应用生成的 6 位验证码。",mfaRecovery:"恢复码",mfaRecoveryLeft:e=>`剩余 ${e} 个`,mfaVerifiedAt:"开启时间",mfaEnable:"开启双因素认证",mfaDisable:"停用",mfaSetupTitle:"开启双因素认证",mfaStep1:"在验证器应用里选“手动输入密钥”，填下面这个密钥。",mfaSecret:"密钥",mfaUri:"链接",mfaStep2:"输入验证器应用显示的 6 位验证码完成开启。",mfaCode:"验证码",mfaCodeInvalid:"请输入 6 位验证码",mfaConfirm:"验证并开启",mfaEnabled:"双因素认证已开启",recoveryTitle:"保存恢复码",recoveryWarn:"恢复码只显示这一次。手机丢失时用它登录，每个只能用一次。请下载或抄写后妥善保存。",recoveryDone:"已保存，关闭",mfaDisableTitle:"停用双因素认证",mfaDisableDesc:"停用后登录只需要密码。请输入当前密码和验证码（或一个恢复码）确认。",mfaDisableNeedCode:"请输入 6 位验证码或一个恢复码",mfaRecoveryCode:"恢复码（没有验证码时填写）",mfaDisabled:"双因素认证已停用",cols:{device:"设备",ip:"来源地址",createdAt:"登录时间",lastSeenAt:"最近活动",expiresAt:"到期时间",actions:"操作",name:"名称",prefix:"令牌前缀",tokenCreated:"创建时间",tokenExpires:"有效期至",lastUsed:"最近使用",status:"状态"},current:"当前设备",revokeSession:"退出",revokeSessionTitle:"退出这台设备？",revokeSessionBody:"该设备上的登录立即失效，需要重新登录。",revokeOthers:"退出其他全部设备",revokeOthersTitle:"退出其他全部设备？",revokeOthersBody:e=>`除当前设备外的 ${e} 个登录将立即失效。`,revokedOthers:e=>`已退出 ${e} 个设备`,sessionRevoked:"已退出该设备",sessionsEmpty:"没有其他登录",unknownDevice:"未知设备",tokensEmpty:"还没有访问令牌",tokensEmptyDesc:"调用平台接口或在流水线里使用平台时，用访问令牌代替密码。令牌继承你的权限。",newToken:"新建令牌",tokenName:"名称",tokenNameRequired:"请输入令牌名称",tokenNameHelp:"写明用途，如“流水线发布”",tokenExpiry:"有效期",tokenExpiryHelp:"最长一年；到期后自动失效",dayUnit:"天",tokenInherit:"令牌继承你的权限：你能在哪些环境做什么，令牌就能做什么。",tokenCreated:"令牌已创建",tokenWarn:e=>`令牌只显示这一次，有效至 ${e}。请立即保存，丢失后只能吊销并重新创建。`,tokenDone:"已保存，关闭",revoke:"吊销",revokeTitle:e=>`吊销令牌“${e}”？`,revokeBody:"使用这个令牌的程序会立即无法访问平台，吊销后不能恢复。",revoked:"令牌已吊销",never:"从未使用",usedFrom:e=>`来自 ${e}`},u={stage:{label:"从沟通资源到服务用户：搭建底层环境，部署汉得产品",overview:"工程师和客户逐项确认服务器、网络、存储和证书，搭好容器平台、数据库、缓存、消息队列、DevOps 和监控，再部署汇联易、H-ZERO、飞搭等 11 个汉得产品，最后用户用上这些产品。",play:"播放动画",pause:"暂停动画",replay:"重新播放",list:"资源清单",resources:["服务器","网络与端口","存储空间","域名与证书"],base:"服务器 · 网络 · 存储",cluster:"容器平台 · 云原生",services:["数据库","缓存","消息队列","DevOps","监控"],products:["H-ZERO","飞搭","H-AI","H-ONE","集星獭","零衍","HMDP","海马汇","鲲苍","行狼"]},subtitle:"汉得基础架构中心",username:"登录名",password:"密码",usernameRequired:"请输入登录名",passwordRequired:"请输入密码",login:"登录",reauthenticate:"请重新登录后继续访问原页面",or:"或",sso:"使用单点登录",ssoNamed:e=>`使用${e}登录`,ldapMode:"目录账号登录",localMode:"返回本地账号登录",ssoErrors:{cancelled:"已取消单点登录，可以重试或使用本地账号登录",not_enabled:"单点登录尚未启用，请使用本地账号登录或联系平台管理员",invalid_state:"单点登录状态已过期，请重新发起单点登录",not_provisioned:"账号尚未由管理员开通，请联系平台管理员",account_disabled:"账号已被停用，请联系平台管理员",identity_conflict:"该账号已关联其他外部身份，请联系平台管理员",provider_unavailable:"单点登录服务暂时不可用，请稍后重试或使用本地账号登录",auth_failed:"单点登录未通过验证，请重试或使用本地账号登录"},ssoErrorFallback:"单点登录未能完成，请重试或使用本地账号登录",badCredentials:"登录名或密码不正确",locked:"尝试次数过多，请 15 分钟后再试，或联系平台管理员解锁",tempExpired:"临时密码已过期，请联系平台管理员重设密码",rateLimited:"登录次数过多，请稍后再试",checking:"正在检查登录状态…",mfaTitle:"输入验证码",mfaDesc:"打开验证器应用，输入为本平台生成的 6 位验证码。",mfaCode:"验证码",mfaCodeRequired:"请输入 6 位验证码",recoveryTitle:"输入恢复码",recoveryDesc:"每个恢复码只能用一次。",recoveryCode:"恢复码",recoveryRequired:"请输入恢复码",verify:"验证",useRecovery:"使用恢复码",useTotp:"使用验证码",backToLogin:"返回",mfaInvalid:"验证码不正确或已过期",setTitle:"设置新密码",expiredTitle:"密码已过期",setDesc:e=>["账号 ",e," 正在用临时密码登录。","设置新密码后才能进入平台，临时密码随即失效。"],expiredDesc:e=>["账号 ",e," 的密码已超过密码策略规定的更换周期。","设置新密码后才能继续使用平台。"],tempPassword:"临时密码",currentPassword:"当前密码",newPassword:"新密码",confirmPassword:"确认新密码",currentRequired:"请输入当前密码",newInvalid:"新密码不满足规则",sameAsCurrent:"新密码不能与当前密码相同",confirmMismatch:"两次输入的新密码不一致",saveNew:"保存新密码",afterSave:"保存后请用新密码重新登录，所有设备上的登录同时失效。",notYou:"不是你的账号？",logout:"退出登录",changed:"密码已更新，请用新密码登录",wrongCurrent:"临时密码不正确"},a=(...e)=>e.filter(([,n])=>n>0).map(([n,t])=>`${n} ${t}`).join(" · "),g={stats:{runningProjects:"进行中的工程",projectsSub:e=>`共 ${e} 个`,checkpointSub:(e,n,t)=>a(["等待确认",e],["预检过期",n],["其他",t]),attentionSub:(e,n,t)=>a(["清单",e],["下线",n],["其他",t]),focusSub:(e,n,t)=>a(["异常执行",e],["预检",n],["告警",t])||"没有要处理的",failed7d:"近 7 天失败执行",failedCompare:e=>e>0?`较前 7 天增加 ${e} 次`:e<0?`较前 7 天减少 ${Math.abs(e)} 次`:"与前 7 天持平",abnormalHosts:"异常主机",hostsBad:(e,n)=>a(["失联",e],["告警",n]),hostsAll:e=>`共 ${e} 台`,unitItem:"项",unitCount:"次",unitHost:"台",unitProject:"个"},attention:{titleMine:"待我处理",titleReadOnly:"需要关注",viewAll:"查看全部",handle:"去处理",view:"查看",kindExecution:"待核对执行",kindManual:"需人工处理",kindPrecheck:"预检未通过",precheckFailed:e=>`${e} 项未通过`,emptyTitle:"当前没有需要处理的事项",emptyDesc:"执行、预检、告警及有权处理的清单与下线事项会汇总在这里。",removalTitle:(e,n,t)=>`${e} · ${n} · ${t}`,manifests:"待确认清单",removals:"待确认下线",runs:"异常执行",prechecks:"失败预检",incidents:"开放告警",more:"加载更多",outdated:"事项状态或权限已变化，已重新读取列表。",loadError:"部分事项读取失败，请重试。",invalid:"待办数据与当前环境不符，请刷新重试。",openError:"暂时无法核实事项状态，请稍后重试。",all:e=>`共 ${e} 项`},projects:{title:"最近的工程",viewAll:"查看全部",cols:{name:"工程名称",scenario:"场景",stage:"阶段",status:"状态",updatedAt:"更新时间"}},trend:{title:"近 14 天执行次数",summary:(e,n)=>`共 ${e} 次，成功 ${n} 次`,aria:"近 14 天执行次数趋势",failed:"失败",others:"其余",emptyTitle:"近 14 天没有执行记录"},nodes:{title:"节点健康",sub:e=>`${e} 台，按业务节点分组`,viewAll:"查看全部",addHost:"添加主机",ungrouped:"未归入",hint:"点击格子查看主机详情",badLabel:"失联",warnLabel:"告警",states:{ok:"正常",warn:"告警",err:"失联",idle:"未接入"},whyOk:"hiops-agent 在线，没有未恢复的告警",whyWarn:"hiops-agent 在线，有未恢复的告警",whyErr:"hiops-agent 离线",whyIdle:"没有接入 hiops-agent",emptyTitle:"还没有纳管主机",emptyDesc:"添加主机并接入执行节点后，此处将以蜂窝图展示全环境节点健康。",aria:"环境节点健康蜂窝图"}},h={sections:{projects:"工程列表",planning:"现场规划",ledger:"交付台账"},scenario:{deploy:"版本部署",upgrade:"补丁升级",scaleOut:"规格扩容",dialingTest:"服务调测",rollback:"回滚"},list:{search:"搜索编号、名称、产品或版本",scenario:"场景",status:"状态",newProject:"新建工程",cols:{name:"工程名称",product:"产品",scenario:"场景",version:"版本",stage:"阶段",status:"状态",creator:"创建人",createdAt:"创建时间",actions:"操作"},exportReport:"验收报告",abandon:"放弃工程",abandonTitle:e=>`放弃工程“${e}”？`,abandonBody:"放弃后工程只读，不能再发起执行；已经执行的结果保留在现网台账里。",abandonReason:"放弃原因",abandoned:"工程已放弃",abandonExpired:"工程状态或权限已变更，请重新核对后再放弃。",empty:"还没有交付工程",prepare:"准备基础环境",firstProject:"安装基础软件或接入已有服务，复杂步骤可用部署模板编排。环境已就绪时，直接新建工程。",emptyDesc:"交付工程记录产品部署、升级、扩容、回滚和调测的进度与结果。",noMatch:"未找到匹配的工程"},ledger:{scope:"范围",scopeEnv:"本环境",scopeAll:"全部环境",cols:{product:"产品",version:"版本",scenario:"场景",project:"工程",env:"环境",acceptedBy:"验收人",acceptedAt:"验收时间",report:"报告摘要",signed:"签收"},signedBy:e=>`已签收 · ${e}`,notSigned:"未签收",empty:"还没有已验收的交付"},create:{deployVersion:"部署此版本",unavailable:"所选版本未就绪或已停用，请选择其他版本。",suggestedName:(e,n,t)=>`${e} · ${n} · ${t}`,versionHelp:"只列已引入并校验通过的版本。",scope:"部署范围",scopeOnly:e=>`只部署 ${e.join("、")}`,scopeAll:"改成全部服务",scopeInvalid:"所选服务与当前版本不匹配，请返回现场规划重新选择，或改成全部服务。",name:"工程名称",nameRequired:"请输入工程名称",nameTooLong:"工程名称不能超过 256 个字",scenario:"场景",version:"目标版本",versionRequired:"请选择目标版本",versionPlaceholder:"搜索版本号",versionFromLedger:"使用现网台账里的版本",versionRollback:"回滚默认使用现网台账中的上一版本，可在回滚范围中核对。",signed:"已签名",unsigned:"未签名",importedAt:e=>`引入于 ${e}`,cannotUpgrade:"不能从现网版本升级",askAdmin:"如需引入其他版本，请联系平台管理员。",description:"描述",submit:"创建工程",created:"工程已创建",noVersions:"版本库里还没有可用的版本",product:"产品",flowTitle:"工程会经过这些步骤",productRequired:"请选择现网产品",noScenarios:"没有可用的交付场景",descriptionTooLong:"描述不能超过 500 个字",versionTitle:"目标版本",versionPick:"在左边选择目标版本后，这里显示版本里的服务、制品和参数。",versionFacts:{product:"产品",version:"版本",signature:"签名",importedAt:"引入时间",services:"版本服务",artifacts:"制品",params:"参数"},tierCount:(e,n)=>`${e} ${n} 个`,countOf:e=>`${e} 个`,versionSourceTitle:"版本来源",noProducts:"本环境还没有已部署的产品，请先部署一个版本。"},detail:{stepsLabel:"工程步骤",prev:"上一步",next:"下一步",readOnlyNote:"工程已结束，只读",failedGate:e=>`失败的项处理完，才能开始${e}`,wrongProject:"返回的数据与当前环境或工程不符，请刷新后重试。",facts:{version:"版本",creator:"创建人",createdAt:"创建时间",product:"产品",scope:"服务范围",selected:e=>e.length>2?`已选 ${e.length} 个服务`:`已选 ${e.join("、")}`,paramSnapshot:"参数快照",planDigest:"计划摘要"},paramSnapshotFrozen:"已冻结",actions:{plan:"生成计划",replan:"重新规划",start:"开始执行",verify:"执行调测",retry:"重试未完成项",skip:"跳过",waive:"豁免","confirm-removed":"确认已下线",reconcile:"核对状态","confirm-succeeded":"确认成功","abandon-item":"放弃处理",stop:"停止执行"},actionDone:{plan:"计划已生成",accept:"工程已验收"},prerequisiteTitle:(e,n,t)=>`${e}“${n}（${t}）”的前置步骤`,prerequisiteName:e=>`${e.kind==="script"?"准备 "+e.name:"分发 "+(e.filename||e.artifactId)}（第 ${e.attemptCount} 次）`,prerequisiteDecision:(e,n,t)=>{const o=n==="confirm-succeeded"?(t==="script"?"请先在主机上核实准备脚本的实际结果。":"请先在主机上核实文件内容与摘要。")+"本次只确认当前步骤，部署脚本仍需执行。":n==="abandon-item"?"仅将当前步骤标为失败，操作理由会记入审计。":"本次只核对当前步骤的回执，后续脚本会按执行结果继续。";return`共 ${e} 个前置步骤待核对。${o}`},reconcileTitle:(e,n)=>`核对“${e}（${n}）”节点实际结果？`,reconcileBody:"将实时查询节点作业回执并回写结果；若节点实际已成功，将自动更新现网台账而不再重复下发。",confirmSucceededTitle:(e,n)=>`人工确认“${e}（${n}）”已成功？`,confirmSucceededBody:"仅在已在目标主机人工核实执行结果成功时使用，确认后将更新现网台账并继续后续步骤。",abandonItemTitle:(e,n)=>`放弃处理待核对项“${e}（${n}）”？`,abandonItemBody:"将把该待核对项标为失败以便后续重试或跳过，操作理由记入审计。",attemptsAction:"尝试历史",attemptsTitle:(e,n)=>`尝试历史 · ${e}（${n}）`,attemptCols:{no:"次序",status:"结果",startedAt:"开始时间",finishedAt:"结束时间",message:"节点输出摘要"},attemptNoLabel:e=>`第 ${e} 次`,stopTitle:e=>`停止执行“${e}”？`,stopBody:"未下发的计划项将立即取消；已在节点运行的脚本会收到停止信号，等待节点确认后更新状态。停止后可重试、重新规划或放弃工程。",replanTitle:e=>`重新规划工程“${e}”？`,replanBody:"将保留已成功项作为历史，丢弃未成功项，并按最新现网台账与现场规划重新生成待执行计划。",executionChanged:"计划或执行结果已更新，请重新核对本次范围后再确认。",verifyTitle:e=>`确认调测“${e}”？`,verifyBody:"将按当前计划冻结参数，并在选定的现网实例上执行检查。",startTitle:e=>`开始执行“${e}”？`,startBody:e=>e===0?"本次没有需要执行的计划项。确认后将冻结计划，可继续调测或验收。":`将执行${e===void 0?"尚未完成的":` ${e} 个`}计划项。执行开始后计划冻结，同一服务同时只有一次执行。`,dispatchOptions:(e,n,t,s)=>[e===void 0?"整体超时自动估算":`整体超时 ${e} 秒`,n!==void 0&&`每批 ${n} 台`,t!==void 0&&`最大并发 ${t}`,s!==void 0&&`失败容忍比例 ${s}%`].filter(Boolean).join("，")+"。",overallTimeoutLabel:"整体超时上限（秒）",overallTimeoutHelp:(e,n)=>`留空自动估算。按当前计划预计为 ${e} 秒（约 ${n}）。指定上限时请填写 60 至 86400 秒。`,autoTimeout:"留空使用默认策略",batchTimeoutHelp:"留空时按分批估算。含主机制品传输的计划默认只限制执行步骤，不设总时限。指定总时限请填写 60 至 86400 秒。",strategy:"调整执行策略",byService:"按服务策略",batchSizeLabel:"每批主机数",maxConcurrencyLabel:"单步最大并发",failureToleranceLabel:"失败容错百分比",retryTitle:"重试未完成项？",retryBody:(e,n)=>`将重新执行 ${e} 个计划项（${n}）。`,retryParts:{failed:e=>`失败 ${e} 项`,cancelled:e=>`已取消 ${e} 项`,pending:e=>`待执行 ${e} 项`},retryEmpty:"当前计划项中没有可重试的失败、已取消或待执行项。",retryIncomplete:"当前计划项明细不全，无法统计准确数量；确认后将由服务端按规则重试失败、已取消及待执行计划项。",retryBlockedUnconfirmed:e=>e?`存在 ${e} 个待核对计划项，请先完成核对、确认成功或放弃后再重试。`:"存在待核对计划项，请先完成核对、确认成功或放弃后再重试。",retryUseLatestParams:"使用最新现场参数重新生成快照",retryUseLatestParamsHelp:"默认沿用上一次执行的参数。切换参数或调整策略会为未完成项创建新执行。未指定的策略按服务配置计算。",retryLatest:"使用最新现场参数。",retryFrozen:"沿用上一次冻结的参数。",skipTitle:(e,n)=>`跳过“${e}（${n}）”？`,skipBody:"跳过后该计划项不再执行，理由记入审计记录。",skipCheckTitle:(e,n)=>`跳过“${e}（${n}）”的调测？`,skipCheckBody:"本计划不再向这个目标派发检查，其他目标照常调测。跳过不计入通过率。",skipDownstreamWarn:e=>`以下下游服务依赖该服务，跳过后将被标记警告“依赖的服务已跳过”：${e.join("、")}`,waiveTitle:(e,n)=>`豁免“${e}（${n}）”的执行失败？`,waiveCheckTitle:(e,n)=>`豁免“${e}（${n}）”的本次调测失败？`,confirmRemovedTitle:(e,n)=>`确认“${e}（${n}）”已在主机手工下线？`,confirmRemovedBody:"确认后将从现网台账中移除该实例，操作理由写入台账历史与审计记录。",reinstallNotice:(e,n)=>`将重装 ${e} 个已在运行的实例：${n.join("、")}`,waiveBody:"只豁免该实例的执行失败，后续调测失败仍需处理。理由记入审计和验收报告。",waiveCheckBody:"只豁免本次调测中该实例的检查失败。重新调测后需要按新结果处理。理由记入审计和验收报告。"},scene:{intro:"缩小范围时请保留前置服务。保存后需要重新核对部署目标和参数。",selectAll:"全选",selected:(e,n)=>`已选 ${e} / ${n} 个`,search:"搜索服务名称",tierDesc:{M1:"基础服务，最先部署",M2:"核心业务服务",M3:"外围与报表服务"},consequence:e=>`将为 ${e} 个服务加载制品和参数。`,saved:"服务选择已保存",save:"保存选择",noServices:"目标版本里没有服务",rollbackIntro:"核对各实例的现网版本和回滚目标。未指定目标时，默认回滚到各实例在现网台账里的上一版本。实际动作以计划预览为准。",rollbackCols:{service:"服务",current:"现网版本",target:"回滚到"},rollbackNone:"现网台账里没有可回滚的上一个版本"},scripts:{cols:{name:"脚本",service:"服务",type:"类型",digest:"摘要",status:"登记状态"},type:{shell:"Shell",sh:"Shell",bash:"Shell",python:"Python",py:"Python",sql:"SQL"},reused:"沿用",changed:"有变化",registerAll:"一键登记全部脚本",registeredAll:"脚本已批量登记"},artifacts:{help:"交付工程会直接使用版本制品。如需单独发布或分发，可将已搬运的软件包登记到当前环境的软件仓库。",registerArtifacts:"登记到软件仓库",registeredArtifacts:(e,n)=>e===0?"这个版本没有可登记的软件包":n===0?`已登记 ${e} 个软件包`:`新增 ${e-n} 个软件包，复用 ${n} 项`},sitePlan:{unavailable:"选择的产品版本已不可用",reselect:"重新选择版本",noRead:"查看部署规划需要工程参数读取权限。",shared:"保存会更新当前环境的产品规划。已开始的交付继续使用原快照。",noBinding:"未规划",bindingHosts:{more:e=>` 等 ${e} 台`,group:(e,n)=>`${e} · ${n} 台`,none:"这个分组现在没有命中主机，部署前检查会拦下",missing:"动态分组已被删除，请重新选",help:"分组命中的主机和上面选的主机合在一起，每次部署前按条件重新算",now:(e,n)=>`现在命中 ${e} 台：${n}。和上面选的主机合在一起，每次部署前按条件重新算`},noVersion:"当前工程尚未指定产品版本，无法核对部署参数。",emptyPlan:"当前工程没有可规划的服务"},precheck:{hostScope:"端口检查只比对部署规划和现网记录。请在主机上核对实际端口占用、磁盘和内存。",run:"执行检查",rerun:"重新检查",planPreview:"计划预览",rollbackSkippedDBs:e=>`回滚不会回退以下数据库：${e.join("、")}`,versionResults:(e,n,t)=>t>1?`检查结果 · 目标版本 ${e||"—"}（${n}/${t}）`:"检查结果",lastRun:"上次检查",onlyIssues:e=>`需要处理 ${e}`,allChecks:e=>`全部 ${e}`,otherProject:"来自同版本的其他工程",historyOnly:"上次结果未满足当前执行条件",noItems:"本次检查没有明细",noTargets:"当前计划没有待检查的回滚目标。",missingVersion:e=>`${e.join("、")} 缺少有效的回滚目标版本编号，无法执行，请重新规划。`,wrongRun:"检查记录与当前环境或目标版本不符，请重新读取。",noRun:"还没有执行部署前检查",noRunDesc:"执行检查后，这里逐主机列出检查结果。",running:"正在检查节点、端口、数据库连接和证书。",cols:{category:"检查项",status:"结果",message:"说明",actions:"操作"},category:{node_online:"节点在线",node_maintenance:"主机维护",artifact_stage:"制品暂存",port_check:"端口冲突",connectivity_db:"数据库连通",database_registration:"数据库登记",connectivity_store:"对象存储连通",params_valid:"参数",certificate_expiry:"证书",deploy_mode:"部署方式",k8s_cluster:"容器集群",k8s_manifest:"容器清单",planning_hosts:"规划主机"},fix:{plan:"去规划",node:"看节点",cert:"看证书"},waive:"豁免",nonWaivable:"不能豁免，修好后重新检查",waived:"已豁免",waiveTitle:e=>`豁免检查项“${e}”？`,waiveBody:"只豁免本次检查的这一项。理由将写入审计记录。",planCols:{diff:"版本差异",script:"执行脚本",artifact:"制品摘要",from:"现网版本",version:"版本",reason:"说明"},versionChange:(e,n)=>`${e} → ${n}`,scriptNote:e=>`执行脚本 ${e}`,planIssue:e=>`不能执行：${e}`,planIssueNotice:e=>`${e} 个计划项不能执行，修好后重新规划，或跳过这些计划项后才能启动。`,templateSteps:"模板步骤",rollout:"分批策略",planEmpty:"还没有生成计划",planEmptyDesc:"执行检查前先生成计划：按场景、目标版本、现网台账和部署规划算出每个服务的动作。",planCount:(e,n,t)=>[`执行 ${e} 项`,n&&`不变 ${n} 项`,t&&`跳过 ${t} 项`].filter(Boolean).join("，")},run:{located:(e,n)=>`已定位待确认下线项 · ${e}（${n}）`,itemGone:"此下线事项已失效、状态已变化或不属于当前工程。",itemDenied:"当前仅可查看工程，无法处理该下线事项。",backHome:"返回运维总览",clearLocation:"取消定位",rule:{M1:"按依赖顺序逐个部署，一个失败，后面的全部取消",M2:"按依赖顺序逐个部署，一个失败，后面的全部取消",M3:"按依赖并行部署，一个失败只影响依赖它的服务"},tier:e=>`${e} 服务部署`,allTiers:"全部",order:e=>`按 ${e.join("、")} 的顺序部署，前一层全部成功才开始下一层`,tierFailed:e=>`失败 ${e}`,tierWaiting:e=>`待处理 ${e}`,tierNoDeploy:"无需部署",tierNoCheck:"无需调测",tierShort:{M1:"M1 基础",M2:"M2 核心",M3:"M3 外围"},cols:{service:"服务名称",serviceTarget:"服务与目标",target:"目标",action:"动作",exec:"部署状态",check:"调测状态",duration:"耗时",remark:"说明与错误",actions:"操作"},action:{install:"安装",upgrade:"升级",skip:"不变",scale_out:"扩容",check:"检查",rollback:"回滚",remove:"下线"},removeSource:(e,n,t)=>`现网版本 ${e}${n?` · 卸载脚本 ${n}`:t?" · 无卸载脚本，需手工下线":""}`,log:"日志",legend:{ok:"成功",fail:"失败",run:"执行中",pending:"未开始"},empty:"还没有执行计划",emptyDesc:"请先核对范围并生成计划。",viewChecks:"查看检查项"},verify:{markHint:"勾选只用于在表格与蜂窝间定位实例，不改变调测范围。",passRate:(e,n)=>`通过率 ${e}${n?"，不含未配置检查的":""}`,legend:{passed:"通过",failed:"不通过",pending:"待检查",unconfigured:"未配置检查",skipped:"不用检查",waived:"已豁免"},failedCheck:(e,n)=>n?`${e}：${n}`:`没有通过：${e}`,details:"检查明细"},accept:{summary:{total:"计划项",succeeded:"成功",unchanged:"不变",failed:"失败",waived:"豁免",checksPassed:"调测通过",checksFailed:"调测不通过",checksPending:"待调测",checksSkipped:"调测跳过",checksWaived:"调测豁免",checksUnconfigured:"未配置检查"},accept:"验收",acceptTitle:e=>`验收工程“${e}”？`,acceptBody:"验收后生成不可变的验收报告，工程变为只读。",blocker:e=>e,report:"验收报告",reportVersion:"验收版本",manifestDigest:"清单摘要",planDigest:"计划摘要",reportDigest:"报告摘要",executor:"执行人",acceptedBy:"验收人",signoff:"记录签收",signedBy:"签收人",signedByRequired:"请输入签收人",signoffNote:"签收说明",signed:"已记录签收",export:"导出报告",exportJson:"导出 JSON",exportXlsx:"导出工作簿",exportPdf:"导出 PDF",snapshotItems:"服务部署与检查明细",executionId:"执行编号",openProject:"查看交付工程",openLedger:"查看交付台账",openCatalog:"查看现网实例",waivers:"豁免记录",waiverCols:{step:"步骤",item:"计划项",reason:"理由",actor:"操作人",at:"时间"}},versions:{search:"搜索版本号或产品",import:"引入版本",cols:{version:"版本号",product:"产品",signature:"签名",services:"服务数",upgradeFrom:"可升级来源",creator:"引入人",createdAt:"引入时间",actions:"操作"},signed:"已签名",unsigned:"未签名",empty:"版本库里还没有产品版本",emptyDesc:"产品版本是交付的依据：引入后不可变，工程从这里选目标版本。",noMatch:"未找到匹配的版本",tabs:{services:"服务与依赖",params:"参数定义",scripts:"脚本",artifacts:"制品",diff:"版本差异"},facts:{product:"产品编码",digest:"清单摘要",creator:"引入人",createdAt:"引入时间",upgradeFrom:"可升级来源"},serviceCols:{name:"服务",tier:"层级",depends:"层内依赖",mode:"部署形态",hostTemplate:"主机模板",databaseTemplate:"数据库模板",artifacts:"制品"},mode:{host:"主机",database:"数据库",dual:"主机或 Kubernetes",container:"Kubernetes",none:"无需部署"},paramCols:{key:"参数",scope:"范围",type:"类型",required:"必填",default:"缺省值",description:"说明"},paramScope:{environment:"环境参数",service:"服务参数"},paramType:{string:"文本",int:"整数",bool:"开关",host_list:"主机列表",secret:"密文",jdbc:"数据库连接",port:"端口"},scriptCols:{name:"脚本"},artifactCols:{file:"文件",image:"镜像",name:"制品",service:"服务",type:"类型",version:"版本",digest:"摘要",size:"大小"},artifactType:{package:"软件包",file:"文件",sql:"SQL 脚本","docker-image":"容器镜像","base-image":"基础镜像",image:"镜像",config:"配置",template:"模板",archive:"归档包",binary:"二进制"},filesTitle:"版本文件（SQL 与容器清单）",filesEmpty:"本版本未附带独立 SQL 或容器清单文件",fileCols:{service:"服务",kind:"文件类型",path:"相对路径",digest:"摘要",size:"大小"},fileKind:{sql:"SQL 脚本",sql_rollback:"SQL 回退脚本",container_manifest:"容器清单"},diffWith:"对比版本",diffPick:"选择另一个版本",diffSections:{services:"服务",artifacts:"制品",scripts:"脚本",parameters:"参数定义"},diffCols:{key:"名称",service:"服务",action:"变化",category:"差异类别",detail:"说明与摘要"},diffHint:"选择另一个版本，按服务、制品、模板、脚本、参数定义列出新增、删除和变化。",importTitle:"引入产品版本",sourcePath:"交付目录或清单",sourcePathHelp:"选择目录，或填写相对交付源目录的路径，例如 orders/1.0.0/manifest-v2.json。",sourceEmpty:"暂无建议目录。可填写目录或清单的相对路径，例如 orders/1.0.0/manifest-v2.json。",sourceUnavailable:"未能读取建议目录。可直接填写相对路径，或检查交付源目录设置。",sourceRequired:"请输入交付目录或清单的相对路径",sourceLayout:"如何整理交付目录",sourceExamples:["按产品编码、版本号、服务名逐层建目录，如 orders/1.0.0/api。上方填写到版本号即可。","主机部署每个服务放一个 JAR。多个服务可以共用版本目录里的 install.sh 或 template.json，二选一。服务目录有自己的安装脚本或模板时优先使用。","容器部署放 deployment.yaml。同一服务也提供主机安装文件时，可在工程里选择部署方式。","数据库单独建目录，如 orders/1.0.0/orders-db。放入 init.sql 和可选的 rollback.sql，默认使用同名 PostgreSQL 连接，也可以在部署规划里选择。","参数放在版本目录的 parameters.json，检查项放在各服务目录的 checks.json，分别使用清单的 parameters 和 checks 数组。","需要声明依赖、升级来源或签名时，请在版本目录提供 manifest-v2.json。目录中有清单时只按清单引入。"],publicKey:"签名公钥",publicKeyHelp:"用 Base64 编码的 Ed25519 公钥校验清单签名。",requireSignature:"必须带有效签名",startImport:"开始引入",disabledTag:"已停用",disabledNotice:e=>`这个版本${e?`已由 ${e} `:"已"}停用，新建交付工程时不能再选它，已有工程不受影响。`,disable:"停用",enable:"恢复使用",disableTitle:e=>`停用版本“${e}”？`,disableConfirm:"停用后，新建交付工程时不能再选这个版本，已有工程照常执行。",disabledDone:"版本已停用",enabledDone:"版本已恢复使用"},params:{tabs:{plan:"部署目标",environment:"环境参数",service:"服务参数",history:"参数历史"},version:"产品版本",noVersionTitle:"还没有可用的产品版本",noVersionDesc:"引入版本后，可按服务清单规划部署目标和参数。",planCols:{service:"服务",hosts:"部署目标"},editBinding:"编辑规划",bindingTitle:e=>`编辑规划“${e}”`,hosts:"目标主机",group:"动态分组",replicas:"实例数",port:"端口",targetKind:"部署方式",containerTarget:"环境容器清单",databasePlan:e=>e?`数据库连接（待选择 ${e}）`:"数据库连接",databasePending:e=>`请为${e.join("、")}选择本环境的数据库连接`,portHint:"部署脚本和检查可直接使用这个端口。预检会核对同机占用，不需要端口时可留空。",spec:"规格",saved:"已保存",outdated:(e,n)=>`改过的 ${e} 还没部署到 ${n}，现网用的仍是旧值。`,andMore:(e,n)=>e.length>3?`${e.slice(0,3).join("、")} 等 ${e.length} 个${n}`:e.join("、"),paramUnit:"参数",serviceUnit:"服务",redeploy:"重新部署",fill:"去填写",validation:e=>`${e}。部署前要补齐，可以分几次保存。`,paramCols:{key:"参数",service:"服务",value:"值",source:"来源与更新时间",actions:"操作"},versionDefault:"版本默认",suggested:"建议值，未保存",adoptCount:e=>`采用配置建议（${e}）`,adoptTitle:"确认采用配置建议",adopt:"确认采用",adoptHint:e=>`以下参数将保存到当前环境的 ${e} 规划中。以后修改配置中心的值，不会自动更新这里。`,fromConfig:(e,n)=>`${n?"服务 "+n:"环境配置"} · 修订 ${e}`,sensitive:"已设置",notSet:"未设置",needed:"还没填",edit:"修改",editTitle:e=>`修改参数“${e}”`,value:"值",sensitiveHelp:"留空会保留已保存的密文。",search:"搜索参数",services:"服务",specCols:{planned:"本次规格",running:"运行中"},instances:e=>`${e} 个实例`,specCpu:"CPU",specMem:"内存",specCpuApply:"CPU 申请",specCpuLimit:"CPU 限制",specMemApply:"内存申请",specMemLimit:"内存限制",noRunningSpec:"现网无运行记录",unitCore:"核",unitMilli:"毫核",empty:"这个版本没有定义参数",historySearch:"搜索产品、服务、参数或操作人",historyCols:{at:"变更时间",category:"类别",scope:"产品 / 适用范围",key:"参数名",action:"动作",oldValue:"变更前",newValue:"变更后",actor:"操作人"},historyCategory:{spec:"规格参数",site_plan:"现场规划"},historyAction:{create:"新增",update:"修改"},historyEmpty:"还没有参数变更记录",historyEmptyDesc:"新增、修改或删除部署规划、环境、服务和规格参数后，变更记录会按时间顺序保存在这里。"},catalog:{search:"搜索服务名或应用标识",noMatch:"没有匹配的服务",pickService:"选择服务",missingService:"这个版本不包含指定服务，请重新选择。",versionChanged:"产品版本已变化，请重新选择。",selectVersion:e=>`选择产品版本，查看${e}。`,allServices:"全部服务",show:"展开服务详情",hide:"收起服务详情",inventoryHint:"本环境中这些服务的实际交付版本可能不同。",tabs:{checks:"检查项",instances:"现网实例"},checkCols:{name:"名称",kind:"类型与位置",target:"目标",expect:"期望"},checkKind:{http:"HTTP",tcp:"TCP",process:"进程",script:"登记脚本",workload:"工作负载",connection:"数据库连接"},databaseBinding:"规划中的连接",appliedWorkload:"已部署的工作负载",execution:{platform:"平台侧",node:"节点侧"},checksEmpty:"还没有配置检查项",noChecks:"未配置",viewChecks:e=>`查看 ${e} 项`,instanceCols:{target:"部署目标",kind:"形态",version:"交付版本",installation:"软件发布",acceptance:"工程验收",previousVersion:"上一版本",template:"模板版本",artifact:"制品摘要",params:"参数快照",lastExecution:"最近执行",lastCheck:"最近检查",lastCheckAt:"检查时间",external:"台账外操作",actions:"操作"},viewExecution:"执行记录",externalChangesBadge:e=>`待核对 ${e}`,instanceTitle:(e,n)=>`${e} · ${n}`,deliveryEvidence:"交付与验收",installEvidence:"软件发布回执",pending:"待核对",reviewed:"已核对",hostWide:"整台主机",eventAt:"变更时间",eventScope:"影响范围",eventSource:"来源",eventSummary:"操作内容",eventActor:"操作人",eventReviewer:"核对人",eventReviewedAt:"核对时间",emptyPending:"当前实例没有待核对变更",emptyReviewed:"当前实例没有已核对变更",eventHint:"主机级操作由同机服务共享。核对只标记已看过的变更，不会修改交付版本、安装回执或验收结果。",project:"交付工程",projectState:"工程状态",acceptedAt:"验收时间",signedAt:"客户签收",application:"应用标识",package:"安装制品",installationTime:"回执时间",configRevision:"配置修订",configDigest:"配置摘要",installHint:"这里显示独立软件发布确认安装的版本和配置。产品交付版本以工程记录为准。",openChanges:"变更明细",externalSource:{release:"软件发布",deploy_stack:"部署堆栈",ops_job:"运维作业",stack_ops:"堆栈命令",k8s_drift:"容器集群漂移",delivery_remove:"交付下线"},acknowledgeExternal:"确认已核对",acknowledgedExternal:e=>`已核对 ${e} 条变更`,acknowledgeExternalTitle:e=>`确认已核对选中的 ${e} 条变更？`,acknowledgeScope:e=>e?`其中 ${e} 条为主机级操作，核对后该主机上的所有服务都会同步标记。`:"只标记当前服务的这些变更。",k8sDriftCheck:"容器漂移检查",k8sDriftResult:(e,n)=>`已比对 ${e} 个集群对象，发现 ${n} 处漂移`,instancesEmpty:"现网台账里还没有对应的实例",live:{action:"读集群规格",title:e=>`集群里的运行规格 · ${e}`,intro:"按最近一次成功部署的清单读取集群，与每个对象下发时的规格比较。",ready:"已就绪",waiting:"未就绪",failed:"任务失败",missing:"对象缺失",count:e=>`共 ${e} 个工作负载`,changed:"服务已有新的部署记录。这里显示最新结果，请刷新现网实例。",empty:"这份部署清单没有可读取的工作负载",completions:"完成数",replicas:"副本",replicasValue:(e,n)=>`就绪 ${e} / 期望 ${n}`,images:"镜像",cpu:"CPU 请求/上限",memory:"内存请求/上限",pair:(e,n)=>`${e} / ${n}`,applied:e=>`已下发 ${e}`,differs:"与下发不同",same:"与下发一致"},timing:"等待与重试",timingValue:(e=0,n=0,t=0,s=0)=>[e&&`等待 ${e} 秒`,n&&`每 ${t} 秒重试，最多 ${n} 次`,s&&`超时 ${s} 秒`].filter(Boolean).join("，"),facts:{app:"应用标识",replicas:"默认实例数",timeout:"部署超时"}}},v={eventKinds:{deploy:"发布",rollback:"回滚",retry:"重试",release:"发布","release.status":"发布状态","release.cancel_requested":"取消发布","release.targets_skipped":"跳过节点","release.maintenance":"维护提醒",task:"节点任务","task.claimed":"节点领取","task.queued":"任务排队","task.running":"节点执行","task.succeeded":"节点完成","task.failed":"节点失败","task.cancelled":"任务取消"},releases:{create:"快速发布",confirming:"正在等待节点核对安装结果。系统会自动更新进度，无需重复发布。",cols:{nodes:"节点数"},op:{deploy:"部署",retry:"重试",rollback:"回滚"},name:"发布名称",artifact:"软件包制品",config:"配置文件",configVersion:"配置版本",nameInvalid:"发布名称不超过 160 字节，也不能含控制字符",nameHint:"留空时按“应用标识 制品版本”自动生成",pickNodes:"对哪些节点执行",pickNodesAll:(e,n)=>`全选（${e} / ${n}）`,pickNodesRequired:"请至少选择一个节点",maintenanceTitle:"向维护中的主机发布？",maintenanceLabel:e=>`维护中 · ${e}`,blockedNode:(e,n)=>`${e}（${n}）`,excluded:(e,n)=>`已排除 ${n} 个当前不可用的节点，包括 ${e}。`,noAvailable:"当前没有可用节点，请核对节点状态后再试。",retryPickTitle:e=>`重试发布“${e}”？`,retryPickBody:"只会重新下发到选中的失败或已取消节点。",configHint:"留空时沿用这个应用在本环境上次成功发布的配置；首次发布需要选择",nodes:"目标执行节点",maxDownloads:"最大并发下载节点数",maxInstalls:"最大并发安装节点数",submit:"发起发布",created:"发布任务已创建",cancel:"终止",retry:"重试",rollback:"回滚",cancelTitle:e=>`终止发布“${e}”？`,cancelBody:"终止后尚未执行的节点将取消，已执行完成的节点不会自动回滚。",rollbackSource:"上一发布",rollbackChoose:"选择要恢复的发布",rollbackDifferent:"节点的上一发布不同。每次只恢复一组的制品和配置，请先选择发布。",rollbackGroup:(e,n,t,s)=>`${e} · ${s>1?t+" 等 "+s+" 台":t} · ${n}`,rollbackTitle:e=>`回滚发布“${e}”？`,rollbackBody:"创建回滚发布，将所选节点的制品和配置恢复到上一版本。",prodConfirmTitle:e=>`在生产环境发起发布“${e}”？`,prodConfirmBody:"该发布将向生产环境目标节点下发软件包并生效。",prodRetryTitle:e=>`在生产环境重试发布“${e}”？`,prodRetryBody:"将基于此次发布创建重试任务，向生产环境节点重新下发软件包。",prodRollbackTitle:e=>`在生产环境回滚发布“${e}”？`,prodRollbackBody:"创建回滚发布，将所选生产节点的制品和配置恢复到上一版本。",invalidSlug:"标识需以字母或数字开头，仅含字母、数字、下划线和连字符",detailPage:{nodesTitle:"节点执行明细",progressTitle:"发布进度",phoneNodes:"发布信息与节点",logsTitle:"发布事件日志",facts:{app:"应用",artifact:"制品",op:"类型",createdAt:"发起时间"},nodeCols:{node:"节点",status:"状态",progress:"进度",attempt:"尝试次数",message:"说明",updatedAt:"更新时间"},noEvents:"还没有发布事件"}},workflows:{search:"搜索编排名称",noMatch:"未找到匹配的编排模板",detailTitle:(e,n)=>`${e} · v${n}`,stepsLabel:"编排步骤",stepAfterText:e=>`在 ${e} 之后`,neverRun:"未运行",createTemplate:"新建编排模板",editTemplate:"新建修订",startRun:"启动运行",tplCols:{name:"模板名称",revision:"最新修订",steps:"步骤数",lastRun:"最近运行",createdAt:"修订时间",actions:"操作"},runCols:{id:"运行编号",revision:"修订",state:"状态",owner:"发起人",createdAt:"开始时间",duration:"耗时"},name:"模板名称",stepTitle:(e,n)=>n?`步骤 ${e} · ${n}`:`步骤 ${e}`,removeStep:(e,n)=>n?`删除步骤 ${e} · ${n}`:`删除步骤 ${e}`,addStep:"添加步骤",stepKey:"步骤标识",stepKind:"步骤类型",stepAfter:"前置步骤",stepKinds:{foundation:"基础软件",deploy:"软件发布",wait_acceptance:"等待工程验收",checkpoint:"人工确认"},eventActions:{submit:"提交运行",start:"启动运行",trigger:"手动触发",approve:"通过检查点",reject:"拒绝检查点",retry:"从失败处续跑",cancel:"终止运行",pending:"等待中",waiting:"等待中",running:"执行中",succeeded:"成功",failed:"失败",skipped:"已跳过",cancelled:"已终止"},deliveryProject:"交付工程",cycleError:"步骤依赖存在循环，请修正后再保存",needStep:"编排模板至少需要一个步骤",acceptanceHint:"启动时选择交付工程。完成验收后，编排自动继续。",openProject:"打开交付工程",saved:"编排模板已保存",started:"编排运行已启动",selectRevision:"模板修订",searchRevision:"搜索模板名称或修订号",optionsFailed:"无法读取模板修订列表，请重试",revisionFailed:"无法核对所选模板修订，请重新读取",revisionOption:(e,n,t)=>t?`v${e}（最新）· ${n} 步`:`v${e} · ${n} 步`,startTitle:(e,n)=>`启动编排“${e}” (v${n})`,prodStartBody:"该编排将在生产环境按步骤自动推进执行，请核对目标后再确认。",startConfirm:"启动运行",emptyTemplates:"还没有编排模板",emptyTemplatesDesc:"添加软件发布、等待工程验收或人工确认步骤，按前置条件自动推进。",emptyRuns:"这个模板还没有运行过",emptyRunsDesc:"启动一次运行后，这里列出每次运行；点开始时间看每一步的进度与事件日志。",detailPage:{stepsTitle:"步骤状态",actionTitle:(e,n)=>`${e}“${n}”？`,waitingTitle:e=>e>1?`${e} 个步骤等人确认`:"等人确认，确认后才继续",waitingFor:e=>`等人确认：${e}`,waitingNext:e=>`通过后执行 ${e}`,eventsTitle:"运行事件日志",workflowScope:"编排",systemActor:"系统调度",facts:{revision:"模板修订",owner:"发起人",createdAt:"开始时间"},stepCols:{key:"步骤标识",kind:"类型",state:"状态",started:"开始时间",ref:"关联任务",reason:"说明"},retry:"从失败处续跑",cancel:"终止运行",prodActionTitle:(e,n)=>`在生产环境对“${n}”执行“${e}”？`,prodActionBody:"该操作将在生产环境继续推进编排步骤执行。",actionDone:"编排操作已提交",noEvents:"还没有运行事件"}},schedules:{search:"搜索定时任务名称或模板",create:"新建定时任务",editTitle:e=>`修改定时任务“${e}”`,edit:"修改",edited:"定时任务已修改",editHint:"保存后会建立新计划。点任务名称或触发记录，再点“上一版计划”可查看原计划。",editPausedHint:"这个定时任务正在暂停，保存后仍保持暂停，需要时在列表里恢复。",cols:{name:"任务名称",template:"编排模板",rule:"执行规则",timezone:"计划时区",nextRun:"下次执行（现场时间）",lastResult:"上次结果",state:"状态",actions:"操作"},kind:{once:"执行一次",daily:"每日执行",weekly:"每周执行"},missed:{skip:"跳过错过窗口",latest:"补跑最近一次"},name:"任务名称",template:"编排模板",ruleKind:"调度频次",timezone:"时区",localStart:"首次执行当地时间",localStartHelp:"按所选时区填写，首次执行时间须晚于当前时间。",weekdays:["周日","周一","周二","周三","周四","周五","周六"],weekday:"执行日",weeklyRule:(e,n)=>`每${e} ${n}`,dailyRule:e=>`每日 ${e}`,onceRule:e=>`一次 ${e}`,weeklyHelp:(e,n)=>`按${n}，从首次执行日起，${e} 执行。`,firstAt:(e,n)=>`首次执行 ${e}（${n}）`,siteAt:e=>`现场时区 · ${e}`,planAt:e=>`计划时区 · ${e}`,plannedTime:e=>`当地时间 ${e}`,zoneOption:(e,n)=>e===n?n:`${e}（${n}）`,zoneNames:{"Asia/Shanghai":"北京时间","Asia/Hong_Kong":"香港时间","Asia/Singapore":"新加坡时间","Asia/Tokyo":"东京时间","Europe/London":"伦敦时间","Europe/Berlin":"柏林时间","America/New_York":"纽约时间","America/Los_Angeles":"美国太平洋时间",UTC:"协调世界时"},utcCreatedAt:"触发时间（UTC）",utcScheduledAt:"计划时间（UTC）",utcNextRun:"下次执行（UTC）",timezonePending:"正在读取现场时区，也可以直接选择时区。",timezoneError:"未能读取现场时区，请手动选择时区。",timezoneInvalid:"无法识别这个时区，请重新选择。",futureStart:"首次执行时间须晚于所选时区的当前时间。",nameRequired:"请输入任务名称",templateRequired:"请选择编排模板",templateMissing:"需要先创建编排模板。",readingTemplate:"正在读取所选修订…",manualProjectRequired:"需在启动时选择交付工程，无法定时执行",templateSteps:(e,n)=>n?`共 ${e} 步，其中软件发布 ${n} 步`:`共 ${e} 步（人工确认）`,goTemplates:"前往编排流程",missingReceipt:"未收到有效的创建回执，请刷新列表核对任务。",zonePlaceholder:"选择时区",triggerUnconfirmed:"本次执行未获受理，请查看触发记录。",replayedWithBlocked:(e,n)=>`${e}（原受阻原因：${n}）`,priorBlocked:e=>`原受阻原因：${e}`,skipped:"已跳过的时段可另行手动执行一次。",fixedRevision:(e,n)=>`${e} · 修订 ${n}`,localStartPlaceholder:"选择日期和时间",timezones:{"Asia/Shanghai":"北京时间（UTC+8）","Asia/Hong_Kong":"香港时间（UTC+8）","Asia/Singapore":"新加坡时间（UTC+8）","Asia/Tokyo":"东京时间（UTC+9）",UTC:"协调世界时（UTC+0）","Europe/London":"伦敦时间（UTC+0）","America/New_York":"纽约时间（UTC-5）"},missedPolicy:"错过窗口策略",created:"定时任务已创建",pause:"暂停",resume:"恢复",runNow:"立即执行",history:"触发记录",replay:"重放",paused:"定时任务已暂停",resumed:"定时任务已恢复",cancel:"取消任务",cancelTitle:e=>`取消定时任务“${e}”？`,cancelContent:"取消后不再触发，任务从列表中移除。已触发的运行、触发记录和通知设置都保留，任务名称可以再用。取消后不能恢复。",cancelKeep:"保留任务",cancelled:"定时任务已取消",cancelUnconfirmed:"没有收到取消回执，请刷新后确认任务状态",triggered:"已手动触发一次运行",replayed:"已重放此次触发",triggerReason:"触发说明",definition:"任务配置",previousPlan:"历史计划",currentPlan:"当前计划",olderPlan:"上一版计划",newerPlan:"下一版计划",backToCurrent:"返回当前计划",occCols:{trigger:"触发方式",scheduledAt:"计划时间（现场时间）",createdAt:"触发时间（现场时间）",state:"状态",run:"编排运行",reason:"说明",actions:"操作"},triggerKind:{scheduled:"定时触发",manual:"手动触发"},empty:"还没有定时任务",emptyDesc:"定时任务按指定时区和频次自动触发编排模板运行，支持暂停、恢复、取消与手动重放。",noMatch:"未找到匹配的定时任务",noOccs:"还没有触发记录",neverTriggered:"尚未触发"}},y={softwareSearch:["Redis","PostgreSQL","MySQL","MariaDB","ClickHouse","Kubernetes","kubeadm","K8s 安装","离线容器镜像","OCI","containerd","RabbitMQ","数据库","中间件","消息队列","复用","基础环境","接入已有"],sections:{templates:"部署模板",groups:"组合模板",components:"步骤组件",software:"基础软件",workflows:"编排流程",schedules:"定时任务"},status:{pending:"等待中",running:"执行中",succeeded:"成功",succeeded_with_warnings:"成功（有警告）",failed:"失败",unconfirmed:"待核对",manual_intervention:"待人工处理",skipped:"已跳过",cancelled:"已终止"},templates:{search:"搜索模板名称或版本",searchGroup:"搜索组合模板名称",add:"新建模板",addGroup:"新建组合模板",import:"导入模板",cols:{name:"模板名称",version:"版本",steps:"步骤数",params:"参数数",updatedAt:"更新时间",actions:"操作"},groupCols:{name:"组合模板名称",version:"当前版本",members:"成员数",description:"说明",updatedAt:"更新时间",actions:"操作"},deploy:"部署",edit:"编辑",view:"查看",saveAs:"另存为",export:"导出",saveAsTitle:e=>`将模板“${e}”另存为本地副本`,saveAsName:"新模板名称",saveAsVersion:"版本号",saveAsDesc:"说明",savedAs:"已另存为环境本地模板",empty:"还没有部署模板",emptyDesc:"新建模板时，可从安装脚本和就绪检查生成步骤，也可以导入已有模板。",groupEmpty:"还没有组合模板",groupEmptyDesc:"选择几个部署模板，设置前后顺序后一起部署。",noMatch:"未找到匹配的模板",groupTitle:"新建组合模板",groupName:"组合模板名称",groupDesc:"说明",groupAddMember:"添加成员",groupMemberKey:"成员标识",groupMemberTemplate:"部署模板",groupMemberVersion:"模板版本",groupMemberDepends:"前置成员",memberTitle:(e,n)=>n?`成员 ${e} · ${n}`:`成员 ${e}`,removeMember:(e,n)=>n?`删除成员 ${e} · ${n}`:`删除成员 ${e}`,groupNeedMember:"至少添加一个模板成员",groupNoMatch:"未找到匹配的组合模板",groupCreated:"组合模板已创建",execParamFrom:e=>`来自 ${e.join("、")}`,execVersion:"组合模板版本",editGroupTitle:(e,n)=>`编辑组合模板“${e}”${n?" · "+n:""}`,groupSaved:"组合模板已保存",groupOverwriteTitle:(e,n)=>`保存组合模板“${e}”的 ${n}？`,groupOverwrite:"保存会覆盖当前版本的成员和说明，其他版本不变；已创建的堆栈不受影响。要保留原内容，请用“另存为新版本”。",groupBranched:"已另存为新版本，并切换为当前版本",groupBranchInfo:"新版本保存后切为当前版本，原版本保留，部署时仍可以选它。",deleteGroup:"删除",deleteGroupTitle:e=>`删除组合模板“${e}”？`,deleteGroupBody:"删除后，这个组合模板和它的所有版本都不能再启动；已创建的堆栈和执行记录不受影响，组合模板记录保留。",groupDeleted:"组合模板已删除",groupVersions:"版本",groupVersionCols:{version:"版本",description:"说明",members:"成员数",count:"部署次数",by:"更新人 / 更新时间",actions:"操作"},groupVersionsEmpty:"没有版本记录",groupHistory:e=>`正在看历史版本 ${e}，只读；部署时可以选它。`},editor:{newTitle:"新建部署模板",startFrom:"从头填写，或者：",tabs:{basic:"基础信息",steps:"部署步骤",params:"模板参数",ops:"堆栈运维"},name:"模板名称",version:"版本号",description:"说明",required:e=>`请填写${e}`,save:"保存模板",saved:"模板已保存",back:"返回列表",cycleError:"步骤依赖存在循环，请修正后再保存",overview:{title:"模板概况",steps:"部署步骤",params:"模板参数",ops:"堆栈运维",updatedAt:"更新时间",count:e=>`${e} 个`,unmet:e=>`${e} 个步骤缺执行条件：可以先保存模板，部署前要补齐，否则部署会在这些步骤失败。`,goSteps:"去看步骤",next:"接下来",nextSteps:"从步骤库添加步骤，或从步骤组件插入一组常用步骤。",nextParams:"步骤里用到的变量在这里声明，部署时按类型生成输入框（主机、开关、密码）。",nextOps:"日常运维命令和服务状态检查，可选。"},steps:{library:"添加步骤",libraryEmpty:"本环境没有可用的步骤类型",libraryError:"步骤类型读取失败，点此重试",unmetDefault:"本环境暂不满足这个步骤的执行条件",unmetHint:e=>`${e}，可以先编排`,unmetShort:"待配置",unmetBody:"可以先编排、保存模板；部署前要补齐，否则部署预检和执行会在这一步拦下。",goConfig:"去配置",fromComponent:"从组件插入",componentTitle:"选择要插入的组件",componentEmpty:"还没有可插入的步骤组件",componentInserted:(e,n)=>`已从组件“${e}”插入 ${n} 个步骤`,empty:"还没有部署步骤",emptyDesc:"从上方步骤库添加步骤，或从步骤组件插入一组常用步骤。",selectTip:"选择步骤以编辑属性与执行策略",requiredBy:e=>`先取消“${e}”对这一步的依赖，才能移除`,moveUp:"上移",moveDown:"下移",remove:"移除",key:"步骤标识",name:"步骤名称",dependsOn:"前置步骤",configSection:"步骤配置",policySection:"失败与重试策略",retryCount:"失败重试次数",retryInterval:"重试间隔（秒）",timeout:"单步超时（秒）",maxConcurrency:"最大并发主机数",batchSize:"每批主机数",batchSizeHint:"填 0 表示不分批",maxConcurrencyHint:"填 0 表示不限",failureTolerance:"失败容忍比例（%）",failureToleranceHint:"失败主机占比不超过这个值时继续，默认 0",toleranceExceeded:"超过容忍比例后",cancelOthers:"取消其余主机",onFailure:"失败后行为",onFailureFail:"立即停止（默认）",onFailureContinue:"记录警告并继续",fields:{scriptId:"登记脚本标识",command:"执行命令或动作",execUser:"执行账号",sourcePath:"源路径或制品路径",targetPath:"目标路径",hosts:"目标主机",url:"请求地址",method:"请求方法",sqlFile:"脚本文件路径",sqlVersion:"脚本版本号",target:"检查目标",port:"检查端口",skipParam:"跳过条件参数名",note:"备注"},categories:{control:"流程控制",host:"主机操作",config:"配置变更",database:"数据库",container:"容器服务",external:"外部接口",deploy:"部署与发布",file:"文件与制品",script:"脚本与命令",check:"检查与等待",api:"接口与协同",other:"其他步骤"}},params:{add:"添加参数",bulkPaste:"批量粘贴",bulkTitle:"批量粘贴模板参数",bulkHint:"每行一条，格式为 键=默认值（以 # 开头的行自动忽略）。",bulkApply:"解析并加入",cols:{key:"参数名",label:"显示名称",type:"类型",defaultValue:"默认值",required:"必填",sensitive:"敏感",actions:"操作"},types:{string:"文本",host:"主机",bool:"开关"},empty:"还没有声明模板参数",emptyDesc:"声明模板参数后，部署时可选择配置来源或手动填写。"}},components:{search:"搜索组件名称或编码",code:"组件编码",revision:e=>`第 ${e} 版`,updatedBy:"更新人",state:"状态",stateHint:"停用后不能再插入，已有模板不受影响。",copyTitle:"复制组件",editTitle:"编辑组件",save:"保存组件",saved:"组件已保存",copyHint:"请填写新名称和新编码。保存后生成独立组件。",latest:"查看最新版本",conflict:"组件已变更，当前草稿已保留。请核对最新版本后重新编辑。",changed:"组件已变更或停用。当前步骤未改变，请刷新候选后重新选择。",invalid:"展开结果的来源、步骤标识或依赖不一致，未插入任何步骤。",count:e=>`${e} 步`,addSteps:"请从步骤库添加步骤，组件内不能再插入组件。",importTitle:"导入组件",importHint:"请选择平台导出的单个组件文件。导入会新建组件，同名或同编码时保留原组件。",invalidFile:"请选择有效的第 1 版组件导出文件。",imported:"组件已导入",exportTitle:"选择要导出的组件",insert:"插入",append:"追加到末尾",after:e=>`插入到第 ${e} 步之后`,independent:"保留组内依赖，不改动现有步骤的依赖。插入后可独立编辑。",origin:(e,n)=>`来自组件 ${e} 第 ${n} 版`,stepError:(e,n)=>`第 ${e} 步 · ${n}`,replace:"确认更换",replaceFile:"更换来源",connection:"数据库连接",lockedKeys:"请在前置步骤中调整引用后再更改标识。",disabledStep:"禁用此步骤",stepOff:"已禁用",add:"新建组件",addTitle:"新建步骤组件",viewTitle:e=>`组件详情 · ${e}`,cols:{steps:"步骤数",updatedAt:"更新时间",actions:"操作"},name:"组件名称",category:"分组",description:"说明",steps:"组件步骤",remove:"删除",removeTitle:e=>`删除组件“${e}”？`,removeBody:"已插入模板的步骤与组件脱钩，删除后不影响已有模板。组件记录保留，名称和编码可以再用。",created:"组件已创建",removed:"组件已删除",needStep:"组件至少需要包含一个步骤",empty:"还没有步骤组件",emptyDesc:"把常用的几个步骤保存为组件，在部署模板里一键插入复用。",noMatch:"未找到匹配的组件"},stacks:{eventTypes:{"run.created":"受理执行","run.started":"开始执行","run.succeeded":"执行结束","run.succeeded_with_warnings":"执行结束","run.failed":"执行结束","run.cancelled":"取消执行","run.cancel_requested":"请求取消","run.deadline_reached":"排队超时","run.manual_intervention":"等待人工处理","run.unconfirmed":"执行待核对","run.retried":"重试执行","run.abandoned":"放弃处理","run.confirm_succeeded":"人工确认成功","step.started":"步骤开始","step.succeeded":"步骤结束","step.succeeded_with_warnings":"步骤结束","step.failed":"步骤结束","step.cancelled":"步骤取消","step.skipped":"步骤跳过","step.unconfirmed":"步骤待核对","step.manual_intervention":"步骤等待人工处理","target.abandoned":"放弃处理","target.confirm_succeeded":"人工确认成功","target.dispatched":"已下发到目标","target.running":"目标执行","target.cancel_requested":"请求取消目标任务","target.manual_intervention":"目标等待人工处理","target.succeeded_with_warnings":"目标完成","target.succeeded":"目标完成","target.failed":"目标失败","target.unconfirmed":"目标待核对","target.cancelled":"目标取消","target.skipped":"目标跳过","target.retry":"目标重试","target.retry_scheduled":"等待重试","target.reconciled":"人工核对","target.reconcile_unrecognized":"人工核对","target.unrecognized_status":"结果不可识别","target.late_writeback":"结果迟到","target.dispatched_after_cancel":"取消后已下发","api.reserved":"登记接口调用"},kind:"类型",memberCount:e=>`${e} 个成员`,kinds:{template:"模板部署","run-group":"组合模板",release:"软件发布"},search:"搜索名称、服务、应用或来源",create:"新建部署",cols:{name:"部署名称",template:"部署来源与版本",service:"服务 / 应用",status:"状态",creator:"创建人",createdAt:"创建时间",actions:"操作"},deployAgain:"再次部署",waiting:"上一次操作正在提交",refreshToAct:"读取失败，请刷新后再操作",cancel:"终止",retry:"重试失败步骤",retryWarned:"重新执行带警告的步骤",reconcile:"核对结果",confirmSucceeded:"确认成功",confirmFailed:"确认失败",confirmSucceededTitle:e=>`确认堆栈“${e}”待核对的目标已成功？`,confirmSucceededBody:"适用于已在主机上核实结果的情况。确认后后续步骤会继续执行。",confirmFailedTitle:e=>`确认堆栈“${e}”待核对的目标已失败？`,confirmFailedBody:"确认失败后会释放目标锁，可以再重试这些步骤。",cancelTitle:e=>`终止堆栈“${e}”？`,cancelBody:"终止后会停止尚未完成的步骤，已执行结果不会自动回滚。",prodRetryTitle:e=>`在生产环境重试堆栈“${e}”？`,prodRetryBody:"该操作将在生产环境重新执行失败的部署步骤。",empty:"还没有部署记录",emptyDesc:"选择部署模板或组合模板发起部署，也可以直接发布软件。",noMatch:"未找到匹配的部署记录",createPage:{title:"新建部署",name:"部署名称",regenerate:"重新生成",serviceName:"关联服务名称",paramsTitle:"模板参数",paramsEmpty:"所选模板没有声明必填参数，可直接启动部署。",missingParams:e=>`${e} 个必填参数尚未填写`,submit:"开始部署",prodConfirmTitle:e=>`在生产环境启动堆栈“${e}”？`,prodConfirmBody:"该操作将在生产环境目标主机上执行部署模板步骤。",selectTemplateFirst:"请先选择一个部署模板",asideSteps:"模板会执行这些步骤",asideNoTemplate:"选择部署模板后，这里显示它会执行的步骤和目标主机。",loadingSteps:"正在读取可用的步骤类型…",unknownSteps:"读不到可用的步骤类型，暂时不能部署。",asideNoSteps:"这个模板还没有步骤，先去模板里添加步骤。",asideHosts:"目标主机",asideTemplate:"模板",editTemplate:"编辑模板",goConfig:"去配置",unmetWarn:e=>`${e} 个步骤缺执行条件，部署会在这些步骤失败。先按提示配置好，再启动部署。`,facts:{version:"版本",params:"参数",updatedAt:"更新时间"},countOf:e=>`${e} 个`},detailPage:{tabs:{execution:"执行与日志",ops:"堆栈运维",params:"可见参数"},runTitle:"执行情况",stepsTitle:"步骤列表",deliver:"继续交付产品",viewConfig:"查看配置中心",configSummary:(e,n)=>`已处理 ${e} 项配置，变更 ${n} 项。`,configNames:e=>`本次核对了环境参数 ${e.join("、")}。工程按产品声明读取配置中心的当前值。`,logsTitle:"执行事件与日志",facts:{service:"关联服务",creator:"创建人",createdAt:"开始时间",runId:"执行编号"},targetCols:{target:"目标",kind:"类型",status:"状态",attempts:"尝试",message:"说明"},targetReadback:{showDetail:"展开目标回读",hideDetail:"收起目标回读",detailTitle:"目标回读详情",filePathLabel:"目标路径",digestLabel:"校验摘要",httpStatusLabel:"HTTP 状态码",exitCodeLabel:"退出码",digestShort:e=>`摘要 ${e}`,httpStatus:e=>`HTTP ${e}`,exitCode:e=>`退出码 ${e}`},noLogs:"还没有执行事件",noParams:"暂无可展示的参数",paramCols:{key:"参数名",value:"参数值"}}}},f={hostPicker:{title:"选择主机",choose:"选择主机",change:"更改",clearAll:"全部清除",removeOne:e=>`移除 ${e}`,moreCount:e=>`+${e}`,search:"搜索主机名或 IP，可粘贴多个",access:"接入状态",noTarget:"还没有选择目标主机",unknownHost:"主机资产里找不到",targetSummary:(e,n)=>n===e?`共 ${e} 台，hiops-agent 都在线`:`共 ${e} 台，${n} 台 hiops-agent 在线`,moreHosts:e=>`还有 ${e} 台`,agentOnline:"hiops-agent 在线（2 分钟内有心跳）",agentOffline:"hiops-agent 离线",agentDisabled:"节点已停用",paste:"粘贴 IP 列表",pastePlaceholder:"每行一个 IP 或主机名，也可以用逗号、空格分隔",pasteApply:"按列表选中",pasteMatched:e=>`选中 ${e} 台`,pasteMissing:(e,n)=>`，${e} 个没有找到或不能选：${n}`,checkFailed:"读取主机失败，请重试后再确认。",agentOnlyNote:"运维作业由 hiops-agent 执行。未接入或节点已停用的主机不能选。",cols:{name:"主机名",ip:"IP 地址",node:"业务节点",note:"说明"},group:"动态分组",pickFound:e=>`选中筛出的 ${e} 台`,retired:"已退役",maintenance:"维护中",maintenanceCount:e=>`，${e} 台维护中`,maintenanceNotice:(e,n)=>`${e}${n>3?`等 ${n} 个节点`:""}正在维护。请确认维护安排后再继续。`,duplicate:"主机重名",pasteAmbiguous:(e,n)=>`，${e} 个值匹配多台主机，请核对 ${n}`,removeUnavailable:e=>`移除不可用的 ${e} 台`,unavailable:"选择中有不可用或重名的主机，请核对后移除。",cannotPick:"不能选择",selectPage:"选择本页全部主机",selectOne:e=>`选择 ${e}`,selectedCount:e=>`已选 ${e} 台`,empty:"本环境还没有主机",emptyDesc:"先在“资产管理 › 主机资产”添加主机。",noMatch:"未找到匹配的主机"},access:{connected:"已接入",none:"未接入"},places:{node:"业务节点",region:"区域",zone:"安全域"},hosts:{treeLabel:"主机分组",treeBusiness:"业务拓扑",treeResource:"资源分组",allHosts:"全部主机",unassigned:"未归入",search:"搜索主机名或 IP，可粘贴多个",viewTable:"表格视图",viewHex:"蜂窝视图",view:"视图",more:"更多",enroll:"接入主机",enrollOne:"接入",reclassify:"按区域规则重新归类",add:"添加主机",cols:{name:"主机名",ip:"IP 地址",lifecycle:"生命周期",access:"接入状态",os:"系统",spec:"配置",user:"使用人",actions:"操作"},spec:(e,n)=>[e?`${e} 核`:"",n].filter(Boolean).join(" · "),retiredNote:"已退役的主机不能作为发布、作业、部署的目标；需要时可以恢复使用",emptyTitle:"还没有主机",noMatch:"未找到匹配的主机",unit:"台",group:"分组",groupBy:{node:"按业务节点",region:"按区域",zone:"按安全域",access:"按接入状态"},badFirst:"异常优先",onlyBad:"只看异常",hexBad:"失联",hexWarn:"告警",hexAria:"主机节点状态蜂窝图",sheet:"主机资产",names:e=>e.length>10?`${e.slice(0,10).join("、")} 等 ${e.length} 台`:e.join("、"),tooMany:e=>`一次最多处理 ${e} 台，请减少勾选`,skipped:e=>`。勾选的里面有 ${e} 台不需要改，跳过。`,setActive:"设为使用中",restore:"恢复使用",activeTitle:(e,n)=>e===1?`把“${n}”设为使用中？`:`把 ${e} 台主机设为使用中？`,activeBody:"已经退役的主机会恢复，有同名或同地址的在用主机时不能恢复。",setMaintenance:"设为维护中",maintenanceTitle:(e,n)=>e===1?`把“${n}”设为维护中？`:`把 ${e} 台主机设为维护中？`,maintenanceBody:"维护中的主机仍然可以作为发布和作业的目标，页面上会标出来。",retire:"退役",retireTitle:(e,n)=>e===1?`退役主机“${n}”？`:`退役 ${e} 台主机？`,retireBody:"退役后不能再作为发布、作业、部署的目标，关联的 hiops-agent 节点一起退役；资产记录保留，之后可以恢复使用。",reason:"原因",reasonPlaceholder:"可以不填；填了会写进变更历史",moved:e=>`已更新 ${e} 台主机`,deleteTitle:(e,n)=>e===1?`删除主机“${n}”？`:`删除 ${e} 台主机？`,deleteBody:"删除后主机从列表、业务拓扑和执行目标里去掉，关联的 hiops-agent 节点标为已退服。界面上不能恢复，记录留在库里，主机名和 IP 可以再登记。",deleted:e=>`已删除 ${e} 台主机`,assign:{action:"归类",title:e=>`归类 ${e} 台主机`,intro:e=>`${e}。没选的项保持不变。`,keep:"保持不变",clearNode:"从业务拓扑里移出",auto:"清空，按区域规则自动归类",nothing:"至少选一项要改的",done:e=>e?`已归类 ${e} 台主机`:"这些主机本来就在这里，没有改动"},addDone:e=>`已添加主机 ${e}`,editTitle:e=>`编辑主机“${e}”`,editDone:e=>`已保存 ${e}`,form:{changed:"主机已被修改，请保留需要的内容后重新打开。",readError:"无法核对主机的最新状态，重新读取后才能保存。",invalid:"部分信息未通过校验，请核对后重试。",nameError:"主机名只能由字母、数字、点、下划线和短横线组成",nameHint:"字母、数字、点、短横线和下划线，最长 32 位",nameRequired:"请填写主机名",locked:"主机已接入 hiops-agent，名称和 IP 不能改",taken:"已有在用的主机用着它",planned:"主机写在部署规划里，请先在规划里换掉再改名",checkName:"请检查主机名是否符合要求或已被占用",checkIp:"请检查 IP 地址是否有效或已被占用",checkPlace:"请刷新后重新选择归属",belonging:"归属",more:"其他",labels:"标签",labelsHelp:"每行一个，写成“名称=值”。区域规则和动态分组可以按标签匹配。",labelsPlaceholder:"env=prod",labelLine:e=>`“${e}”要写成“名称=值”`,labelTwice:e=>`“${e}”写了两次`,labelMax:e=>`最多 ${e} 个标签`,description:"说明",invalidIp:"请输入有效的 IP 地址",auto:"按区域规则自动归类",placeHelp:"这里选过的，重新归类时不会被规则覆盖"}},hostDetail:{tabs:{overview:"概览",services:"软件与服务",processes:"进程",runs:"执行记录",usage:"使用登记",history:"变更历史"},what:"主机",list:"主机列表",overview:{os:"系统",cpu:"CPU",unmeasured:"还没有采集到配置。接入 hiops-agent 后，CPU、内存和磁盘会自动报上来。",coreUnit:"核",memory:"内存",disk:"磁盘",diskFree:e=>`还剩 ${e}`,diskUsed:(e,n)=>`已用 ${e}%，还剩 ${n}`,disks:"磁盘用量",interfaces:"网卡",noAddress:"没有地址",labels:"标签",description:"说明",lifecycle:"生命周期",basic:"归属与系统",manual:"人工选定，区域规则不会改",byRule:e=>`按区域规则“${e}”归类`},agent:{title:"hiops-agent",status:"状态",node:"节点名称",seen:"最近心跳",version:"版本",rotate:"轮换凭据"},services:{cols:{app:"应用与版本",format:"包格式",last:"最近一次操作",actions:"操作"},empty:"暂无已确认安装且可管理的软件服务",emptyNoAgent:"这台主机没有接入 hiops-agent，平台不能在上面安装和启停服务",status:"查询状态",start:"启动",stop:"停止",restart:"重启",actionTitle:(e,n)=>`${e}“${n}”？`,actionBody:e=>`在 ${e} 上执行，结果在“最近一次操作”里显示。`,submitted:"已提交，等待节点领取",actions:{start:"启动",stop:"停止",restart:"重启",status:"查询状态"}},processes:{cols:{name:"进程名称",state:"状态",process:"进程名",port:"端口",dir:"工作目录",seen:"最近检查"},empty:"这台主机上还没有登记进程",emptyDesc:"在“进程管理”里新建进程时选上这台主机。"},runs:{cols:{type:"类型",name:"名称",status:"状态",actor:"发起人",time:"开始时间"},empty:"最近没有涉及这台主机的执行",note:"最近 20 条。同名机器的记录按主机和节点编号区分。"},usage:{user:"使用人",purpose:"用途",state:"状态",started:"开始时间",ended:"归还时间",note:"归还说明",register:"登记使用",registerTitle:e=>`登记使用“${e}”`,purposePlaceholder:"写明用途和预计使用到什么时候",purposeRequired:"请填写用途",registered:"已登记使用",giveBack:"归还",returnFirst:"还有未归还的使用登记，请先归还",changed:"这条登记已归还或发生变化，请关闭后查看最新记录。",giveBackTitle:e=>`归还“${e}”？`,giveBackBody:(e,n)=>`${e} 在用：${n}。归还以后别人可以登记使用，记录保留。`,returned:"已归还",empty:"还没有人登记使用"},history:{cols:{time:"时间",actor:"操作人",action:"动作",changes:"改动"},blank:"空",to:"改为",empty:"还没有修改记录"}},enroll:{title:"接入主机",step1:"填写主机",step2:"安装与接入",name:"主机名",address:"主机 IP",next:"生成接入凭证",warning:e=>`接入凭证只显示这一次，${e} 前有效。丢失后撤销这条记录，重新生成。`,downloadAgent:e=>`下载 hiops-agent（${e}）`,arch:"CPU 架构",arches:{amd64:"x86_64",arm64:"ARM64"},archHint:"在目标机执行 uname -m：显示 x86_64 选 x86_64（英特尔、AMD、海光、兆芯），显示 aarch64 选 ARM64（鲲鹏、飞腾）。",archMissing:e=>`${e}（安装包未带）`,install:"安装方式",installUser:"当前账号",installSystem:"系统服务（root）",installUserHint:"用目标机的当前账号执行，装成这个账号的服务。只能用这个账号的权限跑任务。",installSystemHint:"用 root 执行，开机自启，能切换执行账号。CentOS 7 没有用户级服务，只能选这一项。",steps:"在目标机上执行",copyCommand:"复制命令",copyFailed:"未能复制，请手动复制下方命令。",stepsNote:"确认目标机能访问凭证中的平台地址。将 hiops-agent 和 enroll-ticket.json 放在目标机的同一私有目录，在该目录执行以下命令。接入成功后删除凭证文件。",ticketUnavailable:"接入凭证不完整，请撤销该记录后重新生成。",closeTitle:"确认已保存凭证？",closeBody:"关闭后无法再次查看或下载。丢失后请先撤销该记录，再重新生成。",httpNote:"当前用明文 HTTP 访问平台，命令里带了 --allow-http，只能在可信局域网里使用。",records:"接入记录",cols:{host:"主机",address:"IP 地址",status:"状态",expires:"凭证到期",actions:"操作"},revoke:"撤销",revokeTitle:e=>`撤销“${e}”的接入凭证？`,revokeBody:"撤销后这份凭证不能再用于接入，需要时重新生成。",revoked:"已撤销接入凭证",emptyRecords:"还没有接入记录",done:"完成",invalid:"请填写有效的主机名和 IP"},nodes:{agents:{search:"搜索节点名称或地址",status:"状态",cols:{name:"名称",address:"地址",status:"状态",version:"Agent 版本",seen:"最近心跳",actions:"操作"},empty:"还没有 hiops-agent 节点",emptyDesc:"接入主机后，节点会出现在这里。",noMatch:"未找到匹配的节点",unit:"个",hexAria:"hiops-agent 节点状态蜂窝图",hexLabels:{ok:"在线",err:"离线",idle:"未上报或已停用"},why:{registered:"已登记，还没有上报心跳",disabled:"节点已停用",online:e=>`最近心跳 ${e}`,offline:e=>`2 分钟内没有心跳，最后一次 ${e}`,offlineNever:"2 分钟内没有心跳"},all:"全部节点",rotate:"轮换凭据",rotateTitle:e=>`轮换“${e}”的节点凭据？`,rotateBody:"旧凭据立即失效。把新凭据写进节点并重启 Agent 后，节点才能继续执行。",rotateOk:"轮换",rotatedTitle:e=>`新凭据 · ${e}`,rotatedWarning:"新凭据只显示这一次。把它写进节点的凭据文件后重启 Agent。",enable:"启用",enableTitle:e=>`启用节点“${e}”？`,enableBody:"停用时的凭据不能再用，启用会签发新凭据。把它写进节点并重启 Agent 后，节点恢复执行。",scriptKey:"轮换脚本密钥",scriptKeyTitle:e=>`轮换“${e}”的脚本签名密钥？`,scriptKeyBody:"平台为这台节点生成新的脚本签名密钥，版本加 1。节点下次同步脚本登记时领取新密钥，只能领取一次；之前的同步回执随之过期，要重新同步后才算确认。节点丢了密钥、重装 Agent 或怀疑密钥泄露时使用。",scriptKeyOk:"轮换",scriptKeyDone:e=>`已轮换，脚本签名密钥版本 ${e}，等节点下次同步时领取`,disable:"停用",disableTitle:e=>`停用节点“${e}”？`,disableBody:"停用后不再向这个节点派发任务，凭据随即失效；有在途任务时不能停用。",disabled:"节点已停用"},detail:{what:"节点",list:"节点列表",sections:{overview:"概览",maintenance:"Agent 维护",service:"本地服务",peers:"节点间连通"},host:"主机",noHost:"没有关联的主机资产",basic:"基本信息",revision:"构建提交",noVersion:"没有上报",registeredNote:"节点登记了，还没有上报过心跳。在主机上启动 Agent 后会变成在线。",offlineNote:"2 分钟内没有心跳，新任务要等节点恢复后才会领取。",disabledNote:e=>`节点在 ${e} 停用，不再领取任务。`,files:"平台装的应用",filesNone:"节点的本地策略里没有本环境的应用。",filesStale:"最近 5 分钟没有收到节点上报，暂时不知道文件是否齐全。",artifact:"制品",config:"配置"},peer:{intro:"检查这台节点能不能连到同环境另一台节点的 TCP 端口，只看网络通不通。先授予许可再检查；授予、撤销和检查需要环境管理员。源节点只连它本机连通清单（--peer-checks-file）里登记的地址和端口，清单里没有的回执“节点本地未许可”，没有清单的节点不领取，30 秒后显示“超时未回执”。",offline:"这台节点不在线（2 分钟内没有心跳），现在发起的检查不会被领取。",permits:"探测许可",grantTitle:e=>`授予“${e}”的探测许可`,target:"目标节点",targetPlaceholder:"同环境里其他有地址的节点",port:"端口",grant:"授予许可",granted:"已授予许可",cols:{target:"目标节点",result:"最近结果",checked:"检查时间",granted:"授予时间",actions:"操作"},check:"检查",checking:"已发起检查，等待节点回执",revoke:"撤销许可",revokeTitle:(e,n)=>`撤销到“${e}:${n}”的许可？`,revokeBody:"撤销后不能再检查这个端口，已有的检查记录保留。需要时可以重新授予。",revoked:"已撤销许可",empty:"还没有许可",emptyDesc:"授予许可后才能检查到目标节点端口的连通性。",never:"未检查",targetRequired:"请选择目标节点",portRequired:"请输入 1 至 65535 的端口"},service:{intro:"节点本机的服务策略文件（--services-file）为本环境登记了一个服务单元时，查询状态、启动、重载和停止由节点领取后在本机执行，结果回执到下面。没有服务策略文件的节点不领取，动作 5 分钟后显示“未领取已过期”；策略里没有本环境这一项时动作失败。提交动作需要环境管理员。",disabled:"节点已停用，不能提交动作。",pending:"上一个动作还没结束，结束后才能提交新的动作。",actions:{status:"查询状态",start:"启动",reload:"重载",stop:"停止"},submitted:"已提交，等待节点领取",stopTitle:e=>`停止“${e}”上的本地服务？`,stopBody:"节点领取后在本机停止这个服务单元，依赖它的业务会中断。之后可以再启动。",cols:{action:"动作",status:"状态",state:"服务状态",actor:"发起人",created:"提交时间",finished:"结束时间"},history:"最近动作",empty:"还没有动作",emptyDesc:"提交的动作和节点回执的结果显示在这里，保留最近 20 次。"},maintain:{actions:{install:"安装",upgrade:"升级",uninstall:"卸载"},candidates:"可用版本",candidatesHint:"主机监督器下载并校验过的发行版本。新版本起不来时，监督器自动回退到上一个能启动的版本。",noCandidates:"节点还没有上报可用的版本",noCandidatesDesc:"主机上的监督器校验过发行文件后，版本会出现在这里。",current:"运行中",cols:{version:"版本",sha256:"SHA-256",received:"上报时间",action:"动作",status:"状态",actor:"发起人",created:"提交时间",finished:"结束时间",actions:"操作"},installTitle:(e,n)=>`在“${e}”上安装 Agent ${n}？`,installBody:"节点领取后由主机监督器安装并启动。",upgradeTitle:(e,n)=>`把“${e}”的 Agent 升级到 ${n}？`,upgradeBody:"升级时 Agent 会重启，正在执行发布任务的节点等任务结束后才领取。",uninstall:"卸载 Agent",uninstallTitle:e=>`卸载“${e}”上的 Agent？`,uninstallBody:"卸载后平台不能再在这台主机上执行，需要时可以重新安装。",submitted:"已提交，等待节点领取",pending:"上一次维护还没结束，结束后才能提交新的。",running:"节点正在运行这个版本。",history:"最近维护",noHistory:"还没有维护记录"},inspection:{title:"巡检",intro:"逐台看主机有没有接入、hiops-agent 在不在线，还可以让主机核对自己的一个文件。",guide:"查出问题怎么办",unregistered:"未接入",disabled:"已停用",keep:"结果只留在这个页面，离开就没有了，需要留底就导出。",start:"开始巡检",again:"重新巡检",stop:"停止后面的批次",stopped:"已停止。没有查完的主机可以单独复查。",failed:"有一批没有读到，后面的也没有再查",running:"巡检结束后才能复查",recheck:"复查",progress:(e,n)=>`已查完 ${e} / ${n} 台`,search:"搜索主机名或 IP",onlyBad:"只看异常",noProblems:"没有发现异常",noMatch:"没有匹配的主机",exportFile:"巡检结果.csv",groups:{ok:"正常",offline:"离线",access:"未接入或停用",file:"文件有差异"},cols:{name:"主机名",address:"IP 地址",status:"接入状态",file:"文件",tip:"怎么办",at:"巡检时间",actions:"操作"},tips:{offline:"检查主机上的 hiops-agent 进程和网络",none:"先接入主机",disabled:"到节点详情里启用",gone:"主机已经退役或删除，重新选择主机",failed:"点“复查”再查一次",file:"核对路径和摘要，需要时重新分发"},form:{scope:"查哪些主机",scopes:{all:"全部主机",chosen:"选择主机"},total:e=>`共 ${e} 台，不含已退役的`,none:"本环境没有可以巡检的主机",unread:"主机还没有读出来，请稍候再试",hosts:"主机",hostsNone:"请选择主机",withFile:"核对文件",fileHint:"只问在线的主机。由主机自己算摘要，不回传文件内容。",path:"文件路径",pathError:"请填写文件的绝对路径",sha:"SHA-256 摘要",shaHelp:"在标准文件所在的机器上执行 sha256sum 得到",shaError:"请填写 64 位十六进制的 SHA-256 摘要",batches:"每 32 台一批依次查，核对文件时每批最长约 20 秒。"}}},topology:{missing:"选中的节点已经不在了，请重新选择。",loadFailed:"分组读取失败。",unresolved:"部分归属缺失或循环，请检查上级节点。",tabs:{business:"业务树",resource:"资源分组",rules:"区域规则"},business:{search:"搜索业务、集群或模块",noMatch:"没有匹配的节点",add:"新建节点",addChild:"新建下级",addChildTitle:e=>`在“${e}”下新建节点`,addHosts:"归入主机",addHostsTitle:e=>`把主机归到“${e}”`,addHostsHelp:"已经归在别的节点的主机会移过来。",addHostsNone:"请选择主机",addHostsMax:e=>`一次最多 ${e} 台`,addHostsDone:(e,n)=>`已把 ${e} 台主机归到 ${n}`,manage:"管理节点",editTitle:e=>`编辑“${e}”`,saved:"已保存节点",required:"请填写名称",show:"查看内容",searchChildren:"搜索下级节点",unit:"个",hostUnit:"台",name:"名称",level:"层级",levels:{business:"业务",cluster:"集群",module:"模块"},description:"说明",removeTitle:e=>`删除节点“${e}”？`,removeBody:"删除后不能恢复。节点下面还有节点、主机，或者被动态分组、区域规则引用时不能删除，要先移走。",removed:"已删除节点",added:"已新建节点",empty:"还没有业务拓扑",emptyDesc:"按“业务 › 集群 › 模块”建立业务树，主机按模块归入。",hostCount:e=>`${e} 台`,noHosts:"这个节点下还没有主机",facts:{level:"层级",parent:"上级",host:"主机",hosts:"选择主机",children:"下级节点"},root:"顶层"},resource:{search:"搜索企业、区域或安全域",noMatch:"没有匹配的分组",empty:"还没有基础数据",emptyDesc:"企业、区域、安全域在“配置中心 › 基础数据”维护。",code:"编码",maintain:"在基础数据中维护",denied:"没有读取基础数据的权限。"},rules:{cols:{priority:"顺序",name:"规则名称",match:"条件",target:"归类到",enabled:"状态",updated:"更新时间",actions:"操作"},add:"新建规则",editTitle:e=>`编辑规则“${e}”`,reclassify:"重新归类",name:"规则名称",priority:"顺序",priorityHelp:"数字小的先匹配，命中第一条就停",priorityRange:"顺序是 1 到 100000 之间的整数",required:"请填写规则名称",condition:"匹配条件",conditionHelp:"写了的几种条件要同时满足：网段、主机名各有一行对上，标签全部对上。",cidrs:"网段",cidrsHelp:"每行一个，例如 10.18.0.0/16",patterns:"主机名通配",patternsHelp:"每行一个，例如 hd-prod-*",description:"说明",labels:"标签",labelsHelp:"每行一个，写成 名称=值，例如 env=prod",keep:"不改",more:e=>`还有 ${e} 条`,enable:"启用",disable:"停用",enabledDone:"已启用规则",disabledDone:"已停用规则",removeTitle:e=>`删除规则“${e}”？`,removeBody:"删除后不影响已经归类的主机。",removed:"已删除规则",saved:"已保存规则",empty:"还没有区域规则",emptyDesc:"按网段、主机名把主机自动归到区域、安全域和业务节点。",needCondition:"网段、主机名通配、标签至少填一项",needTarget:"区域、安全域、业务节点至少选一项",previewAgain:"重新预览",previewIntro:(e,n,t)=>`共 ${e} 台主机，命中规则 ${n} 台，将改变 ${t} 台。人工选定过的归属不会改。`,previewCols:{host:"主机",rule:"命中规则",before:"现在",after:"归类后"},previewEmpty:"没有主机需要改变",apply:"应用",applied:e=>`已重新归类 ${e} 台主机`,blank:"空"}},processes:{search:"搜索进程名称、进程名或主机",sheet:"进程",unit:"个",cols:{name:"进程名称",process:"进程名",port:"端口",dir:"工作目录",hosts:"运行情况",updated:"更新时间",actions:"操作"},state:"运行情况",add:"新建进程",editTitle:e=>`编辑进程“${e}”`,name:"进程名称",process:"进程名",processHelp:"用于匹配主机上的进程，例如 java、nginx",port:"端口",dir:"工作目录",hosts:"主机",noHosts:"没有选主机",required:"请填写进程名称",portRange:"端口是 1 到 65535 之间的整数，不监听端口时留空",hostsTitle:e=>`各台主机上的情况 · ${e}`,hostCols:{host:"主机",ip:"IP 地址",state:"状态",seen:"最近检查"},hostsNote:"来自 hiops-agent 最近一次检查；没有接入 hiops-agent 的主机显示“未知”。",removeTitle:e=>`删除进程“${e}”？`,removeBody:"删除登记，不影响主机上实际运行的进程。",removed:"已删除进程",saved:"已保存进程",empty:"还没有登记进程",emptyDesc:"登记以后，这里和主机详情会显示进程在每台主机上有没有运行。",noMatch:"未找到匹配的进程"},groups:{search:"搜索分组名称",cols:{name:"分组名称",condition:"条件",matched:"命中主机",description:"说明",actions:"操作"},add:"新建分组",editTitle:e=>`编辑分组“${e}”`,name:"分组名称",required:"请填写分组名称",conditions:"条件",conditionsHelp:"要同时满足；一个条件都没有时，圈定全部在用的主机。",addCondition:"添加条件",removeCondition:e=>`删除第 ${e} 个条件`,rowTitle:e=>`条件 ${e}`,field:"字段",fields:{hostName:"主机名",address:"IP 地址",region:"区域",securityZone:"安全域",topologyNode:"业务节点",lifecycleStatus:"生命周期",access:"接入状态",label:"标签"},key:"标签名称",keyRequired:"请填写标签名称",op:"比较方式",ops:{contains:"包含",equals:"是",notEquals:"不是"},pattern:"值",valueRequired:"请填写要比较的值",description:"说明",preview:"现在会圈定",previewMore:e=>`还有 ${e} 台`,previewEmpty:"没有命中的主机",previewWait:"条件填完整后显示命中的主机",condition:(e,n,t)=>`${e} ${n} ${t||"空"}`,labelField:e=>`标签 ${e}`,conditionAll:"全部在用主机",matched:e=>`${e} 台`,removeTitle:e=>`删除分组“${e}”？`,removeBody:"还在被部署规划或参数引用的分组不能删除，要先改用别的分组。",removed:"已删除分组",saved:"已保存分组",empty:"还没有动态分组",emptyDesc:"按条件自动圈定主机，部署规划和作业可以直接选分组。",noMatch:"未找到匹配的分组",hostsTitle:e=>`命中的主机 · ${e}`},models:{cols:{name:"模型名称",code:"编码",count:"数量",description:"说明"},count:e=>`${e} 个`,fields:"字段",fieldCols:{name:"名称",key:"字段名"},relations:"关系",empty:"没有资产模型"}},$={create:"创建",certificates:{certCols:{name:"证书名称",service:"服务",subject:"主题",expiresAt:"有效期至",days:"剩余时间",status:"状态",updatedAt:"更新时间"},certDays:e=>e<0?`已过 ${-e} 天`:`${e} 天`,search:"搜索证书、服务或主题",noMatch:"没有符合条件的证书",addCert:"登记证书",certName:"证书名称",certSubject:"主题",certExpires:"有效期至",certService:"服务",certSaved:"证书已登记",certExpiresPick:"选择有效期",editCert:e=>`编辑证书“${e}”`,certNote:"只登记名称和到期时间，用来提醒续期。不要填私钥或证书正文。",timeZone:"现场时区",badTime:"请选择有效的现场时间。",empty:"还没有登记证书"},items:{search:"搜索键、值、服务或说明",group:"适用范围",allGroups:"全部配置",environment:"环境参数",service:"服务参数",create:"新建配置项",cols:{key:"键",group:"适用范围",value:"值",updatedAt:"更新时间",updatedBy:"更新人",actions:"操作"},encrypted:"已加密",plain:"明文",emptyTitle:"还没有配置项",emptyDesc:"配置项按键保存，每次修改都留下一条修订。",noMatch:"未找到匹配的配置项",deleteTitle:e=>`删除配置项“${e}”？`,deleteBody:"删除后将无法查询此项的修订。请核对依赖此项的部署模板和后续部署的参数来源。",deleted:"配置项已删除",saved:"配置项已保存"},itemForm:{editTitle:e=>`编辑配置项“${e}”`,group:"适用范围",key:"键",keyPlaceholder:"如 datasource.max_idle",service:"所属服务",serviceRequired:"请填写所属服务",serviceHint:"与部署时关联的服务名称一致。",keyRequired:"请输入键",sensitive:"敏感",sensitiveHint:"敏感值加密保存，列表和修订里都不显示。",value:"值",valueRequired:"请输入值",valueKeep:"不填就保留原来的值",description:"说明"},itemDetail:{value:"当前内容",revisions:"修订历史",revisionCol:"修订",revision:e=>`V${e}`,current:"当前",compare:"对比当前",comparing:e=>`V${e} 与当前内容的差异`,noRevisions:"还没有修订",secretInRevision:"敏感值的旧内容不保留",edit:"编辑",delete:"删除",reveal:"查看明文",hide:"隐藏明文",gone:"配置项",backList:"配置中心"},groups:{create:"新建标签",edit:"编辑标签",editTitle:e=>`编辑标签“${e}”`,deleteLabel:"删除标签",cols:{description:"说明"},name:"标签名称",nameRequired:"请输入标签名称",description:"说明",saved:"标签已保存",deleteTitle:e=>`删除标签“${e}”？`,deleteBody:"只能删除空标签。请先移动或删除标签内的配置项。",deleted:"标签已删除"},paste:{action:"批量粘贴",title:e=>`批量粘贴到“${e}”`,hint:"每行一条 键=值。空行和 # 开头的行不算，同一个键写了几次以最后一次为准。",placeholder:`datasource.host=10.0.0.10
datasource.port=5432`,required:"请先粘贴要保存的配置项。",badLines:e=>`第 ${e} 行不是 键=值 的写法。`,lineError:(e,n)=>`第 ${e} 行：${n}`,preview:"预览",back:"返回修改",result:"处理",before:"原来的值",after:"新的值",actions:{create:"新增",update:"更新",replaceSecret:"替换敏感值",keepSecret:"保留敏感值",same:"没有变化"},secrets:e=>`有 ${e} 个敏感值会被替换，替换后找不回原来的值。`,same:"粘贴的内容和现在的一样，不用保存。",save:e=>`保存 ${e} 项`,saved:e=>`已保存 ${e} 个配置项`},files:{listLabel:"配置文件",search:"搜索文件名",create:"新建文件",shared:"所有应用",emptyTitle:"还没有配置文件",emptyDesc:"配置文件可以绑定一个应用，不绑定时环境里的应用都能用。第一次保存是 V1，内容变化生成下一修订。",noMatch:"未找到匹配的文件",pick:"选择左侧的文件查看内容和修订",revisions:"修订",revision:e=>`V${e}`,revisionCurrent:e=>`V${e} · 当前`,viewRevision:"查看",compare:"对比当前",restore:"选回此修订",restoreTitle:e=>`选回 V${e}？`,restoreBody:"会把这份内容保存为新的修订，旧修订保留。",edit:"编辑",cancelEdit:"放弃修改",save:"保存修订",diffTitle:"当前修改差异",diffBody:"确认后生成新的修订。",noChange:"内容没有变化",saved:e=>`已保存为 V${e}`,created:"配置文件已创建",conflict:"当前修订已变化，请重新核对。",retryLatest:"重新读取最新修订",conflictWithLatest:(e,n)=>`草稿基于 ${e}，当前修订是 ${n}。草稿已保留，请核对差异后继续编辑。`,compareLatest:"对比最新修订",compareLatestTitle:e=>`最新修订 ${e} 与当前草稿的差异`,rebaseLatest:e=>`基于 ${e} 继续编辑`,restoreSameContent:"与当前修订内容一致，无需重复选回",invalidHistory:"配置修订与所选文件不一致，请重新读取。",revMissing:"未找到指定的历史修订，已展示当前修订。",viewing:e=>`正在查看 V${e}`,backCurrent:"回到当前修订",formTitle:"新建配置文件",name:"文件名",namePlaceholder:"如 application.yaml",nameRequired:"请输入文件名",nameRule:"填写文件名，最长 128 字节。",application:"绑定应用",applicationAny:"不绑定",applicationHint:"不绑定时，环境里的应用都能用这个文件。创建后不能更改。",content:"内容",contentRequired:"请输入内容",choose:"选择本地配置文件",format:"可上传 UTF-8 文本，也可以在线编辑。",upload:"上传新修订",requiredFile:"请选择 UTF-8 配置文件",replace:(e,n)=>`将本地文件保存为 ${e} 的新修订，当前为 V${n}。旧修订保留。`,download:"下载原文件",deferred:"较大的配置文件需手动打开。可以直接下载、替换或选回历史修订。",load:"打开全文",loadError:"未能完整读取或核对配置文件，请重试。",emptyFile:"配置文件内容为空。",appOption:(e,n)=>`${e}（${n}）`,manifests:{listLabel:"容器清单",download:"下载脱敏清单",choose:"选择本地清单",requiredFile:"请选择 UTF-8 YAML 文件",replacing:(e,n)=>`基于 ${e} 的 R${n} 创建并采用新修订。请填写 Secret 原值，下载的脱敏占位符不能直接提交。`,deferred:"清单较大，打开全文后可在线查看和比较。",search:"搜索产品或容器服务",plan:"前往部署规划",emptyTitle:"还没有容器清单",emptyDesc:"在部署规划中选择产品版本，为服务选择 Kubernetes 并保存。产品自带的清单会出现在这里，核对后即可采用或修改。",noMatch:"未找到匹配的容器服务",pick:"先选一个容器服务，这里显示它的清单、修订和待确认的提议",pendingBadge:e=>`${e} 条待确认`,status:{active:"当前生效",pending:"待确认提议",superseded:"历史修订",ignored:"已忽略"},source:{manual:"手工保存",version_baseline:"版本基线"},revLabel:e=>`R${e}`,statusCol:"状态",sourceCol:"来源",versionCol:"产品版本",createdCol:"创建时间",actionsCol:"操作",adopt:"采用修订",ignore:"忽略提议",adopted:"已采用为当前生效容器清单",ignored:"已忽略该版本基线提议",adoptTitle:e=>`采用修订 R${e} 为当前生效清单？`,adoptBody:"后续交付工程将使用该修订渲染并部署。",ignoreTitle:e=>`忽略版本提议 R${e}？`,ignoreBody:"忽略后不改变生效修订。以后仍可从修订历史中采用这份清单。",saved:e=>`已保存为 R${e}`,clusterMissing:"本环境未登记容器集群。可先预览，部署前请登记集群。",clusterDisabled:"本环境的容器集群未启用。可先预览，部署前请启用集群。",clusterFailed:"集群上次连接测试失败，仍可在本地渲染预览。",manageCluster:"管理集群",content:"清单内容",preview:"渲染预览",revision:"已存修订",noRevision:"未找到指定的清单修订，请重新选择。",notAdopted:"只能预览当前或曾经生效的清单。请先在修订历史中处理待确认的提议。",noPreview:"预览需要交付工程和工程参数读取权限。",mask:"已脱敏",reenter:"Secret 已脱敏。请重新填写完整内容，不能保存脱敏标记。",secretReview:"本次内容包含 Secret。为保护敏感值，此处不展示修改差异。请确认已完整填写后再保存。",reviewProposals:"查看提议",needsAdoption:"还没有生效的清单。请先采用一份修订，再执行部署前检查。",pendingNotice:e=>`新提议尚未采用，部署将继续使用 R${e}。`}},masterData:{search:"搜索名称或编码",level:"层级",levels:{enterprise:"企业",region:"区域",security_domain:"安全域"},create:"新建企业",edit:"编辑",delete:"删除",cols:{name:"名称",level:"层级",code:"编码",hosts:"主机",rules:"区域规则",description:"说明",actions:"操作"},emptyTitle:"还没有基础数据",emptyDesc:"企业、区域、安全域只在这里维护，主机和区域规则直接引用。",noMatch:"未找到匹配的基础数据",addTitle:e=>`新建${e}`,editTitle:e=>`编辑“${e}”`,childTitle:(e,n)=>`在“${n}”下新建${e}`,name:"名称",nameRequired:"请输入名称",code:"编码",codeHint:"区域规则和导入表格可以用编码指这一项",description:"说明",saved:"基础数据已保存",deleteTitle:e=>`删除“${e}”？`,deleteBody:"删除后无法恢复。",inUse:(e,n,t)=>"下面还有"+[e&&` ${e} 个下级`,n&&` ${n} 台主机`,t&&` ${t} 条区域规则`].filter(Boolean).join("、")+"，不能删除",deleted:"基础数据已删除"},dictionary:{spaces:{platform:"平台空间",delivery:"交付空间"},spaceLabel:"字典空间",categories:"分类",categoryEmpty:"这个空间还没有分类",search:"搜索编码或内容",createCategory:"新建分类",createItem:"新建字典项",cols:{code:"编码",name:"内容",value:"取值",description:"描述",ext:"扩展字段",order:"排序",actions:"操作"},emptyTitle:"这个分类还没有字典项",noMatch:"未找到匹配的字典项",riskNotice:"高危脚本规则会影响所有模板和命令执行的保存校验，修改前请确认规则无误。",formCategory:"新建分类",formItem:"新建字典项",formEdit:e=>`编辑“${e}”`,code:"编码",codeRequired:"请输入编码",codeImmutable:"编辑时编码不可修改",name:"内容",value:"取值",description:"描述",orderNum:"排序",ext:e=>`扩展字段 ${e}`,saved:"字典项已保存",deleteTitle:e=>`删除字典项“${e}”？`,deleteBody:"引用这个编码的下拉选项会失去这一项。",deleteCategoryTitle:e=>`删除分类“${e}”？`,deleteCategoryBody:"只删除分类本身；分类下的字典项需要先逐项删除。",deleteCategory:"删除分类",deleteCategoryBlocked:e=>`分类下还有 ${e} 个字典项，先逐项删除`,deleted:"已删除"},common:{edit:"编辑",delete:"删除"}},b={execType:{ops_job:"运维作业",deploy_stack:"部署堆栈",release:"发布记录",delivery_plan:"交付工程执行",workflow_run:"编排运行"},accountChoice:{placeholder:"选择本环境执行账号",bound:"脚本已指定此账号，不能在这里更改。",owner:"所选用户名用于设置目标文件属主。",empty:"本环境还没有执行账号",manage:"去登记",contact:"请联系管理成员登记",noMatch:"未找到匹配的账号",denied:"没有读取本环境执行账号的权限",missing:"当前环境无法提供账号候选",invalid:"原账号已失效，请重新选择或恢复默认。",restore:"恢复默认",failed:"无法读取执行账号，请重试",expired:"翻页已失效",changed:"表单已变更，请重新核对"},dispatch:{name:"作业名称",hosts:"目标主机",path:"目标绝对路径",pathHelp:"要写到文件名，不能只写目录",account:"执行账号",owner:"目标文件属主",group:"目标属组",mode:"文件权限模式",content:"文件内容",loadFile:"选择本地文件",asideRun:"将要分发",asideNoPath:"还没有填写目标路径",defaultAccount:"未指定属主",defaultGroup:"未指定属组",size:"内容大小",sizeValue:(e,n)=>`${e} 行，${n} 字节`,emptyContent:"空文件",overwriteNote:"目标路径的同名文件会被直接覆盖。要留底，勾上“覆盖前备份原文件”。",backup:"覆盖前备份原文件",backupNote:"目标路径有同名文件时，先在同一目录留一份备份再覆盖。备份文件名见执行结果。",confirmTitle:e=>`确认分发到“${e}”？`,submit:"发起分发",submitted:"文件分发作业已提交",needHosts:"请至少选择一台目标主机",needPath:"请填写有效的绝对路径（以 / 开头）",prodConfirmTitle:e=>`在生产环境分发文件到“${e}”？`},collect:{name:"作业名称",hosts:"目标主机",path:"待收集绝对路径",asideRun:"将要收集",asideNoPath:"还没有填写收集路径",result:"结果去向",submit:"发起收集",submitted:"文件收集作业已提交",prodConfirmTitle:e=>`从生产环境收集“${e}”？`},commands:{intro:"只能执行脚本仓库里已登记的脚本。",name:"作业名称",script:"已登记脚本",scriptPlaceholder:"选择脚本仓库中已登记的脚本",noScripts:"脚本仓库中还没有已登记的脚本，请先前往“脚本仓库”登记。",goScripts:"去脚本仓库",hosts:"目标主机",account:"执行账号",timeout:"超时时间（秒）",precheck:"执行前预检",precheckRun:"预检",precheckAgain:"重新预检",precheckNeed:"选好脚本和目标主机后可以预检：检查每台主机是否已同步这个脚本、摘要是否一致。",precheckIdle:"还没有预检。执行前建议先预检，没通过的主机会在这里列出来。",precheckReady:"预检通过：所有目标主机已同步该脚本",precheckNotReady:e=>e?`预检未通过：${e}`:"预检未通过",missingNodes:e=>`未就绪的主机：${e}`,asideRun:"将要执行",asideNoScript:"还没有选择脚本。",asideContent:"脚本内容",scriptType:"语言",digest:"SHA-256 摘要",defaultAccount:"脚本默认账号",seconds:e=>`${e} 秒`,submit:"执行脚本",submitted:"命令执行作业已提交",needScript:"请选择一个已登记脚本",needHosts:"请至少选择一台目标主机",prodConfirmTitle:e=>`在生产环境执行脚本“${e}”？`,prodConfirmBody:"脚本将按摘要校验后下发到所选生产主机执行。"},runs:{mismatch:"返回的执行记录与当前记录不符，请重新读取。",search:"搜索执行名称、对象或操作人",type:"类型",status:"状态",cols:{name:"执行名称",type:"类型",object:"目标对象",status:"状态",actor:"执行人",startedAt:"开始时间",finishedAt:"结束时间",reason:"失败原因",duration:"耗时",actions:"操作"},empty:"还没有执行记录",emptyDesc:"运维作业、部署堆栈、发布、交付与编排的所有运行记录统一汇总在这里。",noMatch:"未找到匹配的执行记录",detailPage:{progressTitle:"执行进度",targetMissing:"这次执行中找不到指定的目标，无法显示它的日志。",showRun:"查看整次执行",phoneTargets:"执行信息与目标",targetsTitle:"目标",facts:{kind:"类型",actor:"执行人",createdAt:"创建时间",finishedAt:"结束时间",runId:"执行编号"},kinds:{template:"部署堆栈",delivery_plan:"交付工程执行",delivery_verify:"交付调测",ops_job:"运维作业"},jobKinds:{script:"命令执行",sendFile:"文件分发",opsFileCollect:"文件收集"},targetCols:{target:"目标",kind:"类型",status:"状态",step:"步骤",attempts:"尝试",message:"说明"},outputTitle:"输出",outputRunning:"执行中，还没有输出",noOutput:"这个目标没有输出",noTargets:"这次执行还没有目标",exitCode:e=>`退出码 ${e}`,prodRetryTitle:e=>`在生产环境重试“${e}”？`,prodRetryBody:"将在生产环境重新执行这次作业中需要重试的步骤。",targetUnconfirmed:"请先核对实际结果。处理完所有待核对目标后才能重试失败项。",nodeReceiptRequired:"这项主机操作必须有节点回执。请重新核对结果，或确认现场状态后放弃。",actions:{cancel:"终止",retry:"重试失败项",retryWarned:"重新执行带警告的步骤",reconcile:"重新核对结果",confirmSucceeded:"人工确认为成功",abandon:"人工标记放弃"},rationaleTitle:(e,n)=>`${e}“${n}”？`,rationaleLabel:"处理依据",owner:{stack:"打开部署堆栈",project:"打开交付工程"},managedPending:"仍有目标未收到确定回执，请在原任务中核对。",actionDone:"执行控制命令已生效",unconfirmedHint:"还有目标的结果不确定。请先核对所有待处理目标，再重试失败项。"}},scripts:{search:"搜索脚本名称或说明",status:"状态",add:"新建脚本",editTitle:e=>`编辑脚本“${e}”`,cols:{name:"脚本名称",type:"语言",digest:"SHA-256 摘要",execUser:"执行账号",status:"状态",updatedAt:"更新时间",actions:"操作"},name:"脚本名称",description:"说明",type:"脚本语言",execUser:"默认执行账号",content:"脚本内容",types:{shell:"Shell",python:"Python"},edit:"编辑",revoke:"停用",run:"去执行",saved:"脚本已保存并登记",revoked:"脚本已停用",revokeTitle:e=>`停用脚本“${e}”？`,revokeBody:"停用后，该脚本不能再被命令执行或模板堆栈运维调用。",empty:"脚本仓库还是空的",emptyDesc:"运维脚本保存后即按 SHA-256 摘要登记并同步到执行节点，停用后不可再执行。",noMatch:"未找到匹配的脚本"},packages:{search:"搜索软件名称、版本或文件名",upload:"上传软件包",cols:{name:"软件名称",source:"来源",version:"版本",filename:"文件名",digest:"SHA-256 摘要",size:"大小",uploader:"上传人",uploadedAt:"上传时间",actions:"操作"},delivery:"产品版本",manual:"上传",name:"软件名称",version:"版本号",file:"软件包文件",needFile:"请选择要上传的软件包文件",uploaded:"软件包已上传",download:"下载",empty:"软件仓库里还没有软件包",emptyDesc:"上传后的发布软件包不可覆盖，可直接用于应用发布。",noMatch:"未找到匹配的软件包"},accounts:{search:"搜索账号名称或系统用户名",add:"新建执行账号",detail:"执行账号详情",id:"账号编号",gone:"执行账号已删除或不可访问",cols:{name:"账号名称",username:"系统用户名",description:"说明",updatedAt:"更新时间",actions:"操作"},name:"账号名称",username:"系统用户名",usernameHint:"作业用这个系统用户在主机上运行，不需要口令。",description:"说明",created:"执行账号已创建",removed:"执行账号已删除",remove:"删除",removeTitle:e=>`删除执行账号“${e}”？`,removeBody:"删除后引用该账号的新作业需要重新选择执行账号。账号记录保留，名称可以再用。",empty:"还没有执行账号",emptyDesc:"登记主机上用于执行脚本和分发文件的系统账号，执行时节点代理切换到这个用户运行。",noMatch:"未找到匹配的执行账号"}},k={common:{edit:"编辑",delete:"删除",save:"保存",create:"创建",enabled:"已启用",disabled:"已停用",yes:"是",no:"否"},rules:{allGroups:"全部接口",ungrouped:"未分组",groupsLabel:"上游分组",search:"搜索名称、路由或路径",method:"请求方法",create:"新建接口",edit:e=>`编辑接口“${e}”`,cols:{name:"接口名称",method:"方法",path:"请求路径",upstream:"上游服务",limit:"流控限额",auth:"鉴权",status:"状态",updatedAt:"更新时间",actions:"操作"},authRequired:"需授权",authOpen:"免授权",limitOff:"不限流",noLimit:"不限",limitText:e=>`${e} 次/分`,emptyTitle:"还没有接口规则",emptyDesc:"将已登记的上游服务包装为受控接口，支持参数映射、流控与调用审计。",noMatch:"未找到匹配的接口规则",created:"接口规则已创建",saved:"接口规则已保存",deleted:"接口规则已删除",deleteTitle:e=>`删除接口“${e}”？`,deleteBody:"删除后通过该接口的转发请求会立即失败，历史调用记录保留。",form:{secBasic:"基本配置",secParams:"参数映射与查询键",secLimit:"流量控制",secAuth:"访问权限",name:"接口名称",nameRequired:"请输入接口名称",app:"所属应用",appPlaceholder:"选择所属应用",upstream:"上游服务",upstreamPlaceholder:"选择已登记的上游服务",upstreamEmptyHint:"接口只能转发到登记过的上游服务，现在一个都没有。",upstreamEmptyLink:"去登记上游服务",router:"关联路由",routerPlaceholder:"选择路由",method:"请求方法",path:"固定请求路径",pathPlaceholder:"如 /v1/orders/query",pathRequired:"请输入以 / 开头的固定请求路径",enabled:"启用接口",description:"说明",queryKeys:"允许透传的查询键",queryKeysPlaceholder:"输入键名后回车添加，最多 32 个",strictQuery:"严格校验查询键（拒绝未声明的查询参数）",addParam:"添加参数映射",paramSource:"来源参数名",paramTarget:"目标参数名",paramType:"来源",paramTypes:{query:"查询参数",header:"请求头",body:"请求体",static:"静态附加"},paramValue:"静态取值",isLimit:"启用流控",perMinute:"每分钟限额",perHour:"每小时限额",perDay:"每天限额",needAuthorize:"需要授权后方可调用",needUpstreamOrRouter:"请至少选择一个上游服务或关联路由"}},detail:{gone:"接口规则",backList:"接口列表",tabs:{overview:"概览",auth:"授权",monitor:"监控",test:"测试"},facts:{upstream:"上游服务",path:"请求路径",router:"关联路由",revision:"修订版本",updatedAt:"更新时间"},overview:{basic:"基础信息",params:"参数映射",limits:"流控配置",noParams:"未配置额外参数映射，按允许的查询键转发。",queryKeys:"允许的查询键",strictQuery:"严格模式"},auth:{needAuthorize:"开启调用授权",apps:"已授权应用",appsPlaceholder:"选择允许调用该接口的应用",save:"保存授权",saved:"接口授权已更新"},monitor:{callCount:"调用数",successCount:"成功数",failureCount:"失败数",avgElapsed:"平均耗时",noElapsed:"没有耗时记录",noResult:e=>`其中 ${e} 次没有结果`,samples:e=>`耗时样本 ${e} 次`,daily:"每日调用",dailyElapsed:"每日平均耗时",zone:e=>`按现场时区 ${e} 分日`,asTable:"数据表",asChart:"图表",unit:"次",ms:"ms"},test:{hint:"用当前登录的账号向接口真实发起一次请求，转发到上游的会写入调用记录。",paramsTitle:"请求参数",addField:"添加字段",fieldKey:"字段名",fieldValue:"取值",fieldType:"类型",fieldTypes:{string:"文本",number:"数字",boolean:"布尔"},send:"发起测试",deleteTitle:e=>`向“${e}”真实发出 DELETE 请求？`,deleteBody:"上游收到后会真的删除数据，不能撤回。",resultTitle:"响应结果",status:"状态码",elapsed:"耗时",callId:"调用编号",noCall:"平台未转发，没有调用记录",noResponse:"没有收到完整的 HTTP 响应",noBody:"没有响应正文",responseBody:"响应内容（只读）"}},routes:{routers:{search:"搜索路由名称或域名",create:"新建路由",edit:e=>`编辑路由 ${e}`,cols:{name:"路由名称",domain:"目标地址",status:"状态",updatedAt:"更新时间",actions:"操作"},emptyTitle:"还没有接口路由",emptyDesc:"路由定义统一的协议和域名地址，供多条接口规则复用。",noMatch:"未找到匹配的路由",name:"路由名称",nameRequired:"请输入路由名称",urlType:"协议类型",domain:"域名与端口",domainPlaceholder:"如 api.internal.example.com",domainRequired:"请输入有效的域名地址",isDefault:"设为默认路由",defaultTag:"默认",created:"路由已创建",saved:"路由已保存",deleted:"路由已删除",deleteTitle:e=>`删除路由“${e}”？`,deleteBody:"仍有关联接口时无法删除。若有接口跟随默认路由，请先指定其他默认路由。"},upstreams:{search:"搜索上游名称、别名或地址",create:"登记上游",edit:e=>`编辑上游 ${e}`,cols:{name:"上游名称",alias:"别名",baseUrl:"基础地址",timeout:"超时",healthPath:"健康检查路径",status:"状态",actions:"操作"},emptyTitle:"还没有上游服务",emptyDesc:"接口规则只能转发到此处登记的固定 HTTPS 上游地址（受出站安全策略约束）。",noMatch:"未找到匹配的上游服务",alias:"服务别名",aliasHint:"以字母或数字开头，可用字母、数字、下划线和连字符。登记后不能修改。",aliasRequired:"请输入服务别名",name:"上游名称",nameRequired:"请输入上游名称",baseUrl:"基础地址",baseUrlPlaceholder:"如 https://orders.internal.example.com",baseUrlRequired:"请输入固定的 HTTPS 基础地址",timeoutMs:"请求超时（毫秒）",healthCheckPath:"健康检查路径",healthPlaceholder:"可选，如 /healthz",description:"说明",enabled:"启用上游",created:"上游服务已登记",saved:"上游服务已更新",deleted:"上游服务已删除",updateConfirmTitle:e=>`确认修改上游“${e}”？`,updateConfirmBody:"修改地址、超时或启用状态后，关联的接口立即生效。",deleteTitle:e=>`删除上游“${e}”？`,deleteBody:"有关联接口时无法删除。删除后，同名的集成配置会重新生效。"}},calls:{search:"搜索调用方",rule:"接口规则",outcome:"调用结果",cols:{time:"时间",rule:"接口",caller:"调用方",method:"方法",status:"状态码",elapsed:"耗时",outcome:"结果"},emptyTitle:"近 7 天没有调用记录",emptyDesc:"通过接口管理转发的外部和试调请求会按时间记录在此，敏感字段已脱敏。更早的记录在时间筛选里选更长的范围查看。",noMatch:"未找到匹配的调用记录",drawerTitle:"调用记录详情",callId:"调用编号",notFound:"调用记录不存在",notFoundDesc:e=>`当前环境里没有编号为 ${e} 的调用记录。`,cursorExpired:"这一页的翻页位置已失效，请回到第一页重新读取。",fromStart:"回到第一页",requestPath:"请求路径",upstreamStatus:"上游状态码",callerType:"调用方类型",callerTypes:{user:"用户",personal_token:"访问令牌"}}},T={common:{edit:"编辑",delete:"删除",save:"保存",create:"创建",asTable:"数据表",asChart:"图表"},alerts:{search:"搜索告警对象或名称",kind:"类型",state:"状态",pending:e=>`${e} 条待处理`,checkPrefix:"服务检查连续失败：",kinds:{node:"节点失联",job:"作业失败",release:"发布失败",uncertain:"待核对执行",workflow:"编排失败",api:"接口异常",service_check:"服务检查失败"},states:{open:"待处理",acknowledged:"处理中",resolved:"已恢复",closed:"已关闭"},cols:{name:"告警事件",kind:"类型",state:"状态",firstSeen:"首次发生",lastSeen:"最近发生",resolvedAt:"恢复时间",actions:"操作"},ack:"接手",close:"关闭",ackTitle:e=>`接手告警“${e}”`,closeTitle:e=>`关闭告警“${e}”`,reasonLabel:"处置说明",reasonPlaceholder:"填写接手说明或关闭原因",ackSubmit:"接手告警",closeSubmit:"关闭告警",acked:"已接手告警",closed:"告警已关闭",drawerTitle:"告警事件详情",timeline:"处置时间线",historyActions:{ack:"接手处理",close:"关闭告警",resolve:"系统检测到恢复"},historyEntry:(e,n,t)=>t?`${e}（${n}）：${t}`:`${e}（${n}）`,emptyTitle:"当前没有告警事件",emptyDesc:"当节点失联、作业失败、接口错误或服务检查连续失败时，会在此汇总。",noMatch:"未找到匹配的告警事件"},metrics:{hoursLabel:"统计窗口",hoursOptions:{6:"近 6 小时",24:"近 24 小时",72:"近 3 天",168:"近 7 天"},statQueue:"执行队列",statAttention:"待人工处理",statAlerts:"活跃告警",errorSub:(e,n)=>`${e} ${n} 次`,queueWait:e=>`最长等了 ${e} 秒`,queueSub:(e,n)=>a(["执行中",e],["排队",n])||"没有排队的执行",attentionSub:(e,n,t)=>a(["核对",e],["人工",n],["预检",t])||"没有要处理的",unitCount:"项",unitNode:"台",chartCalls:"调用次数",chartReleaseTitle:"近 14 天发布与执行趋势",chartTotal:"总次数",chartDone:"成功",chartFailed:"失败",chartOthers:"其余",routesTitle:"接口路由统计",routeCols:{route:"接口路由",calls:"调用量",clientErrors:"客户端错误",serverErrors:"服务端错误",averageMs:"平均耗时",maxMs:"最大耗时"},versionsTitle:"现网服务版本分布",versionCols:{product:"产品",service:"服务",version:"版本",kind:"部署形态",instances:"实例数",replicas:"副本数"},targetKinds:{host:"主机",k8s:"容器",container:"容器"},routeMethods:{GET:"查询",POST:"提交",PUT:"更新",PATCH:"修改",DELETE:"删除"},routeFallback:"平台接口",routeSingle:"详情",routeSep:" · ",routeResources:{bootstrap:"启动配置",overview:"运维总览",environments:"环境管理",executions:"执行记录","audit-logs":"审计日志","check-runs":"检查记录","check-metrics":"检查指标","metrics/business":"业务指标",me:"当前账号","me/navigation":"导航菜单","me/tokens":"个人访问令牌","me/permissions":"当前权限","me/sessions":"登录会话",accounts:"用户管理",members:"环境成员",settings:"环境设置",applications:"应用","overview/attention":"待我处理","delivery/ledger":"交付台账","delivery/projects":"交付工程","delivery/project-overview":"交付工程概览","delivery/scenarios":"交付场景","product-versions":"产品版本","site/plan":"部署规划","site/inventory":"服务目录","config-center/certificates":"证书管理","config-center/items":"参数配置","config-center/labels":"配置标签","site/prechecks":"部署前检查","gateway/invoke":"接口调用","gateway/calls":"接口调用记录","gateway/routers":"接口路由","gateway/upstreams":"上游服务","gateway/rules":"接口列表",releases:"发布记录",workflows:"编排流程","workflows/runs":"编排运行","notification-options":"可用通知渠道",schedules:"定时任务","deploy/templates":"部署模板","deploy/run-groups":"组合模板","deploy/components":"步骤组件","deploy/stacks":"新建堆栈","deploy/records":"部署记录","deploy/recent-deployments":"最近部署",hosts:"主机资产",nodes:"执行节点","node-enrollments":"主机接入","host-services":"主机上的服务","cmdb/topology":"业务拓扑","cmdb/processes":"进程管理","cmdb/dynamic-groups":"动态分组","cmdb/models":"资产模型","region-rules":"区域规则","config-center/files":"配置文件","k8s/manifests":"容器清单","master-data":"基础数据",dictionaries:"数据字典","ops/scripts":"脚本仓库","ops/commands":"命令执行","ops/accounts":"执行账号","ops/file-collect":"文件收集","ops/file-collect/directories":"收集目录","ops/file-collect/directories/candidates":"可选收集目录","ops/file-dispatch":"文件分发",artifacts:"软件仓库","database-connections":"数据库连接",incidents:"告警事件",telemetry:"接口统计",checks:"服务检查",integrations:"集成配置","integrations/storage-bindings/file_collect":"文件收集存储设置","system/integrations":"平台集成配置","system/product-versions":"平台产品版本","system/auth/settings":"身份认证设置","system/audit-logs":"平台审计日志","system/upgrades":"平台升级","system/menus":"菜单管理","system/settings":"平台设置","system/notification-channels":"通知渠道","system/scheduler":"后台任务","system/tokens":"访问令牌","system/environments":"环境管理","system/environments/members":"环境成员"},emptyRoutes:"这段时间没有接口调用",emptyVersions:"本环境还没有部署过服务"},checks:{verdicts:{error:"不通过",success:"通过",neutral:"待运行"},search:"搜索检查名称或目标",type:"检查类型",executor:"执行位置",types:{http:"HTTP",tcp:"TCP",process:"进程",script:"脚本"},executors:{platform:"平台侧",node:"节点侧"},create:"新建检查",edit:e=>`编辑检查“${e}”`,runNow:"试运行",runsHistory:"运行记录",cols:{name:"检查名称",type:"类型",executor:"执行位置",target:"检查目标",period:"周期",verdict:"最近结果",failures:"连续失败 / 阈值",lastRun:"最近运行",actions:"操作"},periodSec:e=>e>0?`每 ${e} 秒`:"仅手动",failurePair:(e,n)=>`${e} / ${n}`,emptyTitle:"还没有服务检查",emptyDesc:"配置周期性 HTTP、TCP、进程或脚本检查，连续失败达到阈值自动生成告警事件。",noMatch:"未找到匹配的服务检查",created:"服务检查已创建",saved:"服务检查已保存",deleted:"服务检查已删除",runTriggered:e=>e?`试运行完成：${e}`:"试运行完成",deleteTitle:e=>`删除服务检查“${e}”？`,deleteBody:"删除后不再执行该项周期检查，历史运行记录保留。",form:{name:"检查名称",nameRequired:"请输入检查名称",checkType:"检查类型",executor:"执行位置",status:"状态",url:"请求地址",urlPlaceholder:"如 https://app.internal.example.com/healthz",urlRequired:"请输入检查地址",method:"请求方法",expectMin:"期望最小状态码",expectMax:"期望最大状态码",expectBody:"响应正文须包含",host:"目标主机地址",hostPlaceholder:"如 10.0.0.12",hostRequired:"请输入目标地址",secBasic:"基本信息",secTarget:"检查内容",secRun:"运行与告警",port:"目标端口",processName:"进程名称",processPattern:"命令行匹配规则",minInstances:"最少进程数",scriptId:"已登记脚本",executeUser:"执行账号",periodSeconds:"周期（秒，0 为仅手动）",attempts:"单次尝试次数",intervalSeconds:"重试间隔（秒）",timeoutSeconds:"单次超时（秒）",alertAfterFailures:"连续失败告警阈值",passThreshold:"通过率阈值（%）"},runsDrawerTitle:e=>`运行记录 · ${e}`,runCols:{startedAt:"开始时间",trigger:"触发方式",status:"状态",passRate:"通过率",summary:"摘要"},triggers:{manual:"手动",periodic:"定时",stack:"堆栈检查"},noRuns:"还没有运行记录"}},w={invalid:"无法确认审计记录的完整性，请刷新后再试。",firstPage:"回到首页",search:"搜索操作人、动作或对象",outcome:"结果",actorType:{user:"用户",personal_token:"访问令牌",service_account:"外部应用",system:"系统",node:"节点"},cols:{time:"时间",actor:"操作人",action:"动作",object:"对象",outcome:"结果",source:"来源地址"},drawerTitle:e=>`审计记录 · ${e}`,recordId:"记录编号",requestId:"请求编号",sign:"签名校验",data:"操作数据",redactedNote:"敏感字段已脱敏。",noData:"这次操作没有附带数据",emptyTitle:"当前环境还没有审计记录",emptyDesc:"环境内的交付、部署、发布、资产、配置与运维写操作都会按时间记录在此。",noMatch:"未找到匹配的审计记录",initialAdmin:"初始管理员",actions:{"auth.login":"登录平台","auth.logout":"退出登录","auth.mfa.verify":"双因素校验","auth.mfa.enable":"启用双因素","auth.mfa.disable":"关闭双因素","auth.mfa.admin_reset":"重置双因素","auth.mfa.recovery_used":"使用恢复码登录","auth.account.locked":"账号锁定","auth.account.unlock":"解锁账号","admin.init":"初始化管理员","admin.reset_password":"重置账号密码","account.create":"新建用户","account.update":"更新用户","account.disable":"停用用户","account.enable":"启用用户","account.delete":"删除用户","credential.change":"修改密码","credential.reset":"重置密码","session.revoke":"注销会话","session.revoke_all":"注销全部会话","session.admin_revoke":"强制注销会话","session.admin_revoke_all":"强制注销全部会话","environment.member.set":"设置环境成员","environment.member.remove":"移除环境成员","system.auth.settings.update":"更新认证设置","system.menu.update":"更新菜单配置","audit.partition.purge":"清理审计分区","node.inspect":"主机巡检","cmdb.host.create":"新建主机","cmdb.host.retire":"退役主机","cmdb.host.unretire":"恢复使用主机","cmdb.host.delete":"删除主机","cmdb.host.lifecycle.planned":"主机设为规划中","cmdb.host.lifecycle.active":"主机设为使用中","cmdb.host.lifecycle.maintenance":"主机设为维护中","cmdb.host.usage.register":"登记使用主机","cmdb.host.usage.return":"归还主机","cmdb.host.update":"编辑主机","cmdb.host.assign":"归类主机","cmdb.host.import":"导入主机","cmdb.topology_node.create":"新建业务节点","cmdb.topology_node.update":"编辑业务节点","cmdb.topology_node.delete":"删除业务节点","cmdb.region_rule.create":"新建区域规则","cmdb.region_rule.update":"编辑区域规则","cmdb.region_rule.delete":"删除区域规则","cmdb.region_rule.reclassify":"按区域规则重新归类主机","cmdb.process.create":"新建进程","cmdb.process.update":"编辑进程","cmdb.process.delete":"删除进程","cmdb.process.import":"导入进程","cmdb.dynamic_group.create":"新建动态分组","cmdb.dynamic_group.update":"编辑动态分组","cmdb.dynamic_group.delete":"删除动态分组","ops.command.execute":"执行运维命令","config.create":"新建配置","config.update":"更新配置","config.delete":"删除配置","config.dictionary.create":"新建字典项","config.dictionary.update":"更新字典项","config.dictionary.delete":"删除字典项","config.dictionary.import":"导入数据字典","config.item.create":"新建配置项","config.item.update":"修改配置项","config.item.batch":"批量保存配置项","config.label.update":"修改配置标签","config.item.delete":"删除配置项","config.item.reveal":"查看敏感配置","config.label.create":"新建配置标签","config.label.delete":"删除配置标签","cmdb.master_data.create":"新建基础数据","cmdb.master_data.update":"编辑基础数据","cmdb.master_data.delete":"删除基础数据","system.upgrade.start":"发起平台升级","system.upgrade.confirm":"确认平台升级","system.upgrade.clear":"清理升级状态","system.settings.site.update":"更新站点设置","system.settings.security.update":"更新安全设置","system.settings.retention.update":"更新留存设置","system.settings.runtime.update":"更新运行参数","notification.binding.update":"更新通知绑定","notification.channel.test":"测试通知渠道","software.artifact.create":"登记软件制品","software.artifact.delete":"删除软件制品","software.release.record":"登记软件版本","workflow.version":"保存编排修订","workflow.run":"启动编排运行","workflow.approve":"通过编排检查点","workflow.reject":"拒绝编排检查点","workflow.cancel":"终止编排运行","workflow.retry":"重试编排步骤","workflow.resume":"续跑编排运行","workflow.succeeded":"编排运行成功","workflow.failed":"编排运行失败","workflow.cancelled":"编排运行已终止","observe.check.run":"试运行服务检查","schedule.replay":"补跑定时任务","gateway.rule.auth":"更新接口授权","node.create":"登记节点","node.offline":"停用节点","node.rotate":"轮换节点密钥","node.enrollment.issue":"签发节点接入令牌","node.enrollment.revoke":"作废节点接入令牌","node.enrollment.claimed":"节点领取接入令牌","node.enrollment.online":"节点完成接入","node.peer.permit.POST":"授予节点探测许可","node.peer.permit.DELETE":"撤销节点探测许可","node.provision.install":"安装 hiops-agent","node.provision.upgrade":"升级 hiops-agent","node.provision.uninstall":"卸载 hiops-agent","ops.script.rotate_node_key":"轮换节点脚本密钥","script.register.from_version":"从产品版本登记脚本","product_version.import":"引入产品版本","product_version.import_v1":"引入产品版本","product_version.register_artifacts":"登记产品版本的制品","delivery.archive.image.publish":"推送交付镜像","delivery.service.deploy_mode.update":"更新服务的部署方式","environment.registry.update":"更新环境镜像仓库","deploy.stack.command.run":"执行堆栈运维命令","deploy.stack.status.check":"检查堆栈状态","site.plan.save":"保存部署规划","site.precheck.run":"执行交付预检","site.precheck.waive":"豁免预检项","site.inventory.confirm":"确认推断的现网台账","site.inventory.bootstrap_inferred":"从历史部署推断现网台账","site.inventory.acknowledge_external":"确认平台外变更","config.certificate.upsert":"保存证书","incident.ack":"接手告警","incident.close":"关闭告警","iam.token.first_use":"首次使用访问令牌","iam.token.source_change":"访问令牌换了来源地址","system.sso.update":"更新单点登录","sso.oidc.callback":"OIDC 登录失败","sso.login.oidc":"用 OIDC 单点登录","sso.login.ldap":"用 LDAP 单点登录","sso.auto_provision.oidc":"首次用 OIDC 登录时建账号","sso.auto_provision.ldap":"首次用 LDAP 登录时建账号","release.deploy":"发起发布","k8s.manifest.save":"保存容器清单","k8s.manifest.adopt":"采用容器清单修订","k8s.manifest.ignore":"忽略容器清单修订","k8s.drift_check":"检查容器漂移","artifact.upload":"上传软件包","delivery.item.skip":"跳过计划项","delivery.item.waive":"豁免计划项","delivery.item.reconcile":"核对计划项","delivery.item.confirm_succeeded":"确认计划项成功","delivery.item.confirm_removed":"确认服务已下线","delivery.item.abandon":"放弃处理计划项","deploy.template.save_as":"另存部署模板","deploy.template.stack_ops.save":"保存模板的堆栈运维","deploy.rungroup.version":"保存组合模板修订","deploy.stack.confirm-succeeded":"确认堆栈执行成功","gateway.rule.batch.grant":"批量授权接口","ops.file_dispatch.create":"发起文件分发","ops.file_collect.directory.grant":"登记收集目录","ops.file_collect.directory.revoke":"撤销收集目录授权","schedule.manual.started":"手动启动定时任务","schedule.manual.skipped":"跳过手动启动的定时任务","schedule.manual.blocked":"手动启动定时任务受阻","schedule.scheduled.started":"定时任务按时启动","schedule.scheduled.skipped":"定时任务跳过本次","schedule.scheduled.blocked":"定时任务启动受阻","environment.database_connection.test.success":"测试数据库连接成功","environment.database_connection.test.failed":"测试数据库连接失败","retention.purge.start":"开始清理过期数据","retention.purge":"清理过期数据"},actionSegments:{auth:"认证",admin:"平台管理",user:"用户",users:"用户",token:"访问令牌",tokens:"访问令牌",env:"环境",environment:"环境",database_connection:"数据库连接",member:"成员",credential:"登录凭据",session:"登录会话",policy:"权限策略",system:"系统",settings:"设置",integration:"集成配置",store:"文件存储",audit:"审计日志",oplog:"操作日志",cmdb:"资产",host:"主机",hosts:"主机",node:"节点",nodes:"节点",account:"执行账号",process:"进程",topology_node:"业务节点",dynamic_group:"动态分组",region_rule:"区域规则",usage:"使用登记",config:"配置",dictionary:"数据字典",item:"配置项",label:"标签",master_data:"基础数据",delivery:"交付",project:"交付工程",plan:"部署计划",param:"参数",global:"全局",service:"服务",spec:"规格",file:"交付文件",report:"报告",schedule:"定时任务",task:"任务","artifact-rule":"制品规则","artifact-ruleset":"规则集",deploy:"部署",component:"组件",stack:"堆栈",rungroup:"组合模板",template:"模板",api_call_rule:"调用规则",release:"发布",change:"变更",artifact:"制品",workflow:"编排流程",flow:"编排与定时",ops:"运维",command:"命令",script:"脚本",file_collect:"文件收集",directory:"目录",gateway:"接口",api:"接口",route:"路由",rule:"规则",upstream:"上游",batch:"批量",observe:"监控",alert:"告警",incident:"告警",check:"服务检查",notification:"通知",channel:"渠道",binding:"绑定",inventory:"清单",software:"软件仓库",upgrade:"平台升级",execution:"执行记录",router:"路由",retention:"留存清理",managed_file:"托管文件",master:"主控",certificate:"证书",site:"部署规划",k8s:"容器集群",sso:"单点登录",menu:"菜单",product_version:"产品版本",version:"版本"},actionVerbs:{create:"新建",update:"更新",save:"保存",delete:"删除",remove:"移除",removed:"移除",added:"新增",import:"导入",export:"导出",execute:"执行",start:"启动",stop:"停止",pause:"暂停",resume:"恢复",cancel:"取消",retry:"重试",rollback:"回滚",verify:"校验",accept:"验收",abandon:"放弃",reconcile:"核对",reconcile_abandon:"放弃核对",confirm:"确认",confirm_succeeded:"确认成功",confirm_removed:"确认移除",replace:"替换",rename:"重命名",retire:"退役",register:"登记",return:"归还",reclassify:"重新归类",reveal:"查看密文",inspect:"巡检",download:"下载",expire:"过期处理",enable:"启用",disable:"停用",select:"切换",test:"测试",login:"登录",logout:"退出",unlock:"解锁",locked:"锁定",reset:"重置",reset_password:"重置密码",purge:"清理",clear:"清理",resolve:"处理",generate:"生成",replan:"重排",signoff:"签收",control:"控制",record:"登记",set:"设置",change:"修改",revoke:"注销"},resourceTypes:{auth:"账号会话",credential:"登录凭据",session:"登录会话",user:"用户",token:"访问令牌",env:"环境",environment:"环境",audit:"审计日志",oplog:"操作日志",node:"节点",host:"主机",cmdb:"资产",config:"配置",dictionary:"数据字典",ops:"运维作业",ops_job:"运维作业",execution:"执行记录",release:"发布记录",change:"变更记录",artifact:"制品",workflow:"编排流程",flow:"编排与定时",observe:"监控告警",system:"系统管理",delivery:"交付管理",nodes:"节点",iam:"账号与权限",schedule:"定时任务",delivery_project:"交付工程","delivery.service":"交付服务","delivery.artifact_rule":"制品规则","delivery.artifact_ruleset":"制品规则集",product_version:"产品版本",site_plan:"现场计划",deploy:"应用部署",stack:"部署堆栈",k8s_manifest:"容器清单","gateway.rule":"接口规则",gateway:"接口管理",integration:"集成配置",notification_channel:"通知渠道",retention:"留存策略",system_settings:"系统设置","system.settings.site":"站点设置",upgrade:"平台升级",platform_upgrade:"平台升级","software.artifact":"软件制品","software.release":"软件版本"}},P={common:{save:"保存",create:"创建",edit:"编辑",delete:"删除",remove:"移除",cancel:"取消",close:"关闭",test:"测试连接",testing:"测试中…",testPassed:"连接测试通过",testResultLine:(e,n,t)=>`${e?"连接测试通过":"连接测试失败"}：${n}（${t} ms）`,sourceTag:(e,n)=>`${e}：${n}`,enabled:"启用",disabled:"已停用",configured:"已设置",unconfigured:"未设置",yes:"是",no:"否",secretHint:"留空表示不修改已保存的凭据",saved:"保存成功",deleted:"已删除",updatedAt:"更新时间",lastTestedAt:"最近测试",lastTestMessage:"最近测试结果",actions:"操作",sourceLabels:{platform:"平台默认",environment:"本环境配置",installation:"部署时配置",unset:"未配置",unconfigured:"未配置"},statusLabels:{configured_tested:"已配置并测试通过",configured_untested:"已配置未测试",test_failed:"测试失败",unconfigured:"未配置"},levelHints:{manage:"可管理环境设置与成员、查看审计日志并执行业务操作",operate:"可执行发布、部署与运维作业，不可修改环境设置或成员",read:"可查看环境内的业务数据，不能修改或执行操作"}},opLog:{search:"搜索动作、对象或操作人",drawerTitle:e=>`操作日志 · ${e}`,emptyTitle:"还没有操作日志",emptyDesc:"平台上的系统操作、登录与账号事件会记录在这里。",noMatch:"未找到匹配的操作日志"},env:{search:"搜索环境名称或说明",classFilter:"环境类型",classes:{production:"生产",staging:"预发布",development:"开发",custom:"自定义"},create:"新建环境",editTitle:e=>`编辑环境“${e}”`,cols:{name:"环境名称",class:"类型",myRole:"我的级别",load:"运行情况",description:"说明",actions:"操作"},load:{idle:"空闲",attention:e=>`要处理 ${e}`,queue:(e,n)=>a(["执行中",n],["排队",e]),unconfirmed:e=>`待核对 ${e}`,manual:e=>`需人工处理 ${e}`,precheck:e=>`预检未通过 ${e}`,maxWait:e=>`最长已等 ${e}`},currentDefault:"当前默认",setDefault:"设为默认环境",defaultSwitched:e=>`已将默认环境切换为 ${e}`,deleteAction:"删除",deleteTitle:e=>`删除环境“${e}”？`,deleteBody:"删除后，环境从列表和环境切换里移除，成员不能再进入，定时任务不再触发，界面上无法恢复。环境里的记录仍保留在数据库中，已执行的部署不受影响。",deleteOk:"删除环境",deleted:e=>`已删除环境 ${e}`,builtinNoDelete:"安装时创建的环境不能删除",membersAction:"成员",emptyTitle:"还没有环境",emptyDesc:"新建环境以隔离不同阶段的资产、配置、发布与部署记录。",noMatch:"未找到匹配的环境",form:{name:"环境名称",namePlaceholder:"如 生产环境、联调测试环境",nameRequired:"请输入环境名称",class:"环境类型",classHelp:"类型为“生产”的环境在执行发布、部署和运维作业时会要求输入环境名称确认。",description:"环境说明",descriptionPlaceholder:"说明环境用途、负责人或维护窗口"},created:"环境已创建",updated:"环境信息已更新",navLabel:"环境配置分区",groups:{resource:"资源"},sections:{basic:"基本信息",members:"成员",apps:"应用",registry:"镜像仓库",storage:"对象存储",apicall:"接口调用",k8s:"容器集群",files:"交付文件"},facts:{myRole:"我的级别",id:"环境标识"},basic:{title:"环境基本信息",description:"环境说明",stageRoot:"制品暂存根目录",prodHint:"此环境类型为“生产”，执行发布、部署与高风险运维动作时需输入环境名称确认。"},members:{selfBlocked:"不能调整或移除自己，请让本环境的另一位管理员处理",search:"搜索姓名或登录名",add:"添加成员",cols:{name:"姓名与登录名",level:"环境级别",status:"账号状态",actions:"操作"},accountStatus:{active:"正常",pending:"待改密",disabled:"已停用"},lookupLabel:"按登录名查找",lookupPlaceholder:"输入完整的本地登录名",lookupBtn:"查找账号",lookupFound:(e,n)=>`已找到：${e}（${n}）`,selectUser:"选择用户",selectUserPlaceholder:"选择要加入本环境的用户",levelLabel:"环境级别",added:"成员已添加",levelUpdated:"成员级别已更新",removed:"已移除环境成员",removeTitle:e=>`将“${e}”移出本环境？`,removeDesc:"移除后该用户将失去本环境内的全部访问权限，活跃会话会被清理。",adjustLevel:"调整级别",adjustTitle:e=>`调整“${e}”的环境级别`,emptyTitle:"本环境还没有成员",emptyDesc:"为成员分配管理、实施或只读级别，控制其在本环境内的操作范围。"},maintenance:{label:"维护只读",on:"维护中",off:"未开启",hint:"环境正在维护：只能查看，新的发布、部署、作业和修改都会被拒绝，到点的定时任务跳过。维护结束后请在这里关闭。",start:"开始维护",startTitle:e=>`开始维护“${e}”？`,startBody:"维护期间这个环境只能查看：新的发布、部署、作业和修改都会被拒绝，到点的定时任务跳过。已经在跑的执行会继续，也可以停止。成员管理不受影响。",started:"已开始维护，环境现在只能查看",end:"结束维护",endTitle:e=>`结束维护“${e}”？`,endBody:"结束后恢复正常操作，定时任务从下一次时间点继续；维护期间跳过的不会补跑。",ended:"维护已结束"},apps:{search:"搜索应用标识、名称或说明",add:"新建应用",editTitle:e=>`编辑应用“${e}”`,cols:{name:"应用名称",slug:"应用标识",status:"状态",description:"说明",actions:"操作"},active:"启用",archived:"已归档",archive:"归档",unarchive:"恢复启用",archiveConfirm:e=>`确定归档应用 ${e}？`,archiveDesc:"归档后该应用不可用于新建发布或部署；存在在途发布时无法归档。",nameLabel:"应用名称",nameRequired:"请输入应用名称",slugLabel:"应用标识",slugPlaceholder:"如 core-api、portal-web",slugRequired:"请输入应用标识",descLabel:"说明",saved:"应用已保存",emptyTitle:"还没有应用"},registry:{title:"镜像仓库",url:"仓库地址",urlPlaceholder:"如 https://registry.internal.example.com",namespace:"默认命名空间",namespacePlaceholder:"如 hiops",tokenRealm:"令牌认证地址",tokenRealmPlaceholder:"使用自定义 Token Realm 时填写",mode:"认证方式",modes:{anonymous:"匿名访问",basic:"账号密码",bearer:"Bearer 令牌"},username:"用户名",password:"密码",token:"访问令牌",caCert:"私有根证书（PEM）",caCertPlaceholder:"粘贴 -----BEGIN CERTIFICATE----- 开头的内容",allowHttp:"允许局域网 HTTP 访问",allowHttpHelp:"仅在受控内网镜像仓库未启用 HTTPS 时开启。",credHint:"修改仓库地址、命名空间或认证方式后须重新填写凭据。",saved:"镜像仓库配置已保存",sourceLabel:"当前配置来源"},apicall:{add:"新建规则",editTitle:e=>`编辑规则“${e}”`,desc:"应用部署的 API 调用步骤只能请求以它开头的地址。",cols:{name:"规则名称",prefix:"HTTPS 地址前缀",auth:"认证方式",creds:"凭据",updated:"更新时间",actions:"操作"},authTypes:{none:"无认证",bearer:"Bearer 令牌",basic:"基本认证",hmac_sha256:"HMAC-SHA256 签名"},nameLabel:"规则名称",nameRequired:"请输入规则名称",prefixLabel:"HTTPS 地址前缀",prefixPlaceholder:"如 https://api.internal.example.com/v1/",prefixRequired:"请输入固定 HTTPS 地址前缀",authLabel:"认证方式",tokenLabel:"Bearer 令牌",usernameLabel:"用户名",passwordLabel:"密码",secretLabel:"HMAC 签名密钥",deleteTitle:e=>`删除接口调用规则“${e}”？`,deleteBody:"删除后，使用该规则前缀的部署步骤将无法继续调用对应上游地址。保存的凭据会一并清掉；规则记录保留，名称可以再用。",saved:"接口调用规则已保存",emptyTitle:"还没有接口调用规则",emptyDesc:"应用部署的 API 调用步骤只能请求这里登记过的 HTTPS 地址前缀。"},k8s:{title:"容器集群",desc:"集群只用于本环境。可先规划和预览容器清单，部署前需启用集群，并允许平台服务端访问集群地址。",inputMode:"配置方式",modeKubeconfig:"粘贴或上传 kubeconfig",modeManual:"手动填写连接参数",uploadKubeconfig:"选择 kubeconfig 文件",kubeconfigLabel:"kubeconfig 内容（只写不读）",kubeconfigPlaceholder:"粘贴集群 kubeconfig YAML，保存后只显示已设置状态",apiServer:"API Server 地址",namespace:"默认命名空间",namespacePlaceholder:"如 default",imageRegistryHost:"镜像仓库改写主机",imageRegistryHostPlaceholder:"如 registry.internal.example.com",rolloutTimeout:"滚动发布等待上限（秒）",rolloutTimeoutHint:"从提交清单后开始计时。服务或模板步骤的等待时间更短时，以较短的为准。",bearerToken:"Bearer 令牌（只写不读）",caCert:"集群 CA 证书（PEM）",allowInsecure:"跳过 TLS 证书校验（仅内网测试）",removeTitle:"移除本环境容器集群配置？",removeBody:"移除后本环境将停用容器部署与集群连通检查。",saved:"容器集群配置已保存"},files:{rootDir:"根目录",upload:"上传文件",replace:"替换",replaceTitle:e=>`替换交付文件“${e}”`,download:"下载",deleteTitle:e=>`删除交付文件“${e}”？`,deleteBody:"删除后这个文件路径将不可用，请确认没有未完成的交付工程依赖此文件。",pathLabel:"文件路径",pathPlaceholder:"如 releases/app-1.0.0.tar.gz",fileLabel:"选择本地文件",fileRequired:"请选择要上传的文件",uploaded:"交付文件已上传",replaced:"交付文件已替换",deleted:"交付文件已删除",cols:{name:"名称",size:"大小",modified:"修改时间",sha:"校验摘要",actions:"操作"},emptyTitle:"当前目录为空",emptyDesc:"上传交付所需的制品包或清单文件。"}},users:{search:"搜索姓名或登录名",statusFilter:"账号状态",roleFilter:"平台角色",statuses:{active:"正常",pending:"待设密码",locked:"已锁定",disabled:"已停用"},sources:{local:"本地",sso:"单点登录"},platformAdmin:"平台管理员",member:"普通用户",create:"新建用户",editTitle:e=>`编辑用户“${e}”`,cols:{name:"姓名",username:"登录名",status:"状态",source:"来源",isAdmin:"平台角色",lastLogin:"最近登录",createdAt:"创建时间",actions:"操作"},mustChangeTag:"须改密",tempExpiredTag:"临时密码已过期",resetPwd:"重设密码",unlock:"解锁",disable:"停用",enable:"启用",revokeSessions:"吊销会话",resetMfa:"重置双因素",selfBlocked:"不能对自己的账号做这项操作，请让另一位平台管理员处理",resetDisabledBlocked:"账号已停用，先启用再重设密码",form:{username:"登录名",usernamePlaceholder:"3–32 位字母、数字、下划线或短横线",usernameRequired:"请输入登录名",name:"姓名",namePlaceholder:"显示在页面与审计日志里的姓名",nameRequired:"请输入姓名",email:"邮箱",emailPlaceholder:"如 user@example.com",isAdmin:"授予平台管理员权限",isAdminHelp:"平台管理员可管理全部环境、用户、集成与平台升级。",tempNotice:"创建后平台生成一个临时密码，只显示一次，24 小时内有效。请线下交给本人；本人用它登录后必须先设置新密码。"},tempSecretTitle:e=>`临时密码 · ${e}`,tempSecretWarning:e=>`临时密码只显示这一次，${e} 前有效。请线下交给本人；本人用它登录后必须先设置新密码。丢失或过期后重设密码即可。`,tempSecretDone:"已交给本人，关闭",resetTitle:e=>`重设“${e}”的密码？`,resetBody:"平台生成新的临时密码，原密码立即失效，该账号在所有设备上的登录随即退出。",resetOk:"重设密码",disableTitle:e=>`停用账号“${e}”？`,disableBody:"停用后该账号将无法登录平台，现有会话立即失效。",enableTitle:e=>`重新启用账号“${e}”？`,enableBody:"启用后该账号恢复正常登录权限。",revokeTitle:e=>`吊销“${e}”的全部登录会话？`,revokeBody:"该用户在所有浏览器和设备上的登录状态会立即失效。",resetMfaTitle:e=>`重置“${e}”的双因素认证？`,resetMfaBody:"重置后该用户原有验证码和恢复码失效，下次登录需按策略重新绑定。",created:"用户已创建",updated:"用户信息已更新",unlocked:"账号已解锁",disabledMsg:"账号已停用",enabledMsg:"账号已启用",sessionsRevoked:"已吊销全部会话",mfaReset:"已重置双因素认证",emptyTitle:"还没有用户",noMatch:"未找到匹配的用户",navLabel:"用户详情分区",sections:{profile:"基本资料",sessions:"活跃会话",tokens:"访问令牌"},sessionCols:{device:"设备与客户端",ip:"来源地址",createdAt:"登录时间",lastSeenAt:"最近活跃",expiresAt:"到期时间",actions:"操作"},revokeOne:"下线",revokeOneTitle:e=>`下线“${e}”的这个会话？`,revokeOneBody:"这台设备上的登录会立即失效，需要重新登录。其他会话不受影响。",revokeOneDone:"会话已下线",noSessions:"当前没有活跃会话",noTokens:"这个用户还没有访问令牌",envs:{title:"能进入的环境",adminHint:"平台管理员能进入全部环境，不看成员列表。",hint:"点环境名称，在它的成员列表里调整级别。",name:"环境",class:"类型",level:"级别",empty:"还没有加入任何环境",emptyHint:"在“系统管理 › 环境管理”里打开一个环境，把这个人加进成员。"}},tokens:{search:"搜索令牌名称、所有者或前缀",statusFilter:"令牌状态",statuses:{active:"有效",expiring:"即将到期",expired:"已过期",revoked:"已吊销"},cols:{name:"令牌名称",owner:"所有者",prefix:"令牌前缀",createdAt:"创建时间",expiresAt:"有效期至",lastUsed:"最近使用",lastIp:"最近来源",status:"状态",actions:"操作"},revoke:"吊销",revokeTitle:e=>`吊销访问令牌“${e}”？`,revokeBody:"吊销后使用该令牌的自动化脚本或接口调用会立即失败，且不可恢复。",revoked:"令牌已吊销",neverUsed:"从未使用",emptyTitle:"还没有访问令牌",emptyDesc:"个人访问令牌由用户在“个人账号 › 访问令牌”中自行创建。",noMatch:"未找到匹配的访问令牌"},nav:{title:"菜单管理",cols:{defaultName:"默认名称",displayName:"显示名称",scope:"范围",path:"页面地址",enabled:"启用",order:"排序"},scopes:{environment:"环境内",platform:"平台级"},moveUp:"上移",moveDown:"下移",save:"保存菜单设置",restore:"恢复默认",unsaved:"有未保存的修改",nameTooLong:"菜单显示名称不能超过 4 个字",saved:"菜单设置已保存并立即生效"},integrations:{statusUnavailable:"平台连接状态读取失败。",tabs:{storage:"对象存储",registry:"镜像仓库",upstreams:"上游服务",sso:"单点登录",security:"安全策略",runtime:"运行与保留"},registry:{title:"平台默认镜像仓库",desc:"未单独配置镜像仓库的环境，默认使用此仓库推送与拉取齐套容器镜像。"},upstreams:{desc:"登记常用的上游服务，各环境新建上游时可以直接选用。",baseUrlHelp:"只支持固定的 HTTPS 地址，本机回环可以用 HTTP。",add:"添加上游模板",editTitle:e=>`编辑上游模板“${e}”`,cols:{alias:"别名",name:"名称",baseUrl:"基础地址",timeout:"超时（毫秒）",health:"健康检查路径",enabled:"启用",actions:"操作"},aliasLabel:"上游别名",aliasPlaceholder:"如 billing-api",aliasRequired:"请输入上游别名（字母、数字、下划线或短横线）",nameLabel:"显示名称",baseUrlLabel:"基础地址",baseUrlPlaceholder:"如 https://billing.internal.example.com",baseUrlRequired:"请输入基础地址",timeoutLabel:"超时时间（毫秒）",healthLabel:"健康检查路径",healthPlaceholder:"如 /healthz",descLabel:"说明",emptyTitle:"还没有上游服务模板"},sso:{title:"单点登录（OIDC / LDAP）",desc:"OIDC 与 LDAP 二选一或都停用；启用其中一种时，另一种会自动停用。",inUse:e=>`${e} · 使用中`,enabled:"启用此登录方式",name:"登录按钮显示名称",autoProvision:"首次登录自动创建本地用户",issuer:"签发者地址（Issuer）",clientId:"客户端标识（Client ID）",redirectUri:"回调地址（Redirect URI）",authEndpoint:"授权端点（留空自动发现）",tokenEndpoint:"令牌端点（留空自动发现）",jwksUri:"JWKS 地址（留空自动发现）",signingAlg:"ID Token 签名算法",clientSecret:"客户端密钥（只写不读）",ldapUrl:"LDAP 服务器地址",ldapUrlPlaceholder:"如 ldaps://ldap.internal.example.com:636",baseDn:"基础 DN（Base DN）",userDnTemplate:"用户 DN 模板",bindDn:"绑定账号 DN",bindPassword:"绑定密码（只写不读）",userFilter:"用户过滤条件",saved:"单点登录配置已保存"},security:{keyMissing:"服务启动时没有配置凭据加密密钥，密码和令牌都存不了。请按运维手册配置后重启。",outboundTitle:"出站安全与日志脱敏",outboundSave:"保存出站与脱敏",outboundStrict:"启用严格出站模式",outboundStrictHelp:"开启后，除已登记集成和下方白名单外的内网与外网目标一律拦截。",allowlist:"出站地址白名单（每行一条主机名、IP 或网段）",allowlistPlaceholder:`如 10.20.0.0/16
api.internal.example.com`,sensitiveWords:"日志敏感脱敏词（每行一个）",auditDays:"审计日志保留天数（合规下限 180 天）",authTitle:"登录与会话安全策略",authSave:"保存登录策略",pwdExpiry:"密码有效期（天）",pwdNotice:"到期前提醒（天）",maxSessions:"单账号最大并发会话数",idleTimeout:"会话空闲超时（分钟）",absTimeout:"会话绝对有效期（小时）"},runtime:{siteTitle:"现场信息",siteSave:"保存现场信息",siteName:"现场名称",siteNamePlaceholder:"如 华东生产现场",siteTimezone:"现场时区",siteTimezoneHelp:"定时任务默认按现场时区计算执行时间",runtimeTitle:"平台运行设置",runtimeSave:"保存访问地址",externalUrl:"平台对外访问地址",externalUrlPlaceholder:"如 https://ops.example.com",retentionTitle:"业务数据保留策略",retentionSave:"保存保留天数",execDays:"执行日志保留天数",gatewayDays:"接口调用记录保留天数",checkDays:"服务检查运行记录保留天数",webhookDays:"Webhook 投递记录保留天数"}},upgrade:{currentTitle:"当前平台版本",currentDigest:"程序摘要",checkNow:"重新检测",start:"开始升级",startTitle:e=>`启动平台升级至 ${e}？`,startBody:"启动升级将校验离线包并创建升级任务；确认安装后会替换平台二进制并短暂中断服务。",started:"升级任务已创建，请核对后确认安装",confirmInstall:"确认安装",confirmInstallTitle:e=>`确认安装平台升级包 ${e}？`,confirmInstallBody:"确认后将进入安装队列，升级器会替换程序并执行就绪检查。",confirmed:"已确认安装，正在排队推进",clear:"清理记录",cleared:"升级记录已清理",cols:{stage:"阶段",status:"状态",schema:"结构版本",createdAt:"发起时间",finishedAt:"结束时间",message:"说明",actions:"操作"},stages:{manualConfirm:"等待人工确认",install:"安装与切换",end:"已完成"},logsTitle:"阶段日志",noLogs:"还没有阶段日志"}},S={common:i,status:p,kinds:r,sheet:l,shell:c,showcase:d,home:g,delivery:h,release:v,apps:y,assets:f,config:$,ops:b,api:k,monitor:T,audit:w,admin:P,account:m,auth:u},A=`# Hand Infra OPS 用户手册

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

- **环境范围**。同一现场的产品版本只需引入一次。切换环境后，仍能选择同一版本。主机、配置、模板、脚本登记、工程、现网实例和执行记录按环境分开。开始操作前，先核对顶栏的环境名称。
- **切换环境**：点击顶栏最左侧的环境名称打开环境切换面板，可按名称搜索并切换有权限访问的环境。切换后默认停留在当前业务列表页；若当前处于某个具体对象的详情页，切换后会自动返回对应列表页，避免跨环境误读。
- **平台级范围（全局）**：进入“系统管理”“个人账号”或“使用手册”时，顶栏环境按钮显示“全局”，表示当前操作属于平台级范围，不绑定单个业务环境。
- **生产环境防误操作**：
  - 类型设为“生产”的环境，顶栏顶边始终显示红色警示线并带有“生产”标识，用于视觉提醒；非生产环境与平台级页面不显示该警示线。
  - 在生产环境中执行交付部署、发布、重试、回滚、编排启动、堆栈执行、运维作业、删除上游等高影响操作时，确认框会要求**手动输入当前环境名称**方可继续，这是防误点保护机制，并非额外审批流程。
- **环境不可访问与零环境提示**：若当前账号尚未被加入任何环境，页面会提示“尚未分配环境”；若所在环境已被删除或权限被移除，页面会提示“此环境已不可访问”，点击“切换环境”可进入其他有权访问的环境。

### 导航、全局搜索与快捷键

- **左侧主导航**：
  - 控制台共有 **10 个一级菜单**、**38 个二级菜单**（“运维总览”和“审计日志”直接打开页面，其余 8 个分组展开二级页面，共 **45 个页面**）。
  - 环境内业务菜单与平台级“系统管理”之间以分隔线区分。
  - 宽屏下可点击侧栏底部账号旁的按钮折叠或展开侧栏（偏好自动保存在本机浏览器）；中等屏幕默认折叠且可临时展开；窄屏收进左侧抽屉；手机端底部提供“总览 / 菜单 / 搜索 / 我的”固定导航栏。
  - 点击侧栏底部的账号可打开个人账号各页、退出登录，并在“外观”里选择浅色、深色或跟随系统（保存在本机浏览器）。
- **全局搜索（\`Ctrl / ⌘ + K\`）**：
  - 按快捷键或点击顶栏搜索框，输入菜单名称或业务关键词。搜“JAR”或“容器化部署”找“产品版本”，搜“安装数据库”或“安装消息队列”找“模板管理”，搜“接入主机”找“主机资产”。用方向键选择，按 Enter 打开。
  - 输入“新建模板”“新建部署”“新建工程”或“快速发布”，可直接进入有权限的表单。搜索“组合模板”“步骤组件”“定时任务”可直达页签。打开表单不会执行任何部署。
  - 搜索面板记录当前账号在当前环境下的**最近访问**（最多 5 条），仅显示当前账号有权进入且已启用的页面。
- **页头帮助菜单**：点击顶栏右侧帮助图标（\`?\`）可打开：
  - **使用手册**：在同源新标签页打开 \`/console/help\`，离线阅读本手册完整内容，支持目录分组定位与关键词检索。
  - **键盘快捷键**：查看全局与编辑器快捷键清单。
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
| **管理** | 环境级 | 可查看并操作该环境全部业务功能，且专享环境设置与成员管理、**审计日志查看**、查看加密工程参数/配置项明文、执行账号维护、执行节点管理（凭据/脚本密钥轮换、Agent 维护、节点间连通、本地服务、停用）、上游服务维护、动态分组维护、区域规则维护 |
| **实施** | 环境级 | 可查看并执行交付工程、发布记录、编排流程、定时任务、部署模板/组合模板/步骤组件/部署堆栈、主机维护与使用登记、配置项/配置文件/基础数据/数据字典维护、**文件分发 / 文件收集 / 命令执行**、脚本/软件仓库、接口规则与路由、服务检查与告警处置 |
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

## 典型场景　从准备环境到交付产品

### 先选入口

| 这次要做什么 | 从哪里开始 | 完成后到哪里看 |
|---|---|---|
| 安装或接入数据库、缓存与消息队列，复用现有服务 | 应用部署 › 模板管理 › 基础软件 | 已登记实例、现场规划 |
| 安装数据库、消息队列、Java 或 Kubernetes | 应用部署 › 模板管理 | 部署记录里的堆栈 |
| 交付一个产品版本，包括部分服务、扩容或补丁 | 交付管理 › 产品版本 › 部署此版本 | 交付工程里的计划、实例结果和验收报告 |
| 给独立应用发一个软件包 | 应用部署 › 部署记录 › 快速发布 | 本次发布的节点结果 |
| 定时执行已有流程 | 应用部署 › 任务编排 | 编排的运行记录 |

下文以订单产品 \`orders/1.0.0\` 为例。数据库脚本要在 PostgreSQL 上执行。应用服务 \`api\` 既有 JAR 又有容器清单，可在交付时任选一种。现场已有基础设施时，直接核对接入条件后引入产品。

### 第一步　建环境并核对接入条件

1. 平台管理员在“系统管理 › 环境管理”创建“预发布环境”，在“成员”里添加实施人员和环境负责人。已有环境可直接切换。
2. 主机上需要安装软件时，在“资产管理 › 主机资产”添加主机，例如 \`app-01\`、\`10.20.1.11\`，生命周期选“使用中”。环境管理成员点“接入主机”，用同一主机名和 IP 生成接入凭证。
3. 下载一次性凭证文件 \`enroll-ticket.json\` 和 \`hiops-agent\`，放在目标主机的私有目录。执行页面提供的接入命令，接入成功后删除凭证文件。在“资产管理 › 执行节点”确认主机在线。需要指定脚本运行用户时，在“运维作业 › 执行账号”登记主机上已有的系统账号。
4. 把 JAR 等制品交到主机时，在“系统管理 › 环境管理”核对“制品暂存根目录”。默认是 \`/var/lib/hiops/stage\`。各目标主机的 Agent 运行账号都要能写入或创建这个目录。普通账号可以改用各主机上为它准备的同名可写目录。
5. 数据库和集群可以在环境详情里提前登记，也可以在工程中按提示登记。只往现成的 Kubernetes 集群交付容器时，无需给每个工作节点安装 Agent。

### 第二步　用模板准备缺少的基础服务

先在“应用部署 › 模板管理 › 基础软件”查看同环境的已登记实例。已有服务可直接接入。新装数据库、缓存或消息队列可启用内置单机方案，现场有安装和检查脚本时可新增软件。能复用现有服务时，无需再安装。

需要多步部署、等待其他成员或写入配置中心时，按以下步骤准备模板。

1. 进入“应用部署 › 模板管理”，点“新建模板”，在空白模板点“从脚本生成”。选择数据库、消息队列、Java 运行环境或 Kubernetes 集群。
2. 选择现场的安装脚本和独立的就绪检查脚本。缺少脚本时可点“新建脚本”。核对账号和参数后点“生成草稿”。模板使用你选择的安装文件、脚本和检查规则。
3. 把后续产品要用的普通参数登记到配置中心，例如 \`DB_HOST\` 和 \`MQ_HOST\`。检查成功后才执行登记。数据库账号、口令和集群凭据填写在对应环境的连接中。
4. 保存模板后点“前往部署”，选择主机并核对参数。需要准备多个基础服务时，可把各自的模板加入“组合模板”，设置先后顺序。执行结果在“部署记录”查看。成功后可点“继续交付产品”进入同一环境的新建工程页。

### 第三步　引入产品版本

想用实物演练时，可打开离线发行包中的 \`docs/examples/README.md\`。Open HAND 注册中心示例随包提供目录、主机安装脚本、容器清单和镜像预置脚本。按说明准备好产品文件后，同一版本可以选择主机 JAR 或 Kubernetes。

把版本目录放进平台配置的交付源目录 \`delivery.kit_root\`。以下路径都相对于 \`orders/1.0.0\`。

| 文件 | 用途 |
|---|---|
| \`orders-db/init.sql\` | 在工程选择的 PostgreSQL 连接上初始化数据库 |
| \`api/orders.jar\` 和 \`api/install.sh\` | 在主机安装订单服务。脚本从 \`HIOPS_ARTIFACT_DIR\` 取文件，按产品要求启动服务、检查后退出 |
| \`api/deployment.yaml\` | 在本环境的 Kubernetes 集群部署。先确认集群能拉取镜像 |
| \`parameters.json\` | 可选。声明环境参数和服务参数，也可指定参数适用的部署方式 |
| \`api/checks.json\` | 可选。声明服务调测项目，如容器工作负载就绪检查 |

- 只交付一种方式时，只放对应的文件。多个 JAR 服务共用安装过程时，可把一份 \`install.sh\` 放到版本目录。需要按步骤安装时可以改用 \`template.json\`。每个服务仍拥有自己的目标、参数和执行记录。
- 需要声明依赖、升级来源或签名时，准备 \`manifest-v2.json\`。目录里有这份文件时，平台按它读取版本内容。格式见随包提供的 \`docs/交付清单格式.md\`。
- 平台管理员进入“交付管理 › 产品版本”，点“引入版本”，选择或填写 \`orders/1.0.0\`，按需填写验签信息，点“开始引入”。引入后打开“服务与依赖”。如果从新建工程或现场规划中引入，系统在原页选中新版本。
- 在其他环境使用已引入的版本时直接选择即可。目录或制品有变化时，使用新的版本号。

### 第四步　选择交付目标并确认参数

1. 在版本详情点“部署此版本”，核对工程名称和目标版本，点“创建工程”。默认选中全部服务。如果只交付其中几个，打开“服务范围”勾选并保存。工程会核对已在现网的前置服务，缺少依赖时可选“补齐前置服务”。
2. 在“部署目标”核对 \`orders-db\` 使用的连接。默认匹配同名登记。点“数据库连接”可选本环境中其他已登记的连接。安装数据库软件和执行产品的初始化脚本是两个步骤，初始化前数据库必须能连接。
3. 在 \`api\` 所在行点“编辑规划”。只支持一种方式时直接核对目标。两种方式都提供时参照下表选择。

| 部署方式 | 应当核对 |
|---|---|
| 主机 | 选择主机或动态分组，核对运行环境、端口和实例数。要把多个服务部署到同一批主机，可用“同时设置”。各服务的端口分别填写 |
| Kubernetes | 在部署或升级工程内，已选的容器服务可直接点“核对清单”。更改部署方式、副本数或规格后先保存。比较新旧内容并按需“采用修订”。集群滚动等待上限默认 600 秒，服务或模板步骤设得更短时以较短时间为准。尚未接入集群时，环境管理成员可在此点“登记集群”，粘贴 kubeconfig 或手动填写连接参数 |

4. 点“采用配置建议”一次核对本次可以复用的环境和服务参数。已有值和密文不会被替换。还可到“环境参数”“服务参数”按服务或关键词筛选后逐项修改。样例中 \`SITE_NAME\` 两种方式都用，\`JAVA_PROFILE\` 只供主机使用，\`IMAGE_TAG\` 只供容器使用。
5. 目标和参数齐备后点“生成计划”，工程接着自动检查一次。工程直接使用引入的版本制品。若需要指定执行账号，可在版本详情提前登记脚本。

### 第五步　预检、执行与验收

1. 在“计划与预检”核对每项动作、目标、版本和自动检查的结果。没过的行可以点“去规划”“看节点”或“看证书”去处理，改好后回来点“重新检查”。本例先执行 \`orders-db\`，再部署 \`api\`。局部交付仍会核对产品共用的数据库、环境参数和同机端口冲突。
2. 主机处于“维护中”时会提醒，核对维护安排后可继续。节点离线是单独的问题。主机端口检查比对规划和台账，还要确认现场进程实际占用、磁盘和内存。未通过时先处理原因并重新检查。需要例外处理时，只能按页面提示豁免节点在线、端口冲突、证书有效期和数据库连通性检查。
3. 点“开始执行”并核对范围。生产环境还需输入环境名确认。系统冻结本次计划和参数。M1、M2 依次执行，失败时停止后续部署。M3 中没有依赖关系的服务可并行执行，前置服务失败时下游会写明原因。
4. 在“部署与调测”按服务和实例查看日志。左侧步骤树在部署和调测下面列出 M1、M2、M3 各层做完几项、失败几项，点一层只看这一层，点步骤回到全部。有适用检查项时点“执行调测”。容器检查以本次实际部署的工作负载为准。没有适用检查项时直接进入验收，报告单列“未配置检查”。
5. 核对结果和豁免理由后点“验收”。报告保存在“交付工程 › 交付台账”，支持导出 JSON、工作簿或 PDF。需要签收时点“记录签收”。

### 第六步　日常验证、监控与异常处置

1. **周期巡检与服务检查**：进入**监控告警 › 服务检查**，对已配置检查项点击“试运行”确认健康；连续失败达到阈值时会自动在**监控告警 › 告警事件**生成事件，值班人员点击“接手”填写处置说明，恢复或排障后“关闭”。
2. **统一查日志与处理待核对项**。在**运维作业 › 执行记录**查交付执行、堆栈、发布、编排和作业。点击堆栈名称可查看当次输入、步骤和节点回执，主机历史和现网台账也能回到同一页。查看执行日志时，点击“打开部署堆栈”或“打开交付工程”回到原任务处理。独立作业可在日志页操作。发现“待核对”时先查对应节点的日志和现场结果，避免重复下发。交付工程在部署步骤核对回执，有充分依据时可人工确认成功，确需重跑时先人工标记放弃再重试未完成项。软件发布会继续接收节点回执，处理方法见“快速发布”。

### 第七步　版本升级与回滚

- **补丁升级**。引入 \`1.0.1\`，在版本详情的“版本差异”中选择 \`1.0.0\`。确认升级来源和依赖后，新建“补丁升级”工程。计划按每个实例的实际部署方式比较内容。只改了容器清单时，主机上的 JAR 无需重装。清单未变但参数改变了渲染结果时，容器仍需更新。计划生成后若现网发生变化，按提示重新规划。
- **交付工程回滚**：
  1. 在**交付管理 › 交付工程**点击“新建工程”，场景选择“回滚”（无需选目标版本）。
  2. 在“回滚范围”步骤核对各服务实例当前的现网版本及默认回滚目标（现网台账中的上一版本），点击“生成计划”并完成“回滚前检查”。容器会显示目标版本上次成功交付的清单修订号。无需先手动切回旧清单。核对副本、资源规格和本次参数，现场已选的清单仍保留给下次部署。缺少成功记录时，请核对计划中提示的修订。
  3. 点击“开始执行”，系统按倒序（M3 → M2 → M1，依赖反序）将服务实例恢复至上一版本，再执行服务调测与验收。
- **单次应用发布回滚**：若通过**应用部署 › 部署记录**发起过独立软件包发布，可在该发布记录上点击“回滚”，创建回滚任务将目标节点恢复到上一版本。
- **数据库回退**。先核对计划预览。若成功历史完整，所需的回退脚本都存在且能在同一库执行，平台按相反的版本顺序执行这些脚本。缺少记录或脚本时，计划会列出跳过的数据库和原因。请按现场预案处理未覆盖的变更。回退脚本只能恢复脚本明确处理的内容。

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
工程支持版本部署、补丁升级、规格扩容、服务调测和回滚。版本部署可以只安装或重装部分服务。先看工程摘要中的部署范围，再核对计划里的目标。创建时可以引入产品版本，也可选择已引入的版本。回滚根据现网台账中的上一版本生成计划。可在工程中补齐部署目标、数据库连接和必填参数。仅交付容器时，准备好集群连接和清单即可，无需指定主机。

#### 从创建到验收

  1. 列表页可按工程名称、版本、场景与状态筛选。点击“新建工程”选择场景与目标版本。也可从产品版本和现场规划带入版本。已交付的服务改了参数或规格后，现场规划会列出受影响的服务。点“重新部署”后，在新建工程里核对“只部署”的范围。要部署整个版本可点“改成全部服务”。切换场景时自动清除不适用的选择，已手填的工程名保留。升级时系统核对现网版本。
  2. 进入工程详情后，按左侧步骤树逐步操作：在规划页核对服务范围、目标和参数 → “生成计划”，接着自动检查一次 → “开始执行”（可调整整体超时上限 60–86400 秒、分批大小、最大并发与失败容错比例）→ “执行调测” → “验收”。
     - 只有部署成功或已明确豁免的服务才能进入调测。仅检查的服务和计划中已排除的服务无需部署。工程有关联执行还未结束或回执不完整时，先到执行记录核对结果。
     - 补丁升级时，可在“服务范围”中从已勾选的服务里指定“强制重装服务”。现网已有实例即使内容相同也会重新升级，新增主机仍走安装。保存新范围会撤回未执行的旧计划。编辑期间工程有更新时，点“加载最新范围”，核对后重新勾选。
  3. 遇到执行中断或单服务失败时，可查看日志和“尝试历史”，按需执行“停止执行”“重试未完成项”（可选择沿用冻结参数快照或勾选“使用最新现场参数重新生成快照”）、“重新规划”、“跳过”（含下游依赖警告提示）、“豁免”或“放弃工程”。
  4. 若版本移除了旧服务且无卸载脚本，手工在主机下线后点击“确认已下线”同步清理现网台账。
  5. 验收完成后，在工程的验收页点击“记录签收”。签收人必填，最多 128 字。签收说明选填，最多 500 字。每份报告只能签收一次，请核对后再提交。若网络中断，重新打开验收页查看签收结果。
  6. 工程验收页与交付台账均可查看验收报告，支持导出 JSON / 工作簿 / PDF。签收后重新导出，报告包含签收人、签收时间和签收说明。原验收快照及其摘要保持不变。
- **放弃工程**时，先停止在途执行并处理待核对项。回到交付工程列表，点击“放弃工程”，填写原因并确认。工程将变为只读，已执行的结果保留在现网台账里。工程已更新时，请重新核对后再确认。
- **期望结果与成功判断**：工程中的执行和调测结果均已处理，满足验收条件。点击“验收”后，工程状态变为“已验收”，系统保存验收报告和交付台账。
- **常见阻塞与排查处理**：
  - **调测通过率**只计算已通过、未通过和待调测的目标。未配置检查、跳过和豁免的目标单列。没有计入的目标时显示“—”。独立调测工程生成计划后点“执行调测”。生产环境首次调测要确认环境名。重测沿用已冻结的参数。可在检查前跳过指定目标，其他目标照常执行。失败后回到“服务调测”，点“执行调测”重测或按实际情况豁免。
  - **制品暂存目录检查未通过**。核对提示中的主机和服务。检查该主机上 Agent 运行账号的目录权限，也可由管理员修改本环境的制品暂存根目录。等待节点下次回报后点“重新检查”。更换目录后原预检失效。重新检查通过再重试，系统会把需要重试的服务制品发到新目录，保留已成功的实例。节点还没回报时只显示提醒，权限尚未确认。
  - **可以查看下一步，但无法开始执行**。根据按钮旁的原因核对必填参数、检查结果和待核对项。修正规划后重新生成计划并检查。
  - **待确认容器清单提议提示**：在现场规划或计划预览中点“核对清单”，直接查看本版本与现场清单的差异。两个版本的清单内容相同时，只会看到一份提议，窗口会标明来源版本。采用后重新生成计划并检查。已有生效修订时，未采用的新内容不会覆盖它。需忽略提议或手工编辑时，进入“配置中心 › 容器清单”。
  - **存在待核对计划项无法重试**：先对“待核对”项执行“核对状态”，或按现场核实结果执行“确认成功”或“放弃处理”，解除待核对后再重试。
  - **停止执行报错**。停止指令可能未送达，刷新后核对节点状态再操作。

#### 现场规划

进入“交付管理 › 交付工程 › 现场规划”（\`/console/env/{env}/delivery/projects/planning\`），只读成员可以查看，实施成员可以保存规划。

有已检查的实例时，可用“采用基础软件参数”一次复制同一组普通参数。只显示当前环境内、当前产品的同一范围全部适用且没有手填值的候选。缺少选项时，先核对参数名和类型、节点、检查结果及已有参数。本机实例要求服务明确绑定一台相同主机，不能用于环境参数、动态分组或容器。手工改写某项后，该项不再关联原实例。

1. 先打开的是最新的可用版本，要准备别的版本在左上角换。在“部署目标”点“编辑规划”，核对主机或 Kubernetes、实例数、端口和规格。使用动态分组时先确认成员。数据库服务在“数据库连接”里选择目标。
2. 还有必填参数没填时，点提示里的“去填写”。数据库、缓存还没有时，点“准备基础软件”去安装或接入。点“采用配置建议”可以一起核对环境参数和服务参数。系统按当前环境、服务和键提供普通值建议。可在“环境参数”和“服务参数”中逐项检查并补齐缺失值。主机、端口等由规划生成的值请回到“部署目标”修改。
3. 在“参数历史”中查看变更。已有工程生成过计划时，修改规划后请重新生成计划。

工程启动时冻结参数。修改配置中心的值不会改写已保存的绑定或已启动的工程。

#### 交付台账

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/projects/ledger\`；查看与导出需“只读”及以上。
- **适用场景与前置条件**：集中回溯本环境或本实例全部环境已验收的交付工程记录与签收状态，便于审计报送与交付复盘。前置条件：至少有一个交付工程完成验收。
- **核心操作步骤**：
  1. 在工具栏切换范围（“本环境”或“全部环境”），或按产品名称、版本号搜索过滤。
  2. 查看每条交付记录的产品、版本、场景、关联工程、验收人、验收时间、报告摘要与签收状态。
  3. 点击关联工程进入详情，查看完整不可变验收报告或导出归档。
- **期望结果与成功判断**：已验收的工程准确出现在台账中，报告里的签收人、签收时间和签收说明与工程验收页保持一致。
- **常见阻塞与排查处理**：
  - **刚执行的工程未出现在台账**：仅状态为“已验收”的工程进入交付台账；请回到“交付工程”确认是否已完成最后一步“验收”。

### 产品版本

- **菜单路径与所需权限**：\`/console/env/{env}/delivery/versions\`；查看与对比需“只读”及以上，**“引入版本”需平台管理员**。

同一现场的各环境共用一个产品版本。清单和制品引入后锁定。每个环境分别保存部署目标、参数、脚本登记和现网实例。

平台管理员把版本目录放进交付源目录 \`delivery.kit_root\`，点“引入版本”，选择或填写相对路径（如 \`orders/1.0.0\`）。使用签名清单时可填写 Ed25519 公钥并勾选“必须带有效签名”。点“开始引入”。目录结构和字段见 \`docs/交付清单格式.md\`。若提示依赖错误，检查服务是否依赖了更晚层级的服务，或出现了循环依赖。

列表里的“本环境部署情况”按服务计数。同一服务跑在多台主机上只算一次。查看当前版本时，“2 / 3 个服务”表示三个服务中有两个在本环境有该版本的运行实例。正在部署时优先显示“部署中”。未发现该版本的运行实例且没有正在部署的工程时显示“暂无现网记录”。信息不足时显示“未知”。

打开版本后可点“部署此版本”创建工程，或先到“现场规划”准备目标和参数。详情中的七个页签分别用于以下操作。

| 页签 | 可查看或执行的操作 |
|---|---|
| 服务与依赖 | 按服务名或应用标识搜索。核对 M1、M2、M3 层级、层内依赖和部署形态。展开服务查看模板、默认实例数与部署超时。在检查项或现网实例列点“查看”直接定位到该服务。没有配置检查时标明“未配置” |
| 检查项 | 查看 HTTP、TCP、进程、登记脚本、工作负载和数据库连接检查的目标、执行位置与预期结果。没有适用检查项的服务在调测时标为“未配置检查” |
| 现网实例 | 按主机、容器或数据库查看本环境的实际交付版本、上一版本和最近检查。点目标名称查看交付与验收。主机另有独立软件发布回执时，可查看该次发布的制品和配置 |
| 参数定义 | 查看环境参数、服务参数的类型、必填性和缺省值 |
| 脚本 | 核对登记状态和摘要。需要指定执行账号时，选择账号后提前登记 |
| 制品 | 核对文件摘要与大小。镜像制品另列镜像摘要，用于定位仓库中的镜像清单或索引。单独发布或分发时，可将软件包登记到当前环境的软件仓库，复用版本文件。 |
| 版本差异 | 选择另一个对比版本。从对比版本到当前版本，逐类查看服务、制品、登记脚本和参数定义的新增、变更与移除 |

#### 核对现网实例

- 点实例名查看验收和签收时间、软件制品及配置修订。多个服务在同一台主机共用同一应用标识时，系统无法据此判断每个服务的安装版本。新安装结果不明时，台账保留验收信息，暂停显示原安装版本，主机上也会暂停旧安装的控制操作。请先到部署记录核对回执。
- 实施成员可点“待核对”查看变更，点来源回看发布、堆栈或执行记录。核实后勾选记录并点“确认已核对”。主机级操作会同步标记该主机上的所有服务。核对不会改变交付版本和验收结果。
- 容器服务可由实施成员运行“容器漂移检查”或点“读集群规格”。核对工作负载是否就绪，逐项比对副本数、镜像、CPU、内存与下发清单。检查不修改集群或台账中的运行版本。发现差异时会留下待核对记录。快照不可用、集群读取失败或期间有新发布时，请按提示排查并重试。未完成的检查不会写入部分结果。

---

## 应用部署

### 部署记录

“应用部署 › 部署记录”显示当前环境的模板、组合模板和软件发布。可按类型、状态筛选，也可搜索服务、应用和来源。环境内只读成员可以查看详情，实施成员可以发起操作。生产环境需要按提示确认环境名称。

- “新建部署”可以选择部署模板或组合模板。也可以从“模板管理”直接点击对应版本的“部署”。
- “快速发布”将软件包和指定配置修订装到节点。
- 模板部署失败时，如果只需恢复目标后重试，点“重试失败步骤”。需要改参数时，点“再次部署”，核对原模板版本、关联服务和重新读取的配置，再提交新部署。原执行记录会保留。
- 详情的“可见参数”只列出本次允许展示的值。使用配置中心或标签时不在记录中另存参数明文，没有可展示的值时不显示这个页签。
- 点击名称查看详情。堆栈展示执行步骤、目标和日志，发布展示每台节点的安装回执。重试或回滚前请核对目标主机，维护中的主机将显示提醒。

### 发布记录

- **菜单路径与所需权限**：\`/console/env/{env}/apps/records\`；查看需“只读”，快速发布、重试、回滚、终止需“实施”及以上（生产环境需输入环境名确认）。
- **适用场景与前置条件**：直接向一组在线 hiops-agent 执行节点下发软件仓库中的软件包及配置文件，控制并发下载与安装节奏。前置条件：已在“软件仓库”上传软件包、目标主机已接入在线 hiops-agent，首次发布须在“配置文件”中备好配置。
- **核心操作步骤**：
  1. 点击“快速发布”，选择应用、制品和目标执行节点。按需设置同时下载、同时安装的节点数，点击“发起发布”。
     - 首次发布必须选定配置文件和修订。之后留空时，沿用本环境内该应用上次成功发布的配置。多批并行时以最后成功完成的一批为准。
     - 选择标为“维护中”的节点后，先核对维护安排，再确认发布。生产环境仍须输入环境名。
  2. 点击发布名称进入详情页，实时查看发布进度、各节点执行状态/尝试次数与发布事件日志。
  3. 同一节点队列中，尚未到达重试时间或受发布并发上限限制的任务不会阻塞其他应用的发布领取；同一应用的发布仍按入队顺序依次执行，单节点同一时刻只运行一个发布任务。
  4. 异常处置：执行中可点击“终止”；部分节点失败或取消时点击“重试”并勾选需要重发的失败/已取消节点；需要退回上一版本时点击“回滚”生成回滚发布任务。
     - 同一批发布部分成功时，可以重试失败节点，也可以单独回滚已成功的节点。两项都可用时，在列表的“更多”中找“回滚”，或在详情页直接点击“回滚”。选中节点可查看上一版本或暂不可操作的原因。首次安装、上一版本没有成功回执、安装登记已改变的节点不能回滚。同一应用有更新的发布正在进行、已成功或结果不确定时，回到最新发布查看。
     - 回滚会一并恢复制品与配置。若各节点的上一发布不同，先选择一条上一发布，再勾选这一组的节点。切换发布会重选本组节点。确认后需要回滚其他组时，再选择相应的发布。
     - 重试和回滚前会重新读取节点状态，排除已停用、已退役、未接入或当前环境中找不到的节点。选中的维护节点会在确认框中列出，发布事件会留下维护提醒。
- **期望结果与成功判断**：所有目标节点状态转为“成功”，主机详情的“软件与服务”显示新版本。
- **常见阻塞与排查处理**：
  - **节点长时间处于“排队中”**：检查目标节点 hiops-agent 是否在线（2 分钟内有心跳）、软件包格式是否与节点系统匹配，或该节点是否正忙于上一发布。
  - **节点显示“待核对”**。发布仍在进行时，详情会继续刷新并接收回执，此时可终止，不能重试或回滚。发布结束后，未确认的节点仍有标记。核实主机上实际安装的版本后，再决定是否重试或回滚。

### 任务编排

打开“编排流程”把多个任务按顺序执行。需要定时启动时，在“定时任务”选择流程及其修订。只需把几个部署模板一起执行时，直接使用「模板管理」中的组合模板。

#### 编排流程

- **菜单路径与所需权限**：\`/console/env/{env}/apps/workflows\`；查看需“只读”，新建/修订模板、启动、通过/拒绝人工确认点、重试/续跑、终止需“实施”及以上（生产环境启动或推进需输入环境名确认）。
在“新建编排模板”里点“YAML / JSON”，选择“下载示例”获得订单环境准备模板。离线包也附有同一份 \`docs/examples/foundation.yaml\`。点“从文件读取”选择本地 UTF-8 文件，也可以粘贴内容。修改主机名和端口，点“应用到表单”核对并保存。点模板名称后可下载当前修订的 YAML。变更现有模板要沿用模板名。将定义带到另一个环境时，核对同名软件的版本、主机、账号和安装包。包含软件发布时，重新选择当地的应用、制品、配置修订和节点。

要在一套环境里准备数据库和缓存，可以先在“模板管理 › 基础软件”启用两个软件版本并登记安装包，再建一份编排模板。

1. 添加两个“基础软件”步骤，标识分别填 \`db\` 和 \`cache\`，前置留空。每个步骤选择软件及版本，分别填写实例名和执行节点。安装新服务选“安装”，检查现场已有的服务选“接入已有”。已经在本环境检查通过的服务可以直接选“复用实例”。
2. 添加一个“人工确认”步骤，在“前置步骤”同时选 \`db\` 和 \`cache\`。保存并点“启动运行”。在抽屉中核对每项实际操作、主机、执行账号和安装介质。维护中的主机会提示，核对后仍可启动。含基础软件的编排需要手动启动。
3. 两个节点可分别执行。在运行详情中点“部署记录”核对安装与就绪检查。两项都检查成功后才会等待人工确认。重复启动相同声明，只重新检查已登记且通过检查的实例。主机、参数或方案不同会提示冲突。
4. 缺少介质时，先按目标主机平台补齐安装包，再点“重新预演”。已提交的检查失败时，在原编排中重试，已安装成功的步骤和无关分支不会重跑。若前置实例已移出环境，处理实例后从模板重新预演。编排不会替应用自动填写连接参数。在工程的现场规划中采用实例，并核对访问范围。

交付一套产品后才能发布另一个应用时，可建一个通用的编排模板。

1. 在“任务编排”中点“新建编排模板”，添加“等待工程验收”步骤，标识填 \`accept-erp\`。再添加“软件发布”步骤，把 \`accept-erp\` 选作前置步骤。如果发布前还需要人工核对，可在两者之间加“人工确认”。
2. 点击“启动运行”，核对默认的最新修订或选择历史修订。在 \`accept-erp\` 下搜索本次交付的工程，核对产品、版本和状态。软件发布可以按需更换本次制品、配置和目标。下次启动能用同一模板选择另一个工程。
3. 在运行详情点“打开交付工程”，在工程里执行部署、调测和验收。部署或调测失败时回到工程处理，验收完成后编排自动继续。已放弃或已失效的工程无法再放行，可重新启动编排选择其他工程。
4. 点击模板名称查看运行记录，点开始时间查看步骤状态、耗时和事件。只有人工确认步骤可以通过或拒绝。“从失败处续跑”保留其他分支的结果，重试的步骤重新计时，沿用本次选择的工程。

- **期望结果与成功判断**：编排所有步骤依次到达“成功”，运行状态转为“成功”，事件日志完整记录每步推进时间与操作人。
- **常见阻塞与排查处理**：
  - **保存模板报“步骤依赖存在循环”**：检查各步骤的“前置步骤”连线，消除环形依赖后再保存。

#### 定时任务

- **菜单路径与所需权限**：\`/console/env/{env}/apps/workflows/schedules\`；查看需“只读”，新建、修改、暂停、恢复、取消、立即执行与重放需“实施”及以上。
- **适用场景与前置条件**：按指定时区和频次（执行一次 / 每日执行 / 每周执行）自动触发已保存的编排模板。前置条件：已创建至少一个编排模板。
- **核心操作步骤**：
  1. 点击“新建定时任务”，填写任务名称。按模板名称或修订号（如 \`v12\`）搜索，选中后核对步骤数。含等待工程验收步骤的修订不能用于定时任务。任务始终使用选定的修订，模板更新后需修改任务才能改用新版。选择调度频次（一次 / 每日 / 每周及执行日）、计划时区（默认读取现场时区）、首次执行当地时间（须晚于所选时区当前时间）以及错过窗口策略（“跳过错过窗口”或“补跑最近一次”）。
  2. 可按任务或模板名称搜索未取消的任务。列表显示下次执行时间、上次结果和当前状态。点名称查看“任务配置”。可修改未完成的任务、暂停或恢复，也可立即执行。修改会建立新计划。在配置或触发记录里点“上一版计划”，可以逐版查看原来的名称、规则和运行记录。历史计划只读，点“返回当前计划”继续操作。取消任务后不再触发，名称可复用，取消不能恢复。
  3. 点击“触发记录”按时间倒序查看定时和手动触发，点编排运行编号查看步骤。只有已阻断的记录可以重放。已跳过的时段如需补跑，可另行点击“立即执行”。
- **期望结果与成功判断**：触发受理后生成关联编排运行。上次结果会显示这次编排的执行状态，看到“成功”才代表编排完成。一次性任务处理完时间窗口后显示“已完成”，仍可查看记录。
- **常见阻塞与排查处理**：
  - **创建时提示“首次执行时间须晚于当前时间”**：核对所选计划时区与填写的当地时间是否早于当前时刻。

---

### 模板管理

“基础软件”管理可重复使用的服务实例。常用的一组步骤存到“步骤组件”，可插入多个部署模板。部署模板可以单独启动。需要同时准备数据库和消息队列、等两者完成再初始化应用时，用“组合模板”选择各自版本并设置前置成员。

#### 部署模板

- **菜单路径与所需权限**：\`/console/env/{env}/apps/templates\`；查看与导出需“只读”，新建、编辑、另存为、导入、保存堆栈运维需“实施”及以上。
- **适用场景与前置条件**：编排可重复执行的标准化应用部署步骤、声明部署参数，并配置日常堆栈运维命令与状态检查项。
- **核心操作步骤**：
  1. 列表中的模板属于当前环境。“另存为”会复制指定的模板修订。产品自带步骤在产品版本的服务明细查看，通过交付工程执行。用“导出”保存模板 JSON 文件。要在另一环境使用，切到目标环境，点“新建模板”里的“导入模板”。要替换现有模板的内容，打开它的“版本”页，选择“导入为新版本”。两种方式都会先打开可编辑草稿。
  2. 点击“新建模板”或“编辑”，在编辑器中维护以下内容。
     - **基础信息**：填写名称、版本号与说明。在空白模板里点击“从脚本生成”，选安装脚本和就绪检查。检查通过后需要留给交付工程的普通参数可以勾选登记。生成草稿后，核对主机、账号和步骤，再保存模板。
     - **部署步骤**：从“添加步骤”步骤库选择步骤类型（涵盖流程控制、主机操作、配置变更、数据库、容器服务、外部接口等），或点击“从组件插入”复用步骤组件；使用 \`Alt + ↑ / ↓\` 或按钮调整步骤顺序并设置前置步骤。右侧配置具体参数与“失败与重试策略”：除失败重试次数、重试间隔、单步超时和失败后行为外，**主机上执行的步骤支持设置“每批主机数”（0 不分批）、“最大并发主机数”（0 不限）、“失败容忍比例（%）”与超过容忍比例后是否“取消其余主机”（默认勾选）**（内置主机操作不可设容忍比例，该项自动置灰）。
     - **模板参数**支持文本、主机和开关。可以逐条添加，也能用“批量粘贴”录入 \`键=默认值\`。主机请用选择器填写。开关选“否”表示已经提供值，留空才会继承默认值。建栈和执行组合模板时如提示未声明参数，请核对参数名称及模板版本。
     - **账号和文件操作**只填写步骤面板列出的属性。额外命令和未声明的参数会阻止保存。为当前操作生成的脚本保留一条已审批登记。执行账号和参数规则必须匹配，目标节点都要同步该脚本。登记发生变动后，重新核对再发起部署。
     - **堆栈运维**：先保存模板，再绑定已登记脚本作为常用运维命令，并配置 HTTP / TCP / 进程 / 脚本状态检查项。在“参数来源”中选择固定值、堆栈编号或这个模板版本的共享参数。只有选择固定值时才需要手动填写。填完点“保存运维配置”，有问题的地方会标在对应输入框下面。
     - **版本**显示已保存模板的版本记录，可查看或导出指定版本。
  3. 导入文件后按步骤核对主机、脚本、执行账号、数据库连接和文件。请重新输入主机操作的口令。同名脚本可能用不同的账号，确认登记后再选。新建时点“保存模板”。追加版本时点“另存为新版本”，确认版本号和说明后点“保存并切换”。已有的部署仍指向原修订。
  4. 保存后点“前往部署”，也可在列表点“部署”。如果模板被修改，先载入新修订。核对参数和目标后再发起部署。
- **期望结果与成功判断**：模板保存无循环依赖报错；若存在标注“待配置”的步骤，按提示补齐对应集成（如数据库连接、容器集群或接口调用规则）后即可顺利部署。
- **常见阻塞与排查处理**：
  - **提示“步骤缺执行条件，可以先编排”**：允许先保存模板草稿，但真正创建堆栈部署前必须点击提示中的“去配置”补齐缺少的环境依赖，否则部署预检会拦截。

#### 将环境结果交给产品工程

在安装和验证之后加一个“更新配置”步骤，选择“登记环境参数”。例如把 \`DB_HOST\`、\`DB_PORT\` 和 \`MQ_HOST\` 声明为普通文本参数。登记成功后，产品清单里同名、类型相符的参数可在工程的现场规划中确认采用。不要登记口令、令牌或私钥。

- 打开部署详情，在“执行与日志”核对配置的处理数、变更数和环境参数名。整次部署成功后点“继续交付产品”，在同一环境选择产品版本。交付工程会读取当前值供你核对，已经在工程中填写的内容会保留。
- 同名同值保留原修订。同名不同值或受保护项会阻止登记。需要修改时请在配置中心核对现有值，或用“更新配置”明确选择已有项。
- 一个步骤中的所有行一起提交。前置检查失败时应先排查和重试，避免把尚未可用的地址交给产品。

#### 基础软件

进入“应用部署 › 模板管理 › 基础软件”（\`/console/env/{env}/apps/templates/software\`），或直接搜索“PostgreSQL”“MySQL”“MariaDB”“ClickHouse”“Redis”“RabbitMQ”或“kubeadm”。“软件方案”规定怎样安装和检查。“已登记实例”列出当前环境实际使用的地址和检查时间。查看需要模板读取权限。新增、启用需要模板维护权限和脚本仓库相应权限，安装、接入和重新检查需要部署执行权限。

| 现场情况 | 建议操作 | 实际执行 |
|---|---|---|
| 同环境已有合适的实例 | 用产品、软件或节点名搜索，点实例名称核对参数和使用范围 | 直接复用。检查时间过早时先点“重新检查” |
| 已经运行，尚未登记 | 选方案，点“接入已有”，填名称、检查节点和连接参数 | 只运行检查脚本 |
| 还没有服务 | 选方案，点“安装”，填名称、目标主机和安装参数 | 先安装再检查 |
| 找不到对应方案 | 点“新增软件” | 保存脚本选择、可复用参数和使用范围。保存时不执行脚本 |

有执行权限时，启用内置方案后可以直接选主机。需要文件的方案先打开“安装介质”，登记完成后带入刚才选择的主机和文件。确认安装之前都可以退出，不会在主机上启动服务。

已有方案缺少所选主机的安装包时，有方案维护权限的成员可以在安装表单点“登记安装文件”。核对主机和平台，选择仓库文件，点“登记并返回安装”。之前填写的参数会保留。核对文件和参数后再点“安装”。

选好节点和所需的介质后，系统自动检查节点是否在线、脚本是否已同步。等待时可以继续填写，也可以点“重新核对”。接入已有服务和重新检查只需同步检查脚本。状态更新后，点相应按钮才会执行。

实例名称在本环境内唯一。同一节点不能把同一个回环端口分配给两个单机服务，也不能为它们指定同一实例目录。不同节点可以使用相同的端口和目录。重新检查不释放这些位置。移出登记只解除平台占用，主机上的服务仍需要单独核对。

**安装 Kubernetes 单控制面**

1. 先检查现有集群能否复用。选择“接入已有”只检查 Kubernetes 1.37 控制面，需准备本机 \`kubectl\`、\`/etc/kubernetes/admin.conf\` 和对应的 API 地址。已有集群还可以直接在“集成配置”登记访问方式。
2. 全新安装使用专用空主机，在“软件方案”启用“Kubernetes 单控制面”，选择已登记的 \`root\` 执行账号。安装会加载内核模块、启用 IPv4 转发、创建系统服务和容器网络。主机条件与离线备料见[运维手册](运维手册.md)。
3. 在“安装介质”按目标平台选择 \`kubernetes-media\` 生成的安装包。点“安装”，填写实例名，选择控制面主机。核对主机带出的 IPv4 地址和 API 端口，多网卡主机选择其他节点可以访问的地址。Pod 和服务网段不能与主机已有路由重叠。
4. 在部署记录核对安装与检查两步。检查通过后可复用控制面地址与 API 端口。产品发布还需要在当前环境的 Kubernetes 集成中配置访问身份和目标命名空间。安装中断请查看原记录并在原任务重试，避免重复初始化。

**预置离线容器镜像**

1. 先确认目标节点使用 HiOps 安装的 Kubernetes。若现场通过自己的镜像仓库拉取，可跳过预置。离线包要有一份 OCI 镜像清单及对应架构的镜像层，记录形如 \`registry.example.com/team/app:1.0@sha256:…\` 的完整引用。
2. 在“基础软件”中启用“离线容器镜像”，选择已登记的 \`root\` 账号。在“安装介质”选择主机，填镜像引用，选择软件仓库中的归档，也可以现场上传。文件摘要和镜像摘要分别核对。
3. 点“安装”，选节点。只有一个匹配的镜像时自动选中。多份镜像可按仓库和标签搜索。换到其他架构时核对新摘要。每台会调度这个产品的节点都要备齐，已有镜像可以直接“接入已有”。
4. 检查通过后，在交付工程使用同一完整引用。登记、复检或移出实例不会更改产品的部署状态。多架构部署应在调度策略中选择提供该摘要的节点。可在离线发行包的 \`docs/examples/README.md\` 查看产品交付示例。

**从本地 MinIO 安装 PostgreSQL 单机**

1. 使用具备 Python 3.8 或更高版本的 Linux 主机。启用“PostgreSQL 单机”，选择专用的非 root 执行账号。按运维手册「导入本地二进制包」把可迁移的 16.16 程序目录和所需运行库打包、入库。为目标平台登记这一套安装介质。
2. 点“安装”，填实例名并选节点。核对匹配的文件。默认连接 \`127.0.0.1:5432\`，数据库管理员默认为 \`postgres\`。端口可换成 1024 至 65535 之间的空闲端口。实例目录可指定尚不存在的绝对路径，留空使用执行账号的 \`~/.local/share/hiops/postgresql-端口\`。不要指定现有数据目录。
3. 检查通过后在“已登记实例”查看。已安装的服务可复核、移出或重新接入。移出保留进程和数据。需恢复登记时选“接入已有”，填写原端口、账号及原目录。其他方式部署的 PostgreSQL 16 主库请留空目录，准备系统路径下的 \`pg_isready\`、\`psql\`，以及该账号仅自己能读写的 \`~/.pgpass\`。
4. 检查会登录 \`postgres\` 库，只读执行 \`SELECT 1\`，并核对大版本与主库状态。现场规划仅可采用 \`PG_HOST\` 和 \`PG_PORT\`。产品需要的业务库与最小权限账号另行创建，口令通过凭据功能提供。此方案限同机访问，不会开放远程端口或修改系统自启设置。

**安装 MySQL 单机**

1. 启用“MySQL 单机”，选择 Linux 上独立的非 root 执行账号。按运维手册「打包与维护单机实例」备齐 MySQL 8.4.13 程序。登记介质时核对目标系统、架构、文件名和摘要。
2. 新装填实例名、主机和服务端口，默认 \`3306\`。管理员账号默认 \`hiops\`，安装时在节点生成口令。目录留空使用执行账号的 \`~/.local/share/hiops/mysql-端口\`。只监听本机，不开放 X 协议端口。初始化使用 \`utf8mb4\`。
3. 接入已有 MySQL 8.4 主实例时，使用原端口、账号及实例目录。外部安装的服务请留空目录，在节点准备客户端配置。检查只读查询 \`SELECT 1\`、版本和全局读写状态。成功后可采用 \`MYSQL_HOST\`、\`MYSQL_PORT\`。

**安装 MariaDB 单机**

选择“MariaDB 单机”，准备 11.8.9 的程序和初始化工具。流程与 MySQL 相同。默认端口同为 \`3306\`，所以在同一台主机安装两者时要另选空闲端口。默认目录是 \`~/.local/share/hiops/mariadb-端口\`。采用参数时使用 \`MARIADB_HOST\` 和 \`MARIADB_PORT\`。接入已有服务使用 MariaDB 11.8 系列的主实例，检查会核对实际引擎类型。

**安装 ClickHouse 单机**

1. 在“软件方案”启用“ClickHouse 单机”，选择独立的非 root 执行账号。将对应架构的官方 \`clickhouse-common-static\` 26.8.83.3 原始 TGZ 文件登记为该主机平台的介质。
2. 选主机，填写实例名和原生 TCP 端口，默认 \`9000\`。管理员默认 \`hiops\`，口令在主机生成。目录留空使用执行账号的 \`~/.local/share/hiops/clickhouse-端口\`。当前方案只开放同机访问。
3. 验收后同机服务可采用 \`CLICKHOUSE_HOST\` 与 \`CLICKHOUSE_PORT\`。接入原有 26.8 实例时用原目录、账号和端口。接入外部服务时将目录留空，按运维手册准备本机客户端及账号配置。

**安装 Redis 二进制单机**

1. 启用“Redis 二进制单机”。与 PostgreSQL 一样，选 Linux 主机上的专用非 root 账号。按平台准备 Redis 7.4.12 的 \`redis-server\` 与 \`redis-cli\`，放在备料目录的同一个子目录内。打包、入库并登记安装介质。
2. 选主机，确认使用本机回环地址，默认端口 \`6379\`。目录留空使用执行账号的 \`~/.local/share/hiops/redis-端口\`。新装自动生成口令，打开 AOF 持久化。后续接入原实例请沿用目录和端口，外部实例的凭据配置见运维手册「打包与维护单机实例」。
3. 检查通过后可在同一节点的主机服务中采用 \`REDIS_HOST\` 和 \`REDIS_PORT\`，凭据单独配置。复核会登录并检查 \`PING\`、版本和主从角色，托管实例还要核对进程和 AOF。复核不改动缓存内容。

**用 Redis 容器单机演练**

1. 选一台已接入的 Linux 主机，准备 Python 3.7 或更高版本和执行账号。安装还需要本机 Docker、位于 \`/usr/bin/docker\` 或 \`/usr/local/bin/docker\` 的客户端和访问 \`/var/run/docker.sock\` 的权限。离线节点先准备 Redis 官方镜像 \`redis@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe\`。
2. 在“软件方案”启用 Redis 容器单机，选执行账号，接着打开安装窗口。以后再装从列表点“安装”。输入实例名，如“订单缓存”，选节点和未占用的端口，默认 6379。已有同机无认证 Redis 7.4 单机时用“接入已有”。内置方案新装 7.4.12，接入时检查 7.4 系列。实例详情与现场规划显示方案版本，具体运行版本请在现场核对。
3. 在“已登记实例”核对状态和最近通过时间。检查发送 \`PING\` 并读取 \`INFO server\`，仅代表当时状态。打开“部署记录”查每次执行。检查失败或缺少节点回执时不推荐参数。
4. 在“交付工程 › 现场规划”把使用缓存的主机服务绑定到该节点。产品须在同一服务声明 \`REDIS_HOST\`、\`REDIS_PORT\` 两个普通参数。点“采用基础软件参数”，核对服务、地址、端口和检查时间后确认。
5. 回到实例详情，看哪些产品规划还保留着它的参数来源。重新检查、移出都不会覆盖已复制的值。更换服务主机或同名节点被替换时，请在预检前重新核对并修改本机参数。

容器方案使用 Open HAND 的单机配置，启动 Redis 7.4.12。容器、独立网络和持久卷均命名为 \`hiops-redis-端口号\`，宿主机只发布到 \`127.0.0.1\`。无认证，限可信单机演练。移出只取消登记，容器继续运行，数据卷保留。需要再次使用请接入已有服务。需要跨主机访问、认证或高可用时另建现场方案。

**安装 RabbitMQ 单机**

1. 启用“RabbitMQ 单机”，选择专用非 root 账号。按运维手册「打包与维护单机实例」将消息服务、Erlang 运行时和 AMQP 客户端作为同一套介质入库。安装时只用这一套离线文件。
2. 选主机，填写实例名。默认消息端口 \`5672\`、账号 \`hiops\`、虚拟主机 \`/\`。新装自动生成口令。实例目录留空时使用执行账号的 \`~/.local/share/hiops/rabbitmq-端口\`。
3. 复核时实际登录、打开并关闭 AMQP 通道，不创建业务队列、不发送消息。检查通过后，同机产品可采用 \`RABBITMQ_HOST\` 和 \`RABBITMQ_PORT\`。账号和口令在产品侧单独配置。
4. 已有 RabbitMQ 4.4 单机时选择“接入已有”。本系统安装的实例使用原端口、目录和账号。外部安装的实例将目录留空，在节点准备检查所需的客户端和凭据。

**按平台准备安装包**

1. 在“新增软件”选择安装和检查脚本。安装脚本在参数规则中声明 \`HIOPS_ARTIFACT_DIR\`，路径规则可用 \`/.+\`。脚本从这个目录读取文件，例如 \`cd "$HIOPS_ARTIFACT_DIR"\`。检查脚本不依赖这个目录。保存后打开“安装介质”，以后也能从方案行进入。
2. 选主机带入发行版、版本、类型、构建标识和架构。现场主机尚未接入时，可以对照 \`/etc/os-release\` 手动填写。填 \`ID\` 和 \`VERSION_ID\`，例如 \`ubuntu\` 和 \`22.04\`。选择 x86_64 或 ARM64。类型和构建留空表示同发行版、同版本、同架构下均适用。只有验证过能通用的包才留空。不同发行版之间不自动通用。
3. 在“安装包与依赖”多选已入库的文件。缺少时点“上传到软件仓库”，提交后文件会出现在当前选择中。名称不能重复。核对各文件的版本、大小和 SHA-256 后点“登记介质”。一次登记一套，其他平台用同一方案另行登记。
4. 点“安装”，选主机，复核匹配的平台和文件。系统按文件原名分发到该实例的独立暂存目录，全部完成才安装。没有匹配时先补齐介质或核对主机采集信息。切换平台不会自动安装。维护中的主机会有提示，核对后仍可提交。
5. 更换安装包时先移出旧介质，再登记新的一套。正在安装或等待核对时不能移出。已登记实例仍可复检和复用，原安装不能再用移出的包重试。此操作保留仓库文件和主机上已有的服务、数据与暂存文件。

**新增现场方案**

- 选择独立的安装和只读检查脚本。两者同名的普通参数使用相同的格式规则。平台填写执行节点和操作类型，检查步骤收到 \`HIOPS_ACTION=check\`。检查脚本必须实际验证选中的地址、端口等参数，并在失败时以非零状态退出。
- 勾选可供产品一起采用的普通参数。它们必须由检查脚本声明。只选能共同标识服务的字段。不要填口令、令牌或带凭据的连接串。数据库执行和集群访问仍使用对应环境登记的连接。
- 默认“仅限同一主机”。确认使用方都能访问后再取消。共享地址不能是回环地址。环境内根据选中参数的键值组合防止重复登记，本机方案还区分节点。换账号、脚本或方案版本前，请先核对现有实例。

#### 组合模板

在 \`/console/env/{env}/apps/templates/groups\` 查看和选择组合模板。只读成员可以查看各版本和步骤图。新建、编辑和部署需要实施权限。

1. 点击“新建组合模板”。添加成员，为每个成员选择模板和版本。需要并行的成员不要互相依赖。需要等多项准备工作完成的成员选择所有前置成员。
2. 在预览中核对步骤顺序。成员缺失、没有启用步骤、同名参数类型不同都需要先调整。编辑时可以覆盖当前版本或另存为新版本。
3. 点“部署”进入新建部署，核对版本、步骤和参数。同名参数只填一次。默认值不一致时，使用环境配置或手填值。生产环境还需要确认环境名称。
4. 在“部署记录”查看执行结果。即使之后修改了成员模板，已启动的部署仍保留原来使用的修订。提交时如果提示成员变化，刷新参数，核对后重新提交。

#### 步骤组件

- **菜单路径与所需权限**：\`/console/env/{env}/apps/templates/components\`；查看与导出需“只读”，新建、编辑、复制、导入、停用与删除需“实施”及以上。
- **适用场景与前置条件**：将多个模板中反复出现的标准步骤组合沉淀为可复用组件（支持版本计数与分组管理），供部署模板一键插入复用。
- **核心操作步骤**：
  1. 点击“新建组件”，填写组件名称、唯一组件编码、分组与说明，从步骤库添加步骤并设置组内依赖（组件内部不允许嵌套插入组件）。
  2. 编辑保存后版本号递增。“复制组件”另存为独立新组件。“导出”只保存组件内容。“导入组件”读取导出的 JSON 文件并新建组件，名称和编码必须与现有组件区分。
  3. 停用后不能再插入，已有模板中的步骤副本不受影响。删除后可以复用名称和编码。如果插入、导出或删除时提示组件已变更，请刷新列表，核对最新版本再操作。
- **期望结果与成功判断**：组件保存后可在部署模板编辑器的“从组件插入”弹窗中被选中，并可选择追加末尾或插入到指定步骤之后。
- **常见阻塞与排查处理**：
  - **保存提示“组件已变更，当前草稿已保留”**：说明有他人在编辑期间更新了组件，请点击“查看最新版本”核对差异后再保存，避免覆盖他人改动。

### 部署堆栈

- **菜单路径与所需权限**：\`/console/env/{env}/apps/records\`；查看需“只读”，新建部署、再次部署、重试、核对结果、终止与执行堆栈运维命令需“实施”及以上（生产环境需输入环境名确认）。
- **适用场景与前置条件**：基于部署模板或组合模板发起实际部署执行，并在部署完成后持续执行日常服务状态检查与堆栈运维命令。
- **核心操作步骤**：
  1. 点击“新建部署”，填写部署名称（可点击“重新生成”）、选择部署模板与关联服务名称，右侧预览将要执行的步骤和目标主机，填写所有必填模板参数后点击“开始部署”。从配置中心或配置标签带入的值可以改写。删空后请填入新值，或点击“取消覆盖”恢复来源值。
  2. 按模板类型和状态筛选记录，点击部署名称查看执行结果。详情根据部署内容显示相应页签。
     - **执行与日志**：查看步骤列表、逐目标状态与退出码（支持“展开目标回读”查看目标路径、校验摘要、HTTP 状态码与退出码）及实时执行日志；失败时可点击“重试失败步骤”，带警告成功时可“重新执行带警告的步骤”，有可查询的回执时可点“核对结果”。需要人工处理时，只显示当前能执行的操作。尚未下发的目标不能确认成功，主机操作必须取得节点回执。日志加载失败时可单独重试。
     - 普通模板的 **堆栈运维** 页签可用于日常操作。点击“立即检查”触发状态检查，或点击已绑定的运维命令按钮（如重启、清缓存等）执行日常运维动作。命令会在堆栈的全部主机上执行，执行后显示每台主机的结果和作业号，以后可以“按作业号查询”。若这个模板已有更新版本的运维配置，顶部会提示。
     - **可见参数** 只列出本次允许展示的值。使用配置中心或标签时，部署记录不另存参数明文。没有可展示的值时，详情会隐藏这个页签。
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
- **适用场景与前置条件**：管理本环境的全部主机。想让主机自动归到区域和业务节点，先配好区域规则（见“业务拓扑”）。节点开启主机采集后，主机列表、详情和导出表会显示已识别的发行版、版本及构建信息。只看到 linux 时请先检查目标机的 os-release 文件及节点采集状态。
- **核心操作步骤**：
  1. **找主机**：左栏切换“业务拓扑”和“资源分组”，点节点只看它下面的主机。搜索框认主机名和 IP，可以粘贴一批。右上角切换表格和蜂窝视图，蜂窝视图能只看异常。
  2. **添加主机**时填写主机名和 IP。相同的 IPv6 地址写成全称或缩写只能登记一次。区域和安全域可以按规则自动归类，手工指定的归属会保留。
  3. **接入主机**：点“接入主机”，填主机名、IP，生成接入凭证（\`enroll-ticket.json\`，只显示一次）；选目标机的 CPU 架构和安装方式，按页面给的命令在目标机执行。接入后主机名和 IP 不能再改，CPU、内存、磁盘由 hiops-agent 采集。
  4. **批量处理**：勾选主机后可以归类（一起改业务节点、区域、安全域）、改生命周期、退役、删除、导出所选，一次最多 100 台。
     - 确认期间有人修改了主机，归类、改状态或删除时整批都不生效。关闭确认框，刷新列表核对后再操作。
     - **维护中**的主机仍可发布和执行作业。进入维护后，已有的节点失联告警会关闭，其他类型的告警照常记录。结束维护后节点仍然失联时，会重新告警。
  5. **批量添加和修改**：在“更多”里选“导入”，下载模板填好再拖进来，或者把导出的表改完直接导入。先逐行核对，写明每一行是新增、修改、不变还是有错；有一行不对，整份都不写入。空着的格子不改动，填减号“-”才是清空。一次最多 2000 行，文件不超过 64 MiB。要改主机名时，保留“主机编号”这一列。
  6. **看一台主机**时点主机名。详情有概览、软件与服务、进程、执行记录、使用登记、变更历史六个分区。
  7. **登记使用**时填用途，使用人是当前账号。一次只能有一条未归还的登记。有实施权限的成员可以代还，归还说明选填。
- **期望结果与成功判断**：主机显示“使用中”，接入状态是在线，蜂窝视图里是绿色。
- **常见阻塞与排查处理**：
  - **不能退役或删除**：还有没归还的使用登记，或者有正在跑的发布和作业。先归还，或等任务结束。批量删除时有一台不能删，这一批都不删。
  - **退役和删除有什么区别**：退役的主机留在列表里，之后可以“恢复使用”；删除的从列表、拓扑和执行目标里去掉，界面上不能恢复。两种情况下，新机器都可以用原来的主机名和 IP。
  - 无法启停服务时，先检查主机是否接入 hiops-agent。
  - 停止已安装服务时，节点只有读到 systemd 的 \`inactive\` 状态才会报告停止成功。若服务进入 \`failed\`，先查单元日志。对于正常停止时返回 143 的 Elasticsearch 启动程序，可在确认退出码约定后为该单元设置 \`SuccessExitStatus=143\`。
  - **蜂窝视图显示“未确认”**：当前账号看不到告警，或告警没有读出来。

### 执行节点

- **菜单路径与所需权限**：\`/console/env/{env}/assets/nodes\`；查看需“只读”，发起巡检需“实施”，**其余操作需“管理”**。
- **适用场景与前置条件**：管理装了 hiops-agent 的主机。平台在主机上做的事都由它执行，支持哪些系统见[运维手册](运维手册.md)的“接入一台 Linux 主机”。
- **核心操作步骤**：
  1. 列表写明每个节点的地址、状态、Agent 版本和最近心跳。已完成接入、启用且未退役的节点，最近 2 分钟有心跳才算在线。时间晚于数据库当前时间的记录不算有效心跳。
  2. 点节点名称进详情：
     - **概览**：关联的主机、版本，平台在这台上装的应用。
     - **Agent 维护**：从监督器已经下载并校验过的版本里选一个安装或升级，也能卸载；下面是最近几次维护的结果。升级失败时自动退回上一个能启动的版本。
     - **本地服务**：查询、启动、重载、停止这台机器自己登记过的服务。
     - **节点间连通**：先授许可，再检查这台能不能连到另一台的某个端口。
  3. **轮换凭据**：旧凭据立刻失效，新凭据只显示一次，写进节点的凭据文件后重启 Agent。**轮换脚本密钥**：节点下次同步时自动领取。
  4. **停用**后不再派任务。**启用**会签发新凭据，写进节点、重启 Agent 后恢复。
  5. **巡检**：点“开始巡检”，选全部主机或挑几台，逐台看有没有接入、在不在线。勾上“核对文件”，再填主机上的绝对路径和 SHA-256，能顺便核对文件。结果默认只列异常，每一行写着怎么办，修好以后点“复查”。只读，不改任何东西；结果能导出，离开页面就没有了。
- **期望结果与成功判断**：巡检的“正常”数等于查的台数。
- **常见阻塞与排查处理**：
  - **巡检台数和节点登记数不同**。巡检按选择的主机计数，未接入也会列出，退役主机不参与新巡检。已选择的主机后来被退役或删除，会提示重新选择。
  - **不能停用节点**：还有在途任务，等它结束。
  - **节点间连通或本地服务没有回执**：看节点是不是在线，以及启动 \`hiops-agent\` 时有没有带对应的清单或策略文件。
  - **没有可用版本**：目标机上的监督器还没有上报校验过的发行文件。

### 业务拓扑

- **菜单路径与所需权限**：\`/console/env/{env}/assets/topology\`；查看需“只读”，改节点需“实施”，**改区域规则和重新归类需“管理”**。
- **适用场景与前置条件**：按“业务 › 集群 › 模块”把主机归好类。
- **核心操作步骤**：
  1. 点“新建节点”建业务，选中后再建下级。层级只有业务、集群、模块三种，集群可以跳过；同一个上级下面不能重名。名称、层级、说明、上级之后都能改，改名不影响已经归进来的主机。
  2. 选中节点，右边列出它的下级和主机，可以把主机归进来。
  3. **资源分组**来自“配置中心 › 基础数据”的企业、区域、安全域，这里只看。
  4. **区域规则**：按网段（如 \`10.20.0.0/16\`）、主机名（如 \`hd-prod-*\`）或标签，把主机归到区域、安全域和业务节点。数字小的先匹配，命中第一条就停。点“重新归类”查看未退役主机中需要变化的归属，点“应用”时一起保存。预览后如果有人修改了相关主机或归类结果发生变化，本次整批取消。点“重新预览”核对后再提交。
- **期望结果与成功判断**：新加的主机自动出现在对应的节点下。
- **常见阻塞与排查处理**：
  - **节点删不掉**：下面还有下级或主机，或者被动态分组、区域规则引用。提示里写明是谁在用。
  - **资源分组是空的**：先去“配置中心 › 基础数据”建企业、区域、安全域。
  - **重新归类后有的主机没变**：规则保留手工填写的归属。手工选定区域后，规则不会填入其他区域的安全域。手工选定安全域后也会保留它所属的区域。

### 进程管理

- **菜单路径与所需权限**：\`/console/env/{env}/assets/processes\`；查看与导出需“只读”，其余需“实施”。
- **适用场景与前置条件**：登记主机上该有哪些进程，平台告诉你它在不在跑。主机要接入 hiops-agent 才有结果。
- **核心操作步骤**：
  1. 点“新建进程”，填进程名称、要匹配的进程名（如 \`java\`、\`nginx\`）、端口、工作目录，选主机。
  2. 列表显示它在每台主机上有没有运行，来自 hiops-agent 最近一次检查。
  3. 要登记很多条时，用“更多”里的导入，规则和主机资产一样。
- **期望结果与成功判断**：每台主机都显示“在运行”。
- **常见阻塞与排查处理**：
  - **显示“未知”**：主机没有接入 hiops-agent，或者还没有检查过。
  - **显示“没有找到”，实际在跑**：填的进程名和主机上的不一样。

### 动态分组

- **菜单路径与所需权限**：\`/console/env/{env}/assets/groups\`；查看需“只读”，**新建、编辑、删除需“管理”**。
- **适用场景与前置条件**：按条件圈一批主机。部署规划可以直接用分组当目标，选主机时也能按分组筛。
- **核心操作步骤**：
  1. 点“新建分组”，填名称和条件。条件是“字段 包含 / 是 / 不是 值”，最多 10 条，都满足才算。字段有主机名、IP 地址、区域、安全域、业务节点、生命周期、接入状态、标签。
  2. 改条件时，下面实时列出命中的主机，核对以后保存。
- **期望结果与成功判断**：命中的主机和预期一样。主机的资料变了，命中的主机跟着变。
- **常见阻塞与排查处理**：
  - **分组删不掉**：还有部署规划或参数在用它，先改成别的分组或主机。

### 资产模型

- 进入 \`/console/env/{env}/assets/models\`，只读成员即可查看。
- 点名称查看该类资产的字段、关联和实例数。字段名对应接口返回的内容。
- **常见阻塞与排查处理**：
  - **想加自己的种类或字段**：不支持。主机可以用标签记自己的信息，区域规则和动态分组能按标签匹配。

---

## 配置中心

### 参数配置

进入 \`/console/env/{env}/config/items\`。只读成员可以查看，实施成员可以编辑，管理成员可以在详情查看当前敏感值，查看操作记入审计。

1. 从左栏选择环境参数、服务参数或一个标签。服务参数需要填写对应的服务名。每个范围内的键唯一。
2. 新建一项，或批量粘贴多行 \`键=值\`。批量操作只处理普通值，核对预览里的新增和修改后整批保存。如果期间有人修改了目标，请重新预览。
3. 打开配置项查看修订和差异。敏感项的历史不保存明文。要改变敏感项的作用范围或取消加密，需要重新填写值。
4. 删除标签前先移动或删除里面的配置项，避免把专用配置变成环境默认值。

### 配置文件

进入 \`/console/env/{env}/config/files\`。按应用查找文件，选中后可切换修订。实施成员可新建、编辑和选回旧内容。

- 新建 \`.properties\`、\`.yaml\` 或 \`.yml\` 文件，可编辑文本或直接上传 UTF-8 文件。可以绑定应用，未绑定的文件可供本环境所有应用发布。大文件可直接上传新修订、下载或主动打开全文。历史内容可直接恢复为新修订。
- 保存前核对差异。正文变化才会新增修订，选回旧正文也会生成新修订。若提示其他人已更新，请对照最新修订重新确认。
- 有配置文件读取权限的令牌可通过 \`GET /api/v1/environments/{environment}/config-center/files/fetch?group={应用标识}\` 获取该应用的当前文件，可用 \`file\` 指定文件名。

### 容器清单

进入 \`/console/env/{env}/config/manifests\`。查看、编辑和采用无需连接集群。实际部署前请在环境中登记并启用集群。

在部署或升级工程中选定容器服务，或在部署规划中选定版本并保存容器目标后，按服务核对待确认清单和当前生效内容，再选择采用或忽略。渲染预览会标出缺少的参数。Secret 只显示脱敏内容，编辑时需要重新填写完整值。只允许支持的命名空间级对象。可直接上传新的 YAML 修订，或下载当前修订的脱敏副本。大文件按需打开。

### 证书管理

进入 \`/console/env/{env}/config/certificates\`。实施成员可登记证书名称、所属服务、主题和有效期。这里仅用于到期提醒和交付预检，请勿填入私钥或证书正文。可以按名称、服务或主题搜索，按状态筛出即将到期和已过期的。完成续期后更新有效期。

### 基础数据

- **菜单路径与所需权限**：\`/console/env/{env}/config/master-data\`；查看需“只读”，新建、编辑和删除需“实施”及以上。
- **适用场景与前置条件**：“企业 › 区域 › 安全域”只在这里维护，主机资产、业务拓扑的资源分组和区域规则直接引用。
- **核心操作步骤**：
  1. 点“新建企业”，再在企业、区域那一行点“新建区域”“新建安全域”。
  2. 按名称或编码搜索，按层级筛选；命中的那一项连同它的各级上级一起显示。
  3. 编辑只能改名称、编码和说明。上级和层级建好以后不能改，因为主机和规则的归属跟着它走。
- **期望结果与成功判断**：主机资产和区域规则的下拉里马上能选到；改名以后，用到它的地方都显示新名称。
- **常见阻塞与排查处理**：
  - **删除点不动**：下面还有下级、主机或区域规则在用，鼠标停在“删除”上写明各有多少。先把它们移走。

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
- **适用场景与前置条件**　向已接入且在线的节点下发文本、脚本、安装包或其他二进制文件。确认节点账号能写入目标位置。
- **核心操作步骤**
  1. 填写作业名称、点击“选择主机”勾选在线 hiops-agent 主机。也可以粘贴主机名或 IP 列表，同一台只选一次。遇到重名或地址冲突先核对主机资产。选中维护中的主机会显示提醒，核对维护安排后可以继续。
  2. 填写目标绝对路径（如 \`/etc/app/config.ini\`；发往 \`/opt/hiops/files/\` 的路径会落在节点收发目录；若路径经过符号链接，节点会自动跟随写入实际目标目录；缺少的上级目录自动以 \`0755\` 创建）。
  3. 按需选择执行账号作为文件属主，填写属组和权限。可直接输入文本、选择本地文件或选择仓库文件。输入文本留空会分发空文件。选择仓库文件时核对大小和摘要，原件直接下发到主机。
  4. 核对右侧摘要后点击“发起分发”并确认。同名普通文件会被覆盖，勾上“覆盖前备份原文件”可先在同一目录留一份。未收到回执时先查看执行记录。保持表单内容不变，在原页面重试会复用本次提交。
- **期望结果与成功判断**：提交后自动跳转或可在“执行记录”查看逐台主机结果，目标主机文件已按校验摘要原子替换。
- **常见阻塞与排查处理**：
  - **主机选择器中部分主机不可选**：没有接入 hiops-agent 或已退役的主机不能选。
  - **执行报没有写权限**：普通账号运行的节点程序只能写入自身有权限的路径；写系统受保护目录需节点程序以对应权限运行。
  - **执行报符号链接指向不存在位置**：检查目标绝对路径中的软链接是否悬空。

### 文件收集

- **菜单路径与所需权限**：\`/console/env/{env}/ops/collect\`；**需“实施”及以上级别**（只读成员不可见；生产环境需输入环境名确认）。
- **适用场景与前置条件**　从多台在线节点取回日志或其他文件。先在集成配置中登记环境文件收集桶，再在该环境选用。
- **核心操作步骤**：
  1. 选择在线节点。在工作区填写绝对路径，或选择授权目录并填写相对路径。可收整份文件，也可只收指定长度的末尾内容。
  2. 核对右侧“结果去向”提示后点击“发起收集”。
  3. 进入“执行记录”，核对各节点的读取账号、源文件长度和实际读取范围。请在完成后 24 小时内逐台下载并核对摘要。
- **期望结果与成功判断**：执行记录中各目标状态为“成功”，每台主机均可正常下载对应收集文件。
- **常见阻塞与排查处理**：
  - **收集失败提示文件不存在或无读权限**：确认目标路径在对应主机上真实存在且节点运行账号具备读取权限。

### 命令执行

- **菜单路径与所需权限**：\`/console/env/{env}/ops/commands\`；**需“实施”及以上级别**（只读成员不可见；生产环境需输入环境名确认）。
- **适用场景与前置条件**：在多台在线 hiops-agent 主机上安全执行**脚本仓库中已登记的脚本**（平台禁止下发未登记的临时任意命令）。前置条件：已在“脚本仓库”保存并登记目标脚本。
- **核心操作步骤**：
  1. 填写作业名称，从“已登记脚本”选择目标脚本，核对脚本语言、摘要、默认账号与参数。
  2. 选择目标主机与执行账号（执行账号优先级为：**脚本已指定的默认账号 > 本次作业所选账号 > 节点自身运行账号**；若脚本已绑定默认账号则此处锁定不可改），设置超时时间（秒）。
  3. 强烈建议点击“预检”检查所有目标主机是否已同步该脚本且 SHA-256 摘要一致。
  4. 按脚本声明填写普通文本参数。脚本没有参数时直接提交。修改过脚本或执行账号后，重新选择并预检。
  5. 点击“执行脚本”。页面收到受理回执后进入执行详情。未收到回执时先核对执行记录。在原页面重试相同内容会复用本次提交，修改输入会发起新作业。
- **期望结果与成功判断**：预检显示“所有目标主机已同步该脚本”，提交后在“执行记录”中可见各主机退出码 \`0\` 与标准输出。
- **常见阻塞与排查处理**：
  - **预检提示部分主机未就绪**：等待在线节点完成最新一轮脚本登记同步后点击“重新预检”，或检查未就绪主机 Agent 是否离线。
  - **执行失败报“节点上没有执行账号”或“只能用 X 执行”**：以 root 运行的节点才能切换到其他执行账号；普通账号运行的节点只能用自身账号执行，且目标主机操作系统中必须存在该用户名。

### 执行记录

- **菜单路径与所需权限**：\`/console/env/{env}/ops/runs\`；查看需“只读”，终止、重试失败项、重新核对、人工确认成功与人工标记放弃需“实施”及以上。
- **适用场景与前置条件**：统一汇总当前环境内所有执行来源（运维作业、部署堆栈、发布记录、交付工程执行、编排运行、服务检查、容器部署）的实时进度与历史日志。
- **核心操作步骤**：
  1. 在列表中按执行名称、对象、操作人搜索，或按类型与状态筛选。
  2. 点名称打开对应详情。编排进入“任务编排”，在那里处理人工确认、查看关联发布或打开交付工程。独立作业和服务检查展示对应回执，软件发布进入发布详情。
  3. 对由执行内核处理的记录，点左侧目标查看步骤、退出码和尝试记录，在右侧查看输出日志。可按 \`Ctrl / ⌘ + F\` 搜索。
  4. 运行中可以终止，失败后可重试失败项。目标显示“待核对”时，先“重新核对结果”，核实现场情况后再决定是否“人工确认为成功”或“人工标记放弃”。
- **期望结果与成功判断**：所有目标退出码正常、状态为“成功”，日志输出完整可追溯。
- **常见阻塞与排查处理**：
  - **页面提示“部分目标存在网络中断或结果不确定”**：不要直接重跑，先用“重新核对结果”确认节点是否其实已执行完成，避免重复执行造成副作用。

### 脚本仓库

- **菜单路径与所需权限**：\`/console/env/{env}/ops/scripts\`；查看需“只读”，新建、编辑与停用需“实施”及以上。
- **适用场景与前置条件**：集中维护运维作业与部署模板堆栈运维所调用的 Shell / Python 脚本。平台已取消额外脚本审批步骤，保存即按内容 SHA-256 摘要登记并同步至执行节点（执行时节点仍严格校验签名与摘要）。
- **核心操作步骤**：
  1. 点击“新建脚本”，填写脚本名称、说明、语言（Shell / Python）和可选默认执行账号。可直接输入或上传 UTF-8 脚本，保存即登记。详情可下载，大文件按需查看。
  2. 在列表可按名称、说明或状态筛选；对已登记脚本可直接点击“去执行”跳至“命令执行”，或点击“编辑”修改内容（修改后自动更新 SHA-256 摘要并重新同步）。
  3. 废弃脚本点击“停用”，停用后不可再被命令执行或模板堆栈运维调用。
- **期望结果与成功判断**：脚本状态显示“已登记”且生成 64 位 SHA-256 摘要，命令执行页可正常选取。
- **常见阻塞与排查处理**：
  - **保存脚本被高危规则拦截**：脚本内容命中了“配置中心 › 数据字典”中配置的高危脚本规则，请按提示检查并调整危险指令。

### 软件仓库

- **菜单路径与所需权限**：\`/console/env/{env}/ops/packages\`；查看与下载需“只读”，上传软件包和归档需“实施”及以上。
- 应用发布从本环境选包。平台不限制单个文件的总大小，仓库中已有的版本不能覆盖。上传中断时用原账号在原环境重新选择相同文件即可续传。
- 可以通过以下两种方式入库。
  1. 点击“上传软件包”，填写软件名称、版本号并选择本地文件。
  2. 在“产品版本”中打开目标版本，在“制品”页点击“登记到软件仓库”。系统复用版本中的软件包。名称、版本和摘要一致时会复用已有制品。
- 安装 Elasticsearch 时，先按上述方式将 JSON 安装清单入库，再在该行点击“上传归档”，选择对应的 \`.tar.gz\` 文件，确认后上传。
  - 安装清单只含三个字符串字段。\`kind\` 填 \`elasticsearch\`，\`version\` 填三段式版本号（如 \`8.19.25\`），\`sha512\` 填归档的 128 位小写十六进制 SHA-512 摘要。
  - 系统按本环境中该清单的 SHA-512 校验归档。上传中断可以重新选择同一文件续传。列表中的摘要、大小和“下载”仍对应清单本身。
- 按软件名称、版本或文件名搜索，核对来源、摘要和大小，再下载、分发或发起发布。分发支持手工上传和从产品版本登记的文件，保留原始字节。
- **常见阻塞与排查处理**：
  - **提示文件已存在**　同一版本可以登记多个文件。软件、版本、文件名和适用平台均相同时，上传页会比对大小和摘要。内容一致可以复用，替换文件时请递增版本号。安装介质可在“基础软件”按目标系统和架构上传。
  - **仓库里有文件，分发时找不到**　确认当前环境、分发权限及文件登记状态，产品自带的包先登记到本环境。
  - **无法上传归档**　核对安装清单的 SHA-512、归档版本与环境。若制品存储不可用，联系管理员检查原桶和访问凭据。

### 执行账号

- **菜单路径与所需权限**：\`/console/env/{env}/ops/accounts\`；查看需“只读”，**新建与删除需“管理”级别**。
- **适用场景与前置条件**：预先登记目标主机上供命令执行、文件分发和脚本仓库引用的系统账号。执行时节点代理切换到这个系统用户运行，不需要口令或私钥。
- **核心操作步骤**：
  1. 环境管理员点击“新建执行账号”，填写账号名称、主机真实系统用户名与说明。
  2. 不再使用的账号点击“删除”（历史记录保留，名称可以再用）。
- **期望结果与成功判断**：账号创建成功并出现在“命令执行”“文件分发”“脚本仓库”的执行账号候选下拉中。
- **常见阻塞与排查处理**：
  - **删除账号后新作业无法提交**：引用该账号的新作业需重新选择其他有效执行账号，已有历史执行记录不受影响。

---

## 接口管理

### 接口列表

- **菜单路径与所需权限**：\`/console/env/{env}/api/apis\`；查看需“只读”，新建、编辑、删除、修改授权与发起测试需“实施”及以上。
- **适用场景与前置条件**：将已登记的上游服务包装为受控平台转发接口，统一提供参数映射、查询键白名单、流控限额、应用授权、调用监控与在线测试。前置条件：已在“上游服务”登记至少一个启用状态的上游（或在“接口路由”建好路由）。
- **核心操作步骤**：
  1. 左侧按上游分组筛选接口，点击“新建接口”配置 4 块信息：基本配置（名称、所属应用、上游服务/关联路由、HTTP 方法、以 \`/\` 开头的固定请求路径、启用开关）、参数映射与查询键（允许透传的查询键最多 32 个，可开严格校验拒绝未声明参数，从查询参数、请求头、请求体取值或填写静态值，写入目标位置和参数名）、流量控制（每分钟/每小时/每天限额）、访问权限（是否需要授权）。
     上游服务和关联路由至少选一项，固定请求路径必填。路径中的 \`{action}\` 从请求头 \`action\` 取值。映射的源字段缺失时保留上游原值。关闭严格校验后，查询参数映射到查询参数时保留所有重复值，映射到请求头或请求体时取首值。静态值保留首尾空格。
  2. 点击接口名称进入详情查看 4 个页签：
     - **概览**：查看基础配置、参数映射与流控规则。
     - **授权**：开启调用授权后，勾选允许调用该接口的应用列表并点击“保存授权”（关闭授权时本环境成员可直接调用）。
     - **监控**：查看调用数、成功数、失败数、平均耗时及按现场时区分日的每日调用/耗时趋势（可切换图表与数据表）。
     - **测试**：填写结构化请求参数字段（文本/数字/布尔），点击“发起测试”使用当前登录账号向接口发起真实请求，查看状态码、耗时、调用编号与只读响应正文（成功转发到上游的测试会同步写入调用记录）。
- **期望结果与成功判断**：在线测试返回预期上游 HTTP 状态码与响应内容，监控与“调用记录”同步留痕。
- **常见阻塞与排查处理**：
  - **新建接口提示“没有登记过的上游服务”**：点击提示中的“去登记上游服务”联系环境管理员在“上游服务”菜单先登记。
  - **授权页没有可选应用**：先到“系统管理 › 环境管理 › 应用”维护当前环境的应用清单。
  - 查询参数被拒绝时检查查询键是否已经登记。返回 429 时查看响应头 \`Retry-After\`，按提示的秒数等待后再试。平台按每个接口、每个调用账号分别计数，小时和天限额按现场时区重置。

### 接口路由

- **菜单路径与所需权限**：\`/console/env/{env}/api/routes\`；查看需“只读”，新建、编辑与删除需“实施”及以上。
- **适用场景与前置条件**：统一定义复用的协议类型与域名端口地址，供多条接口规则关联使用，并可指定一条默认路由。
- **核心操作步骤**：
  1. 点击“新建路由”，填写路由名称、协议类型、域名与端口（如 \`api.internal.example.com\`），按需勾选“设为默认路由”。
  2. 在列表搜索检索已有路由，支持编辑与删除。
- **期望结果与成功判断**：路由保存并启用后，可在“接口列表”新建或编辑接口时关联选用。
- **常见阻塞与排查处理**：
  - 如果有接口跟随默认路由，先将其他路由设为默认，再删除旧路由。固定关联的接口需先改选其他路由。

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
  1. 按调用方搜索，按接口、结果、状态码和时间筛选。点击“上一页”或“下一页”浏览记录。
  2. 点击记录打开详情，核对调用编号、请求路径、调用方、耗时和两端的状态码。接口名称取调用时的名称。
- 每次转发生成一条记录。平台在转发前拦下的请求不计入调用次数。平台不保存请求正文和响应正文。
- **常见阻塞与排查处理**：
  - **看不到更早的历史记录**：默认筛选近 7 天，请在时间筛选中选择更长时间范围（超期记录按集成配置中的保留天数自动清理）。
  - **翻页提示游标已失效**：点击“回到第一页”重新拉取最新记录。

---

## 监控告警

### 告警事件

- **菜单路径与所需权限**：\`/console/env/{env}/monitor/alerts\`；查看需“只读”，接手与关闭需“实施”及以上。
- **适用场景与前置条件**：集中汇总 7 类环境异常告警（节点失联、作业失败、发布失败、待核对执行、编排失败、接口异常、服务检查失败），提供接手、关闭与处置时间线追溯。
- **核心操作步骤**：
  1. 按告警对象/名称搜索，或按类型与状态（待处理 / 处理中 / 已恢复 / 已关闭）筛选。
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
  2. 查看节点在线率、7 天失败作业或失败执行、接口错误率、执行队列、待人工处理和活跃告警。执行队列包括执行中和待推进的任务。待人工处理包括待核对、需要人工干预和仍未解决的预检失败，预检按次数统计。
  3. 浏览“接口调用量与服务端错误趋势”和“近 14 天发布与执行趋势”（均支持在图表与数据表视图间切换）。
  4. 查阅下方“接口路由统计”（调用量、客户端/服务端错误、平均与最大耗时）与“现网服务版本分布”（按产品、服务、版本、部署形态汇总实例数与副本数）。
- **期望结果与成功判断**：执行队列无异常积压、服务端错误率为零、现网版本分布与交付台账一致。
- **常见阻塞与排查处理**：
  - **接口路由统计为空**：选定时间窗口内该环境没有接口调用，可放宽统计窗口再查。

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
  - **节点侧检查持续超时**：确认目标主机 hiops-agent 在线，且脚本检查绑定的脚本处于已登记状态。

---

## 审计日志

### 审计日志

- **菜单路径与所需权限**：\`/console/env/{env}/audit\`；**仅环境“管理”级别与平台管理员可见可查**（只读与实施成员不可访问）。
- **适用场景与前置条件**：按时间倒序游标翻页检索本环境内全部业务写操作审计（交付、部署、发布、编排、资产、配置、运维作业、接口与监控变更等），记录不可修改或删除，合规留存不少于 180 天。
- **核心操作步骤**：
  1. 在工具栏按操作人、动作或对象搜索，可按结果（成功 / 失败 / 拒绝）、动作类型与时间范围组合过滤。
  2. 点击任意记录的“详情”，在抽屉中查看请求编号、操作人类型（用户 / 访问令牌 / 外部应用 / 系统）、来源地址、HMAC 签名校验状态（已验签 / 未签名 / 签名无效）及已脱敏的操作数据。
- **期望结果与成功判断**：任意业务变更均可按时间、操作人或请求编号完整溯源，签名校验显示“已验签”。
- **常见阻塞与排查处理**：
  - **侧栏看不到“审计日志”**：当前账号在本环境的级别低于“管理”，请联系平台管理员或环境管理员确认级别。
  - **发现“签名无效”记录**：可能涉及审计签名密钥配置或数据异常，请立即联系运维人员参照[运维手册](运维手册.md)使用校验命令排查。

---

## 系统管理

> “系统管理”属于平台级范围，顶栏环境显示“全局”，仅**平台管理员**可见（环境的成员、应用和交付文件，对应的环境管理员可以从环境切换器直接进）。

### 环境管理

- **菜单路径与所需权限**：\`/console/admin/environments\`；平台管理员管理全部环境（对应环境的环境管理员也可直达该环境的成员、应用等授权分区）。
- **适用场景与前置条件**：创建并维护业务环境，集中管理每个环境的成员权限、应用与基础设施覆盖连接。一个环境就是一个部署目的地：预发布和生产要分开部署，就建两个环境。
- **核心操作步骤**：
  1. 在列表查看各环境类型（生产 / 预发布 / 开发 / 自定义）、运行队列/待核对/预检负载及参数来源模式；点击“新建环境”创建新环境，可将常用环境“设为默认环境”。
  2. 点击环境名称进入详情，按左栏的分区维护：
     - **基本信息**：维护名称、类型（设为“生产”启用输入环境名防误确认）、说明与“新部署默认使用本环境参数库”开关。
     - **成员**：按用户或登录名添加成员并分配“管理 / 实施 / 只读”级别，随时调整级别或移出成员（不可调整或移出自己；移出后该用户在本环境的活跃会话会被清理）。
     - **应用**：维护能发布的应用（支持归档与恢复启用，存在在途发布的应用不可归档）。
     - **镜像仓库**：本环境自己的仓库。没有设置时显示并使用“集成配置”里的平台默认仓库，保存后改用自己的。
     - **对象存储**：选用平台为本环境登记的一个存储，收集来的文件放在里面。下面的“文件收集目录”登记允许从主机的哪些目录收集。
     - **数据库连接 / 接口调用 / 容器集群 / 交付文件**：按需配置，连接能“测试连接”。容器集群支持粘贴/上传 kubeconfig 或手动填写 API Server 与凭据，未登记时不展示容器部署能力；接口调用规则用于登记部署模板 API 调用步骤允许访问的 HTTPS 地址前缀及加密认证方式（无认证 / Bearer / 基本认证 / HMAC-SHA256，签名规则见源码仓库 \`docs/接口调用签名规范.md\`）。
  3. 环境要维护时点“开始维护”：发起、修改都被拒绝，到点的定时任务跳过这一次；查看照常，已经在跑的执行会继续，也可以停止。环境内每个页面顶上都有提示。维护完点“结束维护”。
  4. 停用环境可点击“删除”（软删除，移除列表与环境切换、停用定时任务、保留库内历史记录且界面不可恢复；安装时创建的内置环境不可删除，存在在途执行的环境不可删除）。
- **期望结果与成功判断**：环境各项连接“测试连接”通过，成员登录后可在环境切换器看到该环境并进入对应权限页面。
- **常见阻塞与排查处理**：
  - **改了镜像仓库、对象存储的地址后连不上**：凭据只发给当初登记的地址，换了地址要重新填写。
  - **对象存储不能修改或删除**　检查当前选用的制品桶、历史文件、未完成上传和环境收集绑定。切换不会搬走已有文件，仍被引用的桶需保留。
  - **无法删除环境**：核对是否为安装初始环境，或检查是否有正在执行的交付工程/堆栈/发布任务。

### 用户管理

- **菜单路径与所需权限**：\`/console/admin/users\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：管理平台全部本地与单点登录用户账号的创建、资料维护、密码重置、解锁、启停、会话强制下线与双因素重置（环境权限在“环境管理 › 成员”中维护）。
- **核心操作步骤**：
  1. 点击“新建用户”，填写登录名（3–32 位字母、数字、下划线或短横线）、姓名、可选邮箱及是否授予平台管理员权限。创建后系统生成 **24 小时有效的一次性临时密码**（仅显示一次），线下交给本人用于首次登录并强制改密。
  2. 列表页支持按姓名/登录名搜索及按账号状态（正常 / 待设密码 / 已锁定 / 已停用）和平台角色筛选；行操作支持“重设密码”“解锁”“停用 / 启用”“吊销会话”“重置双因素”（为防误锁，所有针对账号状态的管控动作均**不允许对自己账号执行**）。
  3. 点击用户姓名进入详情页，可查看“基本资料”（含这个人能进入的环境和级别，点环境到它的成员列表调整）“活跃会话”（支持逐条下线）与“访问令牌”。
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
  1. 在列表中查看所有 10 个一级菜单与 38 个二级菜单的默认名称、范围与路径。
  2. 修改“显示名称”（不得超过 4 个汉字）、切换“启用”开关或使用“上移 / 下移”调整同级排序。
  3. 点击“保存菜单设置”立即生效（顶部提示“有未保存的修改”直至保存）；如需还原可点击“恢复默认”。
- **期望结果与成功判断**：保存后左侧栏、面包屑、页面标题、全局搜索与环境切换提示同步刷新为新名称与顺序。
- **常见阻塞与排查处理**：
  - **禁用某菜单后仍有权限要求或启用后普通成员看不到**：菜单管理只管展示名称、启用与排序，绝不替代权限校验；成员仍需具备对应环境或平台权限才能看到已启用的菜单。

### 集成配置

- **菜单路径与所需权限**：\`/console/admin/integrations\`；仅平台管理员可见可操作。
- **适用场景与前置条件**：集中维护平台级默认外部连接、单点登录、出站与登录安全策略、现场信息及各类业务数据保留天数（修改后立即生效并写入平台操作日志，无需重启服务）。
- **核心操作步骤**：按左栏 7 个分区逐项维护并点击“保存”（连接类分区提供“测试连接”）：
  1. **对象存储**　给软件包、产品版本、交付文件、配置、清单和脚本选“平台制品”。给主机收集文件选“环境文件收集”，再到对应环境详情选用。
     - 先在本地 MinIO 准备专用桶，开启版本控制。账号需要查询版本控制状态、写入对象、读取对象和指定版本。填写服务端能访问的 S3 地址、桶名和访问凭据。使用 MinIO 的 API 端口，避开控制台端口。
     - 点“测试”后，系统写入并按版本读回一个固定小对象。点“用作制品桶”，确认后从工具栏核对新文件的存储位置。没有选桶时使用内置分块存储。
     - 切换仅影响新文件。已有文件和续传任务继续使用原来的存储。保留原桶及历史版本，避免生命周期规则清除被引用的块。凭据变化时在原登记上更新。
     - 文件按 4 MiB 分块。网络中断后，在同一环境用原账号重新选择相同文件即可续传。连续七天无操作的未提交上传会被清理。可用容量取决于存储和目标机磁盘。
  2. **镜像仓库**：配置平台默认 OCI 镜像仓库及认证方式（匿名 / 账号密码 / Bearer 令牌）。
  3. **上游服务**：维护供各环境参考复用的平台默认上游服务模板（固定 HTTPS 地址，本机回环允许 HTTP）。
  4. **单点登录**：配置 OIDC 或 LDAP 目录认证（两者互斥，启用一种自动停用另一种；支持配置登录按钮名称与是否首次登录自动创建本地用户）。
  5. **通知渠道**：配置 Webhook 或邮件渠道，可以测试发送。
  6. **安全策略**：配置严格出站模式、出站地址白名单、日志敏感脱敏词、审计日志保留天数（合规下限 180 天），以及登录与会话策略（密码有效期与到期提醒、单账号最大并发会话数、空闲超时与绝对有效期）。双因素认证由用户在个人账号的安全设置里自行开启，平台管理员也一样。
  7. **运行与保留**：维护现场名称与现场时区（全站共享，决定时间展示与定时任务默认时区）、平台对外访问地址，以及执行日志、接口调用记录、服务检查运行记录和 Webhook 投递各保留多少天。
- **判断配置是否生效**　左栏的连接状态随配置和测试结果更新。安全策略、运行与保留没有连接测试，不显示状态点。新建环境继承平台默认连接与安全策略。
- **常见阻塞与排查处理**：
  - **审计日志保留天数无法设为低于 180 天**：受合规留存底线约束，系统拒绝保存少于 180 天的设置。
  - **安全策略里提示没有配置凭据加密密钥**：密钥在服务启动时读取，请运维人员参照[运维手册](运维手册.md)与源码仓库 \`docs/配置说明.md\` 检查服务端启动配置。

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
- **适用场景与前置条件**：查看当前服务端程序版本、数据库结构版本与程序摘要，执行离线升级包的两段确认式受控升级。前置条件：运维人员已按[运维手册](运维手册.md)完成备份并将经校验的离线升级包放入服务端配置的升级包目录。
- **核心操作步骤**：
  1. 核对“当前平台版本”卡片中的程序版本、数据库结构版本与程序摘要。
  2. 点击“重新检测”查看可用的离线升级候选包，核对版本、数据库结构版本和程序、发行包摘要。检测信息不完整时无法开始。确认期间即使版本不变，包被替换后也要重新核对。
  3. 采用两段确认执行升级：
     - 第 1 步点击“开始升级”，服务端校验离线包并创建待确认升级任务。
     - 待确认时可以点击“放弃升级”。记录显示“已放弃”，不计为安装失败，也不会重试。需要再次安装时重新核对候选包并开始。
     - 第 2 步核对目标版本无误后点击“确认安装”，升级任务进入安装队列，由托管升级器替换程序并执行就绪检查（期间服务会有短暂中断）。
  4. 在“升级历史”中点击目标版本查看阶段日志；已完成的旧记录可按需点击“清理记录”（仅隐藏记录，不影响当前版本与数据库）。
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
| 运维作业选择主机时某主机置灰不可选 | 该主机没有接入 hiops-agent、节点已停用、主机已退役或与其他在用主机重名 | 在“主机资产”检查主机名、生命周期和接入状态，接入 hiops-agent 后再发起作业 |
| 交付工程无法重试未完成项 | 存在未处置的“待核对”计划项 | 先对待核对项执行“核对状态”，再按实际结果选择“确认成功”或“放弃处理”，随后重试 |
| 接口调用或平台侧 HTTP 检查被拦截 | 严格出站模式下目标地址不在白名单，或为禁止访问的元数据地址 | 由平台管理员在“系统管理 › 集成配置 › 安全策略”添加可信出站白名单，或改用已登记的上游服务 |
| 容器清单修改后交付工程仍提示存在提议 | 规划的容器服务有待确认的新清单 | 进入“配置中心 › 容器清单”选择对应服务，点击“采用修订”或“忽略提议” |
| 编排能手动启动，但不能用于定时任务 | 模板包含等待工程验收步骤 | 手动启动该修订，或选择只含软件发布和人工确认的模板用于定时任务 |
| 离线打开 \`/console/help\` 无法加载 | 会话已失效 | 重新登录后点击顶栏“帮助 › 使用手册”即可离线访问 |

### 配套文档

本手册聚焦控制台界面使用；安装部署、备份恢复、密钥轮换、接口规范与二次开发请查阅同级配套文档（位于源码仓库及离线发行包的 \`docs/\` 目录）：

- [运维手册](运维手册.md)：平台全新安装、常规升级、备份与恢复、凭据与审计密钥轮换、节点代理部署与升级运维。
- [接口文档](接口文档.md)：基于 OpenAPI 3.1 的平台接口契约、鉴权、分页、幂等与调用示例。
- [开发指南](开发指南.md)：工程目录结构、开发规范、前后端测试与本地门禁验证。

源码仓库另提供以下专项技术规范（按相对路径查阅）：

- \`docs/配置说明.md\`：\`hiops.yaml\` 常驻启动配置、环境变量与 \`hiops admin\` 运维子命令说明。
- \`docs/交付清单格式.md\`：产品版本清单的字段、限制和示例。
- \`docs/接口调用签名规范.md\`：模板步骤接口调用的 HMAC-SHA256 签名算法与校验约定。
`,C={application:"应用",choose:"请选择应用",placeholder:"选择应用",forbidden:"没有读取环境设置的权限，请联系环境管理员",unavailable:"当前选项不可用",changed:"所选应用已失效，请重新选择",closed:"表单已失效，请在当前环境重新打开",checkFailed:"无法核对所选项，请重试"};export{A as a,C as c,S as m};
