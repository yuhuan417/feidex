import assert from 'node:assert/strict'
import { mkdtemp, rm, stat } from 'node:fs/promises'
import net from 'node:net'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'

import { FeidexBridge } from '../bridge.mjs'

function createFakeContext() {
  const listeners = new Map()
  const sessions = new Map()
  const agents = new Map()
  const workspaces = new Map()
  const goals = new Map()
  const presets = ['workspace-write', 'danger-full-access', 'auto']

  function emit(event, ...args) {
    for (const entry of listeners.get(event) ?? []) {
      entry.fn(...args)
    }
  }

  async function waterfall(event, req, fallback) {
    const list = [...(listeners.get(event) ?? [])]
    let index = 0
    const next = async () => {
      if (index >= list.length) return fallback()
      const current = list[index++]
      return current.fn(req, next)
    }
    return next()
  }

  function makeSession(id, cwd) {
    const events = []
    const proj = {
      title: null,
      workingDirectory: cwd,
      modelSelection: { lastUsed: null, next: { provider: 'deepseek-account', model: 'deepseek-chat' } },
      permissions: { currentValue: 'workspace-write' },
      plan: { active: false, pending: false },
      goal: null,
      tokenUsage: { uncachedInputTokens: 120, outputTokens: 45, cacheReadTokens: 30, cacheWriteTokens: 0 },
      contextPressure: { pressureTokens: 150, projectedTokens: 165, contextWindow: 128000 },
      userQuestions: { active: [], settled: [] },
    }
    const session = {
      id,
      header: { version: 4, id, createdAt: Date.now(), cwd, isSeeded: false },
      get seq() { return events.length },
      snapshotEvents: () => [...events],
      append(type, data) {
        const ev = { type, seq: events.length, time: Date.now(), data }
        events.push(ev)
        emit('session/event', session, ev)
        return ev
      },
      _proj: proj,
    }
    sessions.set(id, session)
    const agent = {
      id,
      session,
      status: 'idle',
      inbox: {
        nextTurn: [],
        nextStep: [],
        clear() {
          this.nextTurn = []
          this.nextStep = []
        },
      },
      cancelled: [],
      cancel(cause, opts) {
        this.cancelled.push({ cause, opts })
        this.status = 'idle'
        emit('agent/status', { agent, status: 'idle' })
      },
    }
    agents.set(id, agent)
    return { session, agent }
  }

  const services = {
    webApp: { getAdvertisedUrl: () => 'http://127.0.0.1:3080/' },
    permissionPresets: {
      names: presets,
      defaultPreset: 'workspace-write',
      catalog: () => ({
        options: presets.map(v => ({ value: v, name: v })),
        defaultOptions: presets.slice(0, 2).map(v => ({ value: v, name: v })),
        defaultPreset: 'workspace-write',
      }),
      current: (session) => session._proj.permissions.currentValue,
      set: (session, name) => { session._proj.permissions = { currentValue: name } },
    },
    goals: {
      get: (agent) => goals.get(agent.id),
      create: (agent, req) => {
        const g = {
          id: 'goal-1',
          revision: 1,
          objective: req.objective,
          phase: 'active',
          maxGoalRounds: req.maxGoalRounds ?? 256,
          roundsStarted: 0,
          createdAt: Date.now(),
          updatedAt: Date.now(),
          activation: 'armed',
        }
        goals.set(agent.id, g)
        agent.session._proj.goal = { goal: g, roundsStarted: 0, createdAt: g.createdAt, updatedAt: g.updatedAt }
        return g
      },
      edit: (agent, ref, req) => {
        const cur = goals.get(agent.id)
        const next = { ...cur, revision: ref.revision + 1, objective: req.objective ?? cur.objective }
        goals.set(agent.id, next)
        return next
      },
      pause: (agent, ref) => {
        const cur = goals.get(agent.id)
        const next = { ...cur, revision: ref.revision + 1, phase: 'paused', activation: 'disarmed' }
        goals.set(agent.id, next)
        return next
      },
      resume: (agent, ref) => {
        const cur = goals.get(agent.id)
        const next = { ...cur, revision: ref.revision + 1, phase: 'active', activation: 'armed' }
        goals.set(agent.id, next)
        return next
      },
      clear: (agent) => {
        goals.delete(agent.id)
        agent.session._proj.goal = null
        return { id: 'goal-1', revision: 99 }
      },
    },
    commands: {
      async execute(agent, line) {
        if (line === '/plan') {
          agent.session._proj.plan = { active: true, pending: false }
          return { commandId: 'cmd-1', result: { kind: 'success', text: 'Plan mode on.' } }
        }
        if (line === '/plan off') {
          agent.session._proj.plan = { active: false, pending: false }
          return { commandId: 'cmd-2', result: { kind: 'success', text: 'Plan mode off.' } }
        }
        if (line === '/compact') {
          return { commandId: 'cmd-3', result: { kind: 'success', text: 'Compacted 4 history items (~800 tokens).', sourceEventSeq: 3 } }
        }
        if (line.startsWith('/permission ')) {
          const preset = line.slice('/permission '.length).trim()
          agent.session._proj.permissions = { currentValue: preset }
          return { commandId: 'cmd-4', result: { kind: 'success', text: `preset ${preset}` } }
        }
        return undefined
      },
    },
    sessionSkillCatalog: {
      async list() {
        return {
          skills: [{ name: 'deploy', description: 'Deploy service', modelInvocable: true }],
        }
      },
    },
    userQuestions: {
      answered: [],
      answer(agent, callId, answer) {
        this.answered.push({ sessionId: agent.id, callId, answer })
        return true
      },
    },
  }

  const ctx = {
    sessions,
    agents,
    promptsReceived: [],
    workspaceRegistry: {
      archivedSessionIds: [],
      list: () => [...workspaces.values()],
      resolveByPath: async (p) => [...workspaces.values()].find(w => w.path === p),
      create: async (p) => {
        const ws = {
          id: `ws-${workspaces.size + 1}`,
          path: p,
          title: p,
          sessionIds: [],
          attachSession: async (sid) => { ws.sessionIds.push(sid) },
        }
        workspaces.set(ws.id, ws)
        return ws
      },
    },
    sessionProjections: {
      snapshot: (session) => ({ asOfSeq: session.seq - 1, values: session._proj }),
    },
    sessionQuery: {
      async observeSession(sessionId) {
        const s = sessions.get(sessionId)
        if (!s) throw Object.assign(new Error('not found'), { code: 'SESSION_QUERY_SESSION_NOT_FOUND' })
        return {
          header: s.header,
          events: s.snapshotEvents(),
          projections: { asOfSeq: s.seq - 1, values: s._proj },
          [Symbol.dispose]() {},
        }
      },
    },
    sessionController: {
      async list() {
        return {
          items: [...sessions.values()].map(s => ({
            sessionId: s.id,
            cwd: s.header.cwd,
            updatedAt: s.header.createdAt,
            running: agents.get(s.id)?.status === 'running',
            blank: s.seq === 0,
            agentAvailable: agents.has(s.id),
            projections: { kind: 'sequenced', asOfSeq: s.seq - 1, values: s._proj },
          })),
        }
      },
      async create(req) {
        const ws = req.workspaceId ? workspaces.get(req.workspaceId) : undefined
        const sid = `session-${sessions.size + 1}`
        makeSession(sid, ws?.path ?? req.cwd ?? '/tmp')
        if (ws) await ws.attachSession(sid)
        return { sessionId: sid, agentPreset: req.agentPreset ?? 'standard' }
      },
      async resolveAgent(sessionId) {
        const agent = agents.get(sessionId)
        if (!agent) return { error: Object.assign(new Error('not found'), { code: 'session/not-found' }) }
        return { agent }
      },
      async fork(req) {
        const src = sessions.get(req.sessionId)
        const sid = `session-fork-${sessions.size + 1}`
        makeSession(sid, src.header.cwd)
        return { sessionId: sid }
      },
      async prompt(req) {
        ctx.promptsReceived.push(req)
        return { accepted: true }
      },
      async state(req) {
        const s = sessions.get(req.sessionId)
        const a = agents.get(req.sessionId)
        return {
          cursor: s ? s.seq - 1 : -1,
          active: Boolean(a),
          running: a?.status === 'running',
          queue: a ? [...a.inbox.nextTurn] : null,
          pendingInput: [],
        }
      },
      async projections(req) {
        const s = sessions.get(req.sessionId)
        if (!s) return null
        return { kind: 'sequenced', asOfSeq: s.seq - 1, values: s._proj }
      },
      async modelCatalog() {
        return {
          default: { provider: 'deepseek-account', model: 'deepseek-chat', reasoningEffort: 'medium' },
          routableProviders: ['deepseek-account'],
          groups: [{
            id: 'deepseek-account',
            name: 'DeepSeek',
            models: [{
              id: 'deepseek-chat',
              name: 'DeepSeek Chat',
              reasoning: { efforts: [{ id: 'low', name: 'Low' }, { id: 'medium', name: 'Medium' }], defaultEffort: 'medium' },
            }],
          }],
          failures: [],
        }
      },
      async selectModel(req) {
        const s = sessions.get(req.sessionId)
        const selected = { provider: req.provider, model: req.model, ...(req.reasoningEffort ? { reasoningEffort: req.reasoningEffort } : {}) }
        if (s) s._proj.modelSelection = { lastUsed: null, next: selected }
        return { selected }
      },
    },
    get(key) {
      return services[key]
    },
    on(event, fn, opts) {
      const list = listeners.get(event) ?? []
      const entry = { fn }
      if (opts?.prepend) list.unshift(entry)
      else list.push(entry)
      listeners.set(event, list)
      return () => {
        const idx = list.indexOf(entry)
        if (idx >= 0) list.splice(idx, 1)
      }
    },
    _emit: emit,
    _waterfall: waterfall,
    _makeSession: makeSession,
  }
  return ctx
}

function connectClient(socketPath) {
  return new Promise((resolveConnect, rejectConnect) => {
    const socket = net.createConnection(socketPath)
    let buf = Buffer.alloc(0)
    let nextId = 1
    const pending = new Map()
    const notifications = []
    const waiters = []

    socket.once('error', rejectConnect)
    socket.once('connect', () => {
      socket.off('error', rejectConnect)
      resolveConnect({
        notifications,
        call(method, params = {}) {
          const id = nextId++
          return new Promise((res, rej) => {
            pending.set(id, { res, rej })
            socket.write(`${JSON.stringify({ jsonrpc: '2.0', id, method, params })}\n`)
          })
        },
        waitNotification(predicate, timeoutMs = 2000) {
          const existing = notifications.find(predicate)
          if (existing) return Promise.resolve(existing)
          return new Promise((res, rej) => {
            const timer = setTimeout(() => rej(new Error('timeout waiting notification')), timeoutMs)
            waiters.push({ predicate, res, timer })
          })
        },
        close() {
          socket.destroy()
        },
      })
    })

    socket.on('data', (chunk) => {
      buf = Buffer.concat([buf, chunk])
      while (true) {
        const nl = buf.indexOf(0x0a)
        if (nl === -1) return
        const line = buf.subarray(0, nl).toString('utf8').trim()
        buf = buf.subarray(nl + 1)
        if (!line) continue
        const msg = JSON.parse(line)
        if (msg.id !== undefined && pending.has(msg.id)) {
          const p = pending.get(msg.id)
          pending.delete(msg.id)
          if (msg.error) p.rej(Object.assign(new Error(msg.error.message), { rpcError: msg.error }))
          else p.res(msg.result)
        } else if (msg.method) {
          notifications.push(msg)
          for (let i = waiters.length - 1; i >= 0; i -= 1) {
            if (waiters[i].predicate(msg)) {
              const w = waiters.splice(i, 1)[0]
              clearTimeout(w.timer)
              w.res(msg)
            }
          }
        }
      }
    })
  })
}

test('bridge lifecycle, session CRUD, steer/cancel, replay, and feature RPCs', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'feidex-dsh-bridge-'))
  const socketPath = join(dir, 'bridge.sock')
  const ctx = createFakeContext()
  const bridge = new FeidexBridge(ctx, { socketPath })
  await bridge.start()

  try {
    const st = await stat(socketPath)
    assert.equal(st.mode & 0o777, 0o600)

    const client = await connectClient(socketPath)
    try {
      const init = await client.call('bridge/initialize')
      assert.equal(init.protocolVersion, 1)
      assert.equal(init.capabilities.steer, true)
      assert.equal(init.capabilities.goal, true)
      assert.equal(init.capabilities.plan, true)

      const created = await client.call('session/create', { cwd: '/workspace/demo' })
      assert.equal(created.sessionId, 'session-1')
      assert.equal(created.workspaceId, 'ws-1')

      const listed = await client.call('session/list', { cwd: '/workspace/demo' })
      assert.equal(listed.items.length, 1)
      assert.equal(listed.items[0].sessionId, 'session-1')

      // Subscribe and verify cursor replay + live push without duplicates
      const session = ctx.sessions.get('session-1')
      const agent = ctx.agents.get('session-1')
      session.append('turn/start', { turn: 1 })
      session.append('user/message', { id: 'm1', content: [{ type: 'text', text: 'hello' }], source: { kind: 'user' } })

      const sub = await client.call('session/subscribe', { sessionId: 'session-1', afterSeq: 0 })
      assert.equal(sub.subscribed, true)
      const replayed = await client.waitNotification(n => n.method === 'session/event' && n.params.seq === 1)
      assert.equal(replayed.params.type, 'user/message')

      // Steer rejected while idle
      await assert.rejects(
        () => client.call('session/prompt', {
          sessionId: 'session-1',
          mode: 'steer',
          expectedTurn: 1,
          content: [{ type: 'text', text: 'steer me' }],
        }),
        (err) => err.rpcError?.code === -32010,
      )

      // Mark agent running on turn 1 -> wrong expectedTurn rejected, right expectedTurn accepted
      agent.status = 'running'
      await assert.rejects(
        () => client.call('session/prompt', {
          sessionId: 'session-1',
          mode: 'steer',
          expectedTurn: 2,
          content: [{ type: 'text', text: 'wrong turn' }],
        }),
        (err) => err.rpcError?.code === -32010,
      )

      const steered = await client.call('session/prompt', {
        sessionId: 'session-1',
        requestId: 'req-steer-1',
        mode: 'steer',
        expectedTurn: 1,
        content: [{ type: 'text', text: 'right turn' }],
      })
      assert.equal(steered.accepted, true)
      assert.equal(ctx.promptsReceived.at(-1).mode, 'steer')

      // Cancel
      const cancelled = await client.call('session/cancel', { sessionId: 'session-1', clearInbox: true })
      assert.equal(cancelled.accepted, true)
      assert.equal(agent.cancelled.length, 1)

      // Plan, Goal, Compact, Skills, Permissions, Model
      const planOn = await client.call('plan/set', { sessionId: 'session-1', enabled: true })
      assert.equal(planOn.active, true)
      const planOff = await client.call('plan/set', { sessionId: 'session-1', enabled: false })
      assert.equal(planOff.active, false)

      const createdGoal = await client.call('goal/create', { sessionId: 'session-1', objective: 'ship dsh' })
      assert.equal(createdGoal.goal.phase, 'active')
      const pausedGoal = await client.call('goal/pause', { sessionId: 'session-1' })
      assert.equal(pausedGoal.goal.phase, 'paused')
      const resumedGoal = await client.call('goal/resume', { sessionId: 'session-1' })
      assert.equal(resumedGoal.goal.phase, 'active')
      const clearedGoal = await client.call('goal/clear', { sessionId: 'session-1' })
      assert.equal(clearedGoal.cleared, true)

      const compacted = await client.call('compact/start', { sessionId: 'session-1' })
      assert.match(compacted.text, /Compacted/)

      const skills = await client.call('skills/list', { sessionId: 'session-1' })
      assert.equal(skills.skills[0].name, 'deploy')

      const permCat = await client.call('permission/catalog')
      assert.equal(permCat.defaultPreset, 'workspace-write')
      const permSet = await client.call('permission/set', { sessionId: 'session-1', preset: 'danger-full-access' })
      assert.equal(permSet.currentValue, 'danger-full-access')

      const models = await client.call('model/catalog')
      assert.equal(models.groups[0].id, 'deepseek-account')
      const selectedModel = await client.call('model/select', {
        sessionId: 'session-1',
        provider: 'deepseek-account',
        model: 'deepseek-chat',
        reasoningEffort: 'low',
      })
      assert.equal(selectedModel.selected.reasoningEffort, 'low')
    } finally {
      client.close()
    }
  } finally {
    await bridge.close()
    await rm(dir, { recursive: true, force: true })
  }
})

test('approval and user-question waterfall races bridge vs web and fails closed on disconnect', async () => {
  const dir = await mkdtemp(join(tmpdir(), 'feidex-dsh-interact-'))
  const socketPath = join(dir, 'bridge.sock')
  const ctx = createFakeContext()
  const { session, agent } = ctx._makeSession('session-interact', '/workspace/demo')
  session.append('turn/start', { turn: 1 })
  session.append('tool/call', { turn: 1, step: 1, callId: 'call-1', name: 'bash', arguments: '{"command":"ls"}' })

  const bridge = new FeidexBridge(ctx, { socketPath })
  await bridge.start()

  try {
    // 1. Unsubscribed -> passes straight through to downstream Web listener
    let webHandler = async () => 'allowed-once'
    ctx.on('approval/request', (req, next) => webHandler(req, next))
    const passthrough = await ctx._waterfall('approval/request', { agent, toolName: 'bash', callId: 'call-1' }, () => 'unavailable')
    assert.equal(passthrough, 'allowed-once')

    // 2. Subscribed + Web unavailable -> bridge client answers and wins
    const client = await connectClient(socketPath)
    await client.call('session/subscribe', { sessionId: 'session-interact' })

    webHandler = async () => 'unavailable'
    const approvalPromise = ctx._waterfall('approval/request', { agent, toolName: 'bash', callId: 'call-1', reason: 'run shell' }, () => 'unavailable')
    const reqNotif = await client.waitNotification(n => n.method === 'interaction/request' && n.params.kind === 'approval')
    assert.equal(reqNotif.params.toolArguments, '{"command":"ls"}')
    await client.call('interaction/reply', { requestId: reqNotif.params.requestId, outcome: 'allowed-once' })
    assert.equal(await approvalPromise, 'allowed-once')

    // 3. Subscribed + Web answers first -> bridge receives interaction/resolved with source='web'
    webHandler = async () => {
      await new Promise(r => setTimeout(r, 30))
      return 'rejected'
    }
    const webWinPromise = ctx._waterfall('approval/request', { agent, toolName: 'bash', callId: 'call-1' }, () => 'unavailable')
    const resolvedNotif = await client.waitNotification(n => n.method === 'interaction/resolved' && n.params.source === 'web')
    assert.equal(resolvedNotif.params.outcome, 'rejected')
    assert.equal(await webWinPromise, 'rejected')

    // 4. Subscribed user-question -> bridge answers
    ctx.on('user-questions/request', async () => {
      throw Object.assign(new Error('no web'), { code: 'NO_PROVIDER' })
    })
    const qPromise = ctx._waterfall('user-questions/request', {
      agent,
      questions: [{ id: 'q1', question: 'Proceed?' }],
    }, () => { throw Object.assign(new Error('no provider'), { code: 'NO_PROVIDER' }) })
    const qNotif = await client.waitNotification(n => n.method === 'interaction/request' && n.params.kind === 'user_question')
    await client.call('interaction/reply', {
      requestId: qNotif.params.requestId,
      answers: [{ id: 'q1', selected: ['Yes'] }],
    })
    const qRes = await qPromise
    assert.deepEqual(qRes.answers, [{ id: 'q1', selected: ['Yes'] }])

    // 5. Disconnect while waiting and Web returned unavailable -> fails closed!
    webHandler = async () => 'unavailable'
    const disconnectPromise = ctx._waterfall('approval/request', { agent, toolName: 'bash', callId: 'call-1' }, () => 'unavailable')
    await new Promise(r => setTimeout(r, 20))
    client.close()
    assert.equal(await disconnectPromise, 'unavailable')
  } finally {
    await bridge.close()
    await rm(dir, { recursive: true, force: true })
  }
})
