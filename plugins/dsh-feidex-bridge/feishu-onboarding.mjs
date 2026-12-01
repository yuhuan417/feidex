import { randomBytes } from 'node:crypto'
import { execFile } from 'node:child_process'
import { constants as fsConstants } from 'node:fs'
import { access, chmod, copyFile, mkdir, readFile, realpath, rename, stat, writeFile } from 'node:fs/promises'
import os from 'node:os'
import path from 'node:path'
import { promisify } from 'node:util'
import { encodeQRCode } from './qr.mjs'

const execFileAsync = promisify(execFile)

export const DEFAULT_FEISHU_ACCOUNTS_DOMAIN = 'https://accounts.feishu.cn'
export const DEFAULT_LARK_ACCOUNTS_DOMAIN = 'https://accounts.larksuite.com'
const REGISTRATION_ENDPOINT = '/oauth/v1/app/registration'
const DEFAULT_EXPIRE_SECONDS = 600
const DEFAULT_POLL_INTERVAL_SECONDS = 5
const COMPLETED_RETENTION_MS = 15 * 60_000
const MAX_ACTIVE_SESSIONS = 8
const FRONTEND_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/
const ALLOWED_DOMAINS = new Set(['feishu', 'lark'])

function trimString(value) {
  return typeof value === 'string' ? value.trim() : ''
}

function normalizeBaseUrl(raw, fallback) {
  const value = trimString(raw) || fallback
  const parsed = new URL(value)
  if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
    throw new Error(`Unsupported accounts domain protocol: ${parsed.protocol}`)
  }
  return value.replace(/\/+$/, '')
}

function maskSecret(secret) {
  const s = trimString(secret)
  if (!s) return ''
  if (s.length <= 8) return '••••••••'
  return `${s.slice(0, 4)}••••••${s.slice(-4)}`
}

function tomlQuote(value) {
  return JSON.stringify(String(value ?? ''))
}

export function formatFrontendSnippet({ frontendId = 'dsh', domain = 'feishu', appId = '', appSecret = '<app_secret>', socketPath = '' }) {
  const lines = [
    '[[frontend]]',
    `  id = ${tomlQuote(frontendId)}`,
    '  backend = "dsh"',
    `  app_id = ${tomlQuote(appId)}`,
    `  app_secret = ${tomlQuote(appSecret)}`,
  ]
  if (domain && domain !== 'feishu') {
    lines.push(`  domain = ${tomlQuote(domain)}`)
  }
  const defaultSock = path.join(os.homedir(), '.dsh', 'feidex-bridge.sock')
  if (socketPath && path.resolve(socketPath) !== path.resolve(defaultSock)) {
    lines.push('', '[dsh]', `  socket_path = ${tomlQuote(socketPath)}`)
  }
  return `${lines.join('\n')}\n`
}

function buildQRCodeURL(rawUrl, options = {}) {
  const parsed = new URL(rawUrl)
  parsed.searchParams.set('from', 'sdk')
  parsed.searchParams.set('tp', 'sdk')
  parsed.searchParams.set('source', 'dsh-feidex-bridge')
  const name = trimString(options.appName)
  if (name) parsed.searchParams.set('name', name.slice(0, 64))
  const desc = trimString(options.appDesc)
  if (desc) parsed.searchParams.set('desc', desc.slice(0, 200))
  return parsed.toString()
}

async function postRegistrationForm(fetchImpl, domain, params) {
  const body = new URLSearchParams(params).toString()
  const response = await fetchImpl(`${domain}${REGISTRATION_ENDPOINT}`, {
    method: 'POST',
    headers: {
      'content-type': 'application/x-www-form-urlencoded',
    },
    body,
    signal: AbortSignal.timeout(15_000),
  })
  const text = await response.text()
  if (!text.trim()) {
    throw new Error(`Feishu registration endpoint returned empty response (status ${response.status})`)
  }
  let parsed
  try {
    parsed = JSON.parse(text)
  } catch {
    throw new Error(`Feishu registration endpoint returned invalid JSON (status ${response.status})`)
  }
  return { status: response.status, data: parsed }
}

/**
 * Parse systemd ExecStart line like:
 *   ExecStart=/home/user/feidex-daemon/feidex-linux-amd64 serve --config /home/user/feidex-daemon/config.toml
 */
export function parseSystemdUnit(content) {
  const result = { execPath: '', configPath: '', workingDirectory: '' }
  if (typeof content !== 'string') return result
  for (const rawLine of content.split(/\r?\n/)) {
    const line = rawLine.trim()
    if (!line || line.startsWith('#') || line.startsWith(';')) continue
    if (line.startsWith('WorkingDirectory=')) {
      result.workingDirectory = line.slice('WorkingDirectory='.length).trim().replace(/^"|"$/g, '')
    } else if (line.startsWith('ExecStart=')) {
      const cmd = line.slice('ExecStart='.length).trim()
      const tokens = tokenizeShellLine(cmd)
      if (tokens.length > 0) {
        result.execPath = tokens[0].replace(/^-+/, '')
      }
      for (let i = 1; i < tokens.length; i++) {
        if (tokens[i] === '--config' && i + 1 < tokens.length) {
          result.configPath = tokens[i + 1]
          break
        }
        if (tokens[i].startsWith('--config=')) {
          result.configPath = tokens[i].slice('--config='.length)
          break
        }
      }
    }
  }
  if (result.configPath && !path.isAbsolute(result.configPath) && result.workingDirectory) {
    result.configPath = path.resolve(result.workingDirectory, result.configPath)
  }
  return result
}

function tokenizeShellLine(line) {
  const tokens = []
  let current = ''
  let quote = ''
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (quote) {
      if (ch === quote) {
        quote = ''
      } else {
        current += ch
      }
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      continue
    }
    if (/\s/.test(ch)) {
      if (current) {
        tokens.push(current)
        current = ''
      }
      continue
    }
    current += ch
  }
  if (current) tokens.push(current)
  return tokens
}

/**
 * Extract safe, non-secret summary of [[frontend]] entries from config.toml.
 * Never returns app_secret values.
 */
export function summarizeConfigFrontends(tomlContent) {
  if (typeof tomlContent !== 'string') return []
  const frontends = []
  let current = null
  for (const rawLine of tomlContent.split(/\r?\n/)) {
    const line = rawLine.trim()
    if (!line || line.startsWith('#')) continue
    if (line.startsWith('[')) {
      if (line === '[[frontend]]') {
        current = { id: '', backend: 'codex', appId: '', domain: 'feishu' }
        frontends.push(current)
      } else {
        current = null
      }
      continue
    }
    if (!current) continue
    const match = line.match(/^([A-Za-z0-9_]+)\s*=\s*"([^"]*)"/)
    if (!match) continue
    const [, key, value] = match
    if (key === 'id') current.id = value
    else if (key === 'backend') current.backend = value || 'codex'
    else if (key === 'app_id') current.appId = value
    else if (key === 'domain') current.domain = value || 'feishu'
  }
  return frontends
}

async function isRegularExecutable(filePath) {
  try {
    const info = await stat(filePath)
    if (!info.isFile()) return false
    await access(filePath, fsConstants.X_OK)
    return true
  } catch {
    return false
  }
}

async function pathExists(filePath) {
  try {
    await access(filePath, fsConstants.F_OK)
    return true
  } catch {
    return false
  }
}

function isWithinDirectory(targetPath, dirPath) {
  const resolvedTarget = path.resolve(targetPath)
  const resolvedDir = path.resolve(dirPath)
  return resolvedTarget === resolvedDir || resolvedTarget.startsWith(resolvedDir + path.sep)
}

export async function validateConfigPath(rawPath, options = {}) {
  const homeDir = path.resolve(options.homeDir || os.homedir())
  const explicitAllowed = trimString(options.allowedConfigPath || process.env.FEIDEX_CONFIG || '')
  const trimmed = trimString(rawPath)
  if (!trimmed || trimmed.includes('\0')) {
    throw new Error('configPath must be a non-empty path')
  }
  if (!path.isAbsolute(trimmed)) {
    throw new Error('configPath must be an absolute path')
  }
  const resolved = path.resolve(trimmed)
  if (!resolved.endsWith('.toml')) {
    throw new Error('configPath must point to a .toml file')
  }

  // Verify the nearest existing ancestor's realpath stays inside homeDir (or explicitAllowed)
  // to prevent symlink escape outside the user's directory.
  let ancestor = path.dirname(resolved)
  while (!(await pathExists(ancestor))) {
    const parent = path.dirname(ancestor)
    if (parent === ancestor) break
    ancestor = parent
  }
  const realAncestor = await realpath(ancestor)
  const realTarget = path.join(realAncestor, path.relative(ancestor, resolved))
  const realHome = await realpath(homeDir).catch(() => homeDir)
  const allowedByExplicit = explicitAllowed !== '' && path.resolve(explicitAllowed) === resolved
  if (!allowedByExplicit && !isWithinDirectory(realTarget, realHome)) {
    throw new Error('configPath must be inside the current user home directory')
  }
  return resolved
}

export async function validateFeidexBinary(rawPath, options = {}) {
  const homeDir = path.resolve(options.homeDir || os.homedir())
  const trimmed = trimString(rawPath)
  if (!trimmed || trimmed.includes('\0') || !path.isAbsolute(trimmed)) {
    return ''
  }
  const resolved = path.resolve(trimmed)
  const base = path.basename(resolved)
  if (!/^feidex([.-][A-Za-z0-9._-]+)?$/.test(base)) {
    return ''
  }
  if (!(await isRegularExecutable(resolved))) {
    return ''
  }
  const realBin = await realpath(resolved)
  const realHome = await realpath(homeDir).catch(() => homeDir)
  const allowedRoots = [realHome, '/usr/local/bin', '/usr/bin']
  if (!allowedRoots.some((root) => isWithinDirectory(realBin, root))) {
    return ''
  }
  return realBin
}

export async function detectFeidexEnvironment(options = {}) {
  const homeDir = path.resolve(options.homeDir || os.homedir())
  const systemdUnitPath = path.join(homeDir, '.config', 'systemd', 'user', 'feidex.service')
  let systemdAvailable = false
  let unitInfo = { execPath: '', configPath: '', workingDirectory: '' }

  if (process.platform === 'linux' && (await pathExists(systemdUnitPath))) {
    systemdAvailable = true
    try {
      const content = await readFile(systemdUnitPath, 'utf8')
      unitInfo = parseSystemdUnit(content)
    } catch {
      // Ignore unreadable unit file; fall through to default paths.
    }
  }

  const configCandidates = [
    trimString(options.feidexConfigPath),
    trimString(process.env.FEIDEX_CONFIG),
    unitInfo.configPath,
    path.join(homeDir, 'feidex-daemon', 'config.toml'),
    path.join(homeDir, '.config', 'feidex', 'config.toml'),
  ].filter(Boolean)

  let configPath = ''
  let configExists = false
  for (const candidate of configCandidates) {
    if (await pathExists(candidate)) {
      configPath = path.resolve(candidate)
      configExists = true
      break
    }
  }
  if (!configPath) {
    configPath = path.resolve(configCandidates[0] || path.join(homeDir, 'feidex-daemon', 'config.toml'))
  }

  const binCandidates = [
    trimString(options.feidexBinPath),
    trimString(process.env.FEIDEX_BIN),
    unitInfo.execPath,
    path.join(homeDir, 'feidex-daemon', 'feidex-linux-amd64'),
    path.join(homeDir, 'feidex-daemon', 'feidex'),
    path.join(homeDir, 'feidex', 'bin', 'feidex'),
    '/usr/local/bin/feidex',
  ].filter(Boolean)

  let feidexBin = ''
  for (const candidate of binCandidates) {
    const validated = await validateFeidexBinary(candidate, { homeDir })
    if (validated) {
      feidexBin = validated
      break
    }
  }

  let frontends = []
  if (configExists) {
    try {
      const content = await readFile(configPath, 'utf8')
      frontends = summarizeConfigFrontends(content)
    } catch {
      frontends = []
    }
  }

  const existingIds = new Set(frontends.map((entry) => entry.id).filter(Boolean))
  let suggestedFrontendId = 'dsh'
  if (existingIds.has(suggestedFrontendId)) {
    let idx = 2
    while (existingIds.has(`dsh-${idx}`)) idx++
    suggestedFrontendId = `dsh-${idx}`
  }

  return {
    configPath,
    configExists,
    feidexBin,
    systemdAvailable,
    systemdUnit: systemdAvailable ? 'feidex.service' : '',
    frontends,
    suggestedFrontendId,
  }
}

/**
 * Direct fallback TOML updater when `feidex` binary is unavailable or older.
 * Updates an existing [[frontend]] with matching `id`, or appends a new [[frontend]] block.
 */
export function upsertFrontendInToml(tomlContent, { frontendId, domain, appId, appSecret }) {
  const lines = tomlContent ? tomlContent.split(/\r?\n/) : []
  const blockLines = [
    '[[frontend]]',
    `  id = ${tomlQuote(frontendId)}`,
    '  backend = "dsh"',
    `  app_id = ${tomlQuote(appId)}`,
    `  app_secret = ${tomlQuote(appSecret)}`,
    ...(domain && domain !== 'feishu' ? [`  domain = ${tomlQuote(domain)}`] : []),
  ]

  // Locate existing [[frontend]] blocks.
  const sections = []
  for (let i = 0; i < lines.length; i++) {
    const trimmed = lines[i].trim()
    if (trimmed.startsWith('[')) {
      sections.push({ start: i, header: trimmed })
    }
  }

  for (let s = 0; s < sections.length; s++) {
    if (sections[s].header !== '[[frontend]]') continue
    const start = sections[s].start
    const end = s + 1 < sections.length ? sections[s + 1].start : lines.length
    let matchedId = ''
    let existingEnd = end
    for (let i = start + 1; i < end; i++) {
      const match = lines[i].trim().match(/^id\s*=\s*"([^"]*)"/)
      if (match) {
        matchedId = match[1]
        break
      }
    }
    if (matchedId === frontendId) {
      // Preserve trailing blank lines cleanly.
      while (existingEnd > start + 1 && lines[existingEnd - 1].trim() === '') {
        existingEnd--
      }
      const next = [...lines.slice(0, start), ...blockLines, ...lines.slice(existingEnd)]
      return `${next.join('\n').replace(/\n+$/, '')}\n`
    }
  }

  const trimmedEnd = tomlContent.replace(/\s+$/, '')
  if (!trimmedEnd) {
    return `${blockLines.join('\n')}\n`
  }
  return `${trimmedEnd}\n\n${blockLines.join('\n')}\n`
}

async function writeTomlFallback(configPath, payload) {
  await mkdir(path.dirname(configPath), { recursive: true })
  let existing = ''
  if (await pathExists(configPath)) {
    existing = await readFile(configPath, 'utf8')
    const stamp = new Date().toISOString().replace(/[:.]/g, '-')
    await copyFile(configPath, `${configPath}.bak.${stamp}`)
  }
  const updated = upsertFrontendInToml(existing, payload)
  const tmpPath = `${configPath}.tmp.${randomBytes(6).toString('hex')}`
  await writeFile(tmpPath, updated, { mode: 0o600 })
  await chmod(tmpPath, 0o600)
  await rename(tmpPath, configPath)
}

export class FeishuOnboardingManager {
  constructor(options = {}) {
    this.feishuDomain = normalizeBaseUrl(options.feishuDomain, DEFAULT_FEISHU_ACCOUNTS_DOMAIN)
    this.larkDomain = normalizeBaseUrl(options.larkDomain, DEFAULT_LARK_ACCOUNTS_DOMAIN)
    this.fetchImpl = options.fetchImpl || globalThis.fetch
    this.execFileImpl = options.execFileImpl || execFileAsync
    this.homeDir = path.resolve(options.homeDir || os.homedir())
    this.socketPath = trimString(options.socketPath)
    this.feidexConfigPath = trimString(options.feidexConfigPath)
    this.feidexBinPath = trimString(options.feidexBinPath)
    this.now = options.now || (() => Date.now())
    this.sessions = new Map()
  }

  pruneSessions() {
    const now = this.now()
    for (const [id, session] of this.sessions.entries()) {
      if (session.status === 'pending' && now >= session.expiresAt) {
        session.status = 'expired'
        session.retainUntil = Math.min(session.retainUntil, now + 60_000)
      }
      if (now >= session.retainUntil) {
        session.appSecret = ''
        session.deviceCode = ''
        this.sessions.delete(id)
      }
    }
  }

  async getStatus(extra = {}) {
    this.pruneSessions()
    const env = await detectFeidexEnvironment({
      homeDir: this.homeDir,
      feidexConfigPath: this.feidexConfigPath,
      feidexBinPath: this.feidexBinPath,
    })
    return {
      ok: true,
      bridge: {
        socketPath: this.socketPath,
        running: Boolean(extra.bridgeRunning),
        clientCount: Number.isInteger(extra.clientCount) ? extra.clientCount : 0,
      },
      feidex: env,
    }
  }

  async startRegistration(options = {}) {
    this.pruneSessions()
    if (this.sessions.size >= MAX_ACTIVE_SESSIONS) {
      // Drop the oldest session to avoid unbounded memory usage.
      const oldestKey = this.sessions.keys().next().value
      if (oldestKey) this.sessions.delete(oldestKey)
    }

    const { status, data } = await postRegistrationForm(this.fetchImpl, this.feishuDomain, {
      action: 'begin',
      archetype: 'PersonalAgent',
      auth_method: 'client_secret',
      request_user_info: 'open_id',
    })
    if (status < 200 || status >= 300) {
      throw new Error(data?.error_description || data?.error || `Feishu registration begin failed (HTTP ${status})`)
    }
    const deviceCode = trimString(data?.device_code)
    const verificationUri = trimString(data?.verification_uri_complete)
    if (!deviceCode || !verificationUri) {
      throw new Error(data?.error_description || data?.error || 'Feishu registration response missing QR URL or device code')
    }

    const expireIn = Number.isFinite(Number(data?.expire_in)) && Number(data.expire_in) > 0
      ? Math.min(Number(data.expire_in), 900)
      : DEFAULT_EXPIRE_SECONDS
    const intervalSeconds = Number.isFinite(Number(data?.interval)) && Number(data.interval) > 0
      ? Math.max(2, Math.min(Number(data.interval), 30))
      : DEFAULT_POLL_INTERVAL_SECONDS

    const qrUrl = buildQRCodeURL(verificationUri, options)
    const qr = encodeQRCode(qrUrl)
    const now = this.now()
    const sessionId = randomBytes(24).toString('base64url')

    const session = {
      sessionId,
      deviceCode,
      currentDomain: this.feishuDomain,
      switchedDomain: false,
      qrUrl,
      qr: {
        version: qr.version,
        size: qr.size,
        viewBoxSize: qr.viewBoxSize,
        path: qr.path,
      },
      status: 'pending',
      intervalSeconds,
      createdAt: now,
      expiresAt: now + expireIn * 1000,
      retainUntil: now + expireIn * 1000 + COMPLETED_RETENTION_MS,
      lastPolledAt: 0,
      appId: '',
      appSecret: '',
      domain: 'feishu',
      userOpenId: '',
      error: '',
      applied: null,
    }
    this.sessions.set(sessionId, session)
    return this.publicView(session)
  }

  async pollRegistration(sessionId) {
    this.pruneSessions()
    const session = this.sessions.get(trimString(sessionId))
    if (!session) {
      const err = new Error('Registration session not found or expired')
      err.statusCode = 404
      throw err
    }

    if (session.status !== 'pending') {
      return this.publicView(session)
    }

    const now = this.now()
    if (now >= session.expiresAt) {
      session.status = 'expired'
      return this.publicView(session)
    }

    // Throttle upstream polls so duplicate client timers do not spam Feishu.
    if (session.lastPolledAt > 0 && now - session.lastPolledAt < 1000) {
      return this.publicView(session)
    }
    session.lastPolledAt = now

    for (let attempt = 0; attempt < 2; attempt++) {
      const { data } = await postRegistrationForm(this.fetchImpl, session.currentDomain, {
        action: 'poll',
        device_code: session.deviceCode,
      })

      const tenantBrand = trimString(data?.user_info?.tenant_brand).toLowerCase()
      if (tenantBrand === 'lark' && !session.switchedDomain) {
        session.currentDomain = this.larkDomain
        session.switchedDomain = true
        session.domain = 'lark'
        continue
      }

      const clientId = trimString(data?.client_id)
      const clientSecret = trimString(data?.client_secret)
      if (clientId && clientSecret) {
        session.status = 'completed'
        session.appId = clientId
        session.appSecret = clientSecret
        session.domain = session.switchedDomain || tenantBrand === 'lark' ? 'lark' : 'feishu'
        session.userOpenId = trimString(data?.user_info?.open_id)
        session.deviceCode = ''
        session.retainUntil = this.now() + COMPLETED_RETENTION_MS
        return this.publicView(session)
      }

      const code = trimString(data?.error)
      const desc = trimString(data?.error_description)
      if (code === '' || code === 'authorization_pending') {
        return this.publicView(session)
      }
      if (code === 'slow_down') {
        session.intervalSeconds = Math.min(session.intervalSeconds + 5, 30)
        return this.publicView(session)
      }
      if (code === 'access_denied') {
        session.status = 'denied'
        session.error = desc || '用户在飞书端取消了授权'
        session.deviceCode = ''
        return this.publicView(session)
      }
      if (code === 'expired_token') {
        session.status = 'expired'
        session.error = desc || '二维码已过期，请重新生成'
        session.deviceCode = ''
        return this.publicView(session)
      }

      session.status = 'error'
      session.error = desc || code || '飞书扫码注册失败'
      session.deviceCode = ''
      return this.publicView(session)
    }

    return this.publicView(session)
  }

  revealSecret(sessionId) {
    this.pruneSessions()
    const session = this.sessions.get(trimString(sessionId))
    if (!session || session.status !== 'completed' || !session.appSecret) {
      const err = new Error('Completed registration session not found')
      err.statusCode = 404
      throw err
    }
    return {
      ok: true,
      sessionId: session.sessionId,
      appId: session.appId,
      appSecret: session.appSecret,
      domain: session.domain,
      configSnippet: formatFrontendSnippet({
        frontendId: session.applied?.frontendId || 'dsh',
        domain: session.domain,
        appId: session.appId,
        appSecret: session.appSecret,
        socketPath: this.socketPath,
      }),
    }
  }

  clearRegistration(sessionId) {
    const id = trimString(sessionId)
    const session = this.sessions.get(id)
    if (session) {
      session.appSecret = ''
      session.deviceCode = ''
      this.sessions.delete(id)
    }
    return { ok: true }
  }

  async applyToFeidexConfig({ sessionId, frontendId = 'dsh', configPath = '', restartService = false }) {
    this.pruneSessions()
    const session = this.sessions.get(trimString(sessionId))
    if (!session || session.status !== 'completed' || !session.appId || !session.appSecret) {
      const err = new Error('No completed Feishu registration session available')
      err.statusCode = 404
      throw err
    }

    const cleanFrontendId = trimString(frontendId) || 'dsh'
    if (!FRONTEND_ID_RE.test(cleanFrontendId)) {
      const err = new Error('frontendId 仅允许字母、数字、点、下划线和短横线（1-64 字符）')
      err.statusCode = 400
      throw err
    }
    if (!ALLOWED_DOMAINS.has(session.domain)) {
      const err = new Error(`Unsupported Feishu domain: ${session.domain}`)
      err.statusCode = 400
      throw err
    }

    const env = await detectFeidexEnvironment({
      homeDir: this.homeDir,
      feidexConfigPath: this.feidexConfigPath,
      feidexBinPath: this.feidexBinPath,
    })

    const targetConfigPath = await validateConfigPath(configPath || env.configPath, {
      homeDir: this.homeDir,
      allowedConfigPath: this.feidexConfigPath || env.configPath,
    })

    let method = 'direct-toml'
    if (env.feidexBin) {
      const args = [
        'feishu',
        'bind',
        '--config',
        targetConfigPath,
        '--frontend-id',
        cleanFrontendId,
        '--backend',
        'dsh',
        '--domain',
        session.domain,
        '--app-id',
        session.appId,
      ]
      try {
        await this.execFileImpl(env.feidexBin, args, {
          env: {
            ...process.env,
            FEIDEX_SETUP_APP_SECRET: session.appSecret,
          },
          timeout: 20_000,
        })
        method = 'feidex-cli'
      } catch (cliError) {
        const stderr = String(cliError?.stderr || cliError?.message || '')
        if (stderr.includes('bind mode requires --app or --app-id/--app-secret')) {
          // Older feidex binary without FEIDEX_SETUP_APP_SECRET support: fall back to direct atomic TOML writer.
          await writeTomlFallback(targetConfigPath, {
            frontendId: cleanFrontendId,
            domain: session.domain,
            appId: session.appId,
            appSecret: session.appSecret,
          })
          method = 'direct-toml'
        } else {
          throw new Error(`写入 feidex 配置失败: ${stderr.trim() || 'feidex feishu bind exited with error'}`)
        }
      }
    } else {
      await writeTomlFallback(targetConfigPath, {
        frontendId: cleanFrontendId,
        domain: session.domain,
        appId: session.appId,
        appSecret: session.appSecret,
      })
    }

    let restarted = false
    let restartWarning = ''
    if (restartService) {
      if (!env.systemdAvailable) {
        restartWarning = '未检测到用户级 systemd 服务 feidex.service，请手动重启 feidex。'
      } else {
        try {
          await this.execFileImpl('systemctl', ['--user', 'restart', 'feidex.service'], {
            timeout: 15_000,
          })
          restarted = true
        } catch (restartError) {
          restartWarning = `配置已写入，但重启 feidex.service 失败: ${trimString(restartError?.stderr || restartError?.message) || 'unknown error'}`
        }
      }
    }

    session.applied = {
      configPath: targetConfigPath,
      frontendId: cleanFrontendId,
      method,
      restarted,
      restartWarning,
      appliedAt: this.now(),
    }

    return {
      ok: true,
      applied: session.applied,
      session: this.publicView(session),
    }
  }

  publicView(session) {
    return {
      ok: true,
      sessionId: session.sessionId,
      status: session.status,
      qrUrl: session.qrUrl,
      qr: session.qr,
      intervalSeconds: session.intervalSeconds,
      expiresAt: session.expiresAt,
      domain: session.domain,
      appId: session.appId,
      appSecretMasked: maskSecret(session.appSecret),
      hasSecret: Boolean(session.appSecret),
      userOpenId: session.userOpenId,
      configSnippetMasked: session.appId
        ? formatFrontendSnippet({
            frontendId: session.applied?.frontendId || 'dsh',
            domain: session.domain,
            appId: session.appId,
            appSecret: maskSecret(session.appSecret),
            socketPath: this.socketPath,
          })
        : '',
      error: session.error,
      applied: session.applied,
    }
  }
}
