import { randomUUID } from 'node:crypto'
import { chmod, mkdir, rm } from 'node:fs/promises'
import net from 'node:net'
import { homedir } from 'node:os'
import { dirname, join, resolve } from 'node:path'

import {
  ToolCallIndex,
  findToolCall,
  readObservationEvents,
  readSessionEvents,
  turnPosition,
} from './session-events.mjs'

export const BRIDGE_PROTOCOL_VERSION = 1
export const BRIDGE_VERSION = '0.1.0'

const MAX_LINE_BYTES = 32 * 1024 * 1024

export function resolveSocketPath(configured) {
  if (typeof configured === 'string' && configured.trim() !== '') {
    return expandHome(configured.trim())
  }
  const envSock = process.env.DSH_FEIDEX_BRIDGE_SOCKET
  if (typeof envSock === 'string' && envSock.trim() !== '') {
    return expandHome(envSock.trim())
  }
  const dshHome = process.env.DSH_HOME && process.env.DSH_HOME.trim() !== ''
    ? expandHome(process.env.DSH_HOME.trim())
    : join(homedir(), '.dsh')
  return join(dshHome, 'feidex-bridge.sock')
}

function expandHome(p) {
  if (p === '~') return homedir()
  if (p.startsWith('~/')) return join(homedir(), p.slice(2))
  return p
}

class RpcError extends Error {
  constructor(code, message, data) {
    super(message)
    this.code = code
    this.data = data
  }
}

function toRpcError(error) {
  if (error instanceof RpcError) {
    return {
      code: error.code,
      message: error.message,
      ...(error.data === undefined ? {} : { data: error.data }),
    }
  }
  const code = typeof error?.code === 'string' ? error.code : undefined
  const message = error instanceof Error ? error.message : String(error)
  return {
    code: -32000,
    message,
    ...(code === undefined ? {} : { data: { dshCode: code } }),
  }
}

function normalizePath(p) {
  if (typeof p !== 'string' || p.trim() === '') return ''
  return resolve(p.trim())
}

function isUserQuestionNoProvider(error) {
  return Boolean(error && typeof error === 'object' && error.code === 'NO_PROVIDER')
}

function extractSessionEventWire(sessionId, event) {
  return {
    sessionId,
    seq: Number(event.seq),
    time: Number(event.time ?? Date.now()),
    type: String(event.type),
    data: event.data ?? null,
    ...(event.ignorable ? { ignorable: true } : {}),
    ...(event.surfaceOp === undefined ? {} : { surfaceOp: event.surfaceOp }),
  }
}

/**
 * Whether this DSH Host exposes a model catalog. DSH 0.3 moved the catalog off
 * the Session Remote (`sessionController.modelCatalog`) onto the `models`
 * namespace owned by the `modelController` service, so one plugin build probes
 * both and works on either Host line.
 */
function hasModelCatalogSource(ctx) {
  const modelController = ctx.get?.('modelController')
  if (modelController && typeof modelController.catalog === 'function') return true
  return typeof ctx.sessionController?.modelCatalog === 'function'
}

function normalizeProjections(raw) {
  if (!raw || typeof raw !== 'object') return {}
  const values = raw.values && typeof raw.values === 'object' ? raw.values : raw
  return {
    title: typeof values.title === 'string' ? values.title : null,
    workingDirectory: typeof values.workingDirectory === 'string' ? values.workingDirectory : undefined,
    agentPreset: typeof values.agentPreset === 'string' ? values.agentPreset : undefined,
    modelSelection: values.modelSelection ?? null,
    permissions: values.permissions ?? null,
    plan: values.plan ?? null,
    goal: values.goal ?? null,
    tokenUsage: values.tokenUsage ?? null,
    contextPressure: values.contextPressure ?? null,
    userQuestions: values.userQuestions ?? null,
    sessionStats: values.sessionStats ?? null,
    sessionListMetadata: values.sessionListMetadata ?? null,
  }
}

class ClientConnection {
  constructor(id, socket, bridge) {
    this.id = id
    this.socket = socket
    this.bridge = bridge
    this.subscriptions = new Set()
    this.replaying = new Map() // sessionId -> array of buffered events
    this.buffer = Buffer.alloc(0)
    this.closed = false
    this.inFlightControllers = new Set()

    socket.on('data', (chunk) => { this.onData(chunk) })
    socket.on('close', () => { this.onClose() })
    socket.on('error', () => { this.onClose() })
  }

  send(payload) {
    if (this.closed || this.socket.destroyed) return
    try {
      this.socket.write(`${JSON.stringify(payload)}\n`)
    } catch {
      this.close()
    }
  }

  notify(method, params) {
    this.send({ jsonrpc: '2.0', method, params })
  }

  close() {
    if (this.closed) return
    this.closed = true
    for (const controller of this.inFlightControllers) {
      controller.abort(new Error('bridge client disconnected'))
    }
    this.inFlightControllers.clear()
    this.subscriptions.clear()
    this.replaying.clear()
    try {
      this.socket.destroy()
    } catch {}
    this.bridge.onClientDisconnected(this)
  }

  onClose() {
    this.close()
  }

  onData(chunk) {
    if (this.closed) return
    this.buffer = Buffer.concat([this.buffer, chunk])
    while (true) {
      const nl = this.buffer.indexOf(0x0a)
      if (nl === -1) {
        if (this.buffer.length > MAX_LINE_BYTES) {
          this.close()
        }
        return
      }
      const lineBuf = this.buffer.subarray(0, nl)
      this.buffer = this.buffer.subarray(nl + 1)
      const line = lineBuf.toString('utf8').trim()
      if (line === '') continue
      this.handleLine(line)
    }
  }

  handleLine(line) {
    let message
    try {
      message = JSON.parse(line)
    } catch {
      this.send({
        jsonrpc: '2.0',
        id: null,
        error: { code: -32700, message: 'Parse error' },
      })
      return
    }
    if (!message || typeof message !== 'object' || Array.isArray(message)) {
      this.send({
        jsonrpc: '2.0',
        id: null,
        error: { code: -32600, message: 'Invalid Request' },
      })
      return
    }
    const { id, method, params } = message
    if (typeof method !== 'string' || method === '') {
      if (id !== undefined) {
        this.send({
          jsonrpc: '2.0',
          id,
          error: { code: -32600, message: 'Invalid Request: missing method' },
        })
      }
      return
    }
    const controller = new AbortController()
    this.inFlightControllers.add(controller)
    void this.bridge.dispatch(this, method, params ?? {}, controller.signal).then(
      (result) => {
        this.inFlightControllers.delete(controller)
        if (id !== undefined) {
          this.send({ jsonrpc: '2.0', id, result: result ?? {} })
        }
      },
      (error) => {
        this.inFlightControllers.delete(controller)
        if (id !== undefined) {
          this.send({ jsonrpc: '2.0', id, error: toRpcError(error) })
        }
      },
    )
  }
}

export class FeidexBridge {
  constructor(ctx, options = {}) {
    this.ctx = ctx
    this.socketPath = resolveSocketPath(options.socketPath)
    this.server = null
    this.clients = new Set()
    this.pendingInteractions = new Map() // requestId -> entry
    this.toolCalls = new ToolCallIndex()
    this.disposers = []
    this.closed = false
  }

  async start() {
    if (this.closed) return
    this.installCordisListeners()

    await mkdir(dirname(this.socketPath), { recursive: true })
    try {
      await rm(this.socketPath, { force: true })
    } catch {}

    await new Promise((resolveListen, rejectListen) => {
      const server = net.createServer((socket) => {
        const client = new ClientConnection(`client-${randomUUID()}`, socket, this)
        this.clients.add(client)
      })
      this.server = server
      server.once('error', rejectListen)
      server.listen(this.socketPath, () => {
        server.off('error', rejectListen)
        resolveListen()
      })
    })
    try {
      await chmod(this.socketPath, 0o600)
    } catch {}
    this.ctx.get('logger')?.info?.(`feidex-bridge: listening on ${this.socketPath}`)
  }

  async close() {
    if (this.closed) return
    this.closed = true
    this.toolCalls.clear()
    for (const dispose of this.disposers) {
      try { dispose() } catch {}
    }
    this.disposers.length = 0

    for (const [, entry] of this.pendingInteractions) {
      entry.cancel('bridge_closed')
    }
    this.pendingInteractions.clear()

    for (const client of [...this.clients]) {
      client.close()
    }
    this.clients.clear()

    if (this.server) {
      await new Promise((resolveClose) => {
        this.server.close(() => resolveClose())
      })
      this.server = null
    }
    try {
      await rm(this.socketPath, { force: true })
    } catch {}
  }

  installCordisListeners() {
    const ctx = this.ctx

    this.disposers.push(ctx.on('session/event', (session, event) => {
      const sessionId = String(session.id)
      this.toolCalls.record(sessionId, event)
      const wire = extractSessionEventWire(sessionId, event)
      for (const client of this.clients) {
        if (!client.subscriptions.has(sessionId)) continue
        const replayBuffer = client.replaying.get(sessionId)
        if (replayBuffer !== undefined) {
          replayBuffer.push(wire)
        } else {
          client.notify('session/event', wire)
        }
      }
    }))

    this.disposers.push(ctx.on('agent/status', ({ agent, status }) => {
      const sessionId = String(agent.id)
      const openTurn = this.currentOpenTurn(agent.session)
      this.broadcastToSession(sessionId, 'session/status', {
        sessionId,
        running: status === 'running',
        openTurn,
        cursor: Number(agent.session.seq) - 1,
      })
    }))

    this.disposers.push(ctx.on('agent/error', ({ agent, turn, step, error }) => {
      const sessionId = String(agent.id)
      const message = error instanceof Error ? error.message : String(error)
      this.broadcastToSession(sessionId, 'session/error', {
        sessionId,
        turn: typeof turn === 'number' ? turn : 0,
        step: typeof step === 'number' ? step : 0,
        message,
      })
    }))

    this.disposers.push(ctx.on('goal/activation-changed', (payload) => {
      if (!payload?.sessionId) return
      const sessionId = String(payload.sessionId)
      const agent = ctx.agents.get(sessionId)
      const goal = agent && ctx.get('goals') ? safeCall(() => ctx.goals.get(agent)) : undefined
      this.broadcastToSession(sessionId, 'goal/changed', {
        sessionId,
        goal: goal ?? null,
      })
    }))

    this.disposers.push(ctx.on('approval/request', (request, next) => {
      return this.handleApprovalWaterfall(request, next)
    }, { prepend: true }))

    this.disposers.push(ctx.on('user-questions/request', (request, next) => {
      return this.handleUserQuestionWaterfall(request, next)
    }, { prepend: true }))
  }

  subscribedClientsFor(sessionId) {
    const matched = []
    for (const client of this.clients) {
      if (!client.closed && client.subscriptions.has(sessionId)) {
        matched.push(client)
      }
    }
    return matched
  }

  broadcastToSession(sessionId, method, params) {
    for (const client of this.subscribedClientsFor(sessionId)) {
      client.notify(method, params)
    }
  }

  onClientDisconnected(client) {
    this.clients.delete(client)
    for (const [, entry] of this.pendingInteractions) {
      entry.onClientGone(client.id)
    }
  }

  async handleApprovalWaterfall(request, next) {
    const sessionId = String(request.agent.id)
    const subscribers = this.subscribedClientsFor(sessionId)
    if (subscribers.length === 0) {
      return next()
    }

    const requestId = `approval-${randomUUID()}`
    const toolCall = await this.resolveToolCall(sessionId, request)
    if (this.closed || request.signal?.aborted) {
      // The bridge closed or the caller withdrew the request while the
      // tool-call read was in flight; settle as cancelled instead of leaking
      // an unsettled promise.
      return 'cancelled'
    }
    const activeSubscribers = this.subscribedClientsFor(sessionId)
    if (activeSubscribers.length === 0) {
      return next()
    }
    const openTurn = this.currentOpenTurn(request.agent.session)
    const payload = {
      requestId,
      sessionId,
      kind: 'approval',
      turn: toolCall?.turn ?? openTurn,
      toolName: request.toolName,
      callId: request.callId ?? '',
      reason: request.reason ?? '',
      toolArguments: toolCall?.arguments ?? '',
    }

    return new Promise((resolveOutcome) => {
      let settled = false
      let webReturnedUnavailable = false

      const finish = (outcome, source) => {
        if (settled) return
        settled = true
        this.pendingInteractions.delete(requestId)
        if (request.signal) {
          request.signal.removeEventListener('abort', onAbort)
        }
        this.broadcastToSession(sessionId, 'interaction/resolved', {
          requestId,
          sessionId,
          kind: 'approval',
          source,
          outcome,
        })
        resolveOutcome(outcome)
      }

      const onAbort = () => finish('cancelled', 'cancelled')
      if (request.signal) {
        if (request.signal.aborted) {
          finish('cancelled', 'cancelled')
          return
        }
        request.signal.addEventListener('abort', onAbort, { once: true })
      }

      const entry = {
        requestId,
        sessionId,
        kind: 'approval',
        payload,
        reply: (params) => {
          const outcome = params?.outcome
          if (outcome !== 'allowed-once' && outcome !== 'rejected' && outcome !== 'cancelled') {
            throw new RpcError(-32602, `invalid approval outcome: ${String(outcome)}`)
          }
          finish(outcome, 'bridge')
          return { accepted: true, outcome }
        },
        cancel: () => finish('cancelled', 'cancelled'),
        onClientGone: () => {
          if (settled) return
          if (this.subscribedClientsFor(sessionId).length === 0 && webReturnedUnavailable) {
            finish('unavailable', 'disconnected')
          }
        },
      }
      this.pendingInteractions.set(requestId, entry)

      for (const client of activeSubscribers) {
        client.notify('interaction/request', payload)
      }

      void Promise.resolve().then(() => next()).then(
        (webOutcome) => {
          if (settled) return
          if (webOutcome === 'unavailable') {
            webReturnedUnavailable = true
            if (this.subscribedClientsFor(sessionId).length === 0) {
              finish('unavailable', 'disconnected')
            }
            return
          }
          finish(webOutcome, 'web')
        },
        () => {
          if (settled) return
          webReturnedUnavailable = true
          if (this.subscribedClientsFor(sessionId).length === 0) {
            finish('unavailable', 'disconnected')
          }
        },
      )
    })
  }

  handleUserQuestionWaterfall(request, next) {
    const agent = request.agent
    if (!agent) return next()
    const sessionId = String(agent.id)
    const subscribers = this.subscribedClientsFor(sessionId)
    if (subscribers.length === 0) {
      return next()
    }

    const requestId = `question-${randomUUID()}`
    const openTurn = this.currentOpenTurn(agent.session)
    const payload = {
      requestId,
      sessionId,
      kind: 'user_question',
      turn: openTurn,
      callId: request.wait?.callId ?? '',
      timed: Boolean(request.wait?.timed),
      questions: request.questions ?? [],
    }

    return new Promise((resolveAnswer, rejectAnswer) => {
      let settled = false
      let webNoProviderError = null

      const finishResolve = (answer, source) => {
        if (settled) return
        settled = true
        this.pendingInteractions.delete(requestId)
        if (request.signal) {
          request.signal.removeEventListener('abort', onAbort)
        }
        this.broadcastToSession(sessionId, 'interaction/resolved', {
          requestId,
          sessionId,
          kind: 'user_question',
          source,
          outcome: 'answered',
        })
        resolveAnswer(answer)
      }

      const finishReject = (error, source) => {
        if (settled) return
        settled = true
        this.pendingInteractions.delete(requestId)
        if (request.signal) {
          request.signal.removeEventListener('abort', onAbort)
        }
        this.broadcastToSession(sessionId, 'interaction/resolved', {
          requestId,
          sessionId,
          kind: 'user_question',
          source,
          outcome: 'cancelled',
        })
        rejectAnswer(error)
      }

      const onAbort = () => {
        const reason = request.signal?.reason
        const err = reason instanceof Error ? reason : new Error('user question aborted')
        finishReject(err, 'cancelled')
      }
      if (request.signal) {
        if (request.signal.aborted) {
          onAbort()
          return
        }
        request.signal.addEventListener('abort', onAbort, { once: true })
      }

      const entry = {
        requestId,
        sessionId,
        kind: 'user_question',
        payload,
        reply: (params) => {
          if (params?.cancelled) {
            const err = new Error('user cancelled question')
            err.code = 'ASK_CANCELLED'
            finishReject(err, 'bridge')
            return { accepted: true, outcome: 'cancelled' }
          }
          const answers = Array.isArray(params?.answers) ? params.answers : null
          if (answers === null) {
            throw new RpcError(-32602, 'user_question reply requires answers array')
          }
          finishResolve({ answers }, 'bridge')
          return { accepted: true, outcome: 'answered' }
        },
        cancel: () => finishReject(new Error('bridge closed'), 'cancelled'),
        onClientGone: () => {
          if (settled) return
          if (this.subscribedClientsFor(sessionId).length === 0 && webNoProviderError !== null) {
            finishReject(webNoProviderError, 'disconnected')
          }
        },
      }
      this.pendingInteractions.set(requestId, entry)

      for (const client of subscribers) {
        client.notify('interaction/request', payload)
      }

      void Promise.resolve().then(() => next()).then(
        (webAnswer) => {
          if (settled) return
          finishResolve(webAnswer, 'web')
        },
        (error) => {
          if (settled) return
          if (isUserQuestionNoProvider(error)) {
            webNoProviderError = error
            if (this.subscribedClientsFor(sessionId).length === 0) {
              finishReject(error, 'disconnected')
            }
            return
          }
          finishReject(error, 'web')
        },
      )
    })
  }

  currentOpenTurn(session) {
    if (!session) return 0
    return turnPosition(this.ctx, session).openTurn
  }

  /**
   * Resolve the tool call one approval refers to.
   *
   * The live event stream fills the cache as calls are appended, so the common
   * path answers from memory. A call recorded before this bridge started needs
   * one history read bounded to the open turn, never a full-log scan.
   * @param sessionId - Session that asked for approval.
   * @param request - approval request carrying the tool call identity.
   * @returns the tool name, arguments, and position, or undefined when unknown.
   */
  async resolveToolCall(sessionId, request) {
    const callId = typeof request.callId === 'string' ? request.callId : ''
    const cached = this.toolCalls.get(sessionId, callId)
    if (cached) return cached
    const session = request.agent?.session
    if (!session || callId === '') return undefined
    const { openTurnStartSeq } = turnPosition(this.ctx, session)
    try {
      return findToolCall(await readSessionEvents(session, openTurnStartSeq ?? undefined), callId)
    } catch {
      return undefined
    }
  }

  async dispatch(client, method, params, signal) {
    switch (method) {
      case 'bridge/initialize':
        return this.handleInitialize()
      case 'bridge/ping':
        return { ok: true, time: Date.now() }
      case 'session/list':
        return this.handleSessionList(params, signal)
      case 'session/create':
        return this.handleSessionCreate(params, signal)
      case 'session/resume':
        return this.handleSessionResume(params, signal)
      case 'session/fork':
        return this.handleSessionFork(params, signal)
      case 'session/read':
        return this.handleSessionRead(params, signal)
      case 'session/status':
        return this.handleSessionStatus(params, signal)
      case 'session/prompt':
        return this.handleSessionPrompt(params, signal)
      case 'session/cancel':
        return this.handleSessionCancel(params)
      case 'session/subscribe':
        return this.handleSessionSubscribe(client, params, signal)
      case 'session/unsubscribe':
        return this.handleSessionUnsubscribe(client, params)
      case 'model/catalog':
        return this.handleModelCatalog()
      case 'model/select':
        return this.handleModelSelect(params)
      case 'permission/catalog':
        return this.handlePermissionCatalog()
      case 'permission/set':
        return this.handlePermissionSet(params, signal)
      case 'plan/get':
        return this.handlePlanGet(params, signal)
      case 'plan/set':
        return this.handlePlanSet(params, signal)
      case 'goal/get':
        return this.handleGoalGet(params, signal)
      case 'goal/create':
        return this.handleGoalCreate(params)
      case 'goal/edit':
        return this.handleGoalEdit(params)
      case 'goal/pause':
        return this.handleGoalPause(params)
      case 'goal/resume':
        return this.handleGoalResume(params)
      case 'goal/clear':
        return this.handleGoalClear(params)
      case 'compact/start':
        return this.handleCompactStart(params, signal)
      case 'skills/list':
        return this.handleSkillsList(params, signal)
      case 'interaction/reply':
        return this.handleInteractionReply(params)
      case 'userQuestions/answer':
        return this.handleUserQuestionAnswer(params)
      default:
        throw new RpcError(-32601, `Method not found: ${method}`)
    }
  }

  handleInitialize() {
    const ctx = this.ctx
    const permService = ctx.get('permissionPresets')
    const webApp = ctx.get('webApp')
    return {
      protocolVersion: BRIDGE_PROTOCOL_VERSION,
      bridgeVersion: BRIDGE_VERSION,
      pid: process.pid,
      socketPath: this.socketPath,
      webUrl: safeCall(() => webApp?.getAdvertisedUrl?.()) ?? '',
      defaultPermissionPreset: safeCall(() => permService?.defaultPreset) ?? '',
      capabilities: {
        steer: true,
        interrupt: true,
        fork: true,
        history: true,
        usage: true,
        modelCatalog: hasModelCatalogSource(ctx),
        permissions: Boolean(permService),
        plan: true,
        goal: Boolean(ctx.get('goals')),
        compact: true,
        skills: Boolean(ctx.get('sessionSkillCatalog') || ctx.get('skills')),
        approvals: true,
        userQuestions: Boolean(ctx.get('userQuestions')),
        asyncUserQuestions: Boolean(ctx.get('userQuestions')),
      },
    }
  }

  async resolveOrCreateWorkspace(cwd) {
    const normalized = normalizePath(cwd)
    if (!normalized) return undefined
    const registry = this.ctx.workspaceRegistry
    const existing = await registry.resolveByPath(normalized)
    if (existing) return existing
    return await registry.create(normalized)
  }

  async resolveLiveAgent(sessionId) {
    if (typeof sessionId !== 'string' || sessionId.trim() === '') {
      throw new RpcError(-32602, 'sessionId is required')
    }
    const result = await this.ctx.sessionController.resolveAgent(sessionId.trim())
    if ('error' in result) {
      throw result.error
    }
    return result.agent
  }

  async handleSessionList(params, signal) {
    const listResp = await this.ctx.sessionController.list({}, signal)
    const workspaces = this.ctx.workspaceRegistry.list()
    const archivedSet = new Set(this.ctx.workspaceRegistry.archivedSessionIds.map(String))
    const sessionToWorkspace = new Map()
    for (const ws of workspaces) {
      for (const sid of ws.sessionIds) {
        sessionToWorkspace.set(String(sid), { id: String(ws.id), path: ws.path, title: ws.title })
      }
    }

    const filterCwd = normalizePath(params?.cwd)
    const includeArchived = Boolean(params?.includeArchived)
    const limit = typeof params?.limit === 'number' && params.limit > 0 ? Math.min(params.limit, 200) : 50

    const items = []
    for (const row of listResp.items) {
      if (row.origin === 'subagent') continue
      const sid = String(row.sessionId)
      const archived = archivedSet.has(sid)
      if (!includeArchived && archived) continue
      const ws = sessionToWorkspace.get(sid)
      const effectiveCwd = normalizePath(row.cwd || ws?.path || row.projections?.values?.workingDirectory || '')
      if (filterCwd && effectiveCwd !== filterCwd) continue

      const proj = normalizeProjections(row.projections)
      items.push({
        sessionId: sid,
        title: proj.title ?? '',
        cwd: effectiveCwd,
        workspaceId: ws?.id ?? '',
        updatedAt: Number(row.updatedAt ?? 0),
        running: Boolean(row.running),
        blank: Boolean(row.blank),
        archived,
        agentAvailable: Boolean(row.agentAvailable),
        projections: proj,
      })
      if (items.length >= limit) break
    }
    return { items }
  }

  async handleSessionCreate(params, signal) {
    const cwd = normalizePath(params?.cwd)
    let workspaceId
    if (cwd) {
      try {
        const ws = await this.resolveOrCreateWorkspace(cwd)
        workspaceId = ws?.id
      } catch {
        // Fallback to raw cwd if directory cannot become a DSH workspace.
      }
    }
    const created = await this.ctx.sessionController.create({
      ...(workspaceId ? { workspaceId } : cwd ? { cwd } : {}),
      ...(params?.agentPreset ? { agentPreset: String(params.agentPreset) } : {}),
    })
    const sessionId = String(created.sessionId)
    const agent = await this.resolveLiveAgent(sessionId)

    if (params?.permissionPreset && typeof params.permissionPreset === 'string') {
      await this.applyPermissionPreset(agent, params.permissionPreset.trim(), signal)
    }
    if (params?.modelSelection && params.modelSelection.provider && params.modelSelection.model) {
      await this.ctx.sessionController.selectModel({
        sessionId,
        provider: String(params.modelSelection.provider),
        model: String(params.modelSelection.model),
        ...(params.modelSelection.reasoningEffort ? { reasoningEffort: String(params.modelSelection.reasoningEffort) } : {}),
      })
    }

    const projections = normalizeProjections(this.ctx.sessionProjections.snapshot(agent.session))
    return {
      sessionId,
      workspaceId: workspaceId ? String(workspaceId) : '',
      cwd: cwd || agent.session.header?.cwd || '',
      agentPreset: created.agentPreset ?? '',
      cursor: Number(agent.session.seq) - 1,
      running: agent.status === 'running',
      openTurn: this.currentOpenTurn(agent.session),
      projections,
    }
  }

  async handleSessionResume(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const agent = await this.resolveLiveAgent(sessionId)
    const expectedCwd = normalizePath(params?.expectedCwd)
    const sessionCwd = normalizePath(agent.session.header?.cwd || '')
    if (expectedCwd && sessionCwd && expectedCwd !== sessionCwd) {
      throw new RpcError(-32011, `session "${sessionId}" belongs to "${sessionCwd}", not "${expectedCwd}"`, {
        sessionId,
        existingCwd: sessionCwd,
        requestedCwd: expectedCwd,
      })
    }
    const projections = normalizeProjections(this.ctx.sessionProjections.snapshot(agent.session))
    return {
      sessionId,
      cwd: sessionCwd || projections.workingDirectory || '',
      running: agent.status === 'running',
      openTurn: this.currentOpenTurn(agent.session),
      cursor: Number(agent.session.seq) - 1,
      projections,
    }
  }

  async handleSessionFork(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const forked = await this.ctx.sessionController.fork({
      sessionId,
      ...(typeof params?.atSeq === 'number' ? { atSeq: params.atSeq } : {}),
    })
    const newId = String(forked.sessionId)
    const agent = await this.resolveLiveAgent(newId)
    const projections = normalizeProjections(this.ctx.sessionProjections.snapshot(agent.session))
    return {
      sessionId: newId,
      cwd: agent.session.header?.cwd || projections.workingDirectory || '',
      cursor: Number(agent.session.seq) - 1,
      projections,
    }
  }

  async handleSessionRead(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const afterSeq = typeof params?.afterSeq === 'number' ? params.afterSeq : -1
    const limit = typeof params?.limit === 'number' && params.limit > 0 ? params.limit : 0

    const liveSession = this.ctx.sessions.get(sessionId)
    if (liveSession) {
      const cursor = Number(liveSession.seq) - 1
      const allEvents = afterSeq < cursor
        ? await readSessionEvents(liveSession, afterSeq + 1)
        : []
      const filtered = allEvents.filter(ev => Number(ev.seq) > afterSeq)
      const sliced = limit > 0 ? filtered.slice(0, limit) : filtered
      const projections = normalizeProjections(this.ctx.sessionProjections.snapshot(liveSession))
      return {
        sessionId,
        header: liveSession.header ?? { id: sessionId },
        cursor,
        hasMore: limit > 0 && filtered.length > limit,
        projections,
        events: sliced.map(ev => extractSessionEventWire(sessionId, ev)),
      }
    }

    const observed = await this.ctx.sessionQuery.observeSession(sessionId, { signal })
    try {
      const observedCursor = typeof observed.cursor === 'number'
        ? Number(observed.cursor)
        : (typeof observed.projections?.asOfSeq === 'number' ? Number(observed.projections.asOfSeq) : undefined)
      const allEvents = observedCursor !== undefined && afterSeq >= observedCursor
        ? []
        : await readObservationEvents(observed, afterSeq + 1)
      const filtered = allEvents.filter(ev => Number(ev.seq) > afterSeq)
      const sliced = limit > 0 ? filtered.slice(0, limit) : filtered
      const lastSeq = observedCursor !== undefined
        ? observedCursor
        : (allEvents.length > 0 ? Number(allEvents[allEvents.length - 1].seq) : -1)
      const projections = normalizeProjections(observed.projections)
      return {
        sessionId,
        header: observed.header ?? { id: sessionId },
        cursor: lastSeq,
        hasMore: limit > 0 && filtered.length > limit,
        projections,
        events: sliced.map(ev => extractSessionEventWire(sessionId, ev)),
      }
    } finally {
      observed[Symbol.dispose]?.()
    }
  }

  async handleSessionStatus(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')

    const state = await this.ctx.sessionController.state({ sessionId }, signal)
    const liveAgent = this.ctx.agents.get(sessionId)
    const projResp = await this.ctx.sessionController.projections({ sessionId }, signal)
    const openTurn = liveAgent ? this.currentOpenTurn(liveAgent.session) : 0
    return {
      sessionId,
      active: Boolean(state.active),
      running: Boolean(state.running),
      openTurn,
      cursor: Number(state.cursor ?? -1),
      pendingInput: state.pendingInput ?? [],
      queueLength: Array.isArray(state.queue) ? state.queue.length : 0,
      projections: normalizeProjections(projResp),
    }
  }

  async handleSessionPrompt(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const mode = params?.mode === 'steer' ? 'steer' : 'queue'
    const requestId = typeof params?.requestId === 'string' && params.requestId.trim() !== ''
      ? params.requestId.trim()
      : `req-${randomUUID()}`
    const content = Array.isArray(params?.content) ? params.content : []
    if (content.length === 0) {
      throw new RpcError(-32602, 'prompt content must not be empty')
    }

    const agent = await this.resolveLiveAgent(sessionId)
    const openTurn = this.currentOpenTurn(agent.session)

    if (mode === 'steer') {
      if (agent.status !== 'running' || openTurn <= 0) {
        throw new RpcError(-32010, 'no active turn to steer', {
          code: 'STEER_NOT_RUNNING',
          sessionId,
          openTurn,
        })
      }
      if (typeof params?.expectedTurn === 'number' && params.expectedTurn > 0 && params.expectedTurn !== openTurn) {
        throw new RpcError(-32010, `expected turn ${params.expectedTurn} does not match active turn ${openTurn}`, {
          code: 'STEER_TURN_MISMATCH',
          sessionId,
          expectedTurn: params.expectedTurn,
          openTurn,
        })
      }
    } else {
      if (params?.permissionPreset && typeof params.permissionPreset === 'string') {
        await this.applyPermissionPreset(agent, params.permissionPreset.trim(), signal)
      }
      if (params?.modelSelection && params.modelSelection.provider && params.modelSelection.model) {
        await this.ctx.sessionController.selectModel({
          sessionId,
          provider: String(params.modelSelection.provider),
          model: String(params.modelSelection.model),
          ...(params.modelSelection.reasoningEffort ? { reasoningEffort: String(params.modelSelection.reasoningEffort) } : {}),
        })
      }
    }

    const result = await this.ctx.sessionController.prompt({
      requestId,
      sessionId,
      mode,
      content,
      ...(typeof params?.clientTimeZone === 'string' && params.clientTimeZone.trim() !== ''
        ? { clientTimeZone: params.clientTimeZone.trim() }
        : {}),
    }, signal)

    return {
      accepted: Boolean(result?.accepted),
      requestId,
      sessionId,
      mode,
      openTurn: this.currentOpenTurn(agent.session),
      cursor: Number(agent.session.seq) - 1,
    }
  }

  handleSessionCancel(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const clearInbox = Boolean(params?.clearInbox)
    const agent = this.ctx.agents.get(sessionId)
    if (!agent) {
      return { accepted: false, running: false, openTurn: 0 }
    }
    const openTurn = this.currentOpenTurn(agent.session)
    if (typeof params?.expectedTurn === 'number' && params.expectedTurn > 0 && openTurn > 0 && params.expectedTurn !== openTurn) {
      return { accepted: false, running: agent.status === 'running', openTurn }
    }
    if (clearInbox && agent.inbox && typeof agent.inbox.clear === 'function') {
      try { agent.inbox.clear() } catch {}
    }
    agent.cancel({ kind: 'user' }, { keepInbox: !clearInbox })
    return {
      accepted: true,
      running: agent.status === 'running',
      openTurn,
    }
  }

  async handleSessionSubscribe(client, params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const afterSeq = typeof params?.afterSeq === 'number' ? params.afterSeq : undefined

    client.subscriptions.add(sessionId)
    client.replaying.set(sessionId, [])

    let cursor = -1
    let openTurn = 0
    let running = false
    let projections = {}
    let replayEvents = []
    try {
      const liveSession = this.ctx.sessions.get(sessionId)
      const liveAgent = this.ctx.agents.get(sessionId)
      running = liveAgent?.status === 'running'
      if (liveSession) {
        openTurn = this.currentOpenTurn(liveSession)
        cursor = Number(liveSession.seq) - 1
        projections = normalizeProjections(this.ctx.sessionProjections.snapshot(liveSession))
        if (afterSeq !== undefined && afterSeq < cursor) {
          const tail = await readSessionEvents(liveSession, afterSeq + 1)
          replayEvents = tail
            .filter(ev => Number(ev.seq) > afterSeq)
            .map(ev => extractSessionEventWire(sessionId, ev))
        }
      } else {
        const readResp = await this.handleSessionRead({ sessionId, afterSeq: afterSeq ?? -1 }, signal)
        cursor = readResp.cursor
        projections = readResp.projections
        if (afterSeq !== undefined) {
          replayEvents = readResp.events
        }
      }
    } catch (error) {
      client.replaying.delete(sessionId)
      throw error
    }

    const buffered = client.replaying.get(sessionId) ?? []
    client.replaying.delete(sessionId)

    let maxSentSeq = afterSeq ?? cursor
    for (const ev of replayEvents) {
      if (ev.seq > maxSentSeq) {
        maxSentSeq = ev.seq
        client.notify('session/event', ev)
      }
    }
    for (const ev of buffered) {
      if (ev.seq > maxSentSeq) {
        maxSentSeq = ev.seq
        client.notify('session/event', ev)
      }
    }

    // Re-announce any currently pending interactive requests for this session.
    for (const [, entry] of this.pendingInteractions) {
      if (entry.sessionId === sessionId) {
        client.notify('interaction/request', entry.payload)
      }
    }

    return {
      subscribed: true,
      sessionId,
      running,
      openTurn,
      cursor: Math.max(cursor, maxSentSeq),
      projections,
    }
  }

  handleSessionUnsubscribe(client, params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (sessionId) {
      client.subscriptions.delete(sessionId)
      client.replaying.delete(sessionId)
    }
    return { unsubscribed: true }
  }

  async readModelCatalog() {
    const modelController = this.ctx.get('modelController')
    if (modelController && typeof modelController.catalog === 'function') {
      return await modelController.catalog()
    }
    const sessionController = this.ctx.sessionController
    if (sessionController && typeof sessionController.modelCatalog === 'function') {
      return await sessionController.modelCatalog()
    }
    throw new RpcError(
      -32000,
      'DSH model catalog service is unavailable: neither modelController.catalog (DSH >= 0.3) nor sessionController.modelCatalog (DSH 0.2.x) is mounted',
    )
  }

  async handleModelCatalog() {
    const catalog = await this.readModelCatalog()
    return {
      default: catalog.default ?? null,
      routableProviders: catalog.routableProviders ?? [],
      groups: catalog.groups ?? [],
      failures: catalog.failures ?? [],
    }
  }

  async handleModelSelect(params) {
    const provider = typeof params?.provider === 'string' ? params.provider.trim() : ''
    const model = typeof params?.model === 'string' ? params.model.trim() : ''
    const reasoningEffort = typeof params?.reasoningEffort === 'string' && params.reasoningEffort.trim() !== ''
      ? params.reasoningEffort.trim()
      : undefined
    if (!provider || !model) {
      throw new RpcError(-32602, 'provider and model are required')
    }
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (sessionId) {
      const res = await this.ctx.sessionController.selectModel({
        sessionId,
        provider,
        model,
        ...(reasoningEffort ? { reasoningEffort } : {}),
      })
      return { selected: res.selected }
    }
    const defaultModel = this.ctx.get('agentDefaultModel')
    if (defaultModel && typeof defaultModel.saveSelection === 'function') {
      const selection = { provider, model, ...(reasoningEffort ? { reasoningEffort } : {}) }
      await defaultModel.saveSelection(selection)
      return { selected: selection }
    }
    throw new RpcError(-32000, 'agentDefaultModel service unavailable')
  }

  handlePermissionCatalog() {
    const permService = this.ctx.get('permissionPresets')
    if (!permService) {
      return { options: [], defaultOptions: [], defaultPreset: '' }
    }
    return permService.catalog()
  }

  async applyPermissionPreset(agent, presetName, signal) {
    const permService = this.ctx.get('permissionPresets')
    if (!permService) {
      throw new RpcError(-32000, 'permission presets service is not mounted')
    }
    if (!permService.names.includes(presetName)) {
      throw new RpcError(-32602, `unknown permission preset "${presetName}" (available: ${permService.names.join(', ')})`)
    }
    const commands = this.ctx.get('commands')
    if (commands && typeof commands.execute === 'function') {
      const exec = await commands.execute(agent, `/permission ${presetName}`, [], signal)
      if (exec?.result?.kind === 'error') {
        throw new RpcError(-32000, exec.result.text || 'failed to set permission preset')
      }
      return permService.current(agent.session)
    }
    permService.set(agent.session, presetName)
    return permService.current(agent.session)
  }

  async handlePermissionSet(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    const preset = typeof params?.preset === 'string' ? params.preset.trim() : ''
    if (!sessionId || !preset) throw new RpcError(-32602, 'sessionId and preset are required')
    const agent = await this.resolveLiveAgent(sessionId)
    const current = await this.applyPermissionPreset(agent, preset, signal)
    return { sessionId, currentValue: current }
  }

  async handlePlanGet(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const proj = await this.ctx.sessionController.projections({ sessionId }, signal)
    const normalized = normalizeProjections(proj)
    return {
      sessionId,
      available: normalized.plan !== null,
      active: Boolean(normalized.plan?.active),
      pending: Boolean(normalized.plan?.pending),
    }
  }

  async handlePlanSet(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const enabled = Boolean(params?.enabled)
    const agent = await this.resolveLiveAgent(sessionId)
    const commands = this.ctx.get('commands')
    if (!commands || typeof commands.execute !== 'function') {
      throw new RpcError(-32000, 'commands service unavailable')
    }
    const line = enabled ? '/plan' : '/plan off'
    const exec = await commands.execute(agent, line, [], signal)
    if (!exec) {
      throw new RpcError(-32000, 'plan mode is not enabled on this session preset')
    }
    if (exec.result?.kind === 'error') {
      throw new RpcError(-32000, exec.result.text || 'plan command failed')
    }
    const proj = normalizeProjections(this.ctx.sessionProjections.snapshot(agent.session))
    return {
      sessionId,
      active: Boolean(proj.plan?.active),
      pending: Boolean(proj.plan?.pending),
      text: exec.result?.text ?? '',
    }
  }

  async handleGoalGet(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const goals = this.ctx.get('goals')
    if (!goals) return { sessionId, goal: null }
    const liveAgent = this.ctx.agents.get(sessionId)
    if (liveAgent) {
      const view = goals.get(liveAgent)
      return { sessionId, goal: view ?? null }
    }
    const proj = await this.ctx.sessionController.projections({ sessionId }, signal)
    const normalized = normalizeProjections(proj)
    if (!normalized.goal) return { sessionId, goal: null }
    return {
      sessionId,
      goal: {
        ...normalized.goal.goal,
        roundsStarted: normalized.goal.roundsStarted,
        createdAt: normalized.goal.createdAt,
        updatedAt: normalized.goal.updatedAt,
        activation: 'disarmed',
      },
    }
  }

  async handleGoalCreate(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    const objective = typeof params?.objective === 'string' ? params.objective.trim() : ''
    if (!sessionId || !objective) throw new RpcError(-32602, 'sessionId and objective are required')
    const goals = this.ctx.get('goals')
    if (!goals) throw new RpcError(-32000, 'goals service is not mounted')
    const agent = await this.resolveLiveAgent(sessionId)
    const current = goals.get(agent)
    if (current && current.phase !== 'complete') {
      if (params?.replace) {
        goals.clear(agent, { id: current.id, revision: current.revision })
      } else {
        throw new RpcError(-32012, `goal already exists with phase "${current.phase}"`, {
          code: 'GOAL_ALREADY_EXISTS',
          goal: current,
        })
      }
    }
    const created = goals.create(agent, {
      objective,
      ...(typeof params?.maxGoalRounds === 'number' && params.maxGoalRounds > 0
        ? { maxGoalRounds: params.maxGoalRounds }
        : {}),
    })
    return { sessionId, goal: created }
  }

  async handleGoalEdit(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    const objective = typeof params?.objective === 'string' ? params.objective.trim() : ''
    if (!sessionId || !objective) throw new RpcError(-32602, 'sessionId and objective are required')
    const goals = this.ctx.get('goals')
    if (!goals) throw new RpcError(-32000, 'goals service is not mounted')
    const agent = await this.resolveLiveAgent(sessionId)
    const current = goals.get(agent)
    if (!current) throw new RpcError(-32013, 'no current goal', { code: 'GOAL_NOT_FOUND' })
    if (current.phase === 'complete') {
      const created = goals.create(agent, { objective })
      return { sessionId, goal: created }
    }
    const edited = goals.edit(agent, { id: current.id, revision: current.revision }, { objective })
    return { sessionId, goal: edited }
  }

  async handleGoalPause(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const goals = this.ctx.get('goals')
    if (!goals) throw new RpcError(-32000, 'goals service is not mounted')
    const agent = await this.resolveLiveAgent(sessionId)
    const current = goals.get(agent)
    if (!current) throw new RpcError(-32013, 'no current goal', { code: 'GOAL_NOT_FOUND' })
    const paused = goals.pause(agent, { id: current.id, revision: current.revision })
    return { sessionId, goal: paused }
  }

  async handleGoalResume(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const goals = this.ctx.get('goals')
    if (!goals) throw new RpcError(-32000, 'goals service is not mounted')
    const agent = await this.resolveLiveAgent(sessionId)
    const current = goals.get(agent)
    if (!current) throw new RpcError(-32013, 'no current goal', { code: 'GOAL_NOT_FOUND' })
    const resumed = goals.resume(agent, { id: current.id, revision: current.revision })
    return { sessionId, goal: resumed }
  }

  async handleGoalClear(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const goals = this.ctx.get('goals')
    if (!goals) throw new RpcError(-32000, 'goals service is not mounted')
    const agent = await this.resolveLiveAgent(sessionId)
    const current = goals.get(agent)
    if (!current) return { sessionId, cleared: false }
    goals.clear(agent, { id: current.id, revision: current.revision })
    return { sessionId, cleared: true }
  }

  async handleCompactStart(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    if (!sessionId) throw new RpcError(-32602, 'sessionId is required')
    const agent = await this.resolveLiveAgent(sessionId)
    const commands = this.ctx.get('commands')
    if (!commands || typeof commands.execute !== 'function') {
      throw new RpcError(-32000, 'commands service unavailable')
    }
    const exec = await commands.execute(agent, '/compact', [], signal)
    if (!exec) {
      throw new RpcError(-32000, 'compaction is not enabled on this session preset')
    }
    if (exec.result?.kind === 'error') {
      throw new RpcError(-32000, exec.result.text || 'compaction failed')
    }
    return {
      sessionId,
      commandId: exec.commandId,
      text: exec.result?.text ?? 'Compacted conversation history.',
      sourceEventSeq: exec.result?.sourceEventSeq ?? null,
    }
  }

  async handleSkillsList(params, signal) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    const skillCatalog = this.ctx.get('sessionSkillCatalog')
    if (sessionId && skillCatalog && typeof skillCatalog.list === 'function') {
      const res = await skillCatalog.list({ sessionId }, signal)
      return { skills: res.skills ?? [] }
    }
    const skills = this.ctx.get('skills')
    if (skills && typeof skills.list === 'function') {
      const cwd = normalizePath(params?.cwd) || process.cwd()
      const list = await skills.list({ cwd })
      return {
        skills: (list ?? [])
          .filter(s => s?.invocation?.userInvocable !== false)
          .map(s => ({
            name: s.name,
            ...(s.path ? { path: s.path } : {}),
            description: s.description ?? '',
            ...(s.whenToUse ? { whenToUse: s.whenToUse } : {}),
            modelInvocable: s.invocation?.modelInvocable !== false,
          })),
      }
    }
    return { skills: [] }
  }

  handleInteractionReply(params) {
    const requestId = typeof params?.requestId === 'string' ? params.requestId.trim() : ''
    if (!requestId) throw new RpcError(-32602, 'requestId is required')
    const entry = this.pendingInteractions.get(requestId)
    if (!entry) {
      throw new RpcError(-32014, `pending interaction "${requestId}" not found or already resolved`, {
        code: 'INTERACTION_NOT_FOUND',
        requestId,
      })
    }
    return entry.reply(params)
  }

  async handleUserQuestionAnswer(params) {
    const sessionId = typeof params?.sessionId === 'string' ? params.sessionId.trim() : ''
    const callId = typeof params?.callId === 'string' ? params.callId.trim() : ''
    const answers = Array.isArray(params?.answers) ? params.answers : null
    if (!sessionId || !callId || !answers) {
      throw new RpcError(-32602, 'sessionId, callId, and answers are required')
    }
    const userQuestions = this.ctx.get('userQuestions')
    if (!userQuestions || typeof userQuestions.answer !== 'function') {
      throw new RpcError(-32000, 'userQuestions service is not mounted')
    }
    const agent = await this.resolveLiveAgent(sessionId)
    const accepted = userQuestions.answer(agent, callId, { answers })
    return { accepted: Boolean(accepted) }
  }
}

function safeCall(fn) {
  try {
    return fn()
  } catch {
    return undefined
  }
}
