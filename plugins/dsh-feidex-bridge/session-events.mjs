/**
 * Session event access shared by the Feidex bridge.
 *
 * DSH 0.3 deprecated synchronous history readers (`Session.snapshotEvents`,
 * `SessionObservation.events`): derived values must come from their owning
 * Session projection, and records from an explicit asynchronous read
 * (`Session.readEvents`, `ReadonlySessionData.readEvents`). DSH 0.2.x only has
 * the synchronous readers.
 *
 * Every helper here prefers the 0.3 API and falls back to 0.2, so one plugin
 * build serves both Host lines, and every read stays inside the window its
 * caller actually needs.
 */

/** How many recent tool calls one Session keeps for approval rendering. */
const DEFAULT_TOOL_CALL_LIMIT = 256

/** How many Sessions keep a tool-call cache before the oldest is dropped. */
const DEFAULT_SESSION_LIMIT = 64

/**
 * Fold the turn and step positions out of a raw event list.
 *
 * Only used when the Host does not serve the `turnBoundary` projection, which
 * both 0.2.x and 0.3.x register by default.
 * @param events - complete or suffix event list in log order.
 * @returns the open turn number (0 between turns) and the latest turn number.
 */
export function foldTurnBoundary(events) {
  let openTurn = 0
  let lastTurn = 0
  let openTurnStartSeq = null
  for (const event of events ?? []) {
    if (event.type === 'turn/start' && typeof event.data?.turn === 'number') {
      openTurn = event.data.turn
      lastTurn = event.data.turn
      openTurnStartSeq = Number(event.seq)
    } else if (event.type === 'turn/end') {
      openTurn = 0
      openTurnStartSeq = null
    }
  }
  return { openTurn, lastTurn, openTurnStartSeq }
}

/**
 * Read the turn position of one live Session without scanning its history.
 * @param ctx - Host context carrying the `sessionProjections` registry.
 * @param session - live Session whose `turnBoundary` projection is read.
 * @returns the open turn number (0 between turns), the latest turn number, and the open turn's start seq.
 */
export function turnPosition(ctx, session) {
  if (!session) return { openTurn: 0, lastTurn: 0, openTurnStartSeq: null }
  let boundary
  if (typeof ctx?.agents?.turnBoundaryOf === 'function') {
    try {
      boundary = ctx.agents.turnBoundaryOf(session)
    } catch {
      boundary = undefined
    }
  }
  if (!boundary || typeof boundary.lastTurn !== 'number') {
    boundary = readProjectionSnapshot(ctx, session)?.values?.turnBoundary
  }
  if (boundary && typeof boundary.lastTurn === 'number') {
    const startSeq = boundary.openTurnStartSeq === null || boundary.openTurnStartSeq === undefined
      ? null
      : Number(boundary.openTurnStartSeq)
    return {
      openTurn: startSeq === null ? 0 : boundary.lastTurn,
      lastTurn: boundary.lastTurn,
      openTurnStartSeq: startSeq,
    }
  }
  return foldTurnBoundary(typeof session.snapshotEvents === 'function' ? session.snapshotEvents() : [])
}

/**
 * Read the projection snapshot of one live Session.
 * @param ctx - Host context carrying the `sessionProjections` registry.
 * @param session - live Session to project.
 * @returns the snapshot, or undefined when the registry cannot serve this Session.
 */
export function readProjectionSnapshot(ctx, session) {
  if (!session || typeof ctx?.sessionProjections?.snapshot !== 'function') return undefined
  try {
    return ctx.sessionProjections.snapshot(session)
  } catch {
    return undefined
  }
}

/**
 * Read a window of one Session's durable events.
 *
 * DSH 0.3 hosts answer asynchronously through `readEvents`; a 0.2.x Host has
 * only the synchronous `snapshotEvents`.
 * @param session - live Session or read-only Session data.
 * @param fromSeq - inclusive first seq to read; `undefined` reads from the log start.
 * @returns the requested events in log order.
 */
export async function readSessionEvents(session, fromSeq) {
  const from = typeof fromSeq === 'number' && fromSeq >= 0 ? fromSeq : undefined
  if (!session) return []
  if (typeof session.readEvents === 'function') {
    return await session.readEvents(from)
  }
  if (typeof session.snapshotEvents === 'function') {
    return session.snapshotEvents(from)
  }
  return []
}

/**
 * Read a window of events from a `sessionQuery.observeSession` lease.
 *
 * A 0.3 observation exposes `data.readEvents(fromSeq?)`; a 0.2.x observation
 * carries the deprecated `events` array instead.
 * @param observation - lease returned by `observeSession`.
 * @param fromSeq - inclusive first seq to read; `undefined` reads from the log start.
 * @returns the lease's events in log order.
 */
export async function readObservationEvents(observation, fromSeq) {
  if (!observation) return []
  const from = typeof fromSeq === 'number' && fromSeq >= 0 ? fromSeq : undefined
  const data = observation.data
  if (data && typeof data.readEvents === 'function') {
    return await data.readEvents(from)
  }
  return observation.events ?? []
}

/**
 * Find one `tool/call` payload in an event list.
 * @param events - events in log order.
 * @param callId - tool call identity to match.
 * @returns the recorded tool name, arguments, and position, or undefined.
 */
export function findToolCall(events, callId) {
  if (typeof callId !== 'string' || callId === '') return undefined
  for (let i = (events?.length ?? 0) - 1; i >= 0; i -= 1) {
    const event = events[i]
    if (event.type === 'tool/call' && event.data?.callId === callId) {
      return {
        name: event.data.name,
        arguments: event.data.arguments,
        turn: event.data.turn,
        step: event.data.step,
      }
    }
  }
  return undefined
}

/**
 * Bounded per-Session cache of `tool/call` payloads.
 *
 * Approval cards need the tool arguments, and the live `session/event` stream
 * already delivers every call as it is appended, so the common path answers
 * from memory. Only a Session that produced its call before the bridge started
 * needs a history read, which the caller bounds to the open turn.
 */
export class ToolCallIndex {
  /** @param options - per-Session and per-process cache bounds. */
  constructor(options = {}) {
    this.limit = options.limit ?? DEFAULT_TOOL_CALL_LIMIT
    this.sessionLimit = options.sessionLimit ?? DEFAULT_SESSION_LIMIT
    this.sessions = new Map()
  }

  /**
   * Record one committed Session event.
   * @param sessionId - Session that emitted the event.
   * @param event - event delivered on the live stream.
   * @returns nothing; non `tool/call` events are ignored.
   */
  record(sessionId, event) {
    if (event?.type !== 'tool/call') return
    const callId = event.data?.callId
    if (typeof callId !== 'string' || callId === '') return
    let calls = this.sessions.get(sessionId)
    if (calls) {
      this.sessions.delete(sessionId)
    } else {
      calls = new Map()
    }
    this.sessions.set(sessionId, calls)
    calls.delete(callId)
    calls.set(callId, {
      name: event.data.name,
      arguments: event.data.arguments,
      turn: event.data.turn,
      step: event.data.step,
    })
    if (calls.size > this.limit) {
      calls.delete(calls.keys().next().value)
    }
    while (this.sessions.size > this.sessionLimit) {
      this.sessions.delete(this.sessions.keys().next().value)
    }
  }

  /**
   * Look up one cached tool call.
   * @param sessionId - Session that emitted the call.
   * @param callId - tool call identity.
   * @returns the cached detail, or undefined when it was never observed.
   */
  get(sessionId, callId) {
    if (typeof callId !== 'string' || callId === '') return undefined
    return this.sessions.get(sessionId)?.get(callId)
  }

  /**
   * Drop one Session's cache.
   * @param sessionId - Session to forget.
   */
  forget(sessionId) {
    this.sessions.delete(sessionId)
  }

  /** Drop every cached Session. */
  clear() {
    this.sessions.clear()
  }
}
