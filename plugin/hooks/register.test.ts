import { expect, mock, test } from 'claude-code/testing'
import {
  cleanPath,
  desktopOff,
  desktopOn,
  ENGINE_IDS,
  formatStatus,
  healVerdict,
  isEngineId,
  layoutOf,
  parseCommand,
  parseDropList,
  resolveConfigDir,
  sessionKind,
  staleRecords,
  swapBody,
  tail,
  turnOff,
  turnOn,
  unmatchableDrops,
  USAGE,
  type StatusFacts,
  withSearchText,
} from './register.js'
import { HOOK_MARKER_NONE, HOOK_REPORT } from './testdata/hook-report.js'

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
const STRANGE = [sec('opening', 'shared'), sec('memory'), sec('env_info_simple')]
const ids = (sections: readonly { id: string }[]) => sections.map(s => s.id)

const bytes = (text: string) => new TextEncoder().encode(text).length

type Host = {
  env?: Record<string, string>
  files?: Files
  unreadable?: string[]
  // Paths that are FIFOs: stat says `other`, and reading one would hang a real session.
  fifos?: string[]
  engine?: Section[]
  session?: string | (() => string)
  turns?: number | (() => number)
  // Every $.fs.write is refused with this reason.
  writeFails?: string
  // The modification time $.fs.list gives a file; by default its place in the listing.
  mtime?: (path: string, i: number) => number
}

// Registers every stub the mod may call and returns what it wrote, read and logged.
const host = (on: any, h: Host = {}) => {
  const files = new Map(Object.entries(h.files ?? {}))
  const unreadable = new Set(h.unreadable ?? [])
  const fifos = new Set(h.fifos ?? [])
  const logs: { text: string; to: string }[] = []
  const registered: { name: string; argumentHint?: string }[] = []
  const reads: { path: string; offset?: number; length?: number }[] = []
  let writes = 0
  const isDir = (p: string) => [...files.keys(), ...unreadable, ...fifos].some(k => k.startsWith(`${p}/`))
  const has = (p: string) => files.has(p) || unreadable.has(p) || fifos.has(p) || isDir(p)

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
  on('fs.stat', ($: unknown, e: { path: string }) => {
    const text = files.get(e.path)
    if (text !== undefined) return { value: { kind: 'file', size: bytes(text), mtimeMs: NOW, isLink: false } }
    if (unreadable.has(e.path)) return { value: { kind: 'file', size: 1, mtimeMs: NOW, isLink: false } }
    if (fifos.has(e.path)) return { value: { kind: 'other', size: 0, mtimeMs: NOW, isLink: false } }
    if (isDir(e.path)) return { value: { kind: 'dir', size: 0, mtimeMs: NOW, isLink: false } }
    return { deny: `stat ${e.path} failed: ENOENT` }
  })
  on('fs.read', ($: unknown, e: { path: string; offset?: number; length?: number }) => {
    reads.push({ path: e.path, offset: e.offset, length: e.length })
    if (unreadable.has(e.path)) return { deny: `EACCES: permission denied, open '${e.path}'` }
    if (fifos.has(e.path)) return { deny: `a range reads only a file: ${e.path}` }
    const text = files.get(e.path)
    if (text === undefined) return { deny: `ENOENT: no such file or directory, open '${e.path}'` }
    // Character offsets stand in for byte offsets: the files here are ASCII past their start.
    return { value: text.slice(e.offset ?? 0) }
  })
  on('fs.write', ($: unknown, e: { path: string; text: string }) => {
    writes += 1
    if (h.writeFails !== undefined) return { deny: h.writeFails }
    files.set(e.path, e.text)
    return { value: undefined }
  })
  on('fs.list', ($: unknown, e: { path: string }) => {
    const children = new Map<string, 'file' | 'dir'>()
    for (const k of files.keys()) {
      if (!k.startsWith(`${e.path}/`)) continue
      const rest = k.slice(e.path.length + 1)
      const cut = rest.indexOf('/')
      children.set(cut < 0 ? rest : rest.slice(0, cut), cut < 0 ? 'file' : 'dir')
    }
    if (children.size === 0) return { deny: `ENOENT: no such file or directory, scandir '${e.path}'` }
    return {
      value: [...children].map(([name, kind], i) => ({
        name,
        kind,
        size: kind === 'file' ? bytes(files.get(`${e.path}/${name}`) ?? '') : 0,
        mtimeMs: kind === 'file' ? (h.mtime?.(`${e.path}/${name}`, i) ?? i) : 0,
        isLink: false,
      })),
    }
  })
  return { files, logs, registered, reads, writes: () => writes }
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

const run = async ($: any, args: string) => (await $.command.run({ command: 'souffleur', args })).text as string

// Every report here starts from what the hook writes (testdata/hook-report.ts, which
// internal/hook's TestReportFixture checks against the hook itself), and a marker is always one
// of the shapes the hook writes: ours, none, or another state with the marker's own values.
const REPORT = HOOK_REPORT
const NO_MARKER = HOOK_MARKER_NONE
// The marker of a report whose hook failed before it found the CLI: no state.
const NO_CLI_MARKER = { ...HOOK_MARKER_NONE, state: '' }
// A marker as the hook writes it for a shim that sets no dir (one older than the key).
const { sameDir: _sameDir, ...MARKER_WITHOUT_DIR } = HOOK_REPORT.marker

const reportFile = (over: Record<string, unknown> = {}, session = 'sess-1'): Files => ({
  [`${DIR}/state/sessions/${session}.json`]: JSON.stringify({ ...REPORT, ...over }),
})

// ---- Which sessions -----------------------------------------------------------------------

// pronouns and context_management are session mechanics, not the body: they stay.
const SWAPPED = ['other:shared-note', 'souffleur:body', 'pronouns', 'memory', 'env_info_simple', 'context_management', 'other:tail']
const UNTOUCHED = ids(LEAN)

// What real sessions carry: Desktop and VS Code run the CLI with a piped stdout, so they are
// non-interactive and carry `print` just as -p and the SDK do (finding mod#0). surfaces lists the
// clients attached at that render, whatever the version: Desktop CLI 2.1.345 composed with
// ["desktop"] in some sessions and [] in others (a session claimed from a prewarmed spare, one
// started by another session). claudecode is the CLAUDECODE the CLI's own environment holds:
// Claude Code sets it for the commands a session runs, and the Desktop app does not.
type Row = { name: string; entrypoint: string; surfaces: string[]; traits: string[]; claudecode?: string; report?: string; swap: boolean; why?: string }
const ROWS: Row[] = [
  { name: 'terminal', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean'], swap: true },
  // A background session runs the REPL without a terminal in front of it and still reports one.
  { name: 'background session', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean', 'skills'], swap: true },
  // An interactive claude started from another session's Bash tool is still a terminal session.
  { name: 'terminal started inside another session (CLAUDECODE set)', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean'], claudecode: '1', swap: true },
  { name: 'VS Code', entrypoint: 'claude-vscode', surfaces: ['vscode'], traits: ['lean', 'print'], swap: true },
  { name: 'Desktop with surfaces ["desktop"]', entrypoint: 'claude-desktop', surfaces: ['desktop'], traits: ['lean', 'print'], swap: true },
  // CLAUDECODE only matters where the engine gives no surfaces.
  { name: 'Desktop with surfaces ["desktop"] and CLAUDECODE set', entrypoint: 'claude-desktop', surfaces: ['desktop'], traits: ['lean', 'print'], claudecode: '1', report: 'other', swap: true },
  // A Desktop session without surfaces and without CLAUDECODE: swapped unless its report says other.
  { name: 'Desktop without surfaces, report says desktop', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print', 'skills'], report: 'desktop', swap: true },
  { name: 'Desktop over SSH without surfaces, report says ssh', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], report: 'ssh', swap: true },
  { name: 'Desktop without surfaces, no report (hooks off, SSH host, launch.sh gave up, report not written yet)', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], swap: true },
  { name: 'Desktop without surfaces whose hook failed before it classified', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], report: '', swap: true },
  { name: 'Desktop without surfaces, CLAUDECODE empty, no report', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], claudecode: '', swap: true },
  { name: 'claude-desktop entrypoint without CLAUDECODE, report says other', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], report: 'other', swap: false, why: 'headless' },
  // CLAUDECODE set: a claude started inside another session, such as a claude -p from a Desktop
  // session's Bash tool, which inherits the entrypoint. Whatever its report says.
  { name: 'claude -p from a Desktop Bash tool (CLAUDECODE set), report says other', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], claudecode: '1', report: 'other', swap: false, why: 'headless' },
  { name: 'claude -p from a Desktop Bash tool (CLAUDECODE set), no report', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], claudecode: '1', swap: false, why: 'headless' },
  { name: 'claude-desktop entrypoint with CLAUDECODE set, report says desktop', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], claudecode: '1', report: 'desktop', swap: false, why: 'headless' },
  { name: 'claude-desktop entrypoint with CLAUDECODE set, report says ssh', entrypoint: 'claude-desktop', surfaces: [], traits: ['lean', 'print'], claudecode: '1', report: 'ssh', swap: false, why: 'headless' },
  { name: 'claude -p', entrypoint: 'sdk-cli', surfaces: [], traits: ['lean', 'print'], swap: false, why: 'headless' },
  // A report never makes -p swap: the fallback is for the Desktop entrypoint alone.
  { name: 'claude -p with a desktop report', entrypoint: 'sdk-cli', surfaces: [], traits: ['lean', 'print'], report: 'desktop', swap: false, why: 'headless' },
  { name: 'Agent SDK, Python', entrypoint: 'sdk-py', surfaces: [], traits: ['print', 'sdk-preset'], swap: false, why: 'headless' },
  { name: 'Agent SDK, TypeScript', entrypoint: 'sdk-ts', surfaces: [], traits: ['print'], swap: false, why: 'headless' },
  // Finding mod#7, settled in design.md: a teammate in a tmux or iTerm pane is its own terminal
  // session, without the `teammate` trait, and is swapped like one.
  { name: 'pane teammate (tmux or iTerm)', entrypoint: 'cli', surfaces: ['terminal'], traits: ['lean'], swap: true },
]

for (const row of ROWS) {
  test(`session rule: ${row.name} ${row.swap ? 'swaps' : 'passes through'}`, async ($, on) => {
    const { files } = host(on, {
      env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: row.entrypoint, ...(row.claudecode === undefined ? {} : { CLAUDECODE: row.claudecode }) },
      files: { [`${DIR}/prompt.md`]: BODY, ...(row.report === undefined ? {} : reportFile({ surface: row.report })) },
    })
    const { sections } = await $.prompt.compose(facts(row.surfaces, row.traits))
    expect(ids(sections)).toEqual(row.swap ? SWAPPED : UNTOUCHED)
    const rec = record(files)
    expect(rec.swapped).toBe(row.swap)
    expect(rec.why).toBe(row.swap ? 'ok' : (row.why ?? ''))
    expect(rec.entrypoint).toBe(row.entrypoint)
  })
}

test('in-process teammate: passes through and leaves the record alone', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal'], ['lean', 'teammate']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files)).toBeUndefined()
})

test('sessionKind: without surfaces, the claude-desktop entrypoint swaps unless CLAUDECODE is set or the report says other', () => {
  const none: Parameters<typeof sessionKind>[0] = { surfaces: [], traits: ['print'] }
  expect(sessionKind({ surfaces: [], traits: [] }, '', false)).toBe('headless')
  expect(sessionKind({ surfaces: [], traits: ['teammate'] }, 'claude-desktop', false, 'desktop')).toBe('teammate')
  expect(sessionKind({ surfaces: ['desktop'], traits: ['print'] }, 'claude-desktop', true, 'other')).toBe('swap')
  expect(sessionKind(none, 'claude-vscode', false, 'desktop')).toBe('headless')
  for (const report of ['desktop', 'ssh', 'other', '']) {
    expect([report, sessionKind(none, 'claude-desktop', true, report)]).toEqual([report, 'headless'])
    expect([report, sessionKind(none, 'claude-desktop', false, report)]).toEqual([report, report === 'other' ? 'headless' : 'swap'])
  }
  expect(sessionKind(none, 'claude-desktop', false)).toBe('swap')
})

test('CLAUDECODE set: the hook report is not read', async ($, on) => {
  const { reads, files } = host(on, {
    env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop', CLAUDECODE: '1' },
    files: { [`${DIR}/prompt.md`]: BODY, ...reportFile({ surface: 'desktop' }) },
  })
  const { sections } = await $.prompt.compose(facts([], ['lean', 'print']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files).why).toBe('headless')
  expect(reads.filter(r => r.path.includes('/state/sessions/'))).toEqual([])
})

// The report's answer belongs to the process (its executable never changes), so it holds for later
// session ids in the same process, including after that report is pruned.
test('Desktop fallback: once a report said other, a pruned report does not turn the swap on', async ($, on) => {
  let session = 'sess-1'
  const { files } = host(on, {
    env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' },
    files: { [`${DIR}/prompt.md`]: BODY, ...reportFile({ surface: 'other' }) },
    session: () => session,
  })
  await $.prompt.compose(facts([], ['lean', 'print']))
  files.delete(`${DIR}/state/sessions/sess-1.json`)
  // The same process after /clear: a new id whose report is not there yet.
  session = 'sess-2'
  const { sections } = await $.prompt.compose(facts([], ['lean', 'print']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files, 'sess-2').why).toBe('headless')
})

test('Desktop without surfaces: a render before the hook report is written swaps already', async ($, on) => {
  const { files } = host(on, { env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' }, files: { [`${DIR}/prompt.md`]: BODY } })
  const first = await $.prompt.compose(facts([], ['lean', 'print']))
  expect(ids(first.sections)).toEqual(SWAPPED)
  files.set(`${DIR}/state/sessions/sess-1.json`, JSON.stringify(REPORT))
  const second = await $.prompt.compose(facts([], ['lean', 'print']))
  expect(ids(second.sections)).toEqual(SWAPPED)
  expect(record(files).why).toBe('ok')
})

// ---- What the prompt becomes (finding mod#1) -----------------------------------------------

test('swap: body text as written, shared sections first, every other section kept in order', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(sections.map(s => [s.id, s.scope])).toEqual([
    ['other:shared-note', 'shared'],
    ['souffleur:body', 'session'],
    ['pronouns', 'session'],
    ['memory', 'session'],
    ['env_info_simple', 'session'],
    ['context_management', 'session'],
    ['other:tail', 'session'],
  ])
  expect(sections[1]?.text).toBe(BODY)
  expect(sections[3]?.text).toBe('text of memory')
})

test('swap keeps the session mechanics: background jobs, focus view, the message tool, skills', async ($, on) => {
  const mechanics = ['communication', 'session_guidance', 'memory', 'env_info_static', 'bg-session', 'context_management', 'brief', 'focus_mode', 'act_dont_rederive']
  const engine = [sec('lean_body', 'shared'), sec('memory_static', 'shared'), ...mechanics.map(id => sec(id))]
  const { files } = host(on, { engine, files: { [`${DIR}/prompt.md`]: BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal'], ['lean', 'sdk-preset']))
  expect(ids(sections)).toEqual(['memory_static', 'souffleur:body', ...mechanics])
  expect(record(files).dropped).toEqual(['lean_body'])
})

test('swap drops the six sections of the full body', () => {
  const out = swapBody(FULL, 'new')
  expect(ids(out.sections)).toEqual(['souffleur:body', 'memory', 'env_info_simple'])
  expect(out.dropped).toEqual(['intro', 'system', 'doing_tasks', 'actions', 'tools', 'tone'])
})

// Another plugin's sections are never the engine's, whatever the plugin is called: one named like
// an engine body section ('tools', 'tone') adds 'tools:policy', and the swap leaves it where it was.
test('swap keeps a section of a plugin named like an engine body section, in its place', () => {
  const engine = [...FULL.slice(0, 5), sec('tone', 'shared'), sec('tools:policy', 'shared'), sec('tone:L', 'shared'), sec('memory'), sec('env_info_simple'), sec('system:note')]
  const out = swapBody(engine, 'new')
  expect(ids(out.sections)).toEqual(['tools:policy', 'tone:L', 'souffleur:body', 'memory', 'env_info_simple', 'system:note'])
  expect(out.dropped).toEqual(['intro', 'system', 'doing_tasks', 'actions', 'tools', 'tone'])
  expect(out.pluginSections).toEqual(['tools:policy', 'tone:L', 'system:note'])
})

test('swapBody: an earlier souffleur:body is replaced, not duplicated', () => {
  const out = swapBody([sec('lean_body', 'shared'), sec('souffleur:body'), sec('memory')], 'new')
  expect(ids(out.sections)).toEqual(['souffleur:body', 'memory'])
  expect(out.sections[0]?.text).toBe('new')
})

// The types say "a plugin's own is <plugin>:<name>; a bare name is the engine's", and the engine
// emits its ids without any ':' (2.1.332 cuts them at the first one; real 2.1.345 compose records hold none).
test("isEngineId: a bare name is the engine's, every id with a colon is another plugin's, whatever the plugin is called", () => {
  expect(isEngineId('memory')).toBe(true)
  expect(isEngineId('a_new_engine_section')).toBe(true)
  expect(isEngineId('memory:L')).toBe(false)
  expect(isEngineId('lean_body:x')).toBe(false)
  expect(isEngineId('tools:policy')).toBe(false)
  expect(isEngineId('memory:notes')).toBe(false)
  expect(isEngineId('other-mod:body')).toBe(false)
  expect(isEngineId('other:tail')).toBe(false)
  for (const id of ['lean_body', 'intro', 'system', 'doing_tasks', 'actions', 'tools', 'tone', 'bg-session', 'focus_mode', 'brief', 'session_guidance']) {
    expect(ENGINE_IDS.has(id)).toBe(true)
  }
})

// ---- websearch.md ---------------------------------------------------------------------------

const searched = async ($: any, on: any, h: Host, query = 'mersenne primes', tool = 'WebSearch'): Promise<unknown[]> => {
  host(on, h)
  const seen: unknown[] = []
  on('tool.call', ($$: unknown, e: Record<string, unknown>) => {
    seen.push(e.query, e.allowed_domains)
    return { result: 'ok' }
  })
  await $.tool.call({ tool, query, allowed_domains: ['example.org'] })
  return seen
}
const SEARCH = `${DIR}/websearch.md`

test('websearch.md goes in front of the query, and the other arguments stay', async ($, on) => {
  expect(await searched($, on, { files: { [SEARCH]: '\uFEFF  Search the string literally.\nQuery:\n\n' } })).toEqual([
    'Search the string literally.\nQuery:\n\nmersenne primes',
    ['example.org'],
  ])
})

for (const [name, h] of Object.entries<Host>({
  missing: { files: { [`${DIR}/prompt.md`]: BODY } },
  blank: { files: { [SEARCH]: ' \n' } },
  unreadable: { unreadable: [SEARCH] },
  'a FIFO': { fifos: [SEARCH] },
  off: { files: { [SEARCH]: 'text', [`${DIR}/off`]: '' } },
  'no config directory': { env: {}, files: { [SEARCH]: 'text' } },
})) {
  test(`websearch.md: ${name} leaves the query alone`, async ($, on) => {
    expect((await searched($, on, h))[0]).toBe('mersenne primes')
  })
}

test('websearch.md touches no other tool, and a query that already starts with it and a blank line', async ($, on) => {
  expect((await searched($, on, { files: { [SEARCH]: 'text' } }, 'q', 'mcp__lab__search'))[0]).toBe('q')
  expect(withSearchText(' text ', 'text\n\nq')).toBe('text\n\nq')
  expect(withSearchText('text', 'q')).toBe('text\n\nq')
})

// Audit 26-12-15, websearch.md 1: the check was query.includes(text).
test('websearch.md: a query that only contains the text, or starts with it without a blank line, still gets it', async ($, on) => {
  expect((await searched($, on, { files: { [SEARCH]: 'English\n' } }, 'English grammar rules'))[0]).toBe('English\n\nEnglish grammar rules')
  expect(withSearchText('English', 'rules of English')).toBe('English\n\nrules of English')
  expect(withSearchText('English', 'English\nrules')).toBe('English\n\nEnglish\nrules')
})

// Audit 26-12-15, websearch.md 3: a blank query became websearch.md alone.
test('websearch.md: a blank query goes on as it came', async ($, on) => {
  expect((await searched($, on, { files: { [SEARCH]: 'PROTO' } }, ''))[0]).toBe('')
  expect(withSearchText('PROTO', ' \n\t')).toBe(' \n\t')
})

test('formatStatus: websearch.md shows only when it is there', () => {
  const line = (search: typeof baseFacts.search) => formatStatus({ ...baseFacts, search }).split('\n').filter(l => l.startsWith('websearch.md'))
  expect(line({ state: 'missing' })).toEqual([])
  expect(line({ state: 'ok', text: 'four' })).toEqual(['websearch.md: 4 characters, put before each WebSearch query'])
  expect(line({ state: 'ok', text: ' ' })).toEqual(['websearch.md: only whitespace, so WebSearch queries are left as they are'])
  expect(line({ state: 'unreadable', error: 'x' })).toEqual(['websearch.md: unreadable (x)'])
})

// Audit 26-12-15, websearch.md 2: while off, the line still said the text went before each query.
test('status while off: websearch.md is not put before queries until /souffleur on', async ($, on) => {
  host(on, { files: { [SEARCH]: 'four', [`${DIR}/off`]: '' } })
  const lines = (await run($, 'status')).split('\n').filter(l => l.startsWith('websearch.md'))
  expect(lines).toEqual(['websearch.md: 4 characters; WebSearch queries are left as they are until /souffleur on'])
  const off = (search: typeof baseFacts.search) => formatStatus({ ...baseFacts, off: true, search }).split('\n').filter(l => l.startsWith('websearch.md'))
  expect(off({ state: 'ok', text: ' ' })).toEqual(['websearch.md: only whitespace, so WebSearch queries are left as they are'])
  expect(off({ state: 'unreadable', error: 'x' })).toEqual(['websearch.md: unreadable (x)'])
})

// While off exists the shim passes everything through, so append.md replaces nothing until /souffleur on.
test('status while off: append.md does not replace the block Desktop appends until /souffleur on', async ($, on) => {
  host(on, { files: { [`${DIR}/append.md`]: 'Desktop note.\n', [`${DIR}/off`]: '' } })
  const lines = (await run($, 'status')).split('\n').filter(l => l.startsWith('append.md'))
  expect(lines).toEqual(['append.md: 14 characters; the block Desktop appends is left as it is until /souffleur on'])
  const line = (off: boolean, append: typeof baseFacts.append) => formatStatus({ ...baseFacts, off, append }).split('\n').filter(l => l.startsWith('append.md'))
  // On, nothing changes.
  expect(line(false, { state: 'ok', text: 'four' })).toEqual(['append.md: 4 characters, replacing the block Desktop appends'])
  expect(line(false, { state: 'ok', text: ' \n' })).toEqual(['append.md: only whitespace, so the block Desktop appends is removed'])
  // Off: a blank file would remove the block once souffleur is on, and until then nothing is removed.
  expect(line(true, { state: 'ok', text: ' \n' })).toEqual([
    'append.md: only whitespace, so the block Desktop appends is removed once souffleur is on; until then it is left as it is',
  ])
  // A missing or unreadable file reads the same on and off.
  for (const off of [false, true]) {
    expect(line(off, { state: 'missing' })).toEqual(['append.md: missing, so the block Desktop appends is left as it is'])
    expect(line(off, { state: 'unreadable', error: 'x' })).toEqual(['append.md: unreadable (x)'])
  }
})

test('drop-sections: drops the engine sections it names, never a section of another plugin', async ($, on) => {
  const engine = [sec('lean_body', 'shared'), sec('pronouns'), sec('communication'), sec('memory'), sec('other:tail')]
  const dropText = '\uFEFF# what I do not want\npronouns   # its own comment\n\ncommunication\nother:tail\n'
  const { files } = host(on, { engine, files: { [`${DIR}/prompt.md`]: BODY, [`${DIR}/drop-sections`]: dropText } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(['souffleur:body', 'memory', 'other:tail'])
  const rec = record(files)
  expect(rec.dropped).toEqual(['lean_body', 'pronouns', 'communication'])
  expect(rec.pluginSections).toEqual(['other:tail'])
  const out = await run($, 'status')
  expect(out).toContain('Also dropped (drop-sections): pronouns, communication')
  // other:tail is a line that can never match, and status says so.
  expect(out).toContain("drop-sections: pronouns, communication, other:tail\n  Warning: other:tail can never match: an id with ':' belongs to another plugin")
})

// A plugin named like an engine section adds '<name>:<something>'; naming the engine's section
// in drop-sections, or swapping the body, must leave that plugin's section alone.
test("drop-sections: a plugin named like an engine section keeps its section, and status lists it as the plugin's", async ($, on) => {
  const engine = [sec('lean_body', 'shared'), sec('tools:policy', 'shared'), sec('memory'), sec('memory:notes'), sec('other:tail')]
  const { files } = host(on, { engine, files: { [`${DIR}/prompt.md`]: BODY, [`${DIR}/drop-sections`]: 'memory\n' } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(['tools:policy', 'souffleur:body', 'memory:notes', 'other:tail'])
  const rec = record(files)
  expect(rec.dropped).toEqual(['lean_body', 'memory'])
  expect(rec.pluginSections).toEqual(['tools:policy', 'memory:notes', 'other:tail'])
  const out = await run($, 'status')
  expect(out).toContain('Also dropped (drop-sections): memory')
  expect(out).toContain('Sections other plugins added, sent with it: tools:policy, memory:notes, other:tail')
  expect(out).not.toContain('can never match')
})

test('drop-sections: an entry with a colon matches nothing, an exact name drops only that section', () => {
  const engine = [sec('lean_body', 'shared'), sec('memory:L'), sec('memory')]
  expect(ids(swapBody(engine, 'b', ['memory:L']).sections)).toEqual(['souffleur:body', 'memory:L', 'memory'])
  expect(ids(swapBody(engine, 'b', ['memory']).sections)).toEqual(['souffleur:body', 'memory:L'])
  expect(unmatchableDrops(['memory', 'memory:L', 'tone', 'a:b:c'])).toEqual(['memory:L', 'a:b:c'])
})

test('status: drop-sections lines that can never match are pointed out, once each', () => {
  const lines = (text: string) => formatStatus({ ...baseFacts, drop: { state: 'ok', text } }).split('\n').filter(l => l.startsWith('drop-sections') || l.includes('can never match'))
  expect(lines('pronouns\n')).toEqual(['drop-sections: pronouns'])
  expect(lines('tone:L\n# c\nmemory:notes # x\n')).toEqual([
    'drop-sections: tone:L, memory:notes',
    "  Warning: tone:L, memory:notes can never match: an id with ':' belongs to another plugin, and souffleur never drops those.",
  ])
  expect(lines('# nothing\n')).toEqual(['drop-sections: no ids'])
})

test('parseDropList: one id per line, comments and blank lines skipped', () => {
  expect(parseDropList('a\n  b  \n# c\nd # e\n\n')).toEqual(['a', 'b', 'd'])
})

test('drop-sections is not applied when nothing is swapped', async ($, on) => {
  host(on, { files: { [`${DIR}/drop-sections`]: 'memory\n' } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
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

test('prompt.md with a UTF-8 BOM: the BOM is not sent', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: `\uFEFF${BODY}` } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(sections[1]?.text).toBe(BODY)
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

test('a FIFO where prompt.md belongs is never read, so it cannot hang the request', async ($, on) => {
  const { files, reads, logs } = host(on, { fifos: [`${DIR}/prompt.md`] })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(reads.filter(r => r.path === `${DIR}/prompt.md`)).toEqual([])
  expect(record(files).why).toBe('unreadable-prompt')
  expect(logs[0]?.text).toContain('not a regular file')
})

test('prompt.md over 4 MiB reads as unreadable, and every read asks for a bounded range', async ($, on) => {
  const { files, reads } = host(on, { files: { [`${DIR}/prompt.md`]: 'x'.repeat((4 << 20) + 1), [`${DIR}/drop-sections`]: 'pronouns\n' } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect(record(files).why).toBe('unreadable-prompt')
  expect(reads.filter(r => r.path === `${DIR}/prompt.md`)).toEqual([])
  files.set(`${DIR}/prompt.md`, BODY)
  await $.prompt.compose(facts(['terminal']))
  expect(reads.length).toBeGreaterThan(0)
  for (const r of reads) expect([r.offset, r.length]).toEqual([0, 4 << 20])
})

// ---- The config directory (finding contract#3) ---------------------------------------------

test('resolveConfigDir mirrors internal/config.Dir', () => {
  const cases: [string, string, string][] = [
    ['', '/h', '/h/.claude/souffleur'],
    ['/x/y/', '/h', '/x/y'],
    ['~/s', '/h', '/h/s'],
    ['rel/dir', '/h', '/h/.claude/souffleur'],
    ['~', '/h', '/h/.claude/souffleur'],
    ['./x', '/h', '/h/.claude/souffleur'],
    ['~/', '/h', '/h'],
    ['//a/./b/../c//', '/h', '/a/c'],
    ['', '/home/me/', '/home/me/.claude/souffleur'],
    ['/abs', '', '/abs'],
    ['~/s', '', ''],
    ['rel', '', ''],
  ]
  for (const [dir, home, want] of cases) expect([dir, home, resolveConfigDir(dir, home)]).toEqual([dir, home, want])
})

test('cleanPath folds dots and slashes as Go does', () => {
  expect(cleanPath('/a/../../b')).toBe('/b')
  expect(cleanPath('a/../../b')).toBe('../b')
  expect(cleanPath('/')).toBe('/')
  expect(cleanPath('')).toBe('.')
})

test('config directory: a relative SOUFFLEUR_DIR is ignored, so nothing lands in the project', async ($, on) => {
  const { files } = host(on, {
    env: { SOUFFLEUR_DIR: '~souf', HOME: '/home/me', CLAUDE_CODE_ENTRYPOINT: 'cli' },
    files: { '/home/me/.claude/souffleur/prompt.md': BODY },
  })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(SWAPPED)
  expect([...files.keys()].filter(k => !k.startsWith('/home/me/.claude/souffleur/'))).toEqual([])
})

test('config directory: a leading ~/ is expanded against HOME', async ($, on) => {
  const { files } = host(on, {
    env: { SOUFFLEUR_DIR: '~/souf', HOME: '/home/me', CLAUDE_CODE_ENTRYPOINT: 'cli' },
    files: { '/home/me/souf/prompt.md': BODY },
  })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(SWAPPED)
  expect(files.has('/home/me/souf/state/compose/sess-1.json')).toBe(true)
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

test('config directory: a relative SOUFFLEUR_DIR and no HOME pass through and write nothing', async ($, on) => {
  const { files } = host(on, { env: { SOUFFLEUR_DIR: 'souf', CLAUDE_CODE_ENTRYPOINT: 'cli' }, files: { 'souf/prompt.md': BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(UNTOUCHED)
  expect([...files.keys()]).toEqual(['souf/prompt.md'])
  expect(await run($, 'status')).toContain('SOUFFLEUR_DIR is not an absolute path and HOME is not set')
})

// ---- Layouts and the compose record -----------------------------------------------------------

const LAYOUTS: { name: string; engine: Section[]; layout: string; kept: string[] }[] = [
  { name: 'lean', engine: LEAN, layout: 'lean', kept: SWAPPED },
  { name: 'full', engine: FULL, layout: 'full', kept: ['souffleur:body', 'memory', 'env_info_simple'] },
  { name: 'unknown', engine: STRANGE, layout: 'unknown', kept: ['opening', 'souffleur:body', 'memory', 'env_info_simple'] },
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

test('layoutOf prefers lean_body, then intro', () => {
  expect(layoutOf(['intro', 'lean_body'])).toBe('lean')
  expect(layoutOf(['bare', 'intro'])).toBe('full')
  expect(layoutOf(['bare'])).toBe('unknown')
  expect(layoutOf([])).toBe('unknown')
})

test('compose record: what compose saw and did, under the session id', async ($, on) => {
  const { files } = host(on, {
    env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' },
    files: { [`${DIR}/prompt.md`]: BODY },
    session: 'abc_DEF-123',
  })
  await $.prompt.compose(facts(['desktop'], ['lean', 'print', 'skills']))
  expect(record(files, 'abc_DEF-123')).toEqual({
    v: 1,
    at: '2026-12-14T05:00:00.000Z',
    entrypoint: 'claude-desktop',
    surfaces: ['desktop'],
    traits: ['lean', 'print', 'skills'],
    model: 'claude-test',
    sections: UNTOUCHED,
    dropped: ['lean_body'],
    pluginSections: ['other:shared-note', 'other:tail'],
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

// Findings mod#5 and contract#9: the hook and other sessions prune the newest 200 records.
test('compose record: a pruned record is written again at the next compose', async ($, on) => {
  const { files, writes } = host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  await $.prompt.compose(facts(['terminal']))
  files.delete(`${DIR}/state/compose/sess-1.json`)
  await $.prompt.compose(facts(['terminal']))
  expect(record(files).why).toBe('ok')
  expect(writes()).toBe(2)
})

test('status after the record was pruned in a session that composed: says pruned, not "not composed yet"', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/prompt.md`]: BODY }, turns: 3 })
  await $.prompt.compose(facts(['terminal']))
  files.delete(`${DIR}/state/compose/sess-1.json`)
  const out = await run($, 'status')
  expect(out).not.toContain('not composed yet')
  expect(out).toContain('Prompt: composed, but the record was pruned since')
})

test('status when the record could not be written says why', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: BODY }, writeFails: 'EROFS: read-only file system' })
  await $.prompt.compose(facts(['terminal']))
  const out = await run($, 'status')
  expect(out).toContain('Prompt: composed, but the record could not be written (')
  expect(out).toContain('EROFS: read-only file system)')
})

// Finding mod#4: renders the session never sends leave its record alone.
test('compose record: a teammate render after the lead swapped leaves the record of the lead', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  await $.prompt.compose(facts(['terminal']))
  await $.prompt.compose(facts(['terminal'], ['lean', 'teammate']))
  expect(record(files).why).toBe('ok')
  expect(await run($, 'status')).toContain('Prompt: swapped in')
})

test('compose record: a /context render (analysis) leaves the record, and is still swapped', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/prompt.md`]: BODY } })
  await $.prompt.compose(facts(['terminal']))
  const before = files.get(`${DIR}/state/compose/sess-1.json`)
  const { sections } = await $.prompt.compose(facts(['terminal'], ['lean', 'analysis']))
  expect(ids(sections)).toEqual(SWAPPED)
  expect(files.get(`${DIR}/state/compose/sess-1.json`)).toBe(before)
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

// Finding mod#8: a second persona body from another mod rides along, and status says so.
test('the body of another mod is kept, recorded and flagged by status', async ($, on) => {
  const engine = [sec('lean_body', 'shared'), { id: 'other-mod:body', text: 'OLD PERSONA', scope: 'session' as const }, sec('memory'), sec('env_info_simple')]
  const { files } = host(on, { engine, files: { [`${DIR}/prompt.md`]: BODY } })
  const { sections } = await $.prompt.compose(facts(['terminal']))
  expect(ids(sections)).toEqual(['souffleur:body', 'other-mod:body', 'memory', 'env_info_simple'])
  expect(record(files).pluginSections).toEqual(['other-mod:body'])
  const out = await run($, 'status')
  expect(out).toContain('Sections other plugins added, sent with it: other-mod:body')
  expect(out).toContain("Warning: other-mod:body looks like another mod's prompt body, so two bodies go out")
})

// ---- The prompt a thread sends is the first compose's, not the latest ---------------------------------

const FIRST_VS_LATEST =
  '  Earlier in this session the prompt was composed as: swapped in. The latest request composed: not swapped: souffleur is off. A thread that is already open keeps the prompt of its first request until it is compacted; prompt_snapshot in the transcript shows what went out.'

const promptBlock = (out: string): string[] => {
  const lines = out.split('\n')
  const i = lines.findIndex(l => l.startsWith('Prompt: '))
  return i < 0 ? [] : lines.slice(i, i + 3)
}

test('status: /souffleur off in the middle of a session says the open thread still sends what was composed first', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: BODY }, turns: 3 })
  await $.prompt.compose(facts(['terminal']))
  expect(await run($, 'off')).toContain('souffleur is off')
  await $.prompt.compose(facts(['terminal']))
  const [head, note] = promptBlock(await run($, 'status'))
  expect(head).toBe('Prompt: not swapped: souffleur is off; layout lean, model claude-test')
  expect(note).toBe(FIRST_VS_LATEST)
})

test('status: the prompt composed first and the latest are the same, so nothing more is said', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: BODY }, turns: 3 })
  await $.prompt.compose(facts(['terminal']))
  await $.prompt.compose(facts(['terminal'], ['lean', 'skills']))
  const out = await run($, 'status')
  expect(out).toContain('Prompt: swapped in; layout lean')
  expect(out).not.toContain('Earlier in this session')
})

test('status: a session composed as off first and swapped later says so the other way round', async ($, on) => {
  const { files } = host(on, { files: { [`${DIR}/prompt.md`]: BODY, [`${DIR}/off`]: '' }, turns: 3 })
  await $.prompt.compose(facts(['terminal']))
  // The test kit cannot stub $.fs.remove, so /souffleur on cannot run here; the file goes the way it would.
  files.delete(`${DIR}/off`)
  await $.prompt.compose(facts(['terminal']))
  const [head, note] = promptBlock(await run($, 'status'))
  expect(head).toBe('Prompt: swapped in; layout lean, model claude-test')
  expect(note).toBe(
    '  Earlier in this session the prompt was composed as: not swapped: souffleur is off. The latest request composed: swapped in. A thread that is already open keeps the prompt of its first request until it is compacted; prompt_snapshot in the transcript shows what went out.',
  )
})

// A teammate's render and a /context render are not requests the session sends: the first one that is
// sent is what the thread keeps.
test('status: a teammate render or a /context render before the first request does not count as the first compose', async ($, on) => {
  host(on, { files: { [`${DIR}/prompt.md`]: BODY }, turns: 3 })
  await $.prompt.compose(facts(['terminal'], ['lean', 'analysis']))
  await $.prompt.compose(facts(['terminal'], ['lean', 'teammate']))
  expect(await run($, 'off')).toContain('souffleur is off')
  await $.prompt.compose(facts(['terminal']))
  const out = await run($, 'status')
  expect(out).toContain('Prompt: not swapped: souffleur is off')
  expect(out).not.toContain('Earlier in this session')
})

test('status: the first compose is kept per session id, so a new id after /clear starts from its own', async ($, on) => {
  let session = 'before-clear'
  host(on, { files: { [`${DIR}/prompt.md`]: BODY }, turns: 3, session: () => session })
  await $.prompt.compose(facts(['terminal']))
  await run($, 'off')
  await $.prompt.compose(facts(['terminal']))
  expect(promptBlock(await run($, 'status'))[1]).toBe(FIRST_VS_LATEST)
  session = 'after-clear'
  await $.prompt.compose(facts(['terminal']))
  const fresh = await run($, 'status')
  expect(fresh).toContain('This session: after-clear')
  expect(fresh).not.toContain('Earlier in this session')
  session = 'before-clear'
  expect(promptBlock(await run($, 'status'))[1]).toBe(FIRST_VS_LATEST)
})

test('formatStatus: the first compose is shown only where it differs from the record, and unknown reasons keep their name', () => {
  const record = (over: Record<string, unknown>) => ({ state: 'ok' as const, value: { why: 'ok', swapped: true, layout: 'lean', model: 'm', ...over } })
  const note = (first: { swapped: boolean; why: string } | undefined, over: Record<string, unknown>) =>
    formatStatus({ ...baseFacts, compose: record(over), firstComposed: first }).split('\n').filter(l => l.startsWith('  Earlier in this session'))
  expect(note(undefined, { why: 'off', swapped: false })).toEqual([])
  expect(note({ swapped: true, why: 'ok' }, { why: 'ok', swapped: true })).toEqual([])
  expect(note({ swapped: false, why: 'headless' }, { why: 'headless', swapped: false })).toEqual([])
  expect(note({ swapped: true, why: 'ok' }, { why: 'blank-prompt', swapped: false })).toEqual([
    '  Earlier in this session the prompt was composed as: swapped in. The latest request composed: not swapped: prompt.md holds only whitespace. A thread that is already open keeps the prompt of its first request until it is compacted; prompt_snapshot in the transcript shows what went out.',
  ])
  expect(note({ swapped: false, why: 'strange' }, { why: 'ok', swapped: true })[0]).toContain('composed as: not swapped (strange). The latest request composed: swapped in.')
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

test('staleRecords keeps keep - 1 others and the spared one, only .json files, never the spared one', () => {
  const entry = (name: string, mtimeMs: number, kind: 'file' | 'dir' = 'file') => ({ name, kind, size: 1, mtimeMs, isLink: false })
  const entries = [entry('a.json', 3), entry('b.json', 1), entry('c.json', 2), entry('d.tmp', 0), entry('e.json', 0, 'dir')]
  expect(staleRecords(entries, 3)).toEqual(['b.json'])
  expect(staleRecords(entries, 5)).toEqual([])
  expect(staleRecords(entries, 2, 'b.json')).toEqual(['c.json'])
  expect(staleRecords(entries, 2, 'a.json')).toEqual(['b.json'])
})

// Nit 9 of the final review: the mod kept 200 others plus the current session's record, one more
// than the hook's prune, which keeps 199 others plus the current one.
test('staleRecords leaves 200 records with the current one, as the hook does', () => {
  const entries = Array.from({ length: 206 }, (_, i) => ({ name: `s${i}.json`, kind: 'file' as const, size: 1, mtimeMs: i, isLink: false }))
  // The current session's record is the oldest of all, and still stays.
  const stale = staleRecords(entries, 200, 's0.json')
  expect(stale).toHaveLength(206 - 200)
  expect(stale).not.toContain('s0.json')
  expect(entries.length - stale.length).toBe(200)
})

// ---- /souffleur subcommands ----------------------------------------------------------------------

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
  // A thread that is already open keeps its prompt, so the switch is promised to new sessions only.
  expect(await run($, 'off')).toContain("souffleur is off: sessions started from now on get Claude Code's own system prompt")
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
  expect(out).toContain('cannot delete files from a mod')
  expect(out).toContain("rm '/cfg/off'")
  expect(files.has(`${DIR}/off`)).toBe(true)
})

test('/souffleur desktop on writes consent', async ($, on) => {
  const { files } = host(on)
  const out = await run($, 'desktop on')
  expect(out).toContain('Desktop: opted in')
  expect(out).not.toContain('waits until /souffleur on')
  expect(files.has(`${DIR}/consent`)).toBe(true)
})

// Finding contract#1: the hook installs nothing while off exists.
test('/souffleur desktop on while off: says the install waits for /souffleur on', async ($, on) => {
  host(on, { files: { [`${DIR}/off`]: '' } })
  expect(await run($, 'desktop on')).toContain('souffleur is off (/cfg/off exists), so the install waits until /souffleur on.')
})

// What the hook writes to state/heal/<key>.json (internal/hook/heal.go): every successful fresh install
// writes one too, holding only freshInstalls, so a file that is there does not mean the hook stopped.
// The tests run at 2026-12-14T05:00Z.
const HEAL = `${DIR}/state/heal`
const healJson = (over: Record<string, unknown> = {}, key = '2.1.345-e2e7c90ab5e3') =>
  `${JSON.stringify({ v: 1, key, at: '2026-12-13T09:00:00Z', ...over }, null, 2)}\n`
const FAILED_THRICE = { step: 'seal', failures: 3, size: 215000000, build: '0.1.0+3c91ecc', failedAt: '2026-12-13T09:00:00Z' }
const FAILED_TWICE = { ...FAILED_THRICE, failures: 2 }
const FRESH_RECENTLY = { freshInstalls: ['2026-12-10T08:00:00Z', '2026-12-12T08:00:00Z'] }
const FRESH_LONG_AGO = { freshInstalls: ['2026-11-01T08:00:00Z', '2026-11-20T08:00:00Z'] }
const FRESH_ONCE = { freshInstalls: ['2026-12-13T08:00:00Z'] }

test('/souffleur desktop on where the mod cannot delete files: names the heal files where the hook stopped', async ($, on) => {
  const { files } = host(on, {
    files: {
      [`${HEAL}/2.1.345-e2e7c90ab5e3.json`]: healJson(FAILED_THRICE),
      [`${HEAL}/2.1.344-aaaaaaaaaaaa.json`]: healJson(FRESH_RECENTLY, '2.1.344-aaaaaaaaaaaa'),
    },
  })
  const out = await run($, 'desktop on')
  expect(out).toContain('Desktop: opted in')
  expect(out).toContain(
    'The hook had stopped retrying 2 Desktop versions, and this version of Claude Code cannot delete files from a mod; 2.1.345 can. Delete it by hand to let the hook try again:',
  )
  expect(out).toContain("rm '/cfg/state/heal/2.1.345-e2e7c90ab5e3.json' '/cfg/state/heal/2.1.344-aaaaaaaaaaaa.json'")
  expect(files.has(`${DIR}/consent`)).toBe(true)
})

// A CLI below 2.1.345 cannot delete, and every successful fresh install leaves a heal file behind,
// so a plain install used to be reported as a version the hook had stopped retrying.
test('/souffleur desktop on where the mod cannot delete files: a heal file that does not make the hook stop is not reported', async ($, on) => {
  const { files } = host(on, {
    files: {
      [`${HEAL}/fresh-once.json`]: healJson(FRESH_ONCE),
      [`${HEAL}/fresh-long-ago.json`]: healJson(FRESH_LONG_AGO),
      [`${HEAL}/empty.json`]: '{}',
      [`${HEAL}/not-json.json`]: '{"v": 1, "fail',
      [`${HEAL}/notes.txt`]: 'x',
    },
    unreadable: [`${HEAL}/unreadable.json`],
  })
  const out = await run($, 'desktop on')
  expect(out).toContain('Desktop: opted in')
  expect(out).not.toContain('The hook had')
  expect(out).not.toContain('rm ')
  expect(files.has(`${DIR}/consent`)).toBe(true)
})

test('/souffleur desktop on where the mod cannot delete files: a heal file still counting failures says so, not that the hook stopped', async ($, on) => {
  host(on, {
    files: {
      [`${HEAL}/a.json`]: healJson(FAILED_TWICE, 'a'),
      [`${HEAL}/b.json`]: healJson({ ...FAILED_TWICE, failures: 1 }, 'b'),
    },
  })
  const out = await run($, 'desktop on')
  expect(out).toContain(
    'The hook had been counting failed installs of 2 Desktop versions, and this version of Claude Code cannot delete files from a mod; 2.1.345 can. Delete it by hand to start its count over:',
  )
  expect(out).toContain("rm '/cfg/state/heal/a.json' '/cfg/state/heal/b.json'")
  expect(out).not.toContain('stopped retrying')
})

test('/souffleur desktop on where the mod cannot delete files: stopped and counting heal files are named together, the rest left out', async ($, on) => {
  host(on, {
    files: {
      [`${HEAL}/stopped.json`]: healJson(FAILED_THRICE, 'stopped'),
      [`${HEAL}/counting.json`]: healJson(FAILED_TWICE, 'counting'),
      [`${HEAL}/fresh.json`]: healJson(FRESH_ONCE, 'fresh'),
    },
  })
  const out = await run($, 'desktop on')
  expect(out).toContain('The hook had stopped retrying one Desktop version and been counting failed installs of one Desktop version, and ')
  expect(out).toContain('Delete it by hand to let the hook try again:')
  expect(out).toContain("rm '/cfg/state/heal/stopped.json' '/cfg/state/heal/counting.json'")
  expect(out).not.toContain('fresh.json')
})

// The hook stops after 3 failures in a row, or when a third fresh install would come within 7 days
// of the first of the last two (internal/hook/heal.go: backedOff, givesUp).
test('healVerdict: stopped at 3 failures or a give-up window that is still open, counting below that, nothing for fresh installs alone', () => {
  const now = Date.UTC(2026, 11, 14, 5, 0, 0)
  const day = 24 * 60 * 60 * 1000
  const at = (ms: number) => new Date(ms).toISOString()
  expect(healVerdict({}, now)).toBe('')
  expect(healVerdict({ failures: 1 }, now)).toBe('counting')
  expect(healVerdict({ failures: 2 }, now)).toBe('counting')
  expect(healVerdict({ failures: 3 }, now)).toBe('stopped')
  expect(healVerdict({ failures: 7 }, now)).toBe('stopped')
  expect(healVerdict({ failures: '3' }, now)).toBe('')
  expect(healVerdict({ failures: 0 }, now)).toBe('')
  // One fresh install is never a stop; two need the first of them inside the 7 days.
  expect(healVerdict(FRESH_ONCE, now)).toBe('')
  expect(healVerdict(FRESH_RECENTLY, now)).toBe('stopped')
  expect(healVerdict(FRESH_LONG_AGO, now)).toBe('')
  expect(healVerdict({ freshInstalls: [at(now - 7 * day + 1), at(now - day)] }, now)).toBe('stopped')
  expect(healVerdict({ freshInstalls: [at(now - 7 * day), at(now - day)] }, now)).toBe('')
  // The newest two are what counts; an older third is ignored.
  expect(healVerdict({ freshInstalls: [at(now - 30 * day), at(now - 2 * day), at(now - day)] }, now)).toBe('stopped')
  // Failures still show where fresh installs say nothing, and a stop wins over counting.
  expect(healVerdict({ ...FAILED_TWICE, ...FRESH_LONG_AGO }, now)).toBe('counting')
  expect(healVerdict({ ...FAILED_TWICE, ...FRESH_RECENTLY }, now)).toBe('stopped')
  // Times the hook could not have written say nothing.
  expect(healVerdict({ freshInstalls: ['soon', 'later'] }, now)).toBe('')
  expect(healVerdict({ freshInstalls: 'x' }, now)).toBe('')
  expect(healVerdict({ freshInstalls: [1, 2] }, now)).toBe('')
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
  const out = await run($, 'desktop off')
  expect(out).toContain('Desktop: opted out')
  expect(out).not.toContain('souffleur is off')
  expect(files.has(`${DIR}/uninstall`)).toBe(true)
})

test('/souffleur desktop off while off: says the restore still happens', async ($, on) => {
  host(on, { files: { [`${DIR}/off`]: '' } })
  const out = await run($, 'desktop off')
  expect(out).toContain('restores its CLI')
  expect(out).toContain('souffleur is off, which does not hold the restore back.')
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
  expect(await run($, 'off')).toContain('SOUFFLEUR_DIR is not an absolute path and HOME is not set')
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
      list: async (dir: string) => {
        const names = [...files].filter(p => p.startsWith(`${dir}/`)).map(p => p.slice(dir.length + 1))
        if (names.length === 0) throw new Error(`ENOENT: ${dir}`)
        return names.map(name => ({ name, kind: 'file', size: 2, mtimeMs: 0, isLink: false }))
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

test('desktop on clears the heal state, so a version the hook gave up on is tried again', async () => {
  const { api, files } = fakeHost(['/cfg/state/heal/2.1.345-e2e7c90ab5e3.json', '/cfg/state/heal/notes.txt'])
  const out = await desktopOn(api, DIR)
  expect(out).not.toContain('stopped retrying')
  expect([...files].sort()).toEqual(['/cfg/consent', '/cfg/state/heal/notes.txt'])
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

const composed = (over: Record<string, unknown> = {}) =>
  JSON.stringify({
    v: 1,
    at: '2026-12-14T05:00:00.000Z',
    entrypoint: 'claude-desktop',
    surfaces: ['desktop'],
    traits: ['lean', 'print'],
    model: 'claude-test',
    sections: UNTOUCHED,
    dropped: ['lean_body'],
    pluginSections: [],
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
      ...reportFile(),
      [`${DIR}/log/shim.log`]: log,
    },
  })
  const out = await run($, 'status')
  expect(out).toContain('Config: /cfg')
  expect(out).toContain('Switch: on')
  expect(out).toContain(`prompt.md: ${BODY.length} characters`)
  expect(out).toContain('append.md: 14 characters, replacing the block Desktop appends')
  expect(out).not.toContain('drop-sections')
  expect(out).toContain('Desktop: opted in')
  expect(out).toContain('This session: sess-1')
  expect(out).toContain('Prompt: swapped in; layout lean, model claude-test')
  expect(out).not.toContain('Sections other plugins added')
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: nothing to do')
  expect(out).toContain('Shim: build 0.1.0+3c91ecc, mode rewrite (ok)')
  expect(out).not.toContain('another config directory')
  expect(out).toContain('Shim log (/cfg/log/shim.log), newest lines:\n  line 3\n  line 4\n  line 5\n  line 6\n  line 7')
  expect(out).not.toContain('line 2')
})

test('status reads only the end of a long shim log', async ($, on) => {
  const log = Array.from({ length: 20000 }, (_, i) => `line ${i}`).join('\n') + '\n'
  const { reads } = host(on, { files: { [`${DIR}/log/shim.log`]: log } })
  const out = await run($, 'status')
  expect(out).toContain('  line 19999')
  const read = reads.find(r => r.path === `${DIR}/log/shim.log`)
  expect(read?.offset).toBe(bytes(log) - (64 << 10))
})

test('status is the default subcommand', async ($, on) => {
  host(on)
  expect(await run($, '')).toContain('This session: sess-1')
})

test('status lists drop-sections when there is one', async ($, on) => {
  host(on, { files: { [`${DIR}/drop-sections`]: '# mine\npronouns\ncommunication\n' } })
  expect(await run($, 'status')).toContain('drop-sections: pronouns, communication')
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

test('status: a report missing because 200 newer sessions pushed it out says pruned', async ($, on) => {
  const reports: Files = {}
  for (let i = 0; i < 200; i++) reports[`${DIR}/state/sessions/s${i}.json`] = '{}'
  host(on, { files: reports, mtime: () => NOW })
  await $.session.start({ surface: 'terminal', isInteractive: true, cwd: '/work' })
  const out = await run($, 'status')
  expect(out).toContain('Hook: the report for this session was pruned')
  expect(out).not.toContain('did not run')
})

test('status: a missing report among fewer than 200 means the hook did not run', async ($, on) => {
  host(on, { files: { [`${DIR}/state/sessions/other.json`]: '{}' } })
  expect(await run($, 'status')).toContain('The SessionStart hook did not run')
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

const HEADLESS_DESKTOP = { [`${DIR}/state/compose/sess-1.json`]: composed({ swapped: false, why: 'headless', surfaces: [] }) }

test('status: a claude-desktop session passed through because CLAUDECODE is set says so', async ($, on) => {
  host(on, { env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop', CLAUDECODE: '1' }, files: { ...HEADLESS_DESKTOP, ...reportFile({ surface: 'other' }) } })
  const out = await run($, 'status')
  expect(out).toContain(
    "Prompt: not swapped: -p runs and Agent SDK sessions bring their own system prompt (entrypoint claude-desktop, but CLAUDECODE is set in this CLI's environment, as Claude Code sets it for the commands a session runs: a claude started inside another session, such as a claude -p from a Desktop session's Bash tool)",
  )
  expect(out).not.toContain('hook report says')
})

test('status: a claude-desktop session passed through because its report says other says so', async ($, on) => {
  host(on, { env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' }, files: { ...HEADLESS_DESKTOP, ...reportFile({ surface: 'other' }) } })
  const out = await run($, 'status')
  expect(out).toContain("(entrypoint claude-desktop, but this session's hook report says its CLI is not the Desktop app's: a claude that inherited the entrypoint)")
  expect(out).not.toContain('CLAUDECODE')
})

test('status: a claude-desktop headless record with neither CLAUDECODE nor an other report names both reasons', async ($, on) => {
  host(on, { env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' }, files: HEADLESS_DESKTOP })
  expect(await run($, 'status')).toContain(
    "(entrypoint claude-desktop, but CLAUDECODE was set or this session's hook report said its CLI is not the Desktop app's: a claude started inside another session)",
  )
})

// Audit 26-12-15, part one 1.5: the Prompt line said the report was not there while the Hook line
// said the hook failed at find-cli.
test('status after a Desktop render without surfaces whose hook failed before it classified: swapped, and the Hook line says where it failed', async ($, on) => {
  host(on, {
    env: { SOUFFLEUR_DIR: DIR, CLAUDE_CODE_ENTRYPOINT: 'claude-desktop' },
    files: { [`${DIR}/prompt.md`]: BODY, ...reportFile({ surface: '', cli: '', key: '', marker: NO_CLI_MARKER, action: 'failed', step: 'find-cli', error: 'ps hung' }) },
  })
  await $.prompt.compose(facts([], ['lean', 'print']))
  const out = await run($, 'status')
  expect(out).toContain('Prompt: swapped in; layout lean')
  expect(out).toContain('Hook: failed at find-cli: ps hung')
})

test('status: a no-report record an earlier build wrote is explained, not shown as an unknown reason', async ($, on) => {
  host(on, { files: { [`${DIR}/state/compose/sess-1.json`]: composed({ swapped: false, why: 'no-report', surfaces: [] }) } })
  const out = await run($, 'status')
  expect(out).toContain(
    'Prompt: not swapped, by an earlier souffleur build that passed a Desktop session without surfaces through when its hook report was missing; this build no longer waits for the report there, and the next request writes a new record; layout lean',
  )
  expect(out).not.toContain('(no-report)')
  expect(out).not.toContain('this Desktop build composes without surfaces')
})

test('status shows where a Desktop install failed', async ($, on) => {
  host(on, { files: reportFile({ action: 'failed', step: 'seal', error: 'codesign: exit 1', marker: NO_MARKER }) })
  const out = await run($, 'status')
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: failed at seal: codesign: exit 1')
  expect(out).toContain('Shim: not in use for this session')
})

test('status tells an opted-out Desktop session how to opt in', async ($, on) => {
  host(on, { files: reportFile({ action: 'no-consent', marker: NO_MARKER }) })
  expect(await run($, 'status')).toContain('/souffleur desktop on opts in')
})

test('status for a terminal session', async ($, on) => {
  host(on, { files: reportFile({ surface: 'other', cli: '/usr/local/bin/claude', key: '', marker: NO_MARKER }) })
  const out = await run($, 'status')
  expect(out).toContain("Hook: ran; this CLI is not the Desktop app's, so there is nothing to install")
  expect(out).not.toContain('Shim:')
})

test('status for an SSH host without the shim says to install it there', async ($, on) => {
  host(on, { files: reportFile({ surface: 'ssh', key: 'claude-2.1.345', marker: NO_MARKER }) })
  expect(await run($, 'status')).toContain('Hook: Desktop over SSH CLI claude-2.1.345: the shim is not installed on this host; run `souffleur install` there')
})

test('status: a half-written record is reported, not fatal', async ($, on) => {
  host(on, { files: { [`${DIR}/state/sessions/sess-1.json`]: '{"v": 1, "act' } })
  expect(await run($, 'status')).toContain('Hook: the report could not be read')
})

// Finding contract#1: while off exists the hook writes action off and still restores.
test('status with off set and an uninstall pending: the restore still happens', async ($, on) => {
  host(on, {
    files: {
      [`${DIR}/off`]: '',
      [`${DIR}/uninstall`]: '',
      ...reportFile({ action: 'off', marker: NO_MARKER }),
    },
  })
  const out = await run($, 'status')
  expect(out).toContain('Switch: off; /cfg/off exists, /souffleur on removes it')
  expect(out).toContain('Desktop: opting out; the next session from each installed Desktop version restores its CLI, even while souffleur is off')
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: souffleur is off, so the hook installs and upgrades nothing')
  expect(out).not.toContain('did not run')
})

test('status with consent while off: the install waits', async ($, on) => {
  host(on, { files: { [`${DIR}/off`]: '', [`${DIR}/consent`]: '' } })
  expect(await run($, 'status')).toContain('Desktop: opted in; the install waits until /souffleur on')
})

const baseFacts: StatusFacts = {
  dir: DIR,
  build: '0.1.0+3c91ecc',
  off: false,
  prompt: { state: 'ok', text: 'x' },
  append: { state: 'missing' },
  drop: { state: 'missing' },
  search: { state: 'missing' },
  consent: false,
  uninstall: false,
  session: 'sess-1',
  claudecode: false,
  skipped: true,
  recordWrite: undefined,
  firstComposed: undefined,
  compose: { state: 'missing' },
  report: { state: 'missing' },
  reportPruned: false,
  shimLog: [],
}

const withReport = (over: Record<string, unknown>) => ({ ...baseFacts, report: { state: 'ok' as const, value: { ...REPORT, ...over } } })

test('formatStatus: build header, blank and unreadable files', () => {
  const out = formatStatus({
    ...baseFacts,
    prompt: { state: 'unreadable', error: 'EACCES' },
    append: { state: 'ok', text: '  \n' },
    drop: { state: 'unreadable', error: 'not a regular file' },
    search: { state: 'unreadable', error: 'not a regular file' },
  })
  expect(out.split('\n')[0]).toBe('souffleur 0.1.0+3c91ecc')
  expect(out).toContain('prompt.md: unreadable (EACCES)')
  expect(out).toContain('append.md: only whitespace, so the block Desktop appends is removed')
  expect(out).toContain('drop-sections: unreadable (not a regular file), so only the body is dropped')
})

// Finding contract#4: the marker states in words.
test('formatStatus: an inherited marker, and a shim older than the plugin', () => {
  expect(formatStatus(withReport({ marker: { ...REPORT.marker, state: 'inherited', valid: false, pid: 390 } }))).toContain(
    "Shim: not in use; the marker in this CLI's environment was inherited from the process that started it",
  )
  expect(formatStatus(withReport({ marker: { ...REPORT.marker, build: '0.0.9+aaaaaaa' } }))).toContain(
    'Shim: build 0.0.9+aaaaaaa, mode rewrite (ok); the plugin is at 0.1.0+3c91ecc',
  )
})

// Any marker v other than the one this build speaks is unknown-protocol, from a shim older than the
// plugin as well as a newer one, so the Shim line does not say which.
test('formatStatus: a shim with an unknown marker protocol is not called inherited or newer, and the error shows', () => {
  // As the hook writes it: the marker's own v, and the reason in the error.
  const out = formatStatus(
    withReport({
      marker: { ...REPORT.marker, state: 'unknown-protocol', valid: false, v: 2, build: '9.0.0+fffffff' },
      error: 'the shim speaks marker protocol v=2; this build understands v=1 and leaves it alone (update the plugin, or replace the shim with souffleur install)',
    }),
  )
  expect(out).not.toContain('inherited')
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: left alone\n  the shim speaks marker protocol v=2;')
  expect(out).not.toContain('newer shim')
  expect(out).toContain(
    'Shim: a shim with marker protocol v=2 runs this session, and souffleur leaves it alone; update the plugin or the shim so both speak the same protocol',
  )
  // A shim older than the plugin lands here too.
  const older = formatStatus(withReport({ marker: { ...REPORT.marker, state: 'unknown-protocol', valid: false, v: 0, build: '0.0.1+aaaaaaa' } }))
  expect(older).not.toContain('newer')
  expect(older).toContain('Shim: a shim with marker protocol v=0 runs this session, and souffleur leaves it alone;')
  // A report from a hook that did not write v yet.
  const { v: _v, ...withoutV } = REPORT.marker
  const unnumbered = formatStatus(withReport({ marker: { ...withoutV, state: 'unknown-protocol', valid: false } }))
  expect(unnumbered).not.toContain('newer shim')
  expect(unnumbered).toContain('Shim: a shim with a marker protocol this build does not know runs this session')
})

test('formatStatus: a newer shim with a newer config schema', () => {
  const out = formatStatus(withReport({ marker: { ...REPORT.marker, state: 'newer-schema', valid: false, schema: 2, build: '9.0.0+fffffff' } }))
  expect(out).toContain('Shim: a newer shim that understands a newer config schema (2) runs this session')
})

// A report from a hook older than marker states, deliberately not in the current shape.
test('formatStatus: a report from before marker states falls back on present and valid', () => {
  expect(formatStatus(withReport({ marker: { present: true, valid: false } }))).toContain('was inherited')
  expect(formatStatus(withReport({ marker: { present: true, valid: true, build: '0.1.0+3c91ecc', mode: 'rewrite', why: 'ok' } }))).toContain(
    'Shim: build 0.1.0+3c91ecc',
  )
})

test('formatStatus: the shim did not recognise how Desktop started the CLI', () => {
  for (const why of ['not-stream', 'args-env-unparsed']) {
    expect(formatStatus(withReport({ marker: { ...REPORT.marker, mode: 'passthrough', why } }))).toContain(
      `Shim: build 0.1.0+3c91ecc, mode passthrough (${why})\n  Warning: Desktop started this CLI in a way the shim does not recognise, so the text Desktop appends went through unchanged.\n  Look for a souffleur update.`,
    )
  }
  for (const [mode, why] of [['passthrough', 'off'], ['rewrite', 'ok']]) {
    expect(formatStatus(withReport({ marker: { ...REPORT.marker, mode, why } }))).not.toContain('does not recognise')
  }
})

test('formatStatus: the shim reads another config directory', () => {
  expect(formatStatus(withReport({ marker: { ...REPORT.marker, sameDir: false } }))).toContain(
    'Shim: build 0.1.0+3c91ecc, mode rewrite (ok); it reads another config directory than this session (SOUFFLEUR_DIR reaches it only from the environment Desktop starts with)',
  )
})

// Finding 3 of the final review: for a marker without dir (a shim older than the key) the hook
// wrote sameDir false, and the mod warned about another config directory. The hook now leaves
// sameDir out, and the mod warns only on an explicit false.
test('formatStatus: a marker without dir says nothing about the config directory', () => {
  const out = formatStatus(withReport({ marker: MARKER_WITHOUT_DIR }))
  expect(out).toContain('Shim: build 0.1.0+3c91ecc, mode rewrite (ok)')
  expect(out).not.toContain('another config directory')
})

// Finding contract#5: the error shows whatever the action, prefixed with its step.
test('formatStatus: gave-up shows the error that names the file to delete', () => {
  const out = formatStatus(
    withReport({
      marker: NO_MARKER,
      action: 'gave-up',
      step: 'give-up-rule',
      error: 'something keeps undoing the install (delete /cfg/state/heal/2.1.345-e2e7c90ab5e3.json to try again)',
    }),
  )
  expect(out).toContain('Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: stopped trying to install into this Desktop version')
  expect(out).toContain('  give-up-rule: something keeps undoing the install (delete /cfg/state/heal/2.1.345-e2e7c90ab5e3.json to try again)')
})

test('formatStatus: an error with action none or uninstalled shows too', () => {
  const schema = '/cfg/schema does not hold a config schema this build understands (up to 1); a newer souffleur wrote it'
  expect(formatStatus(withReport({ error: schema }))).toContain(`nothing to do\n  ${schema}`)
  expect(formatStatus(withReport({ action: 'uninstalled', step: 'remove-uninstall-file', error: 'EACCES' }))).toContain(
    'restored the CLI of this Desktop version\n  remove-uninstall-file: EACCES',
  )
})

// Gap 6 of the final review: the provisional report's step (install, upgrade or uninstall, the
// only ones the hook writes there) was never shown.
test('formatStatus: installing names what the hook was stopped in', () => {
  for (const step of ['install', 'upgrade', 'uninstall']) {
    const out = formatStatus(withReport({ action: 'installing', step }))
    expect(out).toContain(`Hook: Desktop CLI 2.1.345-e2e7c90ab5e3: the hook was stopped mid-${step}; the next Desktop session tries again`)
    expect(out).not.toContain(`${step}: `)
  }
  // A note the provisional report already carried shows without the step in front.
  const out = formatStatus(withReport({ action: 'installing', step: 'upgrade', error: 'the shim reads another config directory' }))
  expect(out).toContain('stopped mid-upgrade; the next Desktop session tries again\n  the shim reads another config directory')
})

// Finding contract#6: a failure before the CLI was classified is a failure.
test('formatStatus: a hook that failed before it classified the CLI says where it failed', () => {
  const out = formatStatus(
    withReport({ surface: '', cli: '', key: '', marker: NO_CLI_MARKER, action: 'failed', step: 'find-cli', error: 'pid 498: /bin/ps: no answer within 2s' }),
  )
  expect(out).not.toContain("this CLI is not the Desktop app's")
  expect(out).toContain('Hook: failed at find-cli: pid 498: /bin/ps: no answer within 2s')
})

test('formatStatus: a report without a surface that did not fail still says what the hook did', () => {
  const out = formatStatus(withReport({ surface: '', cli: '', key: '', marker: NO_CLI_MARKER, action: 'off' }))
  expect(out).toContain('Hook: souffleur is off, so the hook installs and upgrades nothing')
  expect(out).not.toContain('Shim:')
})

test('formatStatus: no usable session id', () => {
  expect(formatStatus({ ...baseFacts, session: '' })).toContain('gave no usable session id')
})

test('tail keeps the newest lines and cuts long ones', () => {
  expect(tail('a\n\nb\nc\n', 2)).toEqual(['b', 'c'])
  expect(tail('x'.repeat(400), 1)[0]).toHaveLength(303)
})
