const MAX_BODY_BYTES = 8192
const WILDCARD_BIND_HOSTS = new Set(['0.0.0.0', '::', '[::]'])

export const ROUTE_PATHS = Object.freeze({
  status: '/dsh-feidex-bridge/status',
  registerStart: '/dsh-feidex-bridge/feishu/register/start',
  registerPoll: '/dsh-feidex-bridge/feishu/register/poll',
  registerReveal: '/dsh-feidex-bridge/feishu/register/reveal',
  registerApply: '/dsh-feidex-bridge/feishu/register/apply',
  registerClear: '/dsh-feidex-bridge/feishu/register/clear',
})

function sendJson(response, status, payload, extraHeaders = {}) {
  response.writeHead(status, {
    'content-type': 'application/json; charset=utf-8',
    'cache-control': 'no-store',
    'x-content-type-options': 'nosniff',
    'x-frame-options': 'DENY',
    'content-security-policy': "default-src 'none'; frame-ancestors 'none'",
    ...extraHeaders,
  })
  response.end(JSON.stringify(payload))
}

function parseAuthority(value) {
  if (typeof value !== 'string' || !value.trim()) return null
  try {
    const parsed = new URL(`http://${value}`)
    const canonical = parsed.port === '' ? parsed.hostname : `${parsed.hostname}:${parsed.port}`
    return canonical === value.toLowerCase() ? parsed : null
  } catch {
    return null
  }
}

function isLoopbackHost(hostname) {
  return hostname === 'localhost' || hostname === '127.0.0.1' || hostname === '[::1]' || hostname === '::1'
}

function loopbackAuthority(authority) {
  const parsed = parseAuthority(authority)
  return parsed !== null && isLoopbackHost(parsed.hostname)
}

function trustedAuthority(authority, trustedHosts) {
  const parsed = parseAuthority(authority)
  if (parsed === null) return false
  for (const entry of trustedHosts) {
    if (typeof entry !== 'string' || !entry.trim()) continue
    const trusted = parseAuthority(entry.trim())
    if (trusted === null) continue
    if (trusted.hostname !== parsed.hostname) continue
    if (trusted.port === '' || trusted.port === parsed.port) return true
  }
  return false
}

function resolveTrustedHosts(ctx) {
  const hosts = []
  const connection = ctx?.get?.('connection')
  if (Array.isArray(connection?.trustedHosts)) {
    for (const item of connection.trustedHosts) {
      if (typeof item === 'string' && item.trim() && !hosts.includes(item.trim())) {
        hosts.push(item.trim())
      }
    }
  }
  const bindHost = ctx?.get?.('webServer')?.config?.host
  if (typeof bindHost === 'string' && bindHost.trim() && !WILDCARD_BIND_HOSTS.has(bindHost.trim())) {
    const zoneIdx = bindHost.indexOf('%')
    const address = (zoneIdx === -1 ? bindHost : bindHost.slice(0, zoneIdx)).trim()
    const normalized = address.includes(':') && !address.startsWith('[') ? `[${address}]` : address
    if (!hosts.includes(normalized)) hosts.push(normalized)
  }
  return hosts
}

export function isSameOriginRequest(request, trustedHosts = []) {
  const host = request?.headers?.host
  if (host !== undefined && !loopbackAuthority(host) && !trustedAuthority(host, trustedHosts)) {
    return false
  }
  if (request?.headers?.['sec-fetch-site'] === 'cross-site') {
    return false
  }
  const origin = request?.headers?.origin
  if (origin === undefined) {
    return true
  }
  try {
    const originUrl = new URL(origin)
    if (originUrl.host === host) return true
    if (originUrl.port === '' && host !== undefined && loopbackAuthority(host)) {
      const hostUrl = parseAuthority(host)
      return hostUrl !== null && originUrl.hostname === hostUrl.hostname
    }
    return false
  } catch {
    return false
  }
}

function checkHostGate(ctx, request, response) {
  const connection = ctx?.get?.('connection')
  const gate = connection?.requestRejection
  if (typeof gate !== 'function') return false
  let status
  try {
    status = gate.call(connection, request)
  } catch {
    // Fail closed if the host authentication gate throws.
    status = 403
  }
  if (status === undefined) return false
  sendJson(response, status, {
    ok: false,
    error: status === 401
      ? '需要先登录 DSH：请重新打开 dsh web 启动时打印的链接。'
      : '请求未通过 DSH 安全校验，已拒绝。',
  })
  return true
}

async function readJsonBody(request, maxBytes = MAX_BODY_BYTES) {
  const chunks = []
  let total = 0
  for await (const chunk of request) {
    const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk)
    total += buf.length
    if (total > maxBytes) {
      const err = new Error('Request body too large')
      err.statusCode = 413
      throw err
    }
    chunks.push(buf)
  }
  const raw = Buffer.concat(chunks).toString('utf8').trim()
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
      const err = new Error('Request body must be a JSON object')
      err.statusCode = 400
      throw err
    }
    return parsed
  } catch (error) {
    if (error?.statusCode) throw error
    const err = new Error('Invalid JSON request body')
    err.statusCode = 400
    throw err
  }
}

class SlidingWindowRateLimiter {
  constructor(maxRequests, windowMs) {
    this.maxRequests = maxRequests
    this.windowMs = windowMs
    this.timestamps = []
  }

  allow(now = Date.now()) {
    const cutoff = now - this.windowMs
    while (this.timestamps.length > 0 && this.timestamps[0] <= cutoff) {
      this.timestamps.shift()
    }
    if (this.timestamps.length >= this.maxRequests) {
      return false
    }
    this.timestamps.push(now)
    return true
  }
}

/**
 * Mount same-origin, DSH-authenticated HTTP endpoints for Feishu QR bot onboarding.
 */
export function mountFeishuWebRoutes(ctx, webServer, { bridge, onboarding }) {
  if (!webServer || typeof webServer.register !== 'function') {
    return () => {}
  }

  const startLimiter = new SlidingWindowRateLimiter(20, 5 * 60_000)
  const generalLimiter = new SlidingWindowRateLimiter(180, 60_000)

  const handle = (method, limiter, fn) => (request, response) => {
    void (async () => {
      if (request.method !== method) {
        sendJson(response, 405, { ok: false, error: `Method ${request.method || 'UNKNOWN'} not allowed` }, { allow: method })
        return
      }
      if (checkHostGate(ctx, request, response)) {
        return
      }
      const trustedHosts = resolveTrustedHosts(ctx)
      if (!isSameOriginRequest(request, trustedHosts)) {
        sendJson(response, 403, { ok: false, error: 'Cross-origin or untrusted host request refused' })
        return
      }
      if (method === 'POST') {
        const contentType = String(request.headers?.['content-type'] || '').toLowerCase()
        if (contentType && !contentType.includes('application/json')) {
          sendJson(response, 415, { ok: false, error: 'Content-Type must be application/json' })
          return
        }
      }
      if (!limiter.allow()) {
        sendJson(response, 429, { ok: false, error: '请求过于频繁，请稍后再试' })
        return
      }
      const body = method === 'POST' ? await readJsonBody(request) : {}
      const payload = await fn(body)
      sendJson(response, 200, payload)
    })().catch((error) => {
      const status = Number.isInteger(error?.statusCode) && error.statusCode >= 400 && error.statusCode < 600
        ? error.statusCode
        : 500
      const message = error instanceof Error ? error.message : String(error)
      ctx?.get?.('logger')?.warn?.(`feidex-bridge: web route error (${status}): ${message}`)
      sendJson(response, status, {
        ok: false,
        error: status >= 500 ? (message || 'Internal bridge error') : message,
      })
    })
  }

  const disposers = [
    webServer.register({
      kind: 'exact',
      path: ROUTE_PATHS.status,
      handler: handle('GET', generalLimiter, () =>
        onboarding.getStatus({
          bridgeRunning: Boolean(bridge?.server),
          clientCount: bridge?.clients?.size || 0,
        }),
      ),
    }),
    webServer.register({
      kind: 'exact',
      path: ROUTE_PATHS.registerStart,
      handler: handle('POST', startLimiter, (body) =>
        onboarding.startRegistration({
          appName: body.appName,
          appDesc: body.appDesc,
        }),
      ),
    }),
    webServer.register({
      kind: 'exact',
      path: ROUTE_PATHS.registerPoll,
      handler: handle('POST', generalLimiter, (body) => onboarding.pollRegistration(body.sessionId)),
    }),
    webServer.register({
      kind: 'exact',
      path: ROUTE_PATHS.registerReveal,
      handler: handle('POST', generalLimiter, (body) => onboarding.revealSecret(body.sessionId)),
    }),
    webServer.register({
      kind: 'exact',
      path: ROUTE_PATHS.registerApply,
      handler: handle('POST', generalLimiter, (body) =>
        onboarding.applyToFeidexConfig({
          sessionId: body.sessionId,
          frontendId: body.frontendId,
          configPath: body.configPath,
          restartService: Boolean(body.restartService),
        }),
      ),
    }),
    webServer.register({
      kind: 'exact',
      path: ROUTE_PATHS.registerClear,
      handler: handle('POST', generalLimiter, (body) => onboarding.clearRegistration(body.sessionId)),
    }),
  ]

  return () => {
    for (const dispose of disposers) {
      if (typeof dispose === 'function') {
        try {
          dispose()
        } catch {
          // ignore cleanup errors
        }
      }
    }
  }
}
