import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'

const here = dirname(fileURLToPath(import.meta.url))

function createReactStub() {
  return {
    createElement: (type, props, ...children) => ({ type, props, children }),
    useState: (value) => [value, () => {}],
    useEffect: () => {},
    useCallback: (fn) => fn,
    useRef: (value) => ({ current: value }),
    Fragment: Symbol('Fragment'),
  }
}

async function loadClientBundle() {
  const source = await readFile(join(here, '..', 'client.js'), 'utf8')
  const registrations = []
  const injections = []
  let registration

  const sandbox = {
    window: { __ModuleLoader__: { load: (received) => { registration = received } } },
  }
  sandbox.globalThis = sandbox
  vm.createContext(sandbox)
  vm.runInContext(source, sandbox)

  const module = registration.factory((specifier) => {
    if (specifier === 'react') return createReactStub()
    throw new Error(`unexpected require: ${specifier}`)
  })

  const slots = {
    inject(name, callback) {
      injections.push(name)
      return callback()
    },
    register(options, component) {
      registrations.push({ name: options.name, options, component })
      return () => {}
    },
  }

  return { registration, module, registrations, injections, slots }
}

test('client half registers the Settings section and the bundle config, and no removed slot', async () => {
  const { registration, module, registrations, injections, slots } = await loadClientBundle()

  assert.equal(registration.id, 'dsh-feidex-bridge')

  module.apply({ slots, inject: () => {} })

  const names = registrations.map((entry) => entry.name)
  assert.deepEqual(names.sort(), ['plugins.bundle.config', 'settings.section'])
  assert.ok(!names.includes('settings.plugins.tab'), 'settings.plugins.tab was removed in DSH 0.3')
  assert.deepEqual(injections.sort(), ['plugins.bundle.config', 'settings.section'])

  const section = registrations.find((entry) => entry.name === 'settings.section')
  assert.equal(section.options.id, 'dsh-feidex-bridge')
  assert.equal(section.options.order, 70)
  assert.equal(section.options.label(), 'Feidex 飞书')

  // The section renders the panel component; the bundle slot hides its summary view.
  const panel = section.component()
  assert.equal(typeof panel, 'object')
  const bundle = registrations.find((entry) => entry.name === 'plugins.bundle.config')
  assert.equal(bundle.options.key, 'dsh-feidex-bridge')
  assert.equal(bundle.component({ view: 'summary' }), null)
  assert.equal(typeof bundle.component({ view: 'page' }), 'object')
})
