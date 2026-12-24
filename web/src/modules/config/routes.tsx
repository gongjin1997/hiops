// 配置管理分组的路由（DESIGN.md「导航」、页面设计「配置管理」）：/console/env/{env}/config/…
import { Navigate, Route, Routes, useLocation } from '@/lib/router'
import { ConfigCenterPage } from './pages/ConfigCenterPage'
import { ConfigItemDetailPage } from './pages/ConfigItemDetailPage'
import { ConfigItemFormPage } from './pages/ConfigItemFormPage'
import { ConfigFilesPage } from './pages/ConfigFilesPage'
import { MasterDataPage } from './pages/MasterDataPage'
import { DictionaryPage } from './pages/DictionaryPage'
import { NotFound, RequirePerm, useOverlayBackground } from '@/kit'

const READ_ITEM = ['config.item:read']
const WRITE_ITEM = ['config.item:write']
const READ_FILE = ['config.file:read']

export function Component() {
  const location = useLocation()
  // 从列表或详情打开的配置项表单盖在来处上，主路由按来处匹配（DESIGN.md「弹出层」盖在页面上的地址）
  const background = useOverlayBackground()
  return (
    <>
      <Routes location={background ?? location}>
        <Route
          path="items"
          element={
            <RequirePerm any={READ_ITEM}>
              <ConfigCenterPage />
            </RequirePerm>
          }
        />
        {/* 旧地址：配置中心不分页签，标签在左栏 */}
        <Route path="items/items" element={<Navigate to=".." relative="path" replace />} />
        <Route path="items/groups" element={<Navigate to=".." relative="path" replace />} />
        {/* 配置项只有 5 个字段，表单是对话框（DESIGN.md「弹出层」）；直接打开地址时，新建下面是列表，编辑下面是详情 */}
        <Route
          path="items/new"
          element={
            <RequirePerm any={WRITE_ITEM}>
              <ConfigCenterPage />
              <ConfigItemFormPage />
            </RequirePerm>
          }
        />
        <Route
          path="items/:id"
          element={
            <RequirePerm any={READ_ITEM}>
              <ConfigItemDetailPage />
            </RequirePerm>
          }
        />
        <Route
          path="items/:id/edit"
          element={
            <RequirePerm any={WRITE_ITEM}>
              <ConfigItemDetailPage />
              <ConfigItemFormPage />
            </RequirePerm>
          }
        />
        <Route
          path="files"
          element={
            <RequirePerm any={READ_FILE}>
              <ConfigFilesPage />
            </RequirePerm>
          }
        />
        <Route
          path="files/:id"
          element={
            <RequirePerm any={READ_FILE}>
              <ConfigFilesPage />
            </RequirePerm>
          }
        />
        <Route
          path="files/manifests"
          element={
            <RequirePerm any={READ_FILE}>
              <ConfigFilesPage section="manifests" />
            </RequirePerm>
          }
        />
        <Route
          path="files/manifests/:service"
          element={
            <RequirePerm any={READ_FILE}>
              <ConfigFilesPage section="manifests" />
            </RequirePerm>
          }
        />
        <Route
          path="master-data"
          element={
            <RequirePerm any={READ_ITEM}>
              <MasterDataPage />
            </RequirePerm>
          }
        />
        <Route
          path="dictionary"
          element={
            <RequirePerm any={READ_ITEM}>
              <DictionaryPage />
            </RequirePerm>
          }
        />
        <Route index element={<Navigate to="items" replace />} />
        <Route path="*" element={<NotFound />} />
      </Routes>
      {background && (
        <Routes>
          <Route
            path="items/new"
            element={
              <RequirePerm any={WRITE_ITEM}>
                <ConfigItemFormPage />
              </RequirePerm>
            }
          />
          <Route
            path="items/:id/edit"
            element={
              <RequirePerm any={WRITE_ITEM}>
                <ConfigItemFormPage />
              </RequirePerm>
            }
          />
          <Route path="*" element={null} />
        </Routes>
      )}
    </>
  )
}
