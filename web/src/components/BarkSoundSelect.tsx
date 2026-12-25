import { useState } from 'react'
import { Input, Select, theme } from 'antd'
import type { NotificationProviderFieldOption } from '../api/client'
import { useI18n } from '../i18n'

const IMPORTED = '__imported_sound__'

interface BarkSoundSelectProps {
  value?: string
  onChange?: (value: string | undefined) => void
  options: NotificationProviderFieldOption[]
  id?: string
}

export default function BarkSoundSelect({ value, onChange, options, id }: BarkSoundSelectProps) {
  const { t } = useI18n()
  const { token } = theme.useToken()
  const [forceImported, setForceImported] = useState(
    () => Boolean(value && !options.some((opt) => opt.value === value)),
  )

  const isCustomVal = Boolean(value && !options.some((opt) => opt.value === value))
  const imported = forceImported || isCustomVal

  return (
    <div style={{ display: 'grid', gap: 8 }}>
      <Select
        id={id}
        showSearch
        optionFilterProp="label"
        value={imported ? IMPORTED : (value ?? '')}
        options={[
          { value: '', label: t.settings.barkDefaultSound },
          ...options,
          { value: IMPORTED, label: t.settings.barkImportedSound },
        ]}
        onChange={(next) => {
          const isImp = next === IMPORTED
          setForceImported(isImp)
          onChange?.(isImp || next === '' ? undefined : next)
        }}
      />
      {imported && (
        <>
          <Input
            value={value ?? ''}
            placeholder={t.settings.barkImportedPlaceholder}
            onChange={(e) => {
              setForceImported(true)
              onChange?.(e.target.value)
            }}
          />
          <div
            style={{
              color: token.colorTextSecondary,
              fontSize: token.fontSizeSM,
              lineHeight: 1.5,
            }}
          >
            {t.settings.barkImportedNote}
          </div>
        </>
      )}
    </div>
  )
}
