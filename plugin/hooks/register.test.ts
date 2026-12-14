import { expect, mock, test } from 'claude-code/testing'
import {
  desktopOff,
  desktopOn,
  formatStatus,
  layoutOf,
  parseCommand,
  sessionKind,
  staleRecords,
  swapBody,
  tail,
  turnOff,
  turnOn,
  USAGE,
  type StatusFacts,
} from './register.js'

// The tests play Claude Code: an engine that composes a fixed prompt, an environment, a clock
// and a file system in memory. The config directory is /cfg unless a test says otherwise.

type Scope = 'shared' | 'session'
type Section = { id: string; text: string; scope: Scope }
type Files = Record<string, string>

const DIR = '/cfg'
const NOW = Date.UTC(2026, 11, 14, 5, 0, 0)
const BODY = 'You are a careful assistant.\n'

const sec = (id: string, scope: Scope = 'session'): Section => ({ id, text: `text of ${id}`, scope })

// The short prompt, with a shared and a session section from another plugin.
const LEAN = [
  sec('lean_body', 'shared'),
  sec('other:shared-note', 'shared'),
  sec('pronouns'),
  sec('memory'),
  sec('env_info_simple'),
  sec('context_management'),
  sec('other:tail'),
]
const FULL = ['intro', 'system', 'doing_tasks', 'actions', 'tools', 'tone'].map(id => sec(id, 'shared')).concat([sec('memory'), sec('env_info_simple')])
const BARE = [sec('bare', 'shared')]
const STRANGE = [sec('opening', 'shared'), sec('memory'), sec('env_info_simple')]
const ids = (sections: readonly { id: string }[]) => sections.map(s => s.id)

type Host = {
  env?: Record<string, string>
  files?: Files
  unreadable?: string[]
  engine?: Section[]
  session?: string | (() => string)
  turns?: number | (() => number)
  // Every $.fs.write is refused with this reason.
  writeFails?: string
}

// Registers every stub the mod may call and returns what it wrote and logged.
const host = (on: any, h: Host = {}) => {
  const files = new Map(Object.entries(h.files ?? {}))
  const unreadable = new Set(h.unreadable ?? [])
  const logs: { text: string; to: string }[] = []
  const registered: { name: string; argumentHint?: string }[] = []
  let writes = 0
  const has = (p: string) => files.has(p) || unreadable.has(p) || [...files.keys()].some(k => k.startsWith(`${p}/`))

  mock.env(on, h.env ?? { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'cli' })
  mock.clock(on, { now: NOW })
  on('prompt.compose', () => ({ sections: h.engine ?? LEAN }))
  on('session.start', () => ({ cwd: '/work' }))
  on('session.id', () => ({ value: typeof h.session === 'function' ? h.session() : (h.session ?? 'sess-1') }))
  on('session.turns', () => ({ value: typeof h.turns === 'function' ? h.turns() : (h.turns ?? 1) }))
  on('command.register', ($: unknown, e: { name: string; argumentHint?: string }) => {
    registered.push(e)
    return { value: { command: e.name } }
  })
  on('ui.log', ($: unknown, e: { text: string; to: string }) => {
    logs.push(e)
    return { value: undefined }
  })
  on('fs.exists', ($: unknown, e: { path: string }) => ({ value: has(e.path) }))
  on('fs.read', ($: unknown, e: { path: string }) => {
    if (unreadable.has(e.path)) return { deny: `EACCES: permission denied, open '${e.path}'` }
    const text = files.get(e.path)
    return text === undefined ? { deny: `ENOENT: no such file or directory, open '${e.path}'` } : { value: text }
  })
  on('fs.write', ($: unknown, e: { path: string; text: string }) => {
    writes += 1
    if (h.writeFails !== undefined) return { deny: h.writeFails }
    files.set(e.path, e.text)
    return { value: undefined }
  })
  on('fs.list', ($: unknown, e: { path: string }) => {
    const names = [...files.keys()].filter(k => k.startsWith(`${e.path}/`)).map(k => k.slice(e.path.length + 1))
    if (names.length === 0) return { deny: `ENOENT: no such file or directory, scandir '${e.path}'` }
    return { value: names.map((name, i) => ({ name, kind: 'file', size: 2, mtimeMs: i, isLink: false })) }
  })
  return { files, logs, registered, writes: () => writes }
}

const facts = (surfaces: string[], traits: string[] = ['lean']) => ({
  model: 'claude-test',
  promptModel: 'claude-test',
  surfaces: surfaces as any,
  tools: [],
  outputStyle: null,
  traits: traits as any,
})

const record = (files: Map<string, string>, session = 'sess-1') => {
  const text = files.get(`${DIR}/state/compose/${session}.json`)
  return text === undefined ? undefined : JSON.parse(text)
}

// ---- Which sessions -----------------------------------------------------------------------

const SWAPPED = ['other:shared-note', 'souffleur:body', 'memory', 'env_info_simple', 'other:tail']
const UNTOUCHED = ids(LEAN)

const ROWS: { name: string; entrypoint: string; surfaces: string[]; traits: string[]; swap: boolean }[] = [
  { name: 'terminal', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean'], swap: true },
  // A background session runs the REPL without a terminal in front of it and still reports one.
  { name: 'background session', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean', 'skills'], swap: true },
  { name: 'VS Code, surfaces reported', entrypoint: 'claude-vscode', surfaces: ['vscode'], traits: ['lean'], swap: true },
  { name: 'VS Code, empty surfaces', entrypoint: 'claude-vscode', surfaces: [], traits: ['lean'], swap: true },
  { name: 'Desktop 2.1.345 and later', entrypoint: 'claude-desktop', surfaces: ['desktop'], traits: ['lean'], swap: true },
  { name: 'older Desktop, empty surfaces', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean'], swap: true },
  { name: 'claude -p from a Desktop Bash tool', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], swap: false },
  { name: 'claude -p', entrypoint: 'sdk-cli', surfaces: [], traits: ['lean', 'print'], swap: false },
  { name: 'Agent SDK, Python', entrypoint: 'sdk-py', surfaces: [], traits: ['print', 'sdk-preset'], swap: false },
  { name: 'Agent SDK, TypeScript', entrypoint: 'sdk-ts', surfaces: [], traits: ['print'], swap: false },
  { name: 'teammate', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean', 'teammate'], swap: false },
]

for (const row of ROWS) {
  test(`session rule: ${row.name} ${row.swap ? 'swaps' : 'passes through'}`, async ($, on) => {
    const { files } = host(on, {
      env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: row.entrypoint },
      files: { [`${DIR}/prompt.md`]: BODY },
    })
    const { sections } = await $.prompt.compose(facts(row.surfaces, row.traits))
    expect(ids(sections)).toEqual(row.swap ? SWAPPED : UNTOUCHED)
    const rec = record(files)
    expect(rec.swapped).toBe(row.swap)
    expect(rec.why).toBe(row.swap ? 'ok' : row.traits.includes('teammate') ? 'teammate' : 'headless')
    expect(rec.entrypoint).toBe(row.entrypoint)
  })
}

test('sessionKind: no entrypoint and no surfaces passes through', () => {
  expect(sessionKind({ surfaces: [], traits: [] }, '')).toBe('headless')
  expect(sessionKind({ surfaces: [], traits: ['teammate'] }, 'claude-desktop')).toBe('teammate')
})

// ---- What the prompt becomes ----------------------------------------------------------------

test('swap: body text as written, shared sections first, memory, env and plugin sections kept in order', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(sections.map(s => [s.id, s.scope])).toEqual([
    ['other:shared-note', 'shared'],
    ['souffleur:body', 'session'],
    ['memory', 'session'],
    ['env_info_simple', 'session'],
    ['other:tail', 'session'],
  ])
  expect(sections[1]?.text).toBe(BODY)
  expect(sections[2]?.text).toBe('text of memory')
})

test('swapBody: an earlier souffleur:body is replaced, not duplicated', () => {
  const out = swapBody([sec('lean_body', 'shared'), sec('souffleur:body'), sec('memory')], 'new')
  expect(ids(out)).toEqual(['souffleur:body', 'memory'])
  expect(out[0]?.text).toBe('new')
})

test('off: the engine prompt goes out unchanged', async ($, on) => {
  const { files, logs } = host(on, { files: { [`${DIR}/prompt.md`]: BODY, [`${DIR}/off`]: '' } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files).why).toBe('off')
  expect(logs).toEqual([])
})

test('missing prompt.md: unchanged, nothing logged', async ($, on) => {
  const { files, logs } = host(on)
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files).why).toBe('no-prompt')
  expect(logs).toEqual([])
})

test('blank prompt.md counts as missing', async ($, on) => {
  const { files, logs } = host(on, { files: { [`${DIR}/prompt.md`]: ' \n\t\n' } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files).why).toBe('blank-prompt')
  expect(logs).toEqual([])
})

test('unreadable prompt.md: unchanged, and the person is told once per session', async ($, on) => {
  const { files, logs } = host(on, { unreadable: [`${DIR}/prompt.md`] })
  const first = await $.prompt.compose(facts(['terminal']))
  await $.prompt.compose(facts(['terminal']))
  expect(ids(first.sections)).toEqual(UNTOUCHED)
  expect(record(files).why).toBe('unreadable-prompt')
  expect(logs).toHaveLength(1)
  expect(logs[0]?.to).toBe('transcript')
  expect(logs[0]?.text).toContain('/cfg/prompt.md')
  expect(logs[0]?.text).toContain('EACCES')
})

test('config directory: HOME when SOUFFLEUR_DIR is empty', async ($, on) => {
  const { files } = host(on, {
    env: { SOUFFLEUR_DIR: '', HOME: '/home/me/', CLAUDE_CODE_ENTRYPOINT: 'cli' },
    files: { '/home/me/.claude/souffleur/prompt.md': BODY },
  })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(SWAPPED)
  expect(files.has('/home/me/.claude/souffleur/state/compose/sess-1.json')).toBe(true)
})

test('config directory: neither SOUFFLEUR_DIR nor HOME passes through and writes nothing', async ($, on) => {
  const { files } = host(on, { env: { CLAUDE_CODE_ENTRYPOINT: 'cli' }, files: { '/.claude/souffleur/prompt.md': BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect([...files.keys()]).toEqual(['/.claude/souffleur/prompt.md'])
})

// ---- Layouts and the compose record -----------------------------------------------------------

const LAYOUTS: { name: string; engine: Section[]; layout: string; kept: string[] }[] = [
  { name: 'lean', engine: LEAN, layout: 'lean', kept: SWAPPED },
  { name: 'full', engine: FULL, layout: 'full', kept: ['souffleur:body', 'memory', 'env_info_simple'] },
  { name: 'bare', engine: BARE, layout: 'bare', kept: ['souffleur:body'] },
  { name: 'unknown', engine: STRANGE, layout: 'unknown', kept: ['souffleur:body', 'memory', 'env_info_simple'] },
]

for (const l of LAYOUTS) {
  test(`layout ${l.name}: swapped and recorded`, async ($, on) => {
    const { files, logs } = host(on, { engine: l.engine, files: { [`${DIR}/prompt.md`]: BODY } })
    const { sections } = await $.prompt.compose(facts(['terminal']))
    await $.prompt.compose(facts(['terminal']))
    expect(ids(sections)).toEqual(l.kept)
    expect(record(files).layout).toBe(l.layout)
    // An unknown layout is the one thing here a person has to look at, and only once.
    expect(logs.map(x => x.to)).toEqual(l.layout === 'unknown' ? ['transcript'] : [])
    if (l.layout === 'unknown') expect(logs[0]?.text).toContain('opening, memory, env_info_simple')
  })
}

test('layoutOf prefers lean_body, then intro, then bare', () => {
  expect(layoutOf(['intro', 'lean_body'])).toBe('lean')
  expect(layoutOf(['bare', 'intro'])).toBe('full')
  expect(layoutOf(['bare'])).toBe('bare')
  expect(layoutOf([])).toBe('unknown')
})

test('compose record: what compose saw and did, under the session id', async ($, on) => {
  const { files } = host(on, {
    env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' },
    files: { [`${DIR}/prompt.md`]: BODY },
    session: 'abc_DEF-123',
  })
  await $.prompt.compose(facts(['desktop'], ['lean', 'skills']))
  expect(record(files, 'abc_DEF-123')).toEqual({
    v: 1,
    at: '2026-12-14T05:00:00.000Z',
    entrypoint: 'claude-desktop',
    surfaces: ['desktop'],
    traits: ['lean', 'skills'],
    model: 'claude-test',
    sections: UNTOUCHED,
    layout: 'lean',
    swapped: true,
    why: 'ok',
  })
})

test('compose record: written again only when what compose saw changes', async ($, on) => {
  const { writes } = host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  await $.prompt.compose(facts(['terminal']))
  await $.prompt.compose(facts(['terminal']))
  await $.prompt.compose(facts(['terminal'], ['lean', 'skills']))
  expect(writes()).toBe(2)
})

test('compose record: a session id that is not a plain name writes no record', async ($, on) => {
  const { files } = host(on, { session: '../../etc/x', files: { [`${DIR}/prompt.md`]: BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(SWAPPED)
  expect([...files.keys()]).toEqual([`${DIR}/prompt.md`])
})

test('a failed record write never changes the prompt', async ($, on) => {
  const { writes } = host(on, { files: { [`${DIR}/prompt.md`]: BODY }, writeFails: 'EROFS: read-only file system' })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(SWAPPED)
  expect(writes()).toBe(1)
})

test('/souffleur off on a read-only config directory says it is still on', async ($, on) => {
  host(on, { writeFails: 'EROFS: read-only file system' })
  const out = await run($, 'off')
  expect(out).toStartWith('souffleur is still on: could not create /cfg/off: ')
  expect(out).toContain('EROFS: read-only file system')
})

// ---- session.start ------------------------------------------------------------------------------

test('session.start registers /souffleur', async ($, on) => {
  const { registered } = host(on)
  await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/work' })
  expect(registered.map(r => r.name)).toEqual(['souffleur'])
  expect(registered[0]?.argumentHint).toBe('status | on | off | desktop on | desktop off')
})

test('session.start still registers /souffleur when old records cannot be pruned', async ($, on) => {
  const old: Files = {}
  for (let i = 0; i < 205; i++) old[`${DIR}/state/compose/s${i}.json`] = '{}'
  const { registered, files } = host(on, { files: old })
  await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/work' })
  expect(registered.map(r => r.name)).toEqual(['souffleur'])
  // This Claude Code may have no $.fs.remove: the records stay, nothing breaks.
  expect(files.size).toBeGreaterThanOrEqual(200)
})

test('staleRecords lists the records past the newest few, and only .json files', () => {
  const entry = (name: string, mtimeMs: number, kind: 'file' | 'dir' = 'file') => ({ name, kind, size: 1, mtimeMs, isLink: false })
  const entries = [entry('a.json', 3), entry('b.json', 1), entry('c.json', 2), entry('d.tmp', 0), entry('e.json', 0, 'dir')]
  expect(staleRecords(entries, 2)).toEqual(['b.json'])
  expect(staleRecords(entries, 5)).toEqual([])
})

// ---- /souffleur subcommands ----------------------------------------------------------------------

const run = async ($: any, args: string) => (await $.command.run({ command: 'souffleur', args })).text as string

test('parseCommand: case and spacing do not matter; empty means status', () => {
  expect(parseCommand('')).toBe('status')
  expect(parseCommand('  Desktop   ON ')).toBe('desktop on')
  expect(parseCommand('OFF')).toBe('off')
  expect(parseCommand('desktop')).toBeUndefined()
  expect(parseCommand('on please')).toBeUndefined()
})

test('/souffleur help and unknown subcommands show the usage', async ($, on) => {
  host(on)
  expect(await run($, 'help')).toBe(USAGE)
  const out = await run($, 'restart')
  expect(out).toContain('Unknown subcommand: restart')
  expect(out).toContain(USAGE)
})

test('/souffleur off creates the off file; again says so', async ($, on) => {
  const { files } = host(on)
  expect(await run($, 'off')).toContain('souffleur is off')
  expect(files.has(`${DIR}/off`)).toBe(true)
  expect(await run($, 'off')).toBe('souffleur is already off.')
})

test('/souffleur on when already on', async ($, on) => {
  host(on)
  expect(await run($, 'on')).toBe('souffleur is already on.')
})

test('/souffleur on where the mod cannot delete files: says which file to delete by hand', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/off`]: '' } })
  const out = await run($, 'on')
  expect(out).toContain('souffleur is still off')
  expect(out).toContain("rm '/cfg/off'")
  expect(files.has(`${DIR}/off`)).toBe(true)
})

test('/souffleur desktop on writes consent', async ($, on) => {
  const { files } = host(on)
  expect(await run($, 'desktop on')).toContain('Desktop: opted in')
  expect(files.has(`${DIR}/consent`)).toBe(true)
})

test('/souffleur desktop on with a pending uninstall the mod cannot delete: no consent, delete by hand', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/uninstall`]: '' } })
  const out = await run($, 'desktop on')
  expect(out).toContain("rm '/cfg/uninstall'")
  expect(out).toContain('/souffleur desktop on again')
  expect(files.has(`${DIR}/consent`)).toBe(false)
})

test('/souffleur desktop off writes uninstall', async ($, on) => {
  const { files } = host(on)
  expect(await run($, 'desktop off')).toContain('Desktop: opted out')
  expect(files.has(`${DIR}/uninstall`)).toBe(true)
})

test('/souffleur desktop off where consent cannot be deleted: says the shim would come back', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/consent`]: '' } })
  const out = await run($, 'desktop off')
  expect(out).toContain('the shim would come back')
  expect(out).toContain("rm '/cfg/consent'")
  expect(files.has(`${DIR}/uninstall`)).toBe(true)
})

test('/souffleur with no config directory says so', async ($, on) => {
  host(on, { env: {} })
  expect(await run($, 'off')).toContain('neither SOUFFLEUR_DIR nor HOME is set')
})

// The switches again, on a Claude Code whose mods can delete files ($.fs.remove, 2.1.345 on).
// The kit of an older version cannot stub that call, so these drive the functions directly.
const fakeHost = (initial: string[]) => {
  const files = new Set(initial)
  const api = {
    fs: {
      exists: async (p: string) => files.has(p),
      write: async (p: string) => void files.add(p),
      remove: async (p: string) => {
        if (!files.delete(p)) throw new Error(`ENOENT: ${p}`)
      },
    },
  }
  return { api: api as any, files }
}

test('on, where the mod can delete files', async () => {
  const { api, files } = fakeHost(['/cfg/off'])
  expect(await turnOn(api, DIR)).toBe('souffleur is on: sessions started from now on use /cfg/prompt.md.')
  expect(files.has('/cfg/off')).toBe(false)
})

test('off then on round trip, where the mod can delete files', async () => {
  const { api, files } = fakeHost([])
  await turnOff(api, DIR)
  expect(files.has('/cfg/off')).toBe(true)
  await turnOn(api, DIR)
  expect(files.size).toBe(0)
})

test('desktop on clears a pending uninstall first, where the mod can delete files', async () => {
  const { api, files } = fakeHost(['/cfg/uninstall'])
  expect(await desktopOn(api, DIR)).toContain('Desktop: opted in')
  expect([...files]).toEqual(['/cfg/consent'])
})

test('desktop off removes consent, where the mod can delete files', async () => {
  const { api, files } = fakeHost(['/cfg/consent'])
  expect(await desktopOff(api, DIR)).toContain('Desktop: opted out')
  expect([...files]).toEqual(['/cfg/uninstall'])
})

test('a removal that fails for another reason names it', async () => {
  const { api } = fakeHost(['/cfg/off'])
  api.fs.remove = async () => {
    throw new Error('EBUSY: resource busy')
  }
  const out = await turnOn(api, DIR)
  expect(out).toContain('(EBUSY: resource busy)')
  expect(out).toContain("rm '/cfg/off'")
})

// ---- /souffleur status ----------------------------------------------------------------------------

const REPORT = {
  v: 1,
  at: '2026-12-14T05:00:00Z',
  build: '0.1.0+3c91ecc',
  source: 'startup',
  surface: 'desktop',
  cli: '/x/claude-code/2.1.345/e2e7c90ab5e3/claude.app/Contents/MacOS/claude.real',
  key: '2.1.345-e2e7c90ab5e3',
  marker: { present: true, valid: true, build: '0.1.0+3c91ecc', mode: 'rewrite', why: 'ok' },
  action: 'none',
  step: '',
  error: '',
  ms: 12,
}

const composed = (over: Record<string, unknown> = {}) =>
  JSON.stringify({
    v: 1,
    at: '2026-12-14T05:00:00.000Z',
    entrypoint: 'claude-desktop',
    surfaces: ['desktop'],
    traits: ['lean'],
    model: 'claude-test',
    sections: UNTOUCHED,
    layout: 'lean',
    swapped: true,
    why: 'ok',
    ...over,
  })

test('status with both reports and shim log lines', async ($, on) => {
  const log = Array.from({ length: 8 }, (_, i) => `line ${i}`).join('\n') + '\n'
  host(on, {
    files: {
      [`${DIR}/prompt.md`]: BODY,
      [`${DIR}/append.md`]: 'Desktop note.\n',
      [`${DIR}/consent`]: '',
      [`${DIR}/state/compose/sess-1.json`]: composed(),
      [`${DIR}/state/sessions/sess-1.json`]: JSON.stringify(REPORT),
      [`${DIR}/log/shim.log`]: log,
    },
  })
  const out = await run($, 'status')
  expect(out).toContain('Config: /cfg')
  expect(out).toContain('Switch: on')
  expect(out).toContain(`prompt.md: ${BODY.length} characters`)
  expect(out).toContain('append.md: 14 characters, replacing the block Desktop appends')
  expect(out).toContain('Desktop: opted in')
  expect(out).toContain('This session: sess-1')
  expect(out).toContain('Prompt: swapped in; layout lean, model claude-test')
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: nothing to do')
  expect(out).toContain('Shim: build 0.1.0+3c91ecc, mode rewrite (ok)')
  expect(out).toContain('Shim log (/cfg/log/shim.log), newest lines:\n  line 3\n  line 4\n  line 5\n  line 6\n  line 7')
  expect(out).not.toContain('line 2')
})

test('status is the default subcommand', async ($, on) => {
  host(on)
  expect(await run($, '')).toContain('This session: sess-1')
})

test('status without any report: compose never ran although /souffleur did', async ($, on) => {
  host(on, { turns: 2 })
  const out = await run($, 'status')
  expect(out).toContain('prompt.md: missing')
  expect(out).toContain('Desktop: not opted in (/souffleur desktop on)')
  expect(out).toContain('prompt.compose never ran in this session')
  expect(out).toContain('sec-default@builtin')
  expect(out).toContain('Hook: no report for this session')
  expect(out).not.toContain('Shim log')
})

test('status before the first request: compose has not run yet, which is no fault', async ($, on) => {
  host(on, { turns: 0 })
  const out = await run($, 'status')
  expect(out).toContain('Prompt: not composed yet')
  expect(out).not.toContain('sec-default@builtin')
})

test('status in a resumed session before its first request: not composed yet', async ($, on) => {
  host(on, { turns: 5 })
  await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/work' })
  expect(await run($, 'status')).toContain('Prompt: not composed yet')
})

test('status in a resumed session after a request that compose never saw: the guard warning', async ($, on) => {
  let turns = 5
  host(on, { turns: () => turns })
  await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/work' })
  turns = 6
  expect(await run($, 'status')).toContain('sec-default@builtin')
})

test('status after /clear, before the new id has composed: not composed yet', async ($, on) => {
  let session = 'before-clear'
  host(on, { turns: 3, session: () => session, files: { [`${DIR}/prompt.md`]: BODY } })
  await $.prompt.compose(facts(['terminal']))
  session = 'after-clear'
  const out = await run($, 'status')
  expect(out).toContain('This session: after-clear')
  expect(out).toContain('Prompt: not composed yet')
})

test('status warns about an unknown layout', async ($, on) => {
  host(on, { files: { [`${DIR}/state/compose/sess-1.json`]: composed({ layout: 'unknown', sections: ['opening', 'memory'] }) } })
  const out = await run($, 'status')
  expect(out).toContain('Warning: Claude Code composed a layout souffleur does not know (sections: opening, memory)')
})

test('status explains a pass-through session', async ($, on) => {
  host(on, {
    files: { [`${DIR}/state/compose/sess-1.json`]: composed({ swapped: false, why: 'headless', entrypoint: 'sdk-cli', surfaces: [] }) },
  })
  expect(await run($, 'status')).toContain('Prompt: not swapped: -p runs and Agent SDK sessions bring their own system prompt (entrypoint sdk-cli)')
})

test('status shows where a Desktop install failed', async ($, on) => {
  const failed = { ...REPORT, action: 'failed', step: 'seal', error: 'codesign: exit 1', marker: { present: false, valid: false } }
  host(on, { files: { [`${DIR}/state/sessions/sess-1.json`]: JSON.stringify(failed) } })
  const out = await run($, 'status')
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: failed at seal: codesign: exit 1')
  expect(out).toContain('Shim: not in use for this session')
})

test('status tells an opted-out Desktop session how to opt in', async ($, on) => {
  const report = { ...REPORT, action: 'no-consent', marker: { present: false, valid: false } }
  host(on, { files: { [`${DIR}/state/sessions/sess-1.json`]: JSON.stringify(report) } })
  expect(await run($, 'status')).toContain('/souffleur desktop on opts in')
})

test('status for a terminal session', async ($, on) => {
  const report = { ...REPORT, surface: 'other', cli: '/usr/local/bin/claude', key: '', marker: { present: false, valid: false } }
  host(on, { files: { [`${DIR}/state/sessions/sess-1.json`]: JSON.stringify(report) } })
  const out = await run($, 'status')
  expect(out).toContain("Hook: ran; this CLI is not the Desktop app's, so there is nothing to install")
  expect(out).not.toContain('Shim:')
})

test('status: a half-written record is reported, not fatal', async ($, on) => {
  host(on, { files: { [`${DIR}/state/sessions/sess-1.json`]: '{"v": 1, "act' } })
  expect(await run($, 'status')).toContain('Hook: the report could not be read')
})

test('status with off set and an uninstall pending', async ($, on) => {
  host(on, { files: { [`${DIR}/off`]: '', [`${DIR}/uninstall`]: '', [`${DIR}/consent`]: '' } })
  const out = await run($, 'status')
  expect(out).toContain('Switch: off; /cfg/off exists, /souffleur on removes it')
  expect(out).toContain('Desktop: opting out')
})

const baseFacts: StatusFacts = {
  dir: DIR,
  build: '0.1.0+3c91ecc',
  off: false,
  prompt: { state: 'ok', text: 'x' },
  append: { state: 'missing' },
  consent: false,
  uninstall: false,
  session: 'sess-1',
  skipped: true,
  compose: { state: 'missing' },
  report: { state: 'missing' },
  shimLog: [],
}

test('formatStatus: build header, blank and unreadable files', () => {
  const out = formatStatus({
    ...baseFacts,
    prompt: { state: 'unreadable', error: 'EACCES' },
    append: { state: 'ok', text: '  \n' },
  })
  expect(out.split('\n')[0]).toBe('souffleur 0.1.0+3c91ecc')
  expect(out).toContain('prompt.md: unreadable (EACCES)')
  expect(out).toContain('append.md: only whitespace, so the block Desktop appends is removed')
})

test('formatStatus: an inherited marker, and a shim older than the plugin', () => {
  const report = (marker: object) => ({ state: 'ok' as const, value: { ...REPORT, marker } })
  expect(formatStatus({ ...baseFacts, report: report({ present: true, valid: false, build: 'x' }) })).toContain('a marker was inherited')
  expect(formatStatus({ ...baseFacts, report: report({ ...REPORT.marker, build: '0.0.9+aaaaaaa' }) })).toContain(
    'Shim: build 0.0.9+aaaaaaa, mode rewrite (ok); the plugin is at 0.1.0+3c91ecc',
  )
})

test('formatStatus: no usable session id', () => {
  expect(formatStatus({ ...baseFacts, session: '' })).toContain('gave no usable session id')
})

test('tail keeps the newest lines and cuts long ones', () => {
  expect(tail('a\n\nb\nc\n', 2)).toEqual(['b', 'c'])
  expect(tail('x'.repeat(400), 1)[0]).toHaveLength(303)
})
