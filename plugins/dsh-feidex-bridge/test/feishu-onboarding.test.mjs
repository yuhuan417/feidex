import assert from 'node:assert/strict'
import http from 'node:http'
import { chmod, mkdir, mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import test from 'node:test'
import vm from 'node:vm'

import { encodeQRCode } from '../qr.mjs'
import {
  FeishuOnboardingManager,
  parseSystemdUnit,
  summarizeConfigFrontends,
  upsertFrontendInToml,
  validateConfigPath,
} from '../feishu-onboarding.mjs'
import { isSameOriginRequest, mountFeishuWebRoutes, ROUTE_PATHS } from '../web-routes.mjs'

test('encodeQRCode produces valid QR matrices and SVG paths across versions', () => {
  const shortQr = encodeQRCode('https://accounts.feishu.cn/oauth/v1/app/registration?code=abc')
  assert.ok(shortQr.version >= 1 && shortQr.version <= 20)
  assert.equal(shortQr.size, 17 + 4 * shortQr.version)
  assert.equal(shortQr.modules.length, shortQr.size * shortQr.size)
  assert.equal(shortQr.viewBoxSize, shortQr.size + shortQr.quietZone * 2)
  assert.ok(shortQr.path.startsWith('M'))
  // Top-left finder corners must be dark
  assert.equal(shortQr.modules[0], 1)
  assert.equal(shortQr.modules[6], 1)
  assert.equal(shortQr.modules[6 * shortQr.size], 1)
  assert.equal(shortQr.modules[3 * shortQr.size + 3], 1)

  const longUrl = `https://accounts.feishu.cn/oauth/v1/app/registration?device_code=${'x'.repeat(240)}&from=sdk`
  const longQr = encodeQRCode(longUrl)
  assert.ok(longQr.version >= 7)
  assert.equal(longQr.modules.length, longQr.size * longQr.size)
})

test('parseSystemdUnit and summarizeConfigFrontends parse paths without leaking secrets', () => {
  const unit = `
[Service]
WorkingDirectory=/home/alice/feidex-daemon
ExecStart=/home/alice/feidex-daemon/feidex-linux-amd64 serve --config /home/alice/feidex-daemon/config.toml
`
  const parsed = parseSystemdUnit(unit)
  assert.equal(parsed.execPath, '/home/alice/feidex-daemon/feidex-linux-amd64')
  assert.equal(parsed.configPath, '/home/alice/feidex-daemon/config.toml')

  const toml = `
[[frontend]]
  id = "default"
  backend = "codex"
  app_id = "cli_111"
  app_secret = "SUPER_SECRET_1"

[[frontend]]
  id = "dsh"
  backend = "dsh"
  app_id = "cli_222"
  app_secret = "SUPER_SECRET_2"
  domain = "lark"
`
  const summary = summarizeConfigFrontends(toml)
  assert.deepEqual(summary, [
    { id: 'default', backend: 'codex', appId: 'cli_111', domain: 'feishu' },
    { id: 'dsh', backend: 'dsh', appId: 'cli_222', domain: 'lark' },
  ])
  assert.equal(JSON.stringify(summary).includes('SUPER_SECRET'), false)
})

test('upsertFrontendInToml updates matching frontend id and appends new frontend', () => {
  const initial = `[[frontend]]
  id = "default"
  backend = "codex"
  app_id = "cli_codex"
  app_secret = "sec_codex"

[codex]
  command = "codex"
`
  const appended = upsertFrontendInToml(initial, {
    frontendId: 'dsh',
    domain: 'feishu',
    appId: 'cli_dsh_1',
    appSecret: 'sec_dsh_1',
  })
  assert.ok(appended.includes('id = "dsh"'))
  assert.ok(appended.includes('backend = "dsh"'))
  assert.ok(appended.includes('app_id = "cli_dsh_1"'))

  const updated = upsertFrontendInToml(appended, {
    frontendId: 'dsh',
    domain: 'lark',
    appId: 'cli_dsh_2',
    appSecret: 'sec_dsh_2',
  })
  assert.equal((updated.match(/id = "dsh"/g) || []).length, 1)
  assert.ok(updated.includes('app_id = "cli_dsh_2"'))
  assert.ok(updated.includes('domain = "lark"'))
})

test('validateConfigPath rejects traversal and paths outside home directory', async () => {
  const tmpHome = await mkdtemp(path.join(os.tmpdir(), 'feidex-home-'))
  try {
    const okPath = await validateConfigPath(path.join(tmpHome, 'feidex-daemon', 'config.toml'), { homeDir: tmpHome })
    assert.equal(okPath, path.join(tmpHome, 'feidex-daemon', 'config.toml'))

    await assert.rejects(() => validateConfigPath('/etc/feidex.toml', { homeDir: tmpHome }), /home directory/)
    await assert.rejects(() => validateConfigPath(path.join(tmpHome, '..', 'escape.toml'), { homeDir: tmpHome }), /home directory/)
    await assert.rejects(() => validateConfigPath(path.join(tmpHome, 'config.txt'), { homeDir: tmpHome }), /\.toml/)
    await assert.rejects(() => validateConfigPath('relative/config.toml', { homeDir: tmpHome }), /absolute/)
  } finally {
    await rm(tmpHome, { recursive: true, force: true })
  }
})

test('FeishuOnboardingManager handles begin, lark domain switch, completion, CLI bind with env secret, and fallback TOML write', async () => {
  const tmpHome = await mkdtemp(path.join(os.tmpdir(), 'feidex-onboard-'))
  try {
    const fakeBin = path.join(tmpHome, 'feidex-daemon', 'feidex-linux-amd64')
    const configPath = path.join(tmpHome, 'feidex-daemon', 'config.toml')
    await mkdir(path.dirname(fakeBin), { recursive: true })
    await writeFile(fakeBin, '#!/bin/sh\nexit 0\n', { mode: 0o755 })
    await chmod(fakeBin, 0o755)
    await writeFile(configPath, '[log]\n  level = "info"\n', { mode: 0o600 })

    const fetchCalls = []
    let pollStep = 0
    const mockFetch = async (url, init) => {
      fetchCalls.push({ url, body: init.body })
      const params = new URLSearchParams(init.body)
      const action = params.get('action')
      if (action === 'begin') {
        return {
          status: 200,
          text: async () => JSON.stringify({
            device_code: 'dc_test_1',
            verification_uri_complete: 'https://accounts.feishu.cn/oauth/v1/app/registration?code=xyz',
            expire_in: 300,
            interval: 5,
          }),
        }
      }
      if (action === 'poll') {
        pollStep++
        if (pollStep === 1) {
          return {
            status: 200,
            text: async () => JSON.stringify({ error: 'authorization_pending' }),
          }
        }
        if (pollStep === 2) {
          return {
            status: 200,
            text: async () => JSON.stringify({ user_info: { tenant_brand: 'lark' }, error: 'authorization_pending' }),
          }
        }
        return {
          status: 200,
          text: async () => JSON.stringify({
            client_id: 'cli_new_lark',
            client_secret: 'sec_super_secret_value',
            user_info: { open_id: 'ou_123', tenant_brand: 'lark' },
          }),
        }
      }
      throw new Error(`unexpected action ${action}`)
    }

    const execCalls = []
    const mockExecFile = async (file, args, opts) => {
      execCalls.push({ file, args, envSecret: opts?.env?.FEIDEX_SETUP_APP_SECRET })
      return { stdout: 'ok', stderr: '' }
    }

    let fakeNow = 1_700_000_000_000
    const manager = new FeishuOnboardingManager({
      fetchImpl: mockFetch,
      execFileImpl: mockExecFile,
      homeDir: tmpHome,
      socketPath: path.join(tmpHome, '.dsh', 'feidex-bridge.sock'),
      now: () => fakeNow,
    })

    const started = await manager.startRegistration({ appName: 'My DSH Bot' })
    assert.equal(started.status, 'pending')
    assert.ok(started.qrUrl.includes('source=dsh-feidex-bridge'))
    assert.ok(started.qrUrl.includes('name=My+DSH+Bot'))
    assert.ok(started.qr.path.length > 0)

    fakeNow += 2000
    const poll1 = await manager.pollRegistration(started.sessionId)
    assert.equal(poll1.status, 'pending')

    fakeNow += 2000
    const poll2 = await manager.pollRegistration(started.sessionId)
    assert.equal(poll2.status, 'completed')
    assert.equal(poll2.domain, 'lark')
    assert.equal(poll2.appId, 'cli_new_lark')
    assert.equal(poll2.appSecret, undefined)
    assert.equal(JSON.stringify(poll2).includes('sec_super_secret_value'), false)
    assert.ok(fetchCalls.some((c) => c.url.startsWith('https://accounts.larksuite.com')))

    const revealed = manager.revealSecret(started.sessionId)
    assert.equal(revealed.appSecret, 'sec_super_secret_value')
    assert.ok(revealed.configSnippet.includes('domain = "lark"'))

    const applied = await manager.applyToFeidexConfig({
      sessionId: started.sessionId,
      frontendId: 'dsh-main',
      configPath,
      restartService: false,
    })
    assert.equal(applied.applied.method, 'feidex-cli')
    assert.equal(execCalls.length, 1)
    assert.equal(execCalls[0].envSecret, 'sec_super_secret_value')
    assert.equal(execCalls[0].args.includes('sec_super_secret_value'), false)
    assert.ok(execCalls[0].args.includes('--backend'))
    assert.ok(execCalls[0].args.includes('dsh'))

    // Verify fallback TOML write when CLI does not support env secret
    const fallbackManager = new FeishuOnboardingManager({
      fetchImpl: mockFetch,
      execFileImpl: async () => {
        const err = new Error('exit 1')
        err.stderr = 'feishu setup failed: bind mode requires --app or --app-id/--app-secret'
        throw err
      },
      homeDir: tmpHome,
      socketPath: path.join(tmpHome, '.dsh', 'feidex-bridge.sock'),
      now: () => fakeNow,
    })
    pollStep = 2
    const s2 = await fallbackManager.startRegistration()
    fakeNow += 2000
    await fallbackManager.pollRegistration(s2.sessionId)
    const fallbackApplied = await fallbackManager.applyToFeidexConfig({
      sessionId: s2.sessionId,
      frontendId: 'dsh-fallback',
      configPath,
      restartService: false,
    })
    assert.equal(fallbackApplied.applied.method, 'direct-toml')
    const written = await readFile(configPath, 'utf8')
    assert.ok(written.includes('id = "dsh-fallback"'))
    assert.ok(written.includes('app_id = "cli_new_lark"'))
    const fileStat = await stat(configPath)
    assert.equal(fileStat.mode & 0o777, 0o600)

    // Clear wipes secret from memory
    manager.clearRegistration(started.sessionId)
    assert.throws(() => manager.revealSecret(started.sessionId), /not found/)
  } finally {
    await rm(tmpHome, { recursive: true, force: true })
  }
})

test('web routes enforce DSH auth gate, same-origin fence, method allow-list, and security headers on 127.0.0.1', async () => {
  const routes = new Map()
  const webServer = {
    config: { host: '127.0.0.1' },
    register({ path: routePath, handler }) {
      routes.set(routePath, handler)
      return () => routes.delete(routePath)
    },
  }

  let gateResult = undefined
  const ctx = {
    get(key) {
      if (key === 'connection') {
        return {
          trustedHosts: ['dsh.local'],
          requestRejection() {
            if (gateResult === 'throw') throw new Error('boom')
            return gateResult
          },
        }
      }
      if (key === 'webServer') return webServer
      return undefined
    },
  }

  const onboarding = new FeishuOnboardingManager({
    fetchImpl: async () => ({
      status: 200,
      text: async () => JSON.stringify({
        device_code: 'dc_http',
        verification_uri_complete: 'https://accounts.feishu.cn/oauth/v1/app/registration?code=http',
        expire_in: 300,
        interval: 5,
      }),
    }),
    socketPath: '/tmp/fake.sock',
  })

  const dispose = mountFeishuWebRoutes(ctx, webServer, {
    bridge: { server: {}, clients: new Set(['c1']) },
    onboarding,
  })

  const server = http.createServer((req, res) => {
    const handler = routes.get(req.url)
    if (!handler) {
      res.writeHead(404)
      res.end()
      return
    }
    handler(req, res)
  })
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve))
  const { port } = server.address()
  const baseUrl = `http://127.0.0.1:${port}`

  try {
    // 1. Valid GET /status on loopback
    const statusRes = await fetch(`${baseUrl}${ROUTE_PATHS.status}`)
    assert.equal(statusRes.status, 200)
    assert.equal(statusRes.headers.get('cache-control'), 'no-store')
    assert.equal(statusRes.headers.get('x-content-type-options'), 'nosniff')
    assert.equal(statusRes.headers.get('x-frame-options'), 'DENY')
    const statusJson = await statusRes.json()
    assert.equal(statusJson.bridge.running, true)
    assert.equal(statusJson.bridge.clientCount, 1)

    // 2. Method allow-list rejects GET on POST route
    const wrongMethod = await fetch(`${baseUrl}${ROUTE_PATHS.registerStart}`)
    assert.equal(wrongMethod.status, 405)

    // 3. Cross-site request refused
    const crossSite = await fetch(`${baseUrl}${ROUTE_PATHS.registerStart}`, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        origin: 'https://evil.example',
        'sec-fetch-site': 'cross-site',
      },
      body: '{}',
    })
    assert.equal(crossSite.status, 403)

    // 4. DSH connection request gate 401 and fail-closed 403 on throw
    gateResult = 401
    const unauth = await fetch(`${baseUrl}${ROUTE_PATHS.status}`)
    assert.equal(unauth.status, 401)
    gateResult = 'throw'
    const failClosed = await fetch(`${baseUrl}${ROUTE_PATHS.status}`)
    assert.equal(failClosed.status, 403)
    gateResult = undefined

    // 5. Same-origin POST starts registration
    const startRes = await fetch(`${baseUrl}${ROUTE_PATHS.registerStart}`, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        origin: baseUrl,
      },
      body: JSON.stringify({ appName: 'TestBot' }),
    })
    assert.equal(startRes.status, 200)
    const startJson = await startRes.json()
    assert.equal(startJson.status, 'pending')
    assert.ok(startJson.sessionId)
    assert.ok(startJson.qr.path)

    // 6. Chrome portless loopback origin helper check
    assert.equal(
      isSameOriginRequest({ headers: { host: '127.0.0.1:3080', origin: 'http://127.0.0.1' } }, []),
      true,
    )
    assert.equal(
      isSameOriginRequest({ headers: { host: 'evil.com:3080', origin: 'http://evil.com:3080' } }, ['dsh.local']),
      false,
    )
  } finally {
    dispose()
    await new Promise((resolve) => server.close(resolve))
  }
})

test('client.js registers DSH settings slots cleanly without build step', async () => {
  const source = await readFile(new URL('../client.js', import.meta.url), 'utf8')
  let registeredModule = null
  const sandbox = {
    window: {
      __ModuleLoader__: {
        load(mod) {
          registeredModule = mod
        },
      },
    },
  }
  vm.runInNewContext(source, sandbox)
  assert.equal(registeredModule?.id, 'dsh-feidex-bridge')

  const fakeReact = {
    createElement: (type, props, ...children) => ({ type, props, children }),
    useCallback: (fn) => fn,
    useEffect: () => {},
    useRef: (v) => ({ current: v }),
    useState: (v) => [typeof v === 'function' ? v() : v, () => {}],
  }
  const plugin = registeredModule.factory((dep) => {
    assert.equal(dep, 'react')
    return fakeReact
  })
  assert.equal(plugin.name, 'dsh-feidex-bridge')
  assert.deepEqual(Array.from(plugin.inject), ['slots'])

  const slots = []
  const ctx = {
    slots: {
      inject(_name, fn) {
        fn()
      },
      register(meta, render) {
        slots.push({ meta, render })
        return () => {}
      },
    },
    inject(_deps, fn) {
      fn(ctx)
    },
  }
  plugin.apply(ctx)
  assert.deepEqual(
    slots.map((s) => s.meta.name),
    ['plugins.bundle.config', 'settings.section', 'settings.plugin.item'],
  )
  const section = slots.find((s) => s.meta.name === 'settings.section')
  assert.equal(section.meta.label(), 'Feidex 飞书')
})
