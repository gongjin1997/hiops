import { useState, useRef, useLayoutEffect } from 'react'
import type { IntegrationView } from '@/api/schema'
import { msg } from '@/i18n'
import {
  Button,
  Form,
  FormDrawer,
  FileButton,
  FormActions,
  Input,
  NumberInput,
  Radio,
  RadioGroup,
  SettingsForm,
  Switch,
  Textarea,
  Notice,
  useConfirm,
  useUnsavedGuard,
} from '@/kit'
import type { useClusterAction } from './action'
import KC from './messages.json'
import s from './cluster.module.css'

const K = msg.admin.env.k8s
const defaultRolloutSeconds = 600
const C = msg.admin.common

interface K8sFormVals {
  enabled: boolean
  apiServer: string
  namespace: string
  imageRegistryHost: string
  rolloutTimeoutSeconds: number
  allowInsecureTls: boolean
  caCertPem: string
  bearerToken: string
  kubeconfig: string
}

export function ClusterForm({
  registration,
  data,
  action,
}: {
  registration?: { title: string; close: () => void }
  data: IntegrationView
  action: ReturnType<typeof useClusterAction>
}) {
  const confirm = useConfirm()
  const [form] = Form.useForm<K8sFormVals>()
  const [inputMode, setInputMode] = useState<'kubeconfig' | 'manual'>('kubeconfig')
  const [dirty, setDirty] = useState(false)
  useUnsavedGuard(!registration && dirty)
  const cfg = data.config ?? {}
  const enabled = Form.useWatch('enabled', form) ?? (data.enabled || data.source !== 'environment')
  const server = Form.useWatch('apiServer', form)?.trim()
  const newServer = !!server && server !== cfg.apiServer
  const initial: K8sFormVals = {
    enabled: data.enabled || data.source !== 'environment',
    apiServer: '',
    namespace: String(cfg.namespace ?? 'default'),
    imageRegistryHost: String(cfg.imageRegistryHost ?? ''),
    rolloutTimeoutSeconds: Number(cfg.rolloutTimeoutSeconds) || defaultRolloutSeconds,
    allowInsecureTls: Boolean(cfg.allowInsecureTls),
    caCertPem: '',
    bearerToken: '',
    kubeconfig: '',
  }

  const reader = useRef<FileReader | null>(null)
  useLayoutEffect(() => () => reader.current?.abort(), [])
  const save = () => {
    reader.current?.abort()
    const vals = form.getFieldsValue()
    const kubeconfig = inputMode === 'kubeconfig' ? vals.kubeconfig?.trim() : ''
    const bearerToken = inputMode === 'manual' ? vals.bearerToken?.trim() : ''
    const creds = kubeconfig ? { kubeconfig } : bearerToken ? { bearerToken } : undefined
    // 后端优先使用 config 内的地址与 CA；上传新的 kubeconfig 时交由后端从新文件提取。
    void action.run({
      enabled: registration ? true : vals.enabled,
      config: {
        apiServer: kubeconfig ? '' : vals.apiServer?.trim() || cfg.apiServer || '',
        namespace: vals.namespace.trim(),
        imageRegistryHost: vals.imageRegistryHost.trim(),
        rolloutTimeoutSeconds: vals.rolloutTimeoutSeconds ?? defaultRolloutSeconds,
        allowInsecureTls: vals.allowInsecureTls ?? initial.allowInsecureTls,
        caCertPem: kubeconfig ? '' : vals.caCertPem?.trim() || cfg.caCertPem || '',
      },
      credentials: creds,
    })
  }

  const reset = () => {
    reader.current?.abort()
    action.reset()
    form.resetFields()
    setInputMode('kubeconfig')
    setDirty(false)
  }

  const onReadKubeconfigFile = (file: File | undefined) => {
    if (!file) return
    reader.current?.abort()
    const next = new FileReader()
    reader.current = next
    next.onload = () => {
      if (reader.current === next && typeof next.result === 'string') {
        form.setFieldValue('kubeconfig', next.result)
        setDirty(true)
      }
    }
    next.readAsText(file)
  }

  const busy = !!action.pending
  const error = action.failed
  const test = action.test

  const fields = (
    <SettingsForm
      form={form}
      initialValues={initial}
      disabled={busy}
      onValuesChange={() => setDirty(true)}
      scrollToFirstError={{ focus: true }}
      onFinish={() => {
        if (!busy) save()
      }}
    >
      {!registration && (
        <Form.Item name="enabled" label={C.enabled} valuePropName="checked">
          <Switch />
        </Form.Item>
      )}
      <Form.Item label={K.inputMode}>
        <RadioGroup
          value={inputMode}
          onChange={(next) => setInputMode(next as 'kubeconfig' | 'manual')}
        >
          <Radio value="kubeconfig">{K.modeKubeconfig}</Radio>
          <Radio value="manual">{K.modeManual}</Radio>
        </RadioGroup>
      </Form.Item>
      {inputMode === 'kubeconfig' ? (
        <Form.Item
          name="kubeconfig"
          label={K.kubeconfigLabel}
          rules={[
            {
              required: enabled && !data.hasCredentials,
              whitespace: true,
              message: msg.common.fieldRequired(K.kubeconfigLabel),
            },
          ]}
          extra={data?.hasCredentials ? C.secretHint : undefined}
        >
          <Textarea
            className={s.clusterSecret}
            rows={6}
            spellCheck={false}
            autoComplete="off"
            placeholder={K.kubeconfigPlaceholder}
          />
        </Form.Item>
      ) : (
        <>
          <Form.Item
            name="apiServer"
            label={K.apiServer}
            rules={[
              {
                required: enabled && !cfg.apiServer,
                whitespace: true,
                message: msg.common.fieldRequired(K.apiServer),
              },
            ]}
          >
            <Input
              type="password"
              autoComplete="off"
              placeholder={cfg.apiServer ? KC.keep : undefined}
            />
          </Form.Item>
          <Form.Item
            name="bearerToken"
            label={K.bearerToken}
            dependencies={['apiServer']}
            rules={[
              {
                required: data.hasCredentials ? newServer : enabled,
                whitespace: true,
                message: newServer ? KC.changed : msg.common.fieldRequired(K.bearerToken),
              },
            ]}
            extra={data.hasCredentials && !newServer ? C.secretHint : undefined}
          >
            <Input type="password" autoComplete="new-password" />
          </Form.Item>
          <Form.Item name="caCertPem" label={K.caCert}>
            <Textarea
              className={s.clusterSecret}
              rows={3}
              spellCheck={false}
              autoComplete="off"
              placeholder={cfg.caCertPem ? KC.keep : undefined}
            />
          </Form.Item>
          <Form.Item name="allowInsecureTls" label={K.allowInsecure} valuePropName="checked">
            <Switch />
          </Form.Item>
        </>
      )}
      {inputMode === 'kubeconfig' && (
        <Form.Item>
          <FileButton onPick={onReadKubeconfigFile}>{K.uploadKubeconfig}</FileButton>
        </Form.Item>
      )}
      <Form.Item name="namespace" label={K.namespace}>
        <Input placeholder={K.namespacePlaceholder} />
      </Form.Item>
      <Form.Item name="imageRegistryHost" label={K.imageRegistryHost}>
        <Input placeholder={K.imageRegistryHostPlaceholder} />
      </Form.Item>
      <Form.Item name="rolloutTimeoutSeconds" label={K.rolloutTimeout} extra={K.rolloutTimeoutHint}>
        <NumberInput min={1} max={86400} precision={0} />
      </Form.Item>
      {!!error && <Notice type="error">{KC.operationFailed}</Notice>}
      {!error && !dirty && test && test.testedAt === data.lastTestedAt && (
        <Notice type={test.ok ? 'success' : 'error'}>{test.ok ? C.testPassed : KC.failed}</Notice>
      )}
      {data.configured && dirty && <Notice>{KC.testSaved}</Notice>}
      {!registration && (
        <FormActions>
          {data.source === 'environment' && (
            <Button
              variant="destructive-outline"
              loading={action.pending === 'remove'}
              onClick={async () => {
                if (
                  await confirm({
                    title: K.removeTitle,
                    content: K.removeBody,
                    okText: C.remove,
                    danger: true,
                  })
                )
                  void action.run('remove')
              }}
            >
              {C.remove}
            </Button>
          )}
          {data.configured && data.enabled && (
            <Button
              variant="outline"
              loading={action.pending === 'test'}
              disabled={dirty}
              onClick={() => void action.run('test')}
            >
              {C.test}
            </Button>
          )}
          {dirty && (
            <Button variant="outline" onClick={reset}>
              {KC.cancel}
            </Button>
          )}
          <Button type="submit" loading={action.pending === 'save'}>
            {C.save}
          </Button>
        </FormActions>
      )}
    </SettingsForm>
  )
  if (!registration) return fields
  return (
    <FormDrawer
      open
      title={registration.title}
      dirty={dirty}
      submitting={busy}
      onSubmit={() => form.submit()}
      submitText={KC.register}
      onClose={registration.close}
    >
      {fields}
    </FormDrawer>
  )
}
