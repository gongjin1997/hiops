// 配置中心分组的路由（DESIGN.md「导航」、页面设计「配置中心」）：/console/env/{env}/config/…
import { Navigate, Route, Routes, useLocation } from '@/lib/router'
import { CertificatesPage } from './pages/CertificatesPage'
import { ConfigCenterPage } from './pages/ConfigCenterPage'
import { ConfigItemDetailPage } from './pages/ConfigItemDetailPage'
import { ConfigItemFormPage } from './pages/ConfigItemFormPage'
import { ContainerManifestsPage } from './pages/ContainerManifestsPage'
import { ConfigFilesPage } from './pages/ConfigFilesPage'
import { MasterDataPage } from './pages/MasterDataPage'
import { DictionaryPage } from './pages/DictionaryPage'
import { NotFound, pageGuard, useOverlayBackground } from '@/kit'

const readItem = pageGuard('config.item:read')
const writeItem = pageGuard('config.item:write')
const readFile = pageGuard('config.file:read')

export function Component() {
  const location = useLocation()
  // 从列表或详情打开的配置项表单盖在来处上，主路由按来处匹配（DESIGN.md「弹出层」盖在页面上的地址）
  const background = useOverlayBackground()
  return (
    <>
      <Routes location={background ?? location}>
        <Route path="certificates" element={readItem(<CertificatesPage />)} />
        <Route path="items" element={readItem(<ConfigCenterPage />)} />
        {/* 表单是对话框（DESIGN.md「弹出层」）；直接打开地址时，新建下面是列表，编辑下面是详情 */}
        <Route
          path="items/new"
          element={writeItem(
            <>
              <ConfigCenterPage />
              <ConfigItemFormPage />
            </>,
          )}
        />
        <Route path="items/:id" element={readItem(<ConfigItemDetailPage />)} />
        <Route
          path="items/:id/edit"
          element={writeItem(
            <>
              <ConfigItemDetailPage />
              <ConfigItemFormPage />
            </>,
          )}
        />
        <Route path="files" element={readFile(<ConfigFilesPage />)} />
        <Route path="files/:id" element={readFile(<ConfigFilesPage />)} />
        <Route path="manifests" element={readFile(<ContainerManifestsPage />)} />
        <Route path="manifests/:product/:service" element={readFile(<ContainerManifestsPage />)} />
        <Route path="master-data" element={readItem(<MasterDataPage />)} />
        <Route path="dictionary" element={readItem(<DictionaryPage />)} />
        <Route index element={<Navigate to="items" replace />} />
        <Route path="*" element={<NotFound />} />
      </Routes>
      {background && (
        <Routes>
          <Route path="items/new" element={writeItem(<ConfigItemFormPage />)} />
          <Route path="items/:id/edit" element={writeItem(<ConfigItemFormPage />)} />
          <Route path="*" element={null} />
        </Routes>
      )}
    </>
  )
}
