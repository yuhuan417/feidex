/**
 * dsh-feidex-bridge — Web Client half.
 *
 * Registers one panel in two DSH surfaces so users can:
 *   1. Inspect Feidex bridge socket status & detected local feidex config.
 *   2. Start a Feishu QR self-registration flow and scan directly in DSH Web.
 *   3. One-click write the created DSH Feishu bot into feidex config.toml and
 *      optionally restart feidex.service (or copy the config snippet).
 *
 * Surfaces: a `settings.section` page in Settings and the bundle configuration
 * slot on the Plugins page (`plugins.bundle.config`).
 *
 * Zero build dependencies: uses only host-provided React (`require('react')`)
 * and renders the QR vector declaratively via React SVG elements (no innerHTML).
 */
window.__ModuleLoader__.load({
  id: 'dsh-feidex-bridge',
  factory(require) {
    const React = require('react')
    const h = React.createElement
    const { useCallback, useEffect, useRef, useState } = React

    const PKG_NAME = 'dsh-feidex-bridge'
    const ROUTES = {
      status: '/dsh-feidex-bridge/status',
      start: '/dsh-feidex-bridge/feishu/register/start',
      poll: '/dsh-feidex-bridge/feishu/register/poll',
      reveal: '/dsh-feidex-bridge/feishu/register/reveal',
      apply: '/dsh-feidex-bridge/feishu/register/apply',
      clear: '/dsh-feidex-bridge/feishu/register/clear',
    }

    async function apiRequest(url, options = {}) {
      const method = options.method || 'GET'
      const headers = {}
      let body
      if (method === 'POST') {
        headers['content-type'] = 'application/json'
        body = JSON.stringify(options.body || {})
      }
      const response = await fetch(url, {
        method,
        headers,
        body,
        credentials: 'same-origin',
        cache: 'no-store',
      })
      const data = await response.json().catch(() => ({}))
      if (!response.ok || data?.ok === false) {
        throw new Error(data?.error || `请求失败 (HTTP ${response.status})`)
      }
      return data
    }

    function formatRemaining(expiresAt, nowMs) {
      if (!expiresAt) return ''
      const secs = Math.max(0, Math.ceil((expiresAt - nowMs) / 1000))
      const mins = Math.floor(secs / 60)
      const rem = secs % 60
      return `${mins}:${String(rem).padStart(2, '0')}`
    }

    const styles = {
      root: {
        display: 'flex',
        flexDirection: 'column',
        gap: '16px',
        padding: '12px 0',
        maxWidth: '680px',
        color: 'var(--dsw-alias-text-primary, #1f2937)',
        fontSize: '13px',
        lineHeight: 1.5,
      },
      card: {
        border: '1px solid var(--dsw-alias-border-primary, rgba(127,127,127,0.22))',
        borderRadius: '10px',
        padding: '16px',
        background: 'var(--dsw-alias-bg-elevated, var(--dsw-alias-bg-secondary, transparent))',
        display: 'flex',
        flexDirection: 'column',
        gap: '12px',
      },
      headerRow: {
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: '8px',
        flexWrap: 'wrap',
      },
      title: {
        margin: 0,
        fontSize: '15px',
        fontWeight: 600,
      },
      muted: {
        color: 'var(--dsw-alias-text-secondary, #6b7280)',
        fontSize: '12px',
      },
      badgeOk: {
        display: 'inline-flex',
        alignItems: 'center',
        padding: '2px 8px',
        borderRadius: '999px',
        fontSize: '12px',
        fontWeight: 500,
        background: 'rgba(16, 185, 129, 0.14)',
        color: '#059669',
      },
      badgeWarn: {
        display: 'inline-flex',
        alignItems: 'center',
        padding: '2px 8px',
        borderRadius: '999px',
        fontSize: '12px',
        fontWeight: 500,
        background: 'rgba(245, 158, 11, 0.16)',
        color: '#b45309',
      },
      grid: {
        display: 'grid',
        gridTemplateColumns: '120px 1fr',
        gap: '6px 12px',
        fontSize: '12px',
        alignItems: 'center',
      },
      code: {
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
        fontSize: '12px',
        wordBreak: 'break-all',
      },
      pre: {
        margin: 0,
        padding: '10px 12px',
        borderRadius: '8px',
        border: '1px solid var(--dsw-alias-border-primary, rgba(127,127,127,0.22))',
        background: 'var(--dsw-alias-bg-tertiary, rgba(127,127,127,0.08))',
        fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace',
        fontSize: '12px',
        whiteSpace: 'pre-wrap',
        wordBreak: 'break-all',
      },
      input: {
        width: '100%',
        boxSizing: 'border-box',
        padding: '7px 10px',
        borderRadius: '6px',
        border: '1px solid var(--dsw-alias-border-primary, rgba(127,127,127,0.3))',
        background: 'var(--dsw-alias-bg-primary, transparent)',
        color: 'inherit',
        fontSize: '13px',
      },
      row: {
        display: 'flex',
        alignItems: 'center',
        gap: '8px',
        flexWrap: 'wrap',
      },
      btnPrimary: {
        padding: '7px 14px',
        borderRadius: '6px',
        border: 'none',
        cursor: 'pointer',
        fontSize: '13px',
        fontWeight: 500,
        background: 'var(--dsw-alias-brand-primary, #2563eb)',
        color: '#ffffff',
      },
      btnSecondary: {
        padding: '6px 12px',
        borderRadius: '6px',
        border: '1px solid var(--dsw-alias-border-primary, rgba(127,127,127,0.3))',
        cursor: 'pointer',
        fontSize: '12px',
        background: 'transparent',
        color: 'inherit',
      },
      qrBox: {
        display: 'flex',
        flexDirection: 'column',
        alignItems: 'center',
        gap: '10px',
        padding: '14px',
        borderRadius: '10px',
        background: 'var(--dsw-alias-bg-tertiary, rgba(127,127,127,0.06))',
      },
      qrFrame: {
        background: '#ffffff',
        padding: '10px',
        borderRadius: '8px',
        border: '1px solid rgba(0, 0, 0, 0.08)',
        display: 'inline-flex',
      },
      errorBox: {
        padding: '8px 10px',
        borderRadius: '6px',
        background: 'rgba(239, 68, 68, 0.12)',
        color: 'var(--dsw-alias-state-error-primary, #dc2626)',
        fontSize: '12px',
      },
      successBox: {
        padding: '8px 10px',
        borderRadius: '6px',
        background: 'rgba(16, 185, 129, 0.12)',
        color: '#059669',
        fontSize: '12px',
      },
      warnBox: {
        padding: '8px 10px',
        borderRadius: '6px',
        background: 'rgba(245, 158, 11, 0.14)',
        color: '#b45309',
        fontSize: '12px',
      },
    }

    function FeidexBridgePanel() {
      const [statusData, setStatusData] = useState(null)
      const [statusLoading, setStatusLoading] = useState(false)
      const [statusError, setStatusError] = useState('')

      const [appName, setAppName] = useState('')
      const [appDesc, setAppDesc] = useState('')
      const [session, setSession] = useState(null)
      const [busyAction, setBusyAction] = useState('')
      const [actionError, setActionError] = useState('')
      const [notice, setNotice] = useState('')
      const [nowMs, setNowMs] = useState(() => Date.now())

      const [revealed, setRevealed] = useState(null)
      const [frontendId, setFrontendId] = useState('dsh')
      const [configPath, setConfigPath] = useState('')
      const [restartService, setRestartService] = useState(true)

      const pollTimerRef = useRef(null)
      const mountedRef = useRef(true)

      useEffect(() => {
        mountedRef.current = true
        return () => {
          mountedRef.current = false
          if (pollTimerRef.current) clearTimeout(pollTimerRef.current)
        }
      }, [])

      const loadStatus = useCallback(async () => {
        setStatusLoading(true)
        setStatusError('')
        try {
          const data = await apiRequest(ROUTES.status)
          if (!mountedRef.current) return
          setStatusData(data)
          if (data?.feidex?.configPath) {
            setConfigPath((prev) => prev || data.feidex.configPath)
          }
          if (data?.feidex?.suggestedFrontendId) {
            setFrontendId((prev) => (prev === 'dsh' || !prev ? data.feidex.suggestedFrontendId : prev))
          }
          setRestartService(Boolean(data?.feidex?.systemdAvailable))
        } catch (error) {
          if (mountedRef.current) {
            setStatusError(error instanceof Error ? error.message : String(error))
          }
        } finally {
          if (mountedRef.current) setStatusLoading(false)
        }
      }, [])

      useEffect(() => {
        void loadStatus()
      }, [loadStatus])

      // Countdown ticker while waiting for QR scan.
      useEffect(() => {
        if (!session || session.status !== 'pending') return
        const id = setInterval(() => {
          if (mountedRef.current) setNowMs(Date.now())
        }, 1000)
        return () => clearInterval(id)
      }, [session?.sessionId, session?.status])

      // Polling loop while registration session is pending.
      useEffect(() => {
        if (pollTimerRef.current) {
          clearTimeout(pollTimerRef.current)
          pollTimerRef.current = null
        }
        if (!session || session.status !== 'pending' || !session.sessionId) return

        const delayMs = Math.max(2000, (Number(session.intervalSeconds) || 5) * 1000)
        let cancelled = false

        const tick = async () => {
          if (cancelled || !mountedRef.current) return
          try {
            const next = await apiRequest(ROUTES.poll, {
              method: 'POST',
              body: { sessionId: session.sessionId },
            })
            if (cancelled || !mountedRef.current) return
            setSession(next)
            if (next.status === 'pending') {
              const nextDelay = Math.max(2000, (Number(next.intervalSeconds) || 5) * 1000)
              pollTimerRef.current = setTimeout(() => { void tick() }, nextDelay)
            } else if (next.status === 'completed') {
              setNotice('飞书 Bot 已创建完成，可一键写入 feidex 配置。')
              void loadStatus()
            }
          } catch (error) {
            if (cancelled || !mountedRef.current) return
            setActionError(error instanceof Error ? error.message : String(error))
            pollTimerRef.current = setTimeout(() => { void tick() }, delayMs)
          }
        }

        pollTimerRef.current = setTimeout(() => { void tick() }, delayMs)
        return () => {
          cancelled = true
          if (pollTimerRef.current) {
            clearTimeout(pollTimerRef.current)
            pollTimerRef.current = null
          }
        }
      }, [session?.sessionId, session?.status, session?.intervalSeconds, loadStatus])

      const handleStart = async () => {
        setBusyAction('start')
        setActionError('')
        setNotice('')
        setRevealed(null)
        try {
          const data = await apiRequest(ROUTES.start, {
            method: 'POST',
            body: {
              appName: appName.trim(),
              appDesc: appDesc.trim(),
            },
          })
          if (!mountedRef.current) return
          setNowMs(Date.now())
          setSession(data)
        } catch (error) {
          if (mountedRef.current) {
            setActionError(error instanceof Error ? error.message : String(error))
          }
        } finally {
          if (mountedRef.current) setBusyAction('')
        }
      }

      const handleToggleReveal = async () => {
        if (!session?.sessionId) return
        if (revealed) {
          setRevealed(null)
          return
        }
        setBusyAction('reveal')
        setActionError('')
        try {
          const data = await apiRequest(ROUTES.reveal, {
            method: 'POST',
            body: { sessionId: session.sessionId },
          })
          if (mountedRef.current) setRevealed(data)
        } catch (error) {
          if (mountedRef.current) {
            setActionError(error instanceof Error ? error.message : String(error))
          }
        } finally {
          if (mountedRef.current) setBusyAction('')
        }
      }

      const handleCopySnippet = async () => {
        if (!session?.sessionId) return
        setBusyAction('copy')
        setActionError('')
        try {
          const secretData = revealed || await apiRequest(ROUTES.reveal, {
            method: 'POST',
            body: { sessionId: session.sessionId },
          })
          if (navigator?.clipboard?.writeText) {
            await navigator.clipboard.writeText(secretData.configSnippet || '')
            if (mountedRef.current) setNotice('已复制包含 app_id / app_secret 的 config.toml 配置片段。')
          } else if (mountedRef.current) {
            setRevealed(secretData)
            setNotice('当前浏览器环境不支持自动剪贴板，已展开配置片段供手动复制。')
          }
        } catch (error) {
          if (mountedRef.current) {
            setActionError(error instanceof Error ? error.message : String(error))
          }
        } finally {
          if (mountedRef.current) setBusyAction('')
        }
      }

      const handleApply = async () => {
        if (!session?.sessionId) return
        setBusyAction('apply')
        setActionError('')
        setNotice('')
        try {
          const data = await apiRequest(ROUTES.apply, {
            method: 'POST',
            body: {
              sessionId: session.sessionId,
              frontendId: frontendId.trim() || 'dsh',
              configPath: configPath.trim(),
              restartService,
            },
          })
          if (!mountedRef.current) return
          if (data?.session) setSession(data.session)
          const applied = data?.applied
          if (applied?.restarted) {
            setNotice(`已写入 ${applied.configPath}（frontend=${applied.frontendId}）并重启 feidex.service。`)
          } else if (applied?.restartWarning) {
            setNotice(`已写入 ${applied.configPath}（frontend=${applied.frontendId}）。`)
          } else {
            setNotice(`已写入 ${applied.configPath}（frontend=${applied.frontendId}），请重启 feidex 使配置生效。`)
          }
          void loadStatus()
        } catch (error) {
          if (mountedRef.current) {
            setActionError(error instanceof Error ? error.message : String(error))
          }
        } finally {
          if (mountedRef.current) setBusyAction('')
        }
      }

      const handleClear = async () => {
        const sid = session?.sessionId
        setSession(null)
        setRevealed(null)
        setActionError('')
        setNotice('')
        if (sid) {
          try {
            await apiRequest(ROUTES.clear, {
              method: 'POST',
              body: { sessionId: sid },
            })
          } catch {
            // ignore clear errors
          }
        }
      }

      const bridgeInfo = statusData?.bridge
      const feidexInfo = statusData?.feidex

      return h(
        'div',
        { style: styles.root },
        // Status card
        h(
          'div',
          { style: styles.card },
          h(
            'div',
            { style: styles.headerRow },
            h('h3', { style: styles.title }, 'Feidex 飞书桥接状态'),
            h(
              'div',
              { style: styles.row },
              bridgeInfo && h(
                'span',
                { style: bridgeInfo.running ? styles.badgeOk : styles.badgeWarn },
                bridgeInfo.running ? `Bridge 运行中（已连接 ${bridgeInfo.clientCount}）` : 'Bridge 未就绪',
              ),
              h(
                'button',
                {
                  type: 'button',
                  style: styles.btnSecondary,
                  disabled: statusLoading,
                  onClick: () => { void loadStatus() },
                },
                statusLoading ? '刷新中…' : '刷新状态',
              ),
            ),
          ),
          statusError && h('div', { style: styles.errorBox }, statusError),
          statusData && h(
            'div',
            { style: styles.grid },
            h('span', { style: styles.muted }, 'Unix Socket'),
            h('span', { style: styles.code }, bridgeInfo?.socketPath || '—'),
            h('span', { style: styles.muted }, 'Feidex 配置'),
            h(
              'span',
              { style: styles.code },
              feidexInfo?.configPath
                ? `${feidexInfo.configPath}${feidexInfo.configExists ? '' : '（尚未创建）'}`
                : '未检测到',
            ),
            h('span', { style: styles.muted }, 'Feidex 程序'),
            h('span', { style: styles.code }, feidexInfo?.feidexBin || '未检测到（将使用直接写入 TOML 模式）'),
            h('span', { style: styles.muted }, '已配置机器人'),
            h(
              'span',
              { style: styles.code },
              feidexInfo?.frontends?.length
                ? feidexInfo.frontends
                    .map((f) => `${f.id || 'default'} [${f.backend}]${f.appId ? ` (${f.appId})` : ''}`)
                    .join(' · ')
                : '暂无',
            ),
          ),
        ),

        // QR Onboarding card
        h(
          'div',
          { style: styles.card },
          h(
            'div',
            { style: styles.headerRow },
            h('h3', { style: styles.title }, '扫码创建飞书 Bot'),
            session && h(
              'button',
              { type: 'button', style: styles.btnSecondary, onClick: () => { void handleClear() } },
              session.status === 'completed' ? '清空凭据并结束' : '取消',
            ),
          ),
          h(
            'div',
            { style: styles.muted },
            '使用飞书手机端扫码自助创建个人应用 Bot，授权完成后可直接写入 feidex 配置并重启服务。',
          ),

          actionError && h('div', { style: styles.errorBox }, actionError),
          notice && h('div', { style: styles.successBox }, notice),
          session?.applied?.restartWarning && h('div', { style: styles.warnBox }, session.applied.restartWarning),

          // Idle / error / expired / denied state -> start form
          (!session || session.status === 'expired' || session.status === 'denied' || session.status === 'error') && h(
            'div',
            { style: { display: 'flex', flexDirection: 'column', gap: '10px' } },
            session?.error && h('div', { style: styles.warnBox }, session.error),
            h(
              'div',
              { style: styles.grid },
              h('label', { style: styles.muted, htmlFor: 'dsh-feidex-app-name' }, '预设名称（可选）'),
              h('input', {
                id: 'dsh-feidex-app-name',
                type: 'text',
                placeholder: '例如：DSH 助手（留空则扫码时在飞书内填写）',
                value: appName,
                onChange: (e) => setAppName(e.target.value),
                style: styles.input,
              }),
              h('label', { style: styles.muted, htmlFor: 'dsh-feidex-app-desc' }, '预设描述（可选）'),
              h('input', {
                id: 'dsh-feidex-app-desc',
                type: 'text',
                placeholder: '例如：DeepSeek Harness 飞书机器人',
                value: appDesc,
                onChange: (e) => setAppDesc(e.target.value),
                style: styles.input,
              }),
            ),
            h(
              'div',
              { style: styles.row },
              h(
                'button',
                {
                  type: 'button',
                  style: styles.btnPrimary,
                  disabled: busyAction === 'start',
                  onClick: () => { void handleStart() },
                },
                busyAction === 'start' ? '正在生成二维码…' : '生成飞书扫码二维码',
              ),
            ),
          ),

          // Pending QR state
          session && session.status === 'pending' && h(
            'div',
            { style: styles.qrBox },
            h(
              'div',
              { style: styles.qrFrame },
              session.qr?.path && h(
                'svg',
                {
                  width: 220,
                  height: 220,
                  viewBox: `0 0 ${session.qr.viewBoxSize} ${session.qr.viewBoxSize}`,
                  shapeRendering: 'crispEdges',
                  role: 'img',
                  'aria-label': '飞书创建 Bot 二维码',
                },
                h('rect', {
                  x: 0,
                  y: 0,
                  width: session.qr.viewBoxSize,
                  height: session.qr.viewBoxSize,
                  fill: '#ffffff',
                }),
                h('path', { d: session.qr.path, fill: '#111827' }),
              ),
            ),
            h(
              'div',
              { style: { fontWeight: 500 } },
              `请打开飞书手机客户端扫描二维码完成创建与授权（剩余 ${formatRemaining(session.expiresAt, nowMs)}）`,
            ),
            h(
              'div',
              { style: styles.row },
              session.qrUrl && h(
                'a',
                {
                  href: session.qrUrl,
                  target: '_blank',
                  rel: 'noopener noreferrer',
                  style: { ...styles.btnSecondary, textDecoration: 'none' },
                },
                '在新标签页打开授权链接',
              ),
              h(
                'button',
                {
                  type: 'button',
                  style: styles.btnSecondary,
                  disabled: busyAction === 'start',
                  onClick: () => { void handleStart() },
                },
                '重新生成二维码',
              ),
            ),
          ),

          // Completed state -> credentials + one-click apply form
          session && session.status === 'completed' && h(
            'div',
            { style: { display: 'flex', flexDirection: 'column', gap: '12px' } },
            h(
              'div',
              { style: styles.grid },
              h('span', { style: styles.muted }, '平台域'),
              h('span', { style: styles.code }, session.domain === 'lark' ? 'lark (open.larksuite.com)' : 'feishu (open.feishu.cn)'),
              h('span', { style: styles.muted }, 'App ID'),
              h('span', { style: styles.code }, session.appId),
              h('span', { style: styles.muted }, 'App Secret'),
              h(
                'div',
                { style: styles.row },
                h('span', { style: styles.code }, revealed?.appSecret || session.appSecretMasked),
                h(
                  'button',
                  {
                    type: 'button',
                    style: styles.btnSecondary,
                    disabled: busyAction === 'reveal',
                    onClick: () => { void handleToggleReveal() },
                  },
                  revealed ? '隐藏' : '显示',
                ),
              ),
            ),

            h(
              'div',
              { style: styles.grid },
              h('label', { style: styles.muted, htmlFor: 'dsh-feidex-frontend-id' }, 'Frontend ID'),
              h('input', {
                id: 'dsh-feidex-frontend-id',
                type: 'text',
                value: frontendId,
                onChange: (e) => setFrontendId(e.target.value),
                placeholder: 'dsh',
                style: styles.input,
              }),
              h('label', { style: styles.muted, htmlFor: 'dsh-feidex-config-path' }, 'config.toml 路径'),
              h('input', {
                id: 'dsh-feidex-config-path',
                type: 'text',
                value: configPath,
                onChange: (e) => setConfigPath(e.target.value),
                placeholder: '/home/you/feidex-daemon/config.toml',
                style: styles.input,
              }),
            ),

            h(
              'label',
              { style: { ...styles.row, cursor: 'pointer', fontSize: '12px' } },
              h('input', {
                type: 'checkbox',
                checked: restartService,
                disabled: !feidexInfo?.systemdAvailable,
                onChange: (e) => setRestartService(e.target.checked),
              }),
              h(
                'span',
                null,
                feidexInfo?.systemdAvailable
                  ? '写入后自动重启 systemd 用户服务 feidex.service'
                  : '未检测到 feidex.service，写入后请手动重启 feidex',
              ),
            ),

            h(
              'div',
              { style: styles.row },
              h(
                'button',
                {
                  type: 'button',
                  style: styles.btnPrimary,
                  disabled: busyAction === 'apply' || !configPath.trim(),
                  onClick: () => { void handleApply() },
                },
                busyAction === 'apply'
                  ? '正在写入配置…'
                  : (restartService && feidexInfo?.systemdAvailable ? '写入 config.toml 并重启 feidex' : '写入 config.toml'),
              ),
              h(
                'button',
                {
                  type: 'button',
                  style: styles.btnSecondary,
                  disabled: busyAction === 'copy',
                  onClick: () => { void handleCopySnippet() },
                },
                '复制完整配置片段',
              ),
            ),

            h(
              'pre',
              { style: styles.pre },
              revealed?.configSnippet || session.configSnippetMasked || '',
            ),
          ),
        ),
      )
    }

    return {
      name: PKG_NAME,
      inject: ['slots'],
      apply(ctx) {
        if (!ctx?.slots) return
        const renderPanel = () => h(FeidexBridgePanel)

        ctx.slots.inject('plugins.bundle.config', () =>
          ctx.slots.register(
            {
              name: 'plugins.bundle.config',
              key: PKG_NAME,
            },
            (ownerProps = {}) => (ownerProps.view === 'summary' ? null : renderPanel()),
          ),
        )

        // DSH 0.3 removed the `settings.plugins.tab` slot together with the
        // "Settings -> Plugins" tab surface. A `settings.section` entry renders
        // the same panel from the Settings navigation on 0.2.x and 0.3.x, while
        // the Plugins page keeps its own copy through `plugins.bundle.config`.
        ctx.slots.inject('settings.section', () =>
          ctx.slots.register(
            {
              name: 'settings.section',
              id: PKG_NAME,
              order: 70,
              label: () => 'Feidex 飞书',
            },
            renderPanel,
          ),
        )

        if (typeof ctx.inject === 'function') {
          ctx.inject(['settingsScope'], (scoped) => {
            scoped?.slots?.inject?.('settings.plugin.item', () =>
              scoped.slots.register(
                {
                  name: 'settings.plugin.item',
                  key: PKG_NAME,
                },
                renderPanel,
              ),
            )
          })
        }
      },
    }
  },
})
