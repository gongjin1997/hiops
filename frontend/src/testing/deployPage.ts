// 用真实分页结构构造列表响应。未匹配的测试数据另在搜索用例中过滤。
export function deployPage(rows: readonly unknown[], pageSize = 20, page = 1) {
  const total = rows.length
  return Response.json({
    items: rows.slice((page - 1) * pageSize, page * pageSize),
    page,
    pageSize,
    total,
    tabTotal: total,
  })
}
