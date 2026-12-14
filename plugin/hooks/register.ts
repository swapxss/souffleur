import type { EngineInterface, FsEntry, PromptComposeInput, PromptComposeSection, Register } from 'claude-code'

// The souffleur mod: swaps the main body of the system prompt for the person's prompt.md and
// serves /souffleur. docs/design.md, "The mod", is the contract.
//
// Claude Code reads this module's host calls off its source before it loads it, so every call
// is spelled in full ($.fs.read, $.env.get('HOME')), and $ is only passed to functions declared
// at the top level of this file.

type Api = EngineInterface
type Section = PromptComposeSection

// What the engine composed that stays when the body is swapped: memory holds the person's
// memory rules and index, env_info_simple the working directory, date and model. Sections other
// plugins added (ids with a colon) stay too: they are someone's deliberate addition.
const KEEP = new Set(['memory', 'env_info_simple'])
const BODY_ID = 'souffleur:body'
// Older Desktop and VS Code builds compose with empty surfaces; these entrypoints vouch for them.
const APP_ENTRYPOINTS = new Set(['claude-desktop', 'claude-vscode'])
// A session id becomes a file name; anything outside this set is never used as one (the hook
// applies the same rule to its reports).
const SESSION_ID = /^[A-Za-z0-9_-]{1,128}$/
const KEEP_RECORDS = 200
const LOG_LINES = 5

// ---- Which sessions, and what the prompt becomes --------------------------------------------

export type Kind = 'swap' | 'teammate' | 'headless'

export const sessionKind = (e: Pick<PromptComposeInput, 'surfaces' | 'traits'>, entrypoint: string): Kind => {
  // A teammate's job comes from the prompt its lead spawned it with.
  if (e.traits.includes('teammate')) return 'teammate'
  // Terminal, background sessions, VS Code, and Desktop from 2.1.345 on report where they draw.
  if (e.surfaces.length > 0) return 'swap'
  // `-p` and the Agent SDK carry `print` and bring their own system prompt. So does a `claude -p`
  // started from a Desktop session's Bash tool, which inherits the Desktop entrypoint.
  if (APP_ENTRYPOINTS.has(entrypoint) && !e.traits.includes('print')) return 'swap'
  return 'headless'
}

export type Layout = 'lean' | 'full' | 'bare' | 'unknown'

export const layoutOf = (ids: readonly string[]): Layout =>
  ids.includes('lean_body') ? 'lean' : ids.includes('intro') ? 'full' : ids.includes('bare') ? 'bare' : 'unknown'

export const swapBody = (engine: readonly Section[], body: string): Section[] => {
  const kept = engine.filter(s => s.id !== BODY_ID && (KEEP.has(s.id) || s.id.includes(':')))
  // The person's text differs from everyone else's, so it sits after the cache boundary.
  const mine: Section = { id: BODY_ID, text: body, scope: 'session' }
  // Every shared section must come before every session one, or the engine skips this hook.
  return [...kept.filter(s => s.scope === 'shared'), mine, ...kept.filter(s => s.scope !== 'shared')]
}

export type Why = 'ok' | 'off' | 'no-config-dir' | 'teammate' | 'headless' | 'no-prompt' | 'blank-prompt' | 'unreadable-prompt'

type Decision = { why: Why; body?: string; error?: string }

async function decide($: Api, dir: string, e: PromptComposeInput, entrypoint: string): Promise<Decision> {
  if (dir === '') return { why: 'no-config-dir' }
  if (await exists($, `${dir}/off`)) return { why: 'off' }
  const kind = sessionKind(e, entrypoint)
  if (kind !== 'swap') return { why: kind }
  const prompt = await readFile($, `${dir}/prompt.md`)
  if (prompt.state === 'missing') return { why: 'no-prompt' }
  if (prompt.state === 'unreadable') return { why: 'unreadable-prompt', error: prompt.error }
  if (prompt.text.trim() === '') return { why: 'blank-prompt' }
  return { why: 'ok', body: prompt.text }
}

// ---- Host access that never throws --------------------------------------------------------

const trimSlash = (p: string): string => p.replace(/(.)\/+$/, '$1')

const message = (err: unknown): string => {
  const text = (err instanceof Error ? err.message : String(err)).trim().replace(/\s+/g, ' ')
  return text.length > 300 ? `${text.slice(0, 300)}...` : text
}

// $SOUFFLEUR_DIR when set and not empty, else $HOME/.claude/souffleur; '' when neither is known.
async function configDir($: Api): Promise<string> {
  try {
    const dir = await $.env.get('SOUFFLEUR_DIR')
    if (dir) return trimSlash(dir)
    const home = await $.env.get('HOME')
    return home ? `${home.replace(/\/+$/, '')}/.claude/souffleur` : ''
  } catch {
    return ''
  }
}

async function entrypointOf($: Api): Promise<string> {
  try {
    return (await $.env.get('CLAUDE_CODE_ENTRYPOINT')) ?? ''
  } catch {
    return ''
  }
}

async function sessionId($: Api): Promise<string> {
  try {
    const id = await $.session.id()
    return SESSION_ID.test(id) ? id : ''
  } catch {
    return ''
  }
}

// -1 when the host does not say.
async function turnCount($: Api): Promise<number> {
  try {
    return await $.session.turns()
  } catch {
    return -1
  }
}

async function exists($: Api, path: string): Promise<boolean> {
  try {
    return await $.fs.exists(path)
  } catch {
    return false
  }
}

export type FileRead = { state: 'ok'; text: string } | { state: 'missing' } | { state: 'unreadable'; error: string }

async function readFile($: Api, path: string): Promise<FileRead> {
  try {
    return { state: 'ok', text: await $.fs.read(path) }
  } catch (err) {
    // A file that is there but cannot be read is the person's to fix; a missing one is a choice.
    return (await exists($, path)) ? { state: 'unreadable', error: message(err) } : { state: 'missing' }
  }
}

type JsonRead = { state: 'ok'; value: Record<string, unknown> } | { state: 'missing' } | { state: 'unreadable'; error: string }

async function readJson($: Api, path: string): Promise<JsonRead> {
  const file = await readFile($, path)
  if (file.state !== 'ok') return file
  try {
    const value: unknown = JSON.parse(file.text)
    if (typeof value === 'object' && value !== null && !Array.isArray(value)) return { state: 'ok', value: value as Record<string, unknown> }
    return { state: 'unreadable', error: 'not a JSON object' }
  } catch (err) {
    // Records are written in place, so a reader can meet one half written.
    return { state: 'unreadable', error: message(err) }
  }
}

// '' once the file is gone, else why it is still there. $.fs.remove arrived in Claude Code
// 2.1.345; on older versions the method does not exist and calling it throws a TypeError.
export async function removeFile($: Api, path: string): Promise<string> {
  try {
    await $.fs.remove(path)
    return ''
  } catch (err) {
    if (err instanceof TypeError) return 'this version of Claude Code cannot delete files from a mod; 2.1.345 can'
    return (await exists($, path)) ? message(err) : ''
  }
}

// For telling "compose has not run yet" from "compose is being skipped": it is skipped when a
// request has gone out from this process (the transcript grew since session.start; a resumed
// session starts with turns but has sent nothing yet) and compose never ran here. After /clear
// the id is new and compose has run before, so the new id simply has no record yet.
let composedHere = false
let turnsAtStart = 0

const warned = new Set<string>()

// For what a person has to act on, once per session and kind, in the transcript.
function warnOnce($: Api, key: string, text: string): void {
  if (warned.has(key)) return
  warned.add(key)
  try {
    $.ui.log(text, { to: 'transcript' })
  } catch {
    // Nothing else to tell the person with.
  }
}

// ---- The compose record --------------------------------------------------------------------

export type ComposeRecord = {
  v: 1
  at: string
  entrypoint: string
  surfaces: string[]
  traits: string[]
  model: string
  sections: string[]
  layout: Layout
  swapped: boolean
  why: Why
}

// The engine composes for every request; the record changes only when the facts do.
let lastRecord = ''

async function writeRecord($: Api, path: string, rec: Omit<ComposeRecord, 'v' | 'at'>): Promise<void> {
  const key = `${path}\n${JSON.stringify(rec)}`
  if (key === lastRecord) return
  try {
    const at = new Date(await $.clock.now()).toISOString()
    const full: ComposeRecord = { v: 1, at, ...rec }
    await $.fs.write(path, `${JSON.stringify(full, null, 2)}\n`)
    lastRecord = key
  } catch {
    // The record serves /souffleur status; losing one never changes the prompt.
  }
}

// The names of the records past the newest `keep`, oldest last.
export const staleRecords = (entries: readonly FsEntry[], keep: number): string[] =>
  entries
    .filter(f => f.kind === 'file' && f.name.endsWith('.json'))
    .sort((a, b) => b.mtimeMs - a.mtimeMs || (a.name < b.name ? -1 : 1))
    .slice(keep)
    .map(f => f.name)

async function pruneRecords($: Api, dir: string): Promise<void> {
  let entries: FsEntry[]
  try {
    entries = await $.fs.list(dir)
  } catch {
    return
  }
  for (const name of staleRecords(entries, KEEP_RECORDS)) {
    // Where one removal fails, the rest fail the same way (an older Claude Code, a read-only disk).
    if ((await removeFile($, `${dir}/${name}`)) !== '') return
  }
}

// ---- /souffleur ------------------------------------------------------------------------------

export type Command = 'status' | 'on' | 'off' | 'desktop on' | 'desktop off' | 'help'

const COMMANDS: readonly Command[] = ['status', 'on', 'off', 'desktop on', 'desktop off', 'help']

export const parseCommand = (args: string): Command | undefined => {
  const words = args.trim().toLowerCase().split(/\s+/).filter(w => w !== '').join(' ')
  if (words === '') return 'status'
  return COMMANDS.find(c => c === words)
}

export const USAGE = [
  'Usage: /souffleur [status | on | off | desktop on | desktop off]',
  '  status       what souffleur did in this session (the default)',
  '  on, off      swap in prompt.md, or let everything pass through unchanged',
  "  desktop on   install the shim into the Desktop app's CLI at the next Desktop session (macOS)",
  "  desktop off  restore the Desktop app's CLI at the next Desktop session",
].join('\n')

const quote = (path: string): string => `'${path.replace(/'/g, `'\\''`)}'`

const byHand = (outcome: string, path: string, why: string): string =>
  `${outcome}: ${path} could not be deleted (${why}). Delete it by hand:\n  rm ${quote(path)}`

const OFF_NOTE = 'souffleur passes everything through while this file exists. Delete it, or run /souffleur on.\n'
const CONSENT_NOTE = 'Created by /souffleur desktop on: the hook installs the shim into the Desktop CLI.\n'
const UNINSTALL_NOTE = 'Created by /souffleur desktop off: the hook restores each Desktop CLI it runs from.\n'

async function create($: Api, path: string, text: string): Promise<string> {
  try {
    await $.fs.write(path, text)
    return ''
  } catch (err) {
    return `could not create ${path}: ${message(err)}`
  }
}

export async function turnOn($: Api, dir: string): Promise<string> {
  const off = `${dir}/off`
  if (!(await exists($, off))) return 'souffleur is already on.'
  const failed = await removeFile($, off)
  if (failed !== '') return byHand('souffleur is still off', off, failed)
  return `souffleur is on: sessions started from now on use ${dir}/prompt.md.`
}

export async function turnOff($: Api, dir: string): Promise<string> {
  const off = `${dir}/off`
  if (await exists($, off)) return 'souffleur is already off.'
  const failed = await create($, off, OFF_NOTE)
  if (failed !== '') return `souffleur is still on: ${failed}`
  return "souffleur is off: sessions started from now on get Claude Code's own system prompt, and the Desktop shim passes everything through. /souffleur on switches it back."
}

export async function desktopOn($: Api, dir: string): Promise<string> {
  // A pending uninstall outranks consent in the hook, so it has to go first.
  const uninstall = `${dir}/uninstall`
  if (await exists($, uninstall)) {
    const failed = await removeFile($, uninstall)
    if (failed !== '') return `${byHand('Desktop is still opting out', uninstall, failed)}\nThen run /souffleur desktop on again.`
  }
  const consent = `${dir}/consent`
  if (!(await exists($, consent))) {
    const failed = await create($, consent, CONSENT_NOTE)
    if (failed !== '') return `Desktop is not opted in: ${failed}`
  }
  return [
    'Desktop: opted in. The next Desktop session installs the shim into the CLI it runs from; sessions started after that run through it.',
    'On a host that Desktop reaches over SSH, run `souffleur install` there instead. /souffleur desktop off undoes it.',
  ].join('\n')
}

export async function desktopOff($: Api, dir: string): Promise<string> {
  const uninstall = `${dir}/uninstall`
  if (!(await exists($, uninstall))) {
    const failed = await create($, uninstall, UNINSTALL_NOTE)
    if (failed !== '') return `Desktop is still opted in: ${failed}`
  }
  // Left behind, consent would put the shim back once the uninstall is done.
  const consent = `${dir}/consent`
  if (await exists($, consent)) {
    const failed = await removeFile($, consent)
    if (failed !== '') return byHand('Desktop is opting out, but the shim would come back', consent, failed)
  }
  return [
    'Desktop: opted out. The next session started from each installed Desktop version restores its CLI.',
    'To restore every version at once, run `souffleur uninstall` in a terminal.',
  ].join('\n')
}

// ---- /souffleur status -----------------------------------------------------------------------

export type StatusFacts = {
  dir: string
  build: string
  off: boolean
  prompt: FileRead
  append: FileRead
  consent: boolean
  uninstall: boolean
  session: string
  // A request went out from this process and prompt.compose never ran (see composedHere).
  skipped: boolean
  compose: JsonRead
  report: JsonRead
  shimLog: string[]
}

async function gatherStatus($: Api, dir: string): Promise<StatusFacts> {
  const session = await sessionId($)
  const none: JsonRead = { state: 'missing' }
  const build = await readFile($, `${$.plugin.root}/dist/BUILD`)
  const log = await readFile($, `${dir}/log/shim.log`)
  return {
    dir,
    build: build.state === 'ok' ? build.text.trim() : '',
    off: await exists($, `${dir}/off`),
    prompt: await readFile($, `${dir}/prompt.md`),
    append: await readFile($, `${dir}/append.md`),
    consent: await exists($, `${dir}/consent`),
    uninstall: await exists($, `${dir}/uninstall`),
    session,
    skipped: !composedHere && (await turnCount($)) > turnsAtStart,
    compose: session === '' ? none : await readJson($, `${dir}/state/compose/${session}.json`),
    report: session === '' ? none : await readJson($, `${dir}/state/sessions/${session}.json`),
    shimLog: log.state === 'ok' ? tail(log.text, LOG_LINES) : [],
  }
}

export const tail = (text: string, n: number): string[] =>
  text
    .split('\n')
    .map(l => l.trimEnd())
    .filter(l => l !== '')
    .slice(-n)
    .map(l => (l.length > 300 ? `${l.slice(0, 300)}...` : l))

const str = (v: unknown): string => (typeof v === 'string' ? v : '')

const fileLine = (name: string, file: FileRead, ok: (chars: number) => string, missing: string, blank: string): string => {
  if (file.state === 'missing') return `${name}: missing, ${missing}`
  if (file.state === 'unreadable') return `${name}: unreadable (${file.error})`
  return file.text.trim() === '' ? `${name}: only whitespace, ${blank}` : `${name}: ${ok(file.text.length)}`
}

const WHY: Record<Why, string> = {
  ok: 'swapped in',
  off: 'not swapped: souffleur is off',
  'no-config-dir': 'not swapped: neither SOUFFLEUR_DIR nor HOME is set',
  teammate: 'not swapped: a teammate keeps the prompt its lead spawned it with',
  headless: 'not swapped: -p runs and Agent SDK sessions bring their own system prompt',
  'no-prompt': 'not swapped: prompt.md is missing',
  'blank-prompt': 'not swapped: prompt.md holds only whitespace',
  'unreadable-prompt': 'not swapped: prompt.md could not be read',
}

const composeLines = (f: StatusFacts): string[] => {
  const c = f.compose
  if (c.state === 'unreadable') return [`Prompt: the compose record could not be read (${c.error})`]
  if (c.state === 'missing') {
    if (!f.skipped) return ['Prompt: not composed yet; no request has gone out in this session']
    return [
      'Prompt: prompt.compose never ran in this session, although /souffleur did.',
      '  The likely cause is a guard such as sec-default@builtin, which skips prompt.compose hooks but not commands.',
    ]
  }
  const r = c.value
  const why = str(r.why) as Why
  const layout = str(r.layout)
  const entrypoint = why === 'headless' ? ` (entrypoint ${str(r.entrypoint) || 'unset'})` : ''
  const head = `Prompt: ${WHY[why] ?? `not swapped (${why || 'no reason recorded'})`}${entrypoint}`
  const lines = [`${head}; layout ${layout || 'unknown'}, model ${str(r.model) || 'unknown'}`]
  if (layout === 'unknown') {
    const ids = Array.isArray(r.sections) ? r.sections.map(String).join(', ') : ''
    lines.push(
      `  Warning: Claude Code composed a layout souffleur does not know (sections: ${ids || 'none'}).`,
      '  prompt.md is still swapped in; check that sessions behave as expected and look for a souffleur update.',
    )
  }
  return lines
}

const ACTIONS: Record<string, string> = {
  none: 'nothing to do',
  'no-consent': 'the shim is not installed because Desktop is not opted in; /souffleur desktop on opts in',
  spare: 'this session started before the shim was installed (Desktop keeps one CLI ready); the next one runs through it',
  installed: 'installed the shim; sessions started from now on run through it',
  upgraded: 'upgraded the shim; sessions started from now on run the new build',
  uninstalled: 'restored the CLI of this Desktop version',
  busy: 'another session held the install lock; the next session tries again',
  'gave-up': 'stopped reinstalling: something undid the shim twice in a row for this Desktop version',
}

const markerLine = (report: Record<string, unknown>): string => {
  const m = (typeof report.marker === 'object' && report.marker !== null ? report.marker : {}) as Record<string, unknown>
  if (m.present !== true) return 'Shim: not in use for this session'
  if (m.valid !== true) return 'Shim: a marker was inherited from another session; this CLI was not started by a shim'
  const build = str(m.build)
  const older = build !== '' && build !== str(report.build) ? `; the plugin is at ${str(report.build)}` : ''
  return `Shim: build ${build || 'unknown'}, mode ${str(m.mode) || 'unknown'} (${str(m.why) || 'no reason'})${older}`
}

const hookLines = (f: StatusFacts): string[] => {
  const h = f.report
  if (h.state === 'unreadable') return [`Hook: the report could not be read (${h.error})`]
  if (h.state === 'missing') {
    return [
      'Hook: no report for this session. The SessionStart hook did not run: plugin hooks may be off',
      '  (Desktop sessions over SSH can leave them out), or there is no souffleur binary for this platform.',
    ]
  }
  const r = h.value
  const surface = str(r.surface)
  if (surface === 'other' || surface === '') return ['Hook: ran; this CLI is not the Desktop app\'s, so there is nothing to install']
  const action = str(r.action)
  const where = `${surface === 'ssh' ? 'Desktop over SSH' : 'Desktop'} CLI ${str(r.key) || str(r.cli)}`
  const what =
    action === 'failed'
      ? `failed at ${str(r.step) || 'an unnamed step'}: ${str(r.error) || 'no message'}`
      : (ACTIONS[action] ?? `action ${action || 'unknown'}`)
  return [`Hook: ${where}: ${what}`, markerLine(r)]
}

export const formatStatus = (f: StatusFacts): string => {
  const lines = [
    `souffleur ${f.build || '(build unknown)'}`,
    `Config: ${f.dir}`,
    f.off ? `Switch: off; ${f.dir}/off exists, /souffleur on removes it` : 'Switch: on',
    fileLine(
      'prompt.md',
      f.prompt,
      n => `${n} characters`,
      "so Claude Code's own system prompt goes out",
      "so Claude Code's own system prompt goes out",
    ),
    fileLine(
      'append.md',
      f.append,
      n => `${n} characters, replacing the block Desktop appends`,
      'so the block Desktop appends is left as it is',
      'so the block Desktop appends is removed',
    ),
    f.uninstall
      ? 'Desktop: opting out; the next session from each installed Desktop version restores its CLI'
      : f.consent
        ? 'Desktop: opted in'
        : 'Desktop: not opted in (/souffleur desktop on)',
    '',
  ]
  if (f.session === '') {
    lines.push("This session: Claude Code gave no usable session id, so this session's records cannot be found")
  } else {
    lines.push(`This session: ${f.session}`, ...composeLines(f), ...hookLines(f))
  }
  if (f.shimLog.length > 0) lines.push('', `Shim log (${f.dir}/log/shim.log), newest lines:`, ...f.shimLog.map(l => `  ${l}`))
  return lines.join('\n')
}

// ---- Hooks -------------------------------------------------------------------------------------

async function runCommand($: Api, args: string): Promise<string> {
  const command = parseCommand(args)
  if (command === undefined) return `Unknown subcommand: ${args.trim()}\n${USAGE}`
  if (command === 'help') return USAGE
  const dir = await configDir($)
  if (dir === '') return 'souffleur has no config directory: neither SOUFFLEUR_DIR nor HOME is set.'
  if (command === 'on') return turnOn($, dir)
  if (command === 'off') return turnOff($, dir)
  if (command === 'desktop on') return desktopOn($, dir)
  if (command === 'desktop off') return desktopOff($, dir)
  return formatStatus(await gatherStatus($, dir))
}

async function registerCommand($: Api): Promise<void> {
  try {
    await $.command.register({
      name: 'souffleur',
      description: 'Show what souffleur did in this session, or switch it on and off',
      argumentHint: 'status | on | off | desktop on | desktop off',
    })
  } catch (err) {
    $.ui.log(`/souffleur was not registered: ${message(err)}`, { to: 'debug' })
  }
}

export const register: Register = on => {
  on('prompt.compose', async ($, e, next) => {
    const engine = await next(e)
    composedHere = true
    const dir = await configDir($)
    const entrypoint = await entrypointOf($)
    const decision = await decide($, dir, e, entrypoint)
    const ids = engine.sections.map(s => s.id)
    const layout = layoutOf(ids)
    const id = await sessionId($)
    if (dir !== '' && id !== '') {
      await writeRecord($, `${dir}/state/compose/${id}.json`, {
        entrypoint,
        surfaces: [...e.surfaces],
        traits: [...e.traits],
        model: e.model,
        sections: ids,
        layout,
        swapped: decision.body !== undefined,
        why: decision.why,
      })
    }
    if (decision.why === 'unreadable-prompt') {
      warnOnce(
        $,
        `${id}:unreadable`,
        `${dir}/prompt.md is there but could not be read (${decision.error}), so this session uses Claude Code's own system prompt. Fix the file and start a new session.`,
      )
    }
    if (decision.body === undefined) return engine
    if (layout === 'unknown') {
      warnOnce(
        $,
        `${id}:layout`,
        `Claude Code composed a system prompt layout souffleur does not know (sections: ${ids.join(', ')}). prompt.md was swapped in anyway; run /souffleur status, and look for a souffleur update.`,
      )
    }
    return { sections: swapBody(engine.sections, decision.body) }
  })

  on('session.start', async ($, e, next) => {
    turnsAtStart = Math.max(0, await turnCount($))
    const dir = await configDir($)
    if (dir !== '') await pruneRecords($, `${dir}/state/compose`)
    // Last: a registration that throws would skip everything after it in this hook.
    await registerCommand($)
    return next(e)
  })

  on('command.run', { command: 'souffleur' }, async ($, e) => ({ text: await runCommand($, e.args) })).catch(
    ($, e, next) => ({ text: `/souffleur failed (${next.error?.kind ?? 'error'}): ${next.error?.message ?? 'no message'}` }),
  )
}
