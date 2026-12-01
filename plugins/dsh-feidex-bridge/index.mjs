import { resolveSocketPath, FeidexBridge } from './bridge.mjs'
import { FeishuOnboardingManager } from './feishu-onboarding.mjs'
import { mountFeishuWebRoutes } from './web-routes.mjs'

export const name = 'feidex-bridge'

export const inject = [
  'sessionController',
  'agents',
  'sessions',
  'sessionQuery',
  'sessionProjections',
  'workspaceRegistry',
]

export { FeidexBridge, FeishuOnboardingManager, mountFeishuWebRoutes, resolveSocketPath }

export function apply(ctx, config = {}) {
  const socketPath = resolveSocketPath(config?.socketPath)
  const bridge = new FeidexBridge(ctx, { socketPath })
  const onboarding = new FeishuOnboardingManager({
    socketPath,
    feidexConfigPath: config?.feidexConfigPath,
    feidexBinPath: config?.feidexBinPath,
  })

  ctx.effect(() => {
    void bridge.start().catch((error) => {
      ctx.get('logger')?.error?.(`feidex-bridge: failed to start on ${socketPath}: ${error instanceof Error ? error.message : String(error)}`)
    })
    return async () => {
      await bridge.close()
    }
  }, 'feidex-bridge.serve')

  const mountRoutes = (hostCtx) => {
    const webServer = hostCtx.get?.('webServer')
    if (!webServer) return
    hostCtx.effect(
      () => mountFeishuWebRoutes(hostCtx, webServer, { bridge, onboarding }),
      'feidex-bridge.web-routes',
    )
  }

  if (typeof ctx.inject === 'function') {
    ctx.inject(['webServer'], (webCtx) => {
      mountRoutes(webCtx)
    })
  } else {
    mountRoutes(ctx)
  }
}

export default { name, inject, apply }
