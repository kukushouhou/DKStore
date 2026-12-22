import assert from 'node:assert/strict'
import test from 'node:test'
import {
  buildComposeYamlFromConfig,
  buildDockerRunCommand,
  classifyCredentialScopeKind,
  diffServiceConfig,
  formatCredentialScopeDisplay,
  isBindMountPath,
  isDsmStandaloneUnsupportedBindPath,
  isNamedComposeVolume,
  normalizeRestart,
  parseComposeServices,
  parseDockerRunCommand,
  parseRegistryInputRef,
  patchComposeServiceInYaml,
  resolveComposeServiceImages,
  restoreServiceChangedValues,
  scanComposeTemplateVars,
  stripYamlInlineComment,
  unquoteYamlScalar,
  validatePortRow,
  validateVolumeRow,
} from '../src/components/configSync.ts'

test('validateVolumeRow covers all 6 volume quadrants consistently', () => {
  // 1. Empty row is non-blocking
  const emptyRes = validateVolumeRow(
    { hostPath: '', containerPath: '', mode: 'rw' },
    { mode: 'cmd', envMap: {}, dirExistsMap: {} },
  )
  assert.equal(emptyRes.isEmpty, true)
  assert.equal(emptyRes.hasError, false)

  // 2. OCI anonymous volume (e.g. redis / postgres default /data) is valid and non-blocking in both cmd & yaml
  const anonCmd = validateVolumeRow(
    { hostPath: '', containerPath: '/data', mode: 'rw' },
    { mode: 'cmd', envMap: {}, hostId: 'h1', dirExistsMap: {} },
  )
  assert.equal(anonCmd.hasError, false)
  assert.equal(anonCmd.isMissingDir, false)

  const anonYaml = validateVolumeRow(
    { hostPath: '', containerPath: '/var/lib/postgresql/data', mode: 'rw' },
    { mode: 'yaml', envMap: {}, hostId: 'h1', dirExistsMap: {} },
  )
  assert.equal(anonYaml.hasError, false)

  // 3. Filled hostPath without containerPath or with relative containerPath blocks & highlights containerPath
  const missingCp = validateVolumeRow(
    { hostPath: '/volume1/docker/redis', containerPath: '', mode: 'rw' },
    { mode: 'cmd', envMap: {}, hostId: 'h1', dirExistsMap: { '/volume1/docker/redis': true } },
  )
  assert.equal(missingCp.hasError, true)
  assert.equal(missingCp.isInvalidContainerPath, true)

  const relativeCp = validateVolumeRow(
    { hostPath: '', containerPath: 'data', mode: 'rw' },
    { mode: 'cmd', envMap: {}, dirExistsMap: {} },
  )
  assert.equal(relativeCp.hasError, true)
  assert.equal(relativeCp.isInvalidContainerPath, true)

  // 4. Explicit volume override with empty volume name blocks & highlights hostPath
  const emptyNamedVol = validateVolumeRow(
    { hostPath: '', containerPath: '/data', mode: 'rw' },
    { mode: 'yaml', envMap: {}, kindOverride: 'volume', dirExistsMap: {} },
  )
  assert.equal(emptyNamedVol.hasError, true)
  assert.equal(emptyNamedVol.isInvalidHostPath, true)

  // 5. Missing host bind folder blocks with isMissingDir
  const missingDir = validateVolumeRow(
    { hostPath: './data', containerPath: '/data', mode: 'rw' },
    {
      mode: 'yaml',
      envMap: {},
      composeBaseDir: '/volume1/docker/myapp',
      hostId: 'h1',
      dirExistsMap: { '/volume1/docker/myapp/data': false },
    },
  )
  assert.equal(missingDir.hasError, true)
  assert.equal(missingDir.isMissingDir, true)
  assert.equal(missingDir.resolvedBindPath, '/volume1/docker/myapp/data')
})

test('validatePortRow keeps row error and submit blocker 100% aligned across yaml and cmd modes', () => {
  const freq = new Map<string, number>([['8080/tcp', 1]])

  // $PORT in cmd mode is invalid in both hostPort and containerPort
  const cmdVarCp = validatePortRow(
    { hostPort: '8080', containerPort: '$PORT', protocol: 'tcp' },
    { mode: 'cmd', envMap: { PORT: '80' }, portFreq: freq, portOccupiedMap: {} },
  )
  assert.equal(cmdVarCp.hasError, true)
  assert.equal(cmdVarCp.isInvalidContainerPort, true)

  // ${PORT:-80} in yaml mode expands cleanly to 80
  const yamlVarCp = validatePortRow(
    { hostPort: '8080', containerPort: '${PORT:-80}', protocol: 'tcp' },
    { mode: 'yaml', envMap: {}, portFreq: freq, portOccupiedMap: {} },
  )
  assert.equal(yamlVarCp.hasError, false)

  // Unresolved ${WEB_PORT} in yaml mode sets isUnresolved
  const yamlUnresolved = validatePortRow(
    { hostPort: '${WEB_PORT}', containerPort: '80', protocol: 'tcp' },
    { mode: 'yaml', envMap: {}, portFreq: new Map(), portOccupiedMap: {} },
  )
  assert.equal(yamlUnresolved.hasError, true)
  assert.equal(yamlUnresolved.isUnresolved, true)
})

test('syncTopLevelComposeNamedVolumes skips ${VAR} expressions while declaring genuine named volumes', () => {
  assert.equal(isBindMountPath('${UPLOAD_LOCATION}'), true)
  assert.equal(isNamedComposeVolume('${DATA_DIR:-./data}'), false)
  assert.equal(isNamedComposeVolume('immich_pgdata'), true)

  const yaml = [
    'services:',
    '  server:',
    '    image: ghcr.io/immich-app/immich-server:release',
    '    volumes:',
    '      - ${UPLOAD_LOCATION}:/usr/src/app/upload',
    '      - "${DATA_DIR:-./data}:/data"',
    '      - model-cache:/cache',
    'volumes:',
    '  model-cache:',
    '',
  ].join('\n')

  const svcs = parseComposeServices(yaml)
  assert.equal(svcs.length, 1)
  const next = { ...svcs[0], envs: [{ key: 'TZ', value: 'Asia/Shanghai' }] }
  const patched = patchComposeServiceInYaml(yaml, 'server', next)

  assert.equal(patched.includes('  ${UPLOAD_LOCATION}:'), false)
  assert.equal(patched.includes('  ${DATA_DIR:-./data}:'), false)
  assert.equal(patched.includes('  model-cache:'), true)

  // 4-space indented volumes block with sub-properties (driver/external) must preserve 4-space indent
  const yaml4Space = [
    'services:',
    '    db:',
    '        image: postgres:17',
    '        volumes:',
    '            - pgdata:/var/lib/postgresql/data',
    '            - driver:/backup',
    'volumes:',
    '    pgdata:',
    '        driver: local',
    '',
  ].join('\n')
  const svcs4 = parseComposeServices(yaml4Space)
  const patched4 = patchComposeServiceInYaml(yaml4Space, 'db', {
    ...svcs4[0],
    envs: [{ key: 'TZ', value: 'UTC' }],
  })
  assert.equal(patched4.includes('    driver:\n') || patched4.endsWith('    driver:'), true)
  assert.equal(patched4.includes('\n  driver:'), false)

  // Flow empty `volumes: {}` must be converted in-place rather than emitting duplicate root `volumes:`
  const yamlFlowEmpty = [
    'services:',
    '  app:',
    '    image: redis:7',
    '    volumes:',
    '      - cache_vol:/data',
    'volumes: {}',
    '',
  ].join('\n')
  const svcsFlow = parseComposeServices(yamlFlowEmpty)
  const patchedFlow = patchComposeServiceInYaml(yamlFlowEmpty, 'app', {
    ...svcsFlow[0],
    envs: [{ key: 'TZ', value: 'UTC' }],
  })
  assert.equal(patchedFlow.includes('volumes: {}'), false)
  assert.equal((patchedFlow.match(/^volumes:/gm) ?? []).length, 1)
  assert.equal(patchedFlow.includes('  cache_vol:'), true)
})

test('stripYamlInlineComment and scanComposeTemplateVars preserve quoted keys and # inside quotes', () => {
  const lineWithHash = 'TITLE: "App #1 ${SECRET_A:?need secret a}" # real trailing comment ${IGNORED}'
  assert.equal(
    stripYamlInlineComment(lineWithHash),
    'TITLE: "App #1 ${SECRET_A:?need secret a}"',
  )
  assert.equal(unquoteYamlScalar('"DB_PASS": "${DB_PASS:?req}"'), '"DB_PASS": "${DB_PASS:?req}"')
  assert.equal(unquoteYamlScalar('"value #1" # comment'), 'value #1')

  const yaml = [
    'services:',
    '  app:',
    '    image: acme/app:${APP_TAG:-1.0}',
    '    environment:',
    '      "DB_PASS": "${DB_PASS:?database password required}"',
    '      TITLE: "Portal #1 ${PORTAL_KEY:?portal key required}" # comment',
  ].join('\n')

  const vars = scanComposeTemplateVars(yaml)
  const byName = new Map(vars.map((v) => [v.name, v]))
  assert.equal(byName.get('DB_PASS')?.required, true)
  assert.equal(byName.get('PORTAL_KEY')?.required, true)
  assert.equal(byName.get('APP_TAG')?.defaultValue, '1.0')
  assert.equal(byName.has('IGNORED'), false)

  // Malformed trailing-colon image ref when variable expands empty is filtered out
  assert.deepEqual(resolveComposeServiceImages('services:\n  a:\n    image: myrepo:${EMPTY_TAG}\n', {}), [])
  assert.deepEqual(
    resolveComposeServiceImages('services:\n  a:\n    image: myrepo:${EMPTY_TAG:-2.1}\n', {}),
    ['myrepo:2.1'],
  )
})

test('parseDockerRunCommand and buildComposeYamlFromConfig preserve restart: no and combined short flags', () => {
  const parsed = parseDockerRunCommand(
    'docker run -dit --name cache -p6380:6379 -v/srv/redis:/data -eTZ=Asia/Shanghai --restart no redis:7.4-alpine',
    'fallback',
  )
  assert.equal(parsed.name, 'cache')
  assert.equal(parsed.restartPolicy, 'no')
  assert.equal(normalizeRestart(parsed.restartPolicy), 'no')
  assert.equal(parsed.ports[0]?.hostPort, '6380')
  assert.equal(parsed.ports[0]?.containerPort, '6379')
  assert.equal(parsed.volumes[0]?.hostPath, '/srv/redis')
  assert.equal(parsed.envs[0]?.key, 'TZ')

  const yamlNoRestart = buildComposeYamlFromConfig('cache', parsed)
  assert.equal(yamlNoRestart.includes('restart: unless-stopped'), false)

  const parsedDefault = parseDockerRunCommand('docker run -d nginx:alpine', 'web')
  assert.equal(parsedDefault.restartPolicy, '')
  const yamlDefaultRestart = buildComposeYamlFromConfig('web', parsedDefault)
  assert.equal(yamlDefaultRestart.includes('restart: unless-stopped'), true)
})

test('switching networkMode between bridge and host/none strips and restores ports in YAML and docker run', () => {
  const baseYaml = [
    'services:',
    '  ha:',
    '    image: ghcr.io/home-assistant/home-assistant:stable',
    '    ports:',
    '      - "8123:8123"',
    '',
  ].join('\n')

  const svcs = parseComposeServices(baseYaml)
  assert.equal(svcs.length, 1)

  // bridge -> host must strip incompatible ports: block from compose.yaml
  const hostDraft = { ...svcs[0], networkMode: 'host' }
  const hostYaml = patchComposeServiceInYaml(baseYaml, 'ha', hostDraft)
  assert.equal(hostYaml.includes('network_mode: host'), true)
  assert.equal(hostYaml.includes('ports:'), false)

  // host -> bridge while keeping draft ports in memory restores ports: block
  const backToBridge = { ...hostDraft, networkMode: 'bridge' }
  const restoredYaml = patchComposeServiceInYaml(hostYaml, 'ha', backToBridge)
  assert.equal(restoredYaml.includes('network_mode:'), false)
  assert.equal(restoredYaml.includes('"8123:8123"'), true)

  // buildDockerRunCommand must also omit -p when networkMode is host or none
  const hostCmd = buildDockerRunCommand(hostDraft)
  assert.equal(hostCmd.includes('--network host'), true)
  assert.equal(hostCmd.includes('-p '), false)
  const bridgeCmd = buildDockerRunCommand(backToBridge)
  assert.equal(bridgeCmd.includes('-p 8123:8123'), true)
})

test('parseRegistryInputRef handles localhost:5000, IPv6 [::1]:5000, and bare official images accurately', () => {
  assert.deepEqual(parseRegistryInputRef('localhost:5000'), {
    domain: 'localhost:5000',
    segments: [],
    sampleImage: '',
  })
  assert.equal(formatCredentialScopeDisplay('localhost:5000'), 'localhost:5000/*')
  assert.equal(classifyCredentialScopeKind('localhost:5000'), 'registry')
  assert.equal(
    classifyCredentialScopeKind('registry.cn-shenzhen.aliyuncs.com/kksh'),
    'namespace',
  )
  assert.equal(
    classifyCredentialScopeKind('registry.cn-shenzhen.aliyuncs.com/kksh/ppdapi-proxy'),
    'repository',
  )

  assert.deepEqual(parseRegistryInputRef('[::1]:5000'), {
    domain: '[::1]:5000',
    segments: [],
    sampleImage: '',
  })
  assert.deepEqual(parseRegistryInputRef('[::1]:5000/myteam/app:1.0'), {
    domain: '[::1]:5000',
    segments: ['myteam', 'app'],
    sampleImage: '[::1]:5000/myteam/app:1.0',
  })

  assert.deepEqual(parseRegistryInputRef('nginx'), {
    domain: 'docker.io',
    segments: ['library', 'nginx'],
    sampleImage: 'docker.io/library/nginx:latest',
  })
  assert.deepEqual(parseRegistryInputRef('redis:7'), {
    domain: 'docker.io',
    segments: ['library', 'redis'],
    sampleImage: 'docker.io/library/redis:7',
  })
})

test('parseComposeServices extracts container_name and validatePortRow selfRunningPorts skips false occupancy', () => {
  const yaml = [
    'services:',
    '  comfy-gate:',
    '    image: ghcr.io/firetable/comfy-colab-kit:latest',
    '    container_name: comfy-colab-kit',
    '    ports:',
    '      - "28188:8080"',
    '',
  ].join('\n')

  const svcs = parseComposeServices(yaml)
  assert.equal(svcs.length, 1)
  assert.equal(svcs[0]?.name, 'comfy-gate')
  assert.equal(svcs[0]?.containerName, 'comfy-colab-kit')

  const selfRunningPorts = new Set<string>(['28188/tcp'])

  // 1. Unchanged running container port is directly valid even if portOccupiedMap contains stale true
  const ownPortRes = validatePortRow(
    { hostPort: '28188', containerPort: '8080', protocol: 'tcp' },
    {
      mode: 'yaml',
      envMap: {},
      portFreq: new Map([['28188/tcp', 1]]),
      portOccupiedMap: { '28188/tcp': true },
      selfRunningPorts,
    },
  )
  assert.equal(ownPortRes.isOccupied, false)
  assert.equal(ownPortRes.isDup, false)
  assert.equal(ownPortRes.hasError, false)

  // 2. Duplicate port inside the same form still triggers isDup even for selfRunningPorts
  const dupOwnPortRes = validatePortRow(
    { hostPort: '28188', containerPort: '9090', protocol: 'tcp' },
    {
      mode: 'yaml',
      envMap: {},
      portFreq: new Map([['28188/tcp', 2]]),
      portOccupiedMap: {},
      selfRunningPorts,
    },
  )
  assert.equal(dupOwnPortRes.isOccupied, false)
  assert.equal(dupOwnPortRes.isDup, true)
  assert.equal(dupOwnPortRes.hasError, true)

  // 3. Modified port not in selfRunningPorts still checks portOccupiedMap normally
  const changedOccupiedRes = validatePortRow(
    { hostPort: '8080', containerPort: '8080', protocol: 'tcp' },
    {
      mode: 'yaml',
      envMap: {},
      portFreq: new Map([['8080/tcp', 1]]),
      portOccupiedMap: { '8080/tcp': true },
      selfRunningPorts,
    },
  )
  assert.equal(changedOccupiedRes.isOccupied, true)
  assert.equal(changedOccupiedRes.hasError, true)
})

test('parseDockerRunCommand handles --platform/--pull/--mount and preserves volume modifiers & externalVolumes', () => {
  const parsed = parseDockerRunCommand(
    'docker run -d --name clouddrive --platform linux/amd64 --pull always --mount type=bind,source=/mnt/cd2,target=/CloudNAS,bind-propagation=rslave -v /srv/data:/data:ro,Z -v old_vol:/cache cloudnas/clouddrive2:latest',
    'clouddrive',
  )
  assert.equal(parsed.image, 'cloudnas/clouddrive2:latest')
  assert.deepEqual(parsed.cmdArgs, [])
  assert.equal(parsed.volumes.length, 3)
  assert.equal(parsed.volumes[0]?.hostPath, '/mnt/cd2')
  assert.equal(parsed.volumes[0]?.containerPath, '/CloudNAS')
  assert.equal(parsed.volumes[0]?.mode, 'rw,rslave')
  assert.equal(parsed.volumes[1]?.mode, 'ro,Z')

  const rebuiltCmd = buildDockerRunCommand(parsed)
  assert.equal(rebuiltCmd.includes('-v /mnt/cd2:/CloudNAS:rslave'), true)
  assert.equal(rebuiltCmd.includes('-v /srv/data:/data:ro,Z'), true)
  assert.equal(rebuiltCmd.includes('--platform'), true)
  assert.equal(rebuiltCmd.includes('linux/amd64'), true)

  const migratedYaml = buildComposeYamlFromConfig('clouddrive', parsed, {
    externalVolumes: new Set(['old_vol']),
  })
  assert.equal(migratedYaml.includes('/mnt/cd2:/CloudNAS:rslave'), true)
  assert.equal(migratedYaml.includes('/srv/data:/data:ro,Z'), true)
  assert.equal(migratedYaml.includes('  old_vol:\n    external: true'), true)
})

test('isDsmStandaloneUnsupportedBindPath and parseRegistryInputRef mirror domain isolation & /v2 stripping', () => {
  assert.equal(isDsmStandaloneUnsupportedBindPath('/volume1/docker/app'), false)
  assert.equal(isDsmStandaloneUnsupportedBindPath('/volume2/video'), false)
  assert.equal(isDsmStandaloneUnsupportedBindPath('/var/run/docker.sock'), true)
  assert.equal(isDsmStandaloneUnsupportedBindPath('/dev/dri'), true)
  assert.equal(
    isDsmStandaloneUnsupportedBindPath('/volumeUSB1/usbshare/media', ['/volume1/docker', '/volumeUSB1/usbshare']),
    false,
  )

  // Official Docker Hub aliases normalize to docker.io, whereas third-party paid mirrors remain strictly isolated
  assert.equal(parseRegistryInputRef('https://registry.hub.docker.com/v2/').domain, 'docker.io')
  assert.deepEqual(parseRegistryInputRef('https://index.docker.io/v1/'), {
    domain: 'docker.io',
    segments: [],
    sampleImage: '',
  })
  assert.deepEqual(parseRegistryInputRef('https://docker.1ms.run/v2/'), {
    domain: 'docker.1ms.run',
    segments: [],
    sampleImage: '',
  })
  assert.equal(formatCredentialScopeDisplay('docker.1ms.run'), 'docker.1ms.run/*')
  assert.equal(
    parseRegistryInputRef('docker.1ms.run/library/nginx:alpine').domain,
    'docker.1ms.run',
  )

  // Uppercase repo paths with :tag or @digest normalize repository to lowercase while preserving tag case
  assert.deepEqual(parseRegistryInputRef('ghcr.io/MyOrg/MyApp:1.0-Alpine'), {
    domain: 'ghcr.io',
    segments: ['myorg', 'myapp'],
    sampleImage: 'ghcr.io/myorg/myapp:1.0-Alpine',
  })
  assert.deepEqual(parseRegistryInputRef('MyOrg/MyApp:v2'), {
    domain: 'docker.io',
    segments: ['myorg', 'myapp'],
    sampleImage: 'docker.io/myorg/myapp:v2',
  })
  assert.deepEqual(parseRegistryInputRef('registry.local:5000/TeamA/ServiceB'), {
    domain: 'registry.local:5000',
    segments: ['teama', 'serviceb'],
    sampleImage: 'registry.local:5000/teama/serviceb:latest',
  })
})

test('diffServiceConfig and restoreServiceChangedValues track and restore volume rw/ro mode changes', () => {
  const labels = {
    diffNetLabel: 'Net',
    diffRestartLabel: 'Restart',
    diffUserLabel: 'User',
    diffUserDefault: 'default',
    diffPrivLabel: 'Priv',
    diffPrivOn: 'on',
    diffPrivOff: 'off',
    diffEnvPrefix: 'Env ',
    diffPortPrefix: 'Port ',
    diffVolPrefix: 'Vol ',
    diffDevPrefix: 'Dev ',
    emptyVal: '(empty)',
  }
  const orig = parseDockerRunCommand(
    'docker run -d --name app -v /volume1/docker/app:/config nginx:latest',
    'app',
  )
  // Simulate legacy empty mode string meaning default rw
  orig.volumes[0]!.mode = ''
  const cur = {
    ...orig,
    volumes: [{ hostPath: '/volume1/docker/app', containerPath: '/config', mode: 'ro' }],
  }

  const diff = diffServiceConfig(orig, cur, labels)
  assert.equal(diff.volumes.changed.length, 1)
  assert.equal(diff.volumes.changed[0]?.from, '/volume1/docker/app:ro')
  assert.equal(diff.volumes.changed[0]?.to, '/volume1/docker/app:rw')

  const restored = restoreServiceChangedValues(orig, cur, 'volumes')
  assert.equal(restored.volumes[0]?.mode, 'rw')
  assert.equal(diffServiceConfig(orig, restored, labels).volumes.changed.length, 0)
})
