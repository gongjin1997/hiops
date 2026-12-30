// 组件编辑（页面设计「步骤组件」）：新建、复制和编辑各有地址，刷新后还在原处。
import { envHref, useRequiredEnvId } from '@/lib/env'
import { useLocation, useNavigate, useParams, useSearchParams } from '@/lib/router'
import { ComponentEditor } from '../sections/ComponentEditor'

export function ComponentEditorPage() {
  const env = useRequiredEnvId()
  const { id } = useParams()
  const [params] = useSearchParams()
  const state = useLocation().state as { list?: string } | null
  const navigate = useNavigate()
  const from = params.get('from') ?? undefined
  return (
    <ComponentEditor
      key={`${env}/${id ?? from ?? ''}`}
      env={env}
      id={id ?? from}
      copy={!id && !!from}
      close={() => navigate(envHref(env, 'apps/templates/components') + (state?.list ?? ''))}
    />
  )
}
