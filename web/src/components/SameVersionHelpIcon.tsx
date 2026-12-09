import { QuestionCircleOutlined } from '@ant-design/icons'
import { Tooltip, theme } from 'antd'
import { useI18n } from '../i18n'
import { isSameDisplayVersion, shortImageHash12 } from './versionUtils'

interface SameVersionHelpIconProps {
  currentVersion?: string
  targetVersion?: string
  oldHash?: string
  newHash?: string
  color?: string
}

export default function SameVersionHelpIcon({
  currentVersion,
  targetVersion,
  oldHash,
  newHash,
  color,
}: SameVersionHelpIconProps) {
  const { token } = theme.useToken()
  const { t } = useI18n()

  if (
    !isSameDisplayVersion(currentVersion, targetVersion, [
      t.home.unknownCurrent,
      t.home.newImageDetected,
    ])
  ) {
    return null
  }

  const cleanOld = shortImageHash12(oldHash)
  const cleanNew = shortImageHash12(newHash)
  const showHashes = Boolean(cleanOld && cleanNew && cleanOld !== cleanNew)

  return (
    <Tooltip
      styles={{ root: { maxWidth: 340 }, container: { maxWidth: 340 } }}
      title={
        <div style={{ lineHeight: 1.55 }}>
          <div>{t.home.sameVerRebuildTip}</div>
          {showHashes && (
            <div
              style={{
                marginTop: 6,
                paddingTop: 6,
                borderTop: '1px solid rgba(255, 255, 255, 0.18)',
                fontFamily: token.fontFamilyCode,
                fontSize: 12,
                whiteSpace: 'nowrap',
              }}
            >
              <span style={{ opacity: 0.78 }}>{t.home.sameVerHashProof}</span>
              <span>{cleanOld}</span>
              <span style={{ opacity: 0.72 }}> → </span>
              <span style={{ fontWeight: 600 }}>{cleanNew}</span>
            </div>
          )}
        </div>
      }
    >
      <span
        role="img"
        aria-label={t.home.sameVerRebuildTip}
        onClick={(e) => e.stopPropagation()}
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          color: color ?? token.colorTextTertiary,
          cursor: 'help',
          fontSize: 13,
          lineHeight: 1,
          flexShrink: 0,
        }}
      >
        <QuestionCircleOutlined />
      </span>
    </Tooltip>
  )
}
