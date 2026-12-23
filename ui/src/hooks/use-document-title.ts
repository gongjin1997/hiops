import { useEffect } from 'react'
import { appConfig } from '@/config/app'

export function useDocumentTitle(title?: string) {
  useEffect(() => {
    document.title = title ? `${title} · ${appConfig.title}` : appConfig.title
  }, [title])
}
