import { ArrowRightOutlined } from '@ant-design/icons'
import { Flex, Tag, Typography, theme } from 'antd'
import type { AppCardItem, ServiceItem } from '../api/client'
import { useI18n } from '../i18n'
import SameVersionHelpIcon from './SameVersionHelpIcon'

interface ServiceRoleTagProps {
  service?: ServiceItem | null
  app?: AppCardItem
  includeDbName?: boolean
}

export function ServiceRoleTag({
  service,
  app,
  includeDbName = false,
}: ServiceRoleTagProps) {
  const { t } = useI18n()
  const hasExplicitSvc = Boolean(service)
  const isCautionRole = hasExplicitSvc
    ? Boolean(
        service?.category === 'caution' ||
          service?.isDatabase ||
          service?.databaseName ||
          service?.roleKind === 'database' ||
          service?.roleKind === 'mq' ||
          service?.roleKind === 'middleware',
      )
    : Boolean(
        app?.group === 'caution' ||
          app?.isDatabase ||
          app?.roleKind === 'database' ||
          app?.roleKind === 'mq' ||
          app?.roleKind === 'middleware',
      )
  if (!isCautionRole) return null

  const rk = hasExplicitSvc ? service?.roleKind : app?.roleKind
  let text = ''
  if (rk === 'mq') {
    text = t.home.roleMq
  } else if (rk === 'middleware') {
    text = t.home.roleMiddleware
  } else if (
    rk === 'database' ||
    (hasExplicitSvc ? service?.isDatabase || service?.databaseName : app?.isDatabase)
  ) {
    text =
      includeDbName && service?.databaseName
        ? `${t.home.roleDatabase} · ${service.databaseName}`
        : t.home.roleDatabase
  }
  if (!text) return null

  return (
    <Tag variant="filled" color="warning" style={{ margin: 0, flexShrink: 0 }}>
      {text}
    </Tag>
  )
}

interface VersionCompareGridProps {
  currentLabel: string
  currentVersion: string
  targetLabel: string
  targetVersion: string
  targetExtra?: string
  tone?: 'primary' | 'warning'
  showSameVerHelp?: boolean
  oldHash?: string
  newHash?: string
}

export default function VersionCompareGrid({
  currentLabel,
  currentVersion,
  targetLabel,
  targetVersion,
  targetExtra,
  tone = 'primary',
  showSameVerHelp = true,
  oldHash,
  newHash,
}: VersionCompareGridProps) {
  const { token } = theme.useToken()
  const isWarning = tone === 'warning'
  const accentBg = isWarning ? token.colorWarningBg : token.colorPrimaryBg
  const accentBorder = isWarning ? token.colorWarningBorder : token.colorPrimaryBorder
  const accentText = isWarning ? token.colorWarningText : token.colorPrimary

  return (
    <div
      style={{
        display: 'grid',
        gridTemplateColumns: 'minmax(0, 1fr) auto minmax(0, 1fr)',
        alignItems: 'stretch',
        gap: 8,
      }}
    >
      <div
        style={{
          padding: '8px 12px',
          borderRadius: token.borderRadiusLG,
          border: `1px solid ${token.colorBorderSecondary}`,
          background: token.colorFillAlter,
          minWidth: 0,
        }}
      >
        <div
          style={{
            fontSize: token.fontSizeSM,
            lineHeight: '18px',
            color: token.colorTextSecondary,
            marginBottom: 2,
          }}
        >
          {currentLabel}
        </div>
        <Typography.Text
          ellipsis={{ tooltip: currentVersion }}
          style={{
            display: 'block',
            fontFamily: token.fontFamilyCode,
            fontSize: 13,
            fontWeight: 500,
            lineHeight: '20px',
            color: token.colorText,
          }}
        >
          {currentVersion}
        </Typography.Text>
      </div>

      <Flex
        align="center"
        justify="center"
        style={{
          paddingInline: 2,
          color: token.colorTextTertiary,
          userSelect: 'none',
        }}
      >
        <ArrowRightOutlined style={{ fontSize: 12 }} />
      </Flex>

      <div
        style={{
          padding: '8px 12px',
          borderRadius: token.borderRadiusLG,
          border: `1px solid ${accentBorder}`,
          background: accentBg,
          minWidth: 0,
        }}
      >
        {targetExtra ? (
          <Flex
            align="center"
            justify="space-between"
            gap={8}
            style={{ marginBottom: 2, minWidth: 0 }}
          >
            <span
              style={{
                fontSize: token.fontSizeSM,
                lineHeight: '18px',
                color: accentText,
                flexShrink: 0,
              }}
            >
              {targetLabel}
            </span>
            <Typography.Text
              type="secondary"
              ellipsis={{ tooltip: targetExtra }}
              style={{
                fontFamily: token.fontFamilyCode,
                fontSize: token.fontSizeSM,
                lineHeight: '18px',
                minWidth: 0,
              }}
            >
              {targetExtra}
            </Typography.Text>
          </Flex>
        ) : (
          <div
            style={{
              fontSize: token.fontSizeSM,
              lineHeight: '18px',
              color: accentText,
              marginBottom: 2,
            }}
          >
            {targetLabel}
          </div>
        )}

        <Flex align="center" gap={6} style={{ minWidth: 0 }}>
          <Typography.Text
            ellipsis={{ tooltip: targetVersion }}
            style={{
              fontFamily: token.fontFamilyCode,
              fontSize: 13,
              fontWeight: 600,
              lineHeight: '20px',
              color: accentText,
              minWidth: 0,
            }}
          >
            {targetVersion}
          </Typography.Text>
          {showSameVerHelp && (
            <SameVersionHelpIcon
              currentVersion={currentVersion}
              targetVersion={targetVersion}
              oldHash={oldHash}
              newHash={newHash}
              color={accentText}
            />
          )}
        </Flex>
      </div>
    </div>
  )
}
