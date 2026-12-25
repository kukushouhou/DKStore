import { useEffect, useMemo, useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import {
  Alert,
  Button,
  Checkbox,
  Flex,
  Modal,
  Space,
  Spin,
  Tag,
  Typography,
  message,
  theme,
} from 'antd'
import { CheckCircleFilled, ExclamationCircleFilled, WarningFilled } from '@ant-design/icons'
import {
  api,
  showApiError,
  type DeleteAppPreviewResponse,
  type DeleteAppResult,
  type DeleteFailedItem,
  type DeleteFileItem,
} from '../api/client'
import { useI18n } from '../i18n'

export interface ComposeRemovalContext {
  removedServices: string[]
  addedServices?: string[]
  newContent: string
  onConfirm: (opts: { deleteImages: boolean; fileIds: string[] }) => Promise<void>
}

export interface DeleteAppModalProps {
  open: boolean
  appKey: string
  appName: string
  hostName: string
  source: 'standalone' | 'compose' | 'dsm_project' | 'vendor_managed'
  isProjectHint?: boolean
  composeRemoval?: ComposeRemovalContext
  onClose: () => void
  onDeleted?: () => void
}

export default function DeleteAppModal(props: DeleteAppModalProps) {
  const [submitting, setSubmitting] = useState(false)
  const pendingCloseHookRef = useRef<(() => void) | null>(null)
  const modeKey = props.composeRemoval
    ? `compose::${props.composeRemoval.removedServices.join(',')}`
    : 'full'
  const handleModalCancel = () => {
    if (submitting) return
    const hook = pendingCloseHookRef.current
    pendingCloseHookRef.current = null
    hook?.()
    props.onClose()
  }
  return (
    <Modal
      open={props.open}
      onCancel={handleModalCancel}
      maskClosable={!submitting}
      keyboard={!submitting}
      footer={null}
      width={540}
      destroyOnHidden
      closable={false}
      title={null}
      styles={{ body: { paddingTop: 4 } }}
    >
      {props.open && (
        <DeleteAppModalBody
          key={`${props.appKey}::${modeKey}`}
          {...props}
          onSubmittingChange={setSubmitting}
          pendingCloseHookRef={pendingCloseHookRef}
        />
      )}
    </Modal>
  )
}

function DeleteAppModalBody({
  appKey,
  appName,
  hostName,
  source,
  isProjectHint,
  composeRemoval,
  onClose,
  onDeleted,
  onSubmittingChange,
  pendingCloseHookRef,
}: DeleteAppModalProps & {
  onSubmittingChange: (submitting: boolean) => void
  pendingCloseHookRef: React.MutableRefObject<(() => void) | null>
}) {
  const { token } = theme.useToken()
  const { t, locale } = useI18n()
  const queryClient = useQueryClient()
  const isComposeRemoval = Boolean(composeRemoval)
  const listJoiner = locale === 'zh-CN' ? '、' : ', '

  const [loading, setLoading] = useState(true)
  const [loadErr, setLoadErr] = useState('')
  const [preview, setPreview] = useState<DeleteAppPreviewResponse | null>(null)

  // 默认勾选同时删除本地镜像，默认不勾选删除关联文件与数据
  const [deleteImages, setDeleteImages] = useState(true)
  const [deleteFiles, setDeleteFiles] = useState(false)
  const [selectedFileIds, setSelectedFileIds] = useState<string[]>([])
  const [secondConfirmOpen, setSecondConfirmOpen] = useState(false)
  const [submitting, setSubmitting] = useState(false)
  const [partialResult, setPartialResult] = useState<DeleteAppResult | null>(null)

  const composeRemovalRef = useRef(composeRemoval)
  composeRemovalRef.current = composeRemoval
  const composeRemovalSig = composeRemoval
    ? `${composeRemoval.removedServices.join(',')}\0${composeRemoval.newContent}`
    : ''

  useEffect(() => {
    let cancelled = false
    const removal = composeRemovalRef.current
    const reqPromise = removal
      ? // NOTE: 服务移除预览直接基于宿主机已落盘的 .env 评估挂载引用，不额外向预览接口透传未保存草稿 envContent。
        api.previewComposeRemoval({
          appKey,
          services: removal.removedServices,
          newContent: removal.newContent,
        })
      : api.previewDeleteApp(appKey)

    reqPromise
      .then((res) => {
        if (cancelled) return
        setPreview(res)
        const defaults = res.files.filter((f) => !f.protected && f.defaultSelect).map((f) => f.id)
        setSelectedFileIds(defaults)
      })
      .catch((e) => {
        if (cancelled) return
        setLoadErr((e as Error).message)
      })
      .finally(() => {
        if (!cancelled) setLoading(false)
      })
    return () => {
      cancelled = true
    }
  }, [appKey, composeRemovalSig])

  const isProject = isComposeRemoval
    ? false
    : (preview?.isProject ??
      Boolean(isProjectHint || source === 'compose' || source === 'dsm_project'))
  const targetName = preview?.appName || appName

  const files = useMemo(() => preview?.files ?? [], [preview?.files])
  const cleanableFiles = useMemo(() => files.filter((f) => !f.protected), [files])
  const hasReferencedFiles = useMemo(
    () => files.some((f) => f.reason === 'referenced_by_containers' && (f.referencedBy?.length ?? 0) > 0),
    [files],
  )
  const allFilesReferenced = useMemo(
    () =>
      files.length > 0 &&
      files.every((f) => f.reason === 'referenced_by_containers' && (f.referencedBy?.length ?? 0) > 0),
    [files],
  )
  const images = useMemo(() => preview?.images ?? [], [preview?.images])
  const containers = useMemo(() => preview?.containers ?? [], [preview?.containers])

  const effectiveFileItems = useMemo(() => {
    if (!deleteFiles) return []
    const idSet = new Set(selectedFileIds)
    return cleanableFiles.filter((f) => idSet.has(f.id))
  }, [cleanableFiles, deleteFiles, selectedFileIds])

  const handleToggleFilesMaster = (checked: boolean) => {
    if (!checked) {
      setDeleteFiles(false)
      return
    }
    if (!deleteFiles) {
      setDeleteFiles(true)
      if (selectedFileIds.length === 0) {
        const defaults = cleanableFiles.filter((f) => f.defaultSelect).map((f) => f.id)
        setSelectedFileIds(defaults.length > 0 ? defaults : cleanableFiles.map((f) => f.id))
      }
      return
    }
    // 已展开但处于部分勾选或 0 勾选状态时，再次点击主复选框全选全部可清理项
    setSelectedFileIds(cleanableFiles.map((f) => f.id))
  }

  const handleToggleSubFile = (fileId: string, checked: boolean) => {
    if (!deleteFiles) {
      if (checked) {
        setSelectedFileIds([fileId])
        setDeleteFiles(true)
      }
      return
    }
    setSelectedFileIds((prev) =>
      checked ? Array.from(new Set([...prev, fileId])) : prev.filter((id) => id !== fileId),
    )
  }

  const refreshAfterDelete = () => {
    void queryClient.invalidateQueries({ queryKey: ['overview'] })
    void queryClient.invalidateQueries({ queryKey: ['containers'] })
    void queryClient.invalidateQueries({ queryKey: ['containers-fast'] })
    void queryClient.invalidateQueries({ queryKey: ['containers-cached'] })
    onDeleted?.()
  }

  const executeDelete = async () => {
    setSubmitting(true)
    onSubmittingChange(true)
    try {
      const effectiveDeleteImages = deleteImages && images.length > 0
      if (composeRemoval) {
        await composeRemoval.onConfirm({
          deleteImages: effectiveDeleteImages,
          fileIds: effectiveFileItems.map((f) => f.id),
        })
        setSecondConfirmOpen(false)
        onClose()
        return
      }

      const res = await api.deleteApp({
        appKey,
        deleteImages: effectiveDeleteImages,
        fileIds: effectiveFileItems.map((f) => f.id),
      })
      setSecondConfirmOpen(false)
      if ((res.result?.failedFiles?.length ?? 0) > 0) {
        // 存在部分文件清理失败时延迟刷新缓存至关闭结果弹窗后（含点击按钮、遮罩或 ESC 关闭），防止父级卡片被卸载闪退销毁失败详情弹窗
        pendingCloseHookRef.current = refreshAfterDelete
        setPartialResult(res.result)
        return
      }
      refreshAfterDelete()
      message.success(
        (isProject ? t.deleteModal.deletedProjectMsg : t.deleteModal.deletedContainerMsg).replace(
          '{name}',
          targetName,
        ),
      )
      onClose()
    } catch (e) {
      showApiError(e)
    } finally {
      setSubmitting(false)
      onSubmittingChange(false)
    }
  }

  const handlePrimaryClick = () => {
    if (effectiveFileItems.length > 0) {
      setSecondConfirmOpen(true)
      return
    }
    void executeDelete()
  }

  const renderFileTag = (item: DeleteFileItem) => {
    if (item.protected && item.reason !== 'referenced_by_containers') {
      return (
        <Tag variant="filled" style={{ margin: 0, flexShrink: 0 }}>
          {t.deleteModal.kindProtected}
        </Tag>
      )
    }
    if (item.kind === 'project_dir') {
      const isSingleFile = item.id.startsWith('project_file:')
      return (
        <Tag variant="filled" color="error" style={{ margin: 0, flexShrink: 0 }}>
          {isSingleFile ? t.deleteModal.kindProjectFile : t.deleteModal.kindProjectDir}
        </Tag>
      )
    }
    if (item.kind === 'volume') {
      const isExtVol = item.reason === 'external_bind'
      return (
        <Tag
          variant="filled"
          color={isExtVol ? 'warning' : 'orange'}
          style={{ margin: 0, flexShrink: 0 }}
        >
          {isExtVol ? t.deleteModal.kindExternalVolume : t.deleteModal.kindVolume}
        </Tag>
      )
    }
    if (item.reason === 'external_bind') {
      return (
        <Tag variant="filled" color="warning" style={{ margin: 0, flexShrink: 0 }}>
          {t.deleteModal.kindExternalBind}
        </Tag>
      )
    }
    return (
      <Tag variant="filled" color="error" style={{ margin: 0, flexShrink: 0 }}>
        {t.deleteModal.kindBindMount}
      </Tag>
    )
  }

  const renderFailedKindTag = (item: DeleteFailedItem) => {
    if (item.kind === 'project_dir') {
      const isSingleFile = Boolean(item.id?.startsWith('project_file:'))
      return (
        <Tag variant="filled" color="error" style={{ margin: 0, flexShrink: 0 }}>
          {isSingleFile ? t.deleteModal.kindProjectFile : t.deleteModal.kindProjectDir}
        </Tag>
      )
    }
    if (item.kind === 'volume') {
      return (
        <Tag variant="filled" color="orange" style={{ margin: 0, flexShrink: 0 }}>
          {t.deleteModal.kindVolume}
        </Tag>
      )
    }
    return (
      <Tag variant="filled" color="error" style={{ margin: 0, flexShrink: 0 }}>
        {t.deleteModal.kindBindMount}
      </Tag>
    )
  }

  const renderFileReason = (item: DeleteFileItem): string => {
    switch (item.reason) {
      case 'referenced_by_containers':
        return ''
      case 'system_protected':
        return t.deleteModal.reasonProtected
      case 'external_bind': {
        const base =
          item.kind === 'volume' ? t.deleteModal.reasonExternalVolume : t.deleteModal.reasonExternal
        return item.target ? `${base} · → ${item.target}` : base
      }
      case 'readonly_bind':
        return item.target
          ? `${t.deleteModal.reasonReadonly} · → ${item.target}`
          : t.deleteModal.reasonReadonly
      case 'dsm_api_host_path_unsupported':
        return t.deleteModal.reasonDsmUnsupported
      default:
        return item.target ? `→ ${item.target}` : ''
    }
  }

  const summaryText = useMemo(() => {
    const baseNoun = isComposeRemoval
      ? t.deleteModal.nounOldContainers
      : isProject
        ? t.deleteModal.nounProject
        : t.deleteModal.nounContainer
    const hasImg = deleteImages && images.length > 0
    const fileCnt = effectiveFileItems.length
    if (!hasImg && fileCnt === 0) {
      if (isComposeRemoval) return t.deleteModal.summaryOnlyRemovedContainers
      return isProject ? t.deleteModal.summaryOnlyProject : t.deleteModal.summaryOnlyContainer
    }
    const parts = [baseNoun]
    if (hasImg) parts.push(t.deleteModal.nounImages)
    if (fileCnt > 0) {
      parts.push(t.deleteModal.nounFilesCount.replace('{count}', String(fileCnt)))
    }
    return `${t.deleteModal.summaryPrefix}${parts.join(' + ')}`
  }, [deleteImages, effectiveFileItems.length, images.length, isComposeRemoval, isProject, t.deleteModal])

  const removedSvcList = composeRemoval?.removedServices ?? []
  const addedSvcList = composeRemoval?.addedServices ?? []
  const removedCount = removedSvcList.length

  const headerTitleText = isComposeRemoval
    ? removedCount === 1
      ? t.deleteModal.titleContainer.replace('{name}', containers[0] || removedSvcList[0])
      : t.deleteModal.titleComposeRemoveMulti
          .replace('{name}', targetName)
          .replace('{count}', String(removedCount))
    : (isProject ? t.deleteModal.titleProject : t.deleteModal.titleContainer).replace(
        '{name}',
        targetName,
      )

  const subtitleText = isComposeRemoval
    ? removedCount === 1
      ? t.deleteModal.subComposeRemoveSingle
          .replace('{host}', hostName)
          .replace('{service}', removedSvcList[0])
      : t.deleteModal.subComposeRemoveMulti
          .replace('{host}', hostName)
          .replace('{services}', removedSvcList.join(listJoiner))
          .replace('{count}', String(removedCount))
    : isProject
      ? containers.length > 0
        ? t.deleteModal.subProject
            .replace('{host}', hostName)
            .replace('{count}', String(containers.length))
        : t.deleteModal.subProjectGeneric.replace('{host}', hostName)
      : t.deleteModal.subContainer.replace('{host}', hostName)

  const showFileSubList =
    files.length > 0 &&
    (deleteFiles ||
      cleanableFiles.length === 0 ||
      (isComposeRemoval && hasReferencedFiles))

  if (partialResult) {
    const failedList = partialResult.failedFiles ?? []
    const skippedImgs = partialResult.skippedImages ?? []
    const partialSub = (
      isProject ? t.deleteModal.partialSubProject : t.deleteModal.partialSubContainer
    )
      .replace('{host}', hostName)
      .replace('{count}', String(failedList.length))

    return (
      <Flex vertical gap={14}>
        <Flex
          align="flex-start"
          justify="space-between"
          gap={12}
          style={{
            paddingBottom: 12,
            borderBottom: `1px solid ${token.colorSplit}`,
          }}
        >
          <Flex align="flex-start" gap={10} style={{ minWidth: 0, flex: 1 }}>
            <WarningFilled
              style={{ color: token.colorWarning, fontSize: 18, marginTop: 3, flexShrink: 0 }}
            />
            <div style={{ minWidth: 0, flex: 1 }}>
              <Typography.Title level={5} style={{ margin: 0 }}>
                {t.deleteModal.partialTitle}
              </Typography.Title>
              <Typography.Text
                type="secondary"
                style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 4 }}
              >
                {partialSub}
              </Typography.Text>
            </div>
          </Flex>
          <Tag variant="filled" color="success" style={{ margin: 0, flexShrink: 0 }}>
            {t.deleteModal.partialDoneChip}
          </Tag>
        </Flex>

        <Flex
          align="center"
          gap={8}
          style={{
            padding: '8px 12px',
            borderRadius: token.borderRadius,
            background: token.colorSuccessBg,
            border: `1px solid ${token.colorSuccessBorder}`,
          }}
        >
          <CheckCircleFilled style={{ color: token.colorSuccess, flexShrink: 0 }} />
          <Typography.Text style={{ fontSize: token.fontSizeSM }}>
            {isProject && containers.length > 0
              ? t.deleteModal.partialRemovedContainersOk.replace(
                  '{names}',
                  containers.join(listJoiner),
                )
              : t.deleteModal.partialRemovedSingleOk.replace('{name}', targetName)}
          </Typography.Text>
        </Flex>

        <Flex
          vertical
          gap={8}
          style={{
            padding: '10px 12px',
            borderRadius: token.borderRadiusLG,
            border: `1px solid ${token.colorWarningBorder}`,
            background: token.colorFillAlter,
            maxHeight: 220,
            overflowY: 'auto',
          }}
        >
          {failedList.map((f, idx) => (
            <div
              key={`${f.path}-${idx}`}
              style={{
                padding: '6px 8px',
                borderRadius: token.borderRadiusSM,
                background: token.colorBgContainer,
              }}
            >
              <Flex align="flex-start" gap={8}>
                {renderFailedKindTag(f)}
                <Typography.Text
                  style={{
                    fontFamily: token.fontFamilyCode,
                    fontSize: token.fontSizeSM,
                    wordBreak: 'break-all',
                  }}
                >
                  {f.path}
                </Typography.Text>
              </Flex>
              <Typography.Text
                type="secondary"
                style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 4 }}
              >
                {t.deleteModal.partialFailedReasonPrefix}
                {f.reason}
              </Typography.Text>
            </div>
          ))}
        </Flex>

        {skippedImgs.length > 0 && (
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {t.deleteModal.partialSkippedImagesNote
              .replace('{count}', String(skippedImgs.length))
              .replace('{names}', skippedImgs.join(listJoiner))}
          </Typography.Text>
        )}

        <Flex
          wrap="wrap"
          align="center"
          justify="space-between"
          gap={8}
          style={{
            paddingTop: 12,
            borderTop: `1px solid ${token.colorSplit}`,
          }}
        >
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {t.deleteModal.partialLaterCleanHint}
          </Typography.Text>
          <Button
            type="primary"
            onClick={() => {
              pendingCloseHookRef.current = null
              refreshAfterDelete()
              onClose()
            }}
          >
            {t.deleteModal.partialAckBtn}
          </Button>
        </Flex>
      </Flex>
    )
  }

  return (
    <>
      <Flex vertical gap={14}>
        {/* 头部标题区 */}
        <Flex
          align="flex-start"
          justify="space-between"
          gap={12}
          style={{
            paddingBottom: 12,
            borderBottom: `1px solid ${token.colorSplit}`,
          }}
        >
          <div style={{ minWidth: 0, flex: 1 }}>
            <Typography.Title level={5} style={{ margin: 0 }}>
              {headerTitleText}
            </Typography.Title>
            <Typography.Text
              type="secondary"
              style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 4 }}
            >
              {subtitleText}
            </Typography.Text>
          </div>
          {isComposeRemoval ? (
            <Tag variant="filled" color="warning" style={{ margin: 0, flexShrink: 0 }}>
              {t.deleteModal.composeRemoveChip.replace('{count}', String(removedCount))}
            </Tag>
          ) : (
            isProject && (
              <Tag variant="filled" color="warning" style={{ margin: 0, flexShrink: 0 }}>
                {t.deleteModal.projectChip}
              </Tag>
            )
          )}
        </Flex>

        {loading ? (
          <Flex align="center" justify="center" gap={10} style={{ padding: '28px 0' }}>
            <Spin size="small" />
            <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
              {t.deleteModal.loadingPreview}
            </Typography.Text>
          </Flex>
        ) : loadErr ? (
          <Alert type="error" showIcon title={loadErr} />
        ) : (
          <Flex vertical gap={10}>
            {/* 容器胶囊清单（整项目删除或随新版配置移除旧容器时展示） */}
            {(isProject || isComposeRemoval) && containers.length > 0 && (
              <Space size={[6, 6]} wrap align="center">
                {containers.map((c) => (
                  <Tag
                    key={c}
                    style={{
                      margin: 0,
                      fontFamily: token.fontFamilyCode,
                      fontSize: token.fontSizeSM,
                    }}
                  >
                    {c}
                  </Tag>
                ))}
                {isComposeRemoval && addedSvcList.length > 0 && (
                  <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                    {t.deleteModal.composeAddedNote.replace('{names}', addedSvcList.join(listJoiner))}
                  </Typography.Text>
                )}
              </Space>
            )}

            {/* 勾选项 1：同时删除本地镜像（默认勾选） */}
            <div
              style={{
                padding: '12px 14px',
                borderRadius: token.borderRadiusLG,
                border: `1px solid ${deleteImages && images.length > 0 ? token.colorPrimaryBorder : token.colorBorderSecondary}`,
                background: token.colorBgContainer,
              }}
            >
              <Flex align="flex-start" gap={10}>
                <Checkbox
                  checked={deleteImages && images.length > 0}
                  disabled={images.length === 0}
                  onChange={(e) => setDeleteImages(e.target.checked)}
                  style={{ marginTop: 2 }}
                />
                <div
                  style={{ flex: 1, minWidth: 0, cursor: images.length > 0 ? 'pointer' : 'default' }}
                  onClick={() => {
                    if (images.length > 0) setDeleteImages((v) => !v)
                  }}
                >
                  <Flex align="center" justify="space-between" gap={8}>
                    <Typography.Text strong>{t.deleteModal.optDeleteImages}</Typography.Text>
                    {images.length > 0 && (
                      <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                        {t.deleteModal.imagesCount.replace('{count}', String(images.length))}
                      </Typography.Text>
                    )}
                  </Flex>
                  <Typography.Text
                    type="secondary"
                    style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
                  >
                    {t.deleteModal.optDeleteImagesDesc}
                  </Typography.Text>
                  {deleteImages && images.length > 0 && (
                    <div
                      onClick={(e) => e.stopPropagation()}
                      style={{
                        marginTop: 8,
                        padding: '6px 10px',
                        borderRadius: token.borderRadiusSM,
                        background: token.colorFillAlter,
                        maxHeight: 96,
                        overflowY: 'auto',
                      }}
                    >
                      {images.map((img) => (
                        <Typography.Text
                          key={img}
                          ellipsis={{ tooltip: img }}
                          style={{
                            display: 'block',
                            fontFamily: token.fontFamilyCode,
                            fontSize: token.fontSizeSM,
                            color: token.colorTextSecondary,
                          }}
                        >
                          {img}
                        </Typography.Text>
                      ))}
                    </div>
                  )}
                </div>
              </Flex>
            </div>

            {/* 勾选项 2：同时删除关联文件与数据（默认不勾选） */}
            <div
              style={{
                padding: '12px 14px',
                borderRadius: token.borderRadiusLG,
                border: `1px solid ${effectiveFileItems.length > 0 ? token.colorErrorBorder : token.colorBorderSecondary}`,
                background: token.colorBgContainer,
              }}
            >
              <Flex align="flex-start" gap={10}>
                <Checkbox
                  checked={
                    deleteFiles &&
                    cleanableFiles.length > 0 &&
                    effectiveFileItems.length === cleanableFiles.length
                  }
                  indeterminate={
                    deleteFiles &&
                    effectiveFileItems.length > 0 &&
                    effectiveFileItems.length < cleanableFiles.length
                  }
                  disabled={cleanableFiles.length === 0}
                  onChange={(e) => handleToggleFilesMaster(e.target.checked)}
                  style={{ marginTop: 2 }}
                />
                <div
                  style={{
                    flex: 1,
                    minWidth: 0,
                    cursor: cleanableFiles.length > 0 ? 'pointer' : 'default',
                  }}
                  onClick={() => {
                    if (cleanableFiles.length > 0) {
                      const allChecked =
                        deleteFiles && effectiveFileItems.length === cleanableFiles.length
                      handleToggleFilesMaster(!allChecked)
                    }
                  }}
                >
                  <Flex align="center" justify="space-between" gap={8}>
                    <Typography.Text
                      strong
                      style={{
                        color:
                          cleanableFiles.length === 0 ? token.colorTextDisabled : token.colorText,
                      }}
                    >
                      {t.deleteModal.optDeleteFiles}
                    </Typography.Text>
                    {cleanableFiles.length > 0 ? (
                      <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                        {t.deleteModal.filesCount.replace('{count}', String(cleanableFiles.length))}
                      </Typography.Text>
                    ) : (
                      allFilesReferenced && (
                        <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
                          {t.deleteModal.filesAllReferencedBadge}
                        </Typography.Text>
                      )
                    )}
                  </Flex>
                  <Typography.Text
                    type="secondary"
                    style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 2 }}
                  >
                    {cleanableFiles.length > 0
                      ? isComposeRemoval
                        ? t.deleteModal.optDeleteRemovedFilesDesc
                        : t.deleteModal.optDeleteFilesDesc
                      : allFilesReferenced
                        ? t.deleteModal.optDeleteRemovedFilesAllRef
                        : t.deleteModal.optDeleteFilesEmpty}
                  </Typography.Text>
                </div>
              </Flex>

              {/* 展开路径与数据卷子项（含被其他容器引用的禁用项及路径后括号具体引用标注） */}
              {showFileSubList && (
                <Flex
                  vertical
                  gap={6}
                  style={{
                    marginTop: 10,
                    paddingTop: 10,
                    paddingLeft: 26,
                    borderTop: `1px solid ${token.colorSplit}`,
                    maxHeight: 190,
                    overflowY: 'auto',
                  }}
                >
                  {files.map((item) => {
                    const subChecked =
                      deleteFiles && !item.protected && selectedFileIds.includes(item.id)
                    const note = renderFileReason(item)
                    const refText =
                      item.reason === 'referenced_by_containers' &&
                      item.referencedBy &&
                      item.referencedBy.length > 0
                        ? t.deleteModal.referencedInlineSuffix.replace(
                            '{names}',
                            item.referencedBy.join(listJoiner),
                          )
                        : ''
                    return (
                      <Flex
                        key={item.id}
                        align="flex-start"
                        gap={8}
                        onClick={() => {
                          if (!item.protected) handleToggleSubFile(item.id, !subChecked)
                        }}
                        style={{
                          padding: '6px 8px',
                          borderRadius: token.borderRadiusSM,
                          background: token.colorFillAlter,
                          cursor: item.protected ? 'not-allowed' : 'pointer',
                          opacity: item.protected ? 0.65 : 1,
                        }}
                      >
                        <Checkbox
                          checked={subChecked}
                          disabled={item.protected}
                          onClick={(e) => e.stopPropagation()}
                          onChange={(e) => handleToggleSubFile(item.id, e.target.checked)}
                          style={{ marginTop: 2 }}
                        />
                        <div style={{ flex: 1, minWidth: 0 }}>
                          <Flex align="flex-start" gap={6}>
                            <div style={{ flexShrink: 0, paddingTop: 1 }}>
                              {renderFileTag(item)}
                            </div>
                            <Typography.Text
                              style={{
                                flex: 1,
                                minWidth: 0,
                                fontSize: token.fontSizeSM,
                                wordBreak: 'break-all',
                                lineHeight: 1.5,
                              }}
                            >
                              <span style={{ fontFamily: token.fontFamilyCode }}>{item.path}</span>
                              {refText && (
                                <span style={{ color: token.colorWarning }}>{refText}</span>
                              )}
                            </Typography.Text>
                          </Flex>
                          {note && (
                            <Typography.Text
                              type="secondary"
                              style={{
                                fontSize: token.fontSizeSM,
                                display: 'block',
                                marginTop: 2,
                              }}
                            >
                              {note}
                            </Typography.Text>
                          )}
                        </div>
                      </Flex>
                    )
                  })}
                </Flex>
              )}
            </div>
          </Flex>
        )}

        {/* 底部操作栏 */}
        <Flex
          wrap="wrap"
          align="center"
          justify="space-between"
          gap={8}
          style={{
            paddingTop: 12,
            borderTop: `1px solid ${token.colorSplit}`,
          }}
        >
          <Typography.Text type="secondary" style={{ fontSize: token.fontSizeSM }}>
            {summaryText}
          </Typography.Text>
          <Space size={8}>
            <Button onClick={onClose} disabled={submitting}>
              {isComposeRemoval ? t.deleteModal.backToEditBtn : t.deleteModal.cancelBtn}
            </Button>
            <Button
              type="primary"
              danger
              loading={submitting && !secondConfirmOpen}
              disabled={loading || Boolean(loadErr)}
              onClick={handlePrimaryClick}
            >
              {isComposeRemoval
                ? t.deleteModal.confirmRemoveAndUpdateBtn
                : isProject
                  ? t.deleteModal.confirmProjectBtn
                  : t.deleteModal.confirmContainerBtn}
            </Button>
          </Space>
        </Flex>
      </Flex>

      {/* 勾选删除关联文件与数据后，点击确认时触发二次确认弹窗 */}
      <Modal
        open={secondConfirmOpen}
        onCancel={() => !submitting && setSecondConfirmOpen(false)}
        footer={null}
        width={460}
        closable={false}
        title={null}
        styles={{ body: { paddingTop: 4 } }}
      >
        <Flex vertical gap={14}>
          <Flex align="flex-start" gap={10}>
            <ExclamationCircleFilled
              style={{ color: token.colorError, fontSize: 20, marginTop: 2, flexShrink: 0 }}
            />
            <div style={{ flex: 1, minWidth: 0 }}>
              <Typography.Title level={5} style={{ margin: 0, color: token.colorError }}>
                {t.deleteModal.secondConfirmTitle}
              </Typography.Title>
              <Typography.Text
                type="secondary"
                style={{ fontSize: token.fontSizeSM, display: 'block', marginTop: 6 }}
              >
                {isComposeRemoval
                  ? t.deleteModal.secondConfirmComposeDesc
                  : t.deleteModal.secondConfirmDesc}
              </Typography.Text>
            </div>
          </Flex>

          <Flex
            vertical
            gap={6}
            style={{
              padding: '10px 12px',
              borderRadius: token.borderRadius,
              background: token.colorFillAlter,
              border: `1px solid ${token.colorErrorBorder}`,
              maxHeight: 180,
              overflowY: 'auto',
            }}
          >
            {effectiveFileItems.map((item) => (
              <Flex key={item.id} align="center" gap={8}>
                {renderFileTag(item)}
                <Typography.Text
                  style={{
                    fontFamily: token.fontFamilyCode,
                    fontSize: token.fontSizeSM,
                    wordBreak: 'break-all',
                  }}
                >
                  {item.path}
                </Typography.Text>
              </Flex>
            ))}
          </Flex>

          <Flex justify="flex-end" gap={8} style={{ paddingTop: 4 }}>
            <Button onClick={() => setSecondConfirmOpen(false)} disabled={submitting}>
              {t.deleteModal.secondConfirmBack}
            </Button>
            <Button type="primary" danger loading={submitting} onClick={() => void executeDelete()}>
              {isComposeRemoval ? t.deleteModal.secondConfirmComposeOk : t.deleteModal.secondConfirmOk}
            </Button>
          </Flex>
        </Flex>
      </Modal>
    </>
  )
}
