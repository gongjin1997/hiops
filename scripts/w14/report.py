#!/usr/bin/env python3
"""Build an offline evidence index, with no third-party dependencies."""
import collections
import hashlib
import html
import json
from pathlib import Path
import sys

LABELS = {
    'englishWord':'未列入白名单的英文','englishMessage':'英文提示','internalCode':'内部编码',
    'id32':'32 位编号','idShort':'缩略编号','isoTime':'ISO 时间','permission':'权限异常','errorText':'页面报错',
    'development':'开发用语','retired':'已取消入口','cardBottom':'底距不符','collapsed':'高度或宽度塌陷',
    'clipped':'卡片裁切','cardMissing':'缺少卡片','doubleScroll':'嵌套纵滚','pageScroll':'页面纵滚',
    'horizontal':'横向溢出','columnBottom':'列底边不齐','blank':'空白页','consoleError':'控制台报错',
    'pageError':'脚本异常','network':'请求失败','shell':'外壳尺寸','environment':'环境不符',
    'route':'路由错误','activeLink':'导航选中错误','breadcrumb':'面包屑错误','loading':'仍在加载',
    'accessFailed':'未完成导航','screenshot':'截图失败','notSettled':'未稳定','noResponse':'未收到响应',
    'viewport':'视口不符','apiVersion':'未走 V1','external':'外部请求','http4xx':'HTTP 4xx','http5xx':'HTTP 5xx'
}
def check(ok, msg):
    if not ok:
        raise ValueError(msg)

def read(p):
    return json.loads(p.read_text())

def digest(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()

def audit(folder, summary, profiles, rows, result):
    widths = {1280:720,1366:768,1536:864,1920:1080}
    expected = {(p['role'], key, w) for p in profiles for key in p.get('selected', []) for w in widths}
    got = {(r['role'],r['key'],r['width']) for r in rows}
    check(got == expected and len(got) == len(rows) == result['expected'] == result['executed'] > 0, '菜单覆盖不完整')
    check(not result['incomplete'] and not result['skipped'], '巡检未完成')
    check(result['failed']==sum(bool(r['issues']) for r in rows), '失败统计不一致')
    check(result['passed']+result['failed']==len(rows), '分母不一致')
    shots=set()
    for row in rows:
        check(row['height']==widths[row['width']], '视口错误')
        for capture in [row]+([row['wheel']] if 'wheel' in row else []):
            file=folder/'menus'/capture['shot']
            check(file.resolve().is_relative_to((folder/'menus/shots').resolve()), '无效截图路径')
            check(file not in shots and digest(file)==capture['shotSha256'], '截图缺失、重用或摘要不一致')
            check(file.read_bytes()[:3]==b'\xff\xd8\xff', '截图格式错误')
            shots.add(file)
    check(len(shots)==summary['menus']['screens'], '截图统计不一致')
    check(summary['childrenClean'] and summary['tempClean'] and summary['sourceUnchanged']
          and all(summary['menus']['cleanup'].values()), '清理或源码核实失败')
    return len(shots)

def human(role):
    return {'admin':'管理员','read':'只读成员'}.get(role,role)

def report(folder):
    script=Path(__file__).resolve().parent
    summary=read(folder/'summary.json')
    base=folder/'menus'
    rows=read(base/'matrix.json')
    profiles=read(base/'profiles.json')
    result=read(base/'result.json')
    issues=read(base/'issues.json')
    faults=issues['incomplete']+issues['global']
    def tag(row):
        return '、'.join(LABELS.get(v,v) for v in row['issues']) or '通过'
    def evidence(row):
        m=row.get('metrics',{})
        values=[]
        if 'wheel' in row:
            values.append('滚轮后仍在裁切区外的按钮 '+str(len(row['wheel']['stillClipped'])))
        if 'cardBottom' in row['issues']:
            values.append('底距 '+str(min(m.get('outerBottoms') or [0]))+' px')
        if 'collapsed' in row['issues']:
            values.extend(c['element']+' '+str(c['height'])+' px' for c in m['cards'] if c['height']<=2)
        if row.get('detail'):
            values.append(row['detail'])
        values.extend(r['method']+' '+r['path']+' '+str(r['status']) for r in row['requests'] if (r['status'] or 0)>=400 or r.get('failed'))
        values.extend(row['pageErrors']+row['console'])
        values.extend(dict.fromkeys(h['sample'] for h in row.get('hits',[])))
        return values
    per=collections.defaultdict(list)
    for row in rows:
        per[(row['role'],row['key'])].append(row)
    failed_keys={r['key'] for r in rows if r['issues']}
    stat=f"{result['executed']} / {result['expected']} 组已到达，{result['passed']} 组通过，{result['failed']} 组命中，{result['skipped']} 组未到达。涉及 {len(failed_keys)} 个不同菜单页。"
    title='W14 · 新装菜单页巡检'
    md=['# '+title,'',stat,'',f"提交 {summary['commit']}，浏览器用时 {result['seconds']:.2f} 秒，准备和执行合计 {summary['elapsedSeconds']:.2f} 秒。",'',
        '| 身份 | 授权页 | 本次选中 | 已检查组合 | 命中 |','|---|---:|---:|---:|---:|']
    for p in profiles:
        batch=[r for r in rows if r['role']==p['role']]
        md.append(f"| {human(p['role'])} | {p.get('count',{}).get('leaves',0)} | {len(p.get('selected',[]))} | {len(batch)} | {sum(bool(r['issues']) for r in batch)} |")
    md.extend(['','## 需要核对的页面',''])
    md += ['- '+f['where']+' '+f['message'] for f in faults]
    for (role,key),series in per.items():
        bad=[r for r in series if r['issues']]
        if bad:
            sample=bad[0]
            md.append('- '+human(role)+' · '+sample['name']+' '+tag(sample)+' '+
                      ' '.join(f"[{r['width']}](menus/{r.get('shot','')})" for r in bad))
    md.extend(['','每个组合为一个身份、一个授权菜单页和一个视口。原因允许重叠。完整逐页数据与截图索引见 [离线报告](index.html)。'])
    (folder/'report.md').write_text('\n'.join(md)+'\n')
    esc=lambda value:html.escape(str(value),quote=True)
    status='覆盖不完整' if result['incomplete'] else ('发现问题' if failed_keys or faults else '全部通过')
    html_rows=[]
    for r in sorted(rows,key=lambda row:(not row['issues'],row['key'],row['role'],row['width'])):
        m=r.get('metrics',{})
        dimensions=f"{r['width']} × {r['height']}"
        detail=evidence(r)
        hint=' · '.join(detail[:2])[:140]
        path=esc(r.get('route','—'))
        href='menus/'+esc(r.get('shot',''))
        view=f'<a href="{href}" target="_blank" rel="noopener">截图</a>' if r.get('shot') else '缺失'
        if r.get('wheel',{}).get('shot'):
            view+=f'<br><a href="menus/{esc(r["wheel"]["shot"])}" target="_blank" rel="noopener">滚轮后</a>'
        details=json.dumps({k:r[k] for k in ('key','route','ms','hits','requests','pageErrors','console','metrics','wheel','detail') if k in r},
                           ensure_ascii=False,indent=2)
        html_rows.append(f'''<tr data-role="{esc(r['role'])}" data-width="{r['width']}" data-bad="{int(bool(r['issues']))}">
<td><b>{esc(r['name'])}</b><small>{esc(r['key'])}</small></td><td>{human(r['role'])}<small>{dimensions}</small></td>
<td><strong>{esc(tag(r))}</strong><small>{esc(hint) or path}</small>
<details><summary>查看记录</summary><pre>{esc(details)}</pre></details></td>
<td>{len(r['requests'])}<small>{r['ms']} ms</small></td><td>{view}</td></tr>''')
    top=''.join(f'<p>{esc(i["where"])} {esc(i["message"])}</p>' for i in faults)
    doc='''<!doctype html><html lang="zh-CN"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>W14 菜单巡检</title>
<style>
*{box-sizing:border-box}body{margin:0;background:#f3f6f9;color:#162c44;font:15px/1.55 system-ui,sans-serif}
main{max-width:1250px;margin:auto;padding:34px 28px 80px}header{border-top:4px solid #14615c;padding:18px 0}
h1{font-size:27px;margin:4px 0}p{margin:8px 0}small{display:block;color:#53687d;overflow-wrap:anywhere}
a{color:#075f83}nav{position:sticky;top:0;background:#f3f6f9;padding:12px 0;display:flex;gap:9px;flex-wrap:wrap;border-bottom:1px solid #cdd7e1}
input,select{padding:8px 10px;background:white;color:#162c44;border:1px solid #b6c5d4;border-radius:5px;font:inherit}input{flex:1;min-width:150px}
table{width:100%;table-layout:fixed;border-collapse:collapse;background:white}td,th{text-align:left;vertical-align:top;padding:12px;border-bottom:1px solid #dfe6ed;overflow-wrap:anywhere}
th{background:#e7eef4}td strong{color:#14615c;font-weight:600}tr[data-bad="1"] strong{color:#a43712}
summary{color:#26628c;cursor:pointer;font-size:13px}pre{font-size:12px;max-height:420px;overflow:auto;background:#f4f7fa;padding:10px;white-space:pre-wrap;word-break:break-all}
#count{align-self:center;padding:6px}
</style><main><header>'''
    doc+=f'''<small>{esc(summary['commit'])} · Chrome {esc(result["browser"])} · {esc(summary["started"])}</small>
<h1>{title}　{status}</h1><p>{stat}</p><small>每组按身份、菜单和视口计数。请求数为菜单切换期间的请求，初始加载及缓存复用详见 <a href="menus/profiles.json">授权与导航</a>。<a href="summary.json">版本与退出状态</a>　<a href="menus/issues.json">异常索引</a></small>{top}</header>'''
    doc+='''<nav><input type="search" id="query" aria-label="查找" placeholder="查找菜单、路由、判定或词条">
<select id="role" aria-label="身份"><option value="">所有身份</option><option value="admin">管理员</option><option value="read">只读成员</option></select>
<select id="width" aria-label="视口"><option value="">所有视口</option><option>1280</option><option>1366</option><option>1536</option><option>1920</option></select>
<select id="bad" aria-label="判定"><option value="">全部判定</option><option value="1">仅命中</option><option value="0">仅通过</option></select><span id="count"></span></nav>
<table><colgroup><col style="width:18%"><col style="width:15%"><col><col style="width:10%"><col style="width:10%"></colgroup>
<thead><tr><th>菜单</th><th>身份与视口</th><th>判定及证据</th><th>请求</th><th>原图</th></tr></thead><tbody>'''
    doc+=''.join(html_rows)
    doc+='''</tbody></table></main><script>
const filterRows=()=>{let n=0
const val=id=>document.getElementById(id).value
for(const tr of document.querySelectorAll('tbody tr')){
const keys=['role','width','bad']
tr.hidden=keys.some(k=>val(k)&&val(k)!==tr.dataset[k])||!tr.textContent.toLowerCase().includes(val('query').trim().toLowerCase())
if(!tr.hidden)n++
}
document.getElementById('count').textContent=n+' 组'}
document.querySelector('nav').addEventListener('input',filterRows)
filterRows()
</script></html>'''
    (folder/'index.html').write_text(doc)
    return audit(folder,summary,profiles,rows,result)

def verify_checksums(target):
    checked = 0
    for line in (target / 'SHA256SUMS').read_text().splitlines():
        d, p = line.split('  ', 1)
        check((target / p).resolve().is_relative_to(target.resolve()), '文件路径越界')
        check(digest(target / p) == d, p)
        checked += 1
    return checked


def strict_pass(target):
    checked = verify_checksums(target)
    summary = read(target / 'summary.json')
    check(summary.get('ruleChecks', {}).get('passed', 0) > 0, 'W14 规则自测未通过')
    check(bool(summary.get('menus')), 'W14 菜单检查未启动')
    data = target / 'menus'
    profiles = read(data / 'profiles.json')
    rows = read(data / 'matrix.json')
    result = read(data / 'result.json')
    issues = read(data / 'issues.json')
    total = audit(target, summary, profiles, rows, result)

    # Full CI gate: require fresh PG16, both permission profiles, all 4 viewports,
    # zero skipped/filtered menus, zero mask/screenshot failures and zero findings.
    check(summary.get('role') == 'all', 'CI 门禁禁止按角色跳过巡检')
    check(not (summary.get('only') or ''), 'CI 门禁禁止按菜单子集过滤巡检')
    check(not result.get('filter'), 'CI 门禁禁止存在菜单过滤条件')
    check(str(summary.get('menus', {}).get('pg', '')).startswith('16.'), '需要全新 PostgreSQL 16 实例')
    check(
        result.get('viewports') == [[1280, 720], [1366, 768], [1536, 864], [1920, 1080]],
        '四档视口组合不完整',
    )
    by_role = {p.get('role'): p for p in profiles}
    check(set(by_role.keys()) == {'admin', 'read'}, '管理员与只读成员权限组合不完整')
    for role_name, prof in by_role.items():
        leaves = prof.get('count', {}).get('leaves', 0)
        selected = prof.get('selected') or []
        check(leaves > 0 and len(selected) == leaves, f'{role_name} 授权菜单存在漏跑或整页跳过')
    check(by_role['admin'].get('access', {}).get('platformAdmin') is True, '管理员身份断言失败')
    check(
        by_role['read'].get('access', {}).get('platformAdmin') is False
        and by_role['read'].get('access', {}).get('level') == 'read',
        '只读成员权限级别断言失败',
    )
    check(summary.get('exit') == 0, f"W14 退出码非零：{summary.get('exit')}")
    check(summary.get('menus', {}).get('result') == 'PASS', f"W14 巡检未清零：{summary.get('menus', {}).get('result')}")
    check(summary.get('menus', {}).get('exit') == 0, 'Go 测试退出码非零')
    check(result.get('browserExit') == 0, '浏览器巡检未正常结束')
    check(result.get('failed') == 0, f"存在 {result.get('failed')} 组失败页面")
    check(result.get('passed') == result.get('expected') == result.get('executed') > 0, '通过组合数与预期不一致')
    check(result.get('skipped') == 0 and result.get('incomplete') == 0, '存在漏跑或未完成项')
    check(result.get('globalIssues') == 0 and result.get('pageErrors') == 0, '存在全局异常或页面脚本错误')
    check(not issues.get('global') and not issues.get('incomplete') and not issues.get('findings'), '异常索引非空')
    for row in rows:
        actions = row.get('actions') or []
        check(not row.get('issues'), f"页面存在未清零问题：{row.get('role')}/{row.get('key')}/{row.get('width')}")
        check(not row.get('pageErrors') and not row.get('console'), f"页面存在脚本或控制台报错：{row.get('role')}/{row.get('key')}/{row.get('width')}")
        check('screenshot' not in actions, f"遮罩或截图失败：{row.get('role')}/{row.get('key')}/{row.get('width')}")
        check('notSettled' not in actions, f"页面未落定：{row.get('role')}/{row.get('key')}/{row.get('width')}")
    check(summary.get('verifiedScreens') == total > 0, '已核验截图数与实际不一致')
    return checked, total, result['passed']


if __name__=='__main__':
    target=Path(sys.argv[1])
    if len(sys.argv)>2 and sys.argv[2]=='--verify':
        checked=verify_checksums(target)
        data=target/'menus'
        total=audit(target,read(target/'summary.json'),read(data/'profiles.json'),read(data/'matrix.json'),read(data/'result.json'))
        print(f'核对 {checked} 个文件，{total} 张截图。此结果只证明证据完整。')
    elif len(sys.argv)>2 and sys.argv[2]=='--strict-pass':
        try:
            checked,total,passed=strict_pass(target)
        except (ValueError, OSError) as error:
            raise SystemExit(f'FAIL W14 {error}') from None
        print(f'PASS W14 严格门禁：{passed} 组全绿，核对 {checked} 个文件与 {total} 张截图（PG16、四档、双角色全覆盖）。')
    else:
        print(report(target))
