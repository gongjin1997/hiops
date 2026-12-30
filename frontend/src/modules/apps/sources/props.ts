import type { StepInputField, TemplateParam } from '@/api/schema'
import type { Config, Issue } from '../stepInputs'

export type SourceProps = {
  env: string
  params?: TemplateParam[]
  /** 这类步骤开放的字段 */
  fields: StepInputField[]
  config: Config
  issues: Issue[]
  readOnly?: boolean
  update: (config: Config) => void
}
