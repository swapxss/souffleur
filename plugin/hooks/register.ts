import type { EngineInterface, FsEntry, PromptComposeInput, PromptComposeSection, Register } from 'claude-code'

// The souffleur mod: swaps the main body of the system prompt for the person's prompt.md and
// serves /souffleur. docs/design.md, "The mod", is the contract.
//
// Claude Code reads this module's host calls off its source before it loads it, so every call
// is spelled in full ($.fs.read, $.env.get('HOME')), and $ is only passed to functions declared
// at the top level of this file.

type Api = EngineInterface
type Section = PromptComposeSection

// ---- Section ids ------------------------------------------------------------------------------

// The engine's own section names, read from the section builder of Claude Code 2.1.332 (the
// ids it composes next to "bg-session"). Every id in the compose records of real sessions on
// 2.1.345 is among them. Two more sections take their id from a list (an advisor pairing, a
// channel) that is empty in 2.1.332, so they are not here.
// Nothing consults the list: ownership of an id is read off the id (isEngineId), and it is a
// record of the names the rules below were checked against.
export const ENGINE_IDS: ReadonlySet<string> = new Set([
  'bare',
  'lean_body',
  'intro',
  'system',
  'doing_tasks',
  'actions',
  'tools',
  'tone',
  'memory_static',
  'communication',
  'pronouns',
  'action_caution',
  'user_privacy',
  'task_continuity',
  'fable_identity',
  'llm_rnd_capabilities',
  'tool_param_json',
  'session_guidance',
  'memory',
  'env_info_static',
  'env_info_simple',
  'bg-session',
  'context_management',
  'brief',
  'focus_mode',
  'act_dont_rederive',
  'delivering_work_max',
  'overcorrection',
  'subagent_steer_delegation',
  'opus5_reduced_delegation',
  'original_games',
  'heron_brook',
  'brook_heron',
  'finishing_work',
  'notes_and_feedback',
  'willow_tern',
  'autonomy_append',
  'endconv_deferred_hint',
  'total_tokens',
  'repl_working',
])

// The engine's main body, which prompt.md replaces: the short prompt's one section, or the six
// that open the full prompt. Everything else the engine composes is session mechanics (memory,
// environment, background jobs, focus view, the message tool...) and stays.
const BODY_IDS: ReadonlySet<string> = new Set(['lean_body', 'intro', 'system', 'doing_tasks', 'actions', 'tools', 'tone'])

const BODY_ID = 'souffleur:body'

// An id without ':' is the engine's, one with ':' is another plugin's ('<plugin>:<name>'). The
// prompt.compose types of 2.1.332 and 2.1.345 say so ("a bare name is the engine's"), and the
// 2.1.332 engine cuts every id it emits at the first ':'. So a plugin named like an engine
// section ('tools:policy', 'memory:notes') never has its sections taken for the engine's.
export const isEngineId = (id: string): boolean => !id.includes(':')

// drop-sections: one engine id per line, matched exactly; '#' starts a comment. A line with ':'
// names no engine section, so it drops nothing.
export const parseDropList = (text: string): string[] =>
  text
    .split('\n')
    .map(line => line.replace(/#.*/, '').trim())
    .filter(line => line !== '')

// The drop-sections lines that can never match, which status points out.
export const unmatchableDrops = (drop: readonly string[]): string[] => drop.filter(d => !isEngineId(d))

const isDropped = (id: string, drop: readonly string[]): boolean => isEngineId(id) && (BODY_IDS.has(id) || drop.includes(id))

export type Swap = { sections: Section[]; dropped: string[]; pluginSections: string[] }

// The ids another plugin added: kept whatever souffleur does, and listed by /souffleur status.
export const pluginSectionsOf = (ids: readonly string[]): string[] => ids.filter(id => id !== BODY_ID && !isEngineId(id))

export const swapBody = (engine: readonly Section[], body: string, drop: readonly string[] = []): Swap => {
  const kept: Section[] = []
  const dropped: string[] = []
  for (const s of engine) {
    // An earlier souffleur:body (another pass through this chain) is replaced, never doubled.
    if (s.id === BODY_ID) continue
    if (isDropped(s.id, drop)) dropped.push(s.id)
    else kept.push(s)
  }
  // The person's text differs from everyone else's, so it sits after the cache boundary, ahead
  // of every other session section, where the body it replaces opened the prompt.
  const mine: Section = { id: BODY_ID, text: body, scope: 'session' }
  // Every shared section must come before every session one, or the engine skips this hook.
  const sections = [...kept.filter(s => s.scope === 'shared'), mine, ...kept.filter(s => s.scope !== 'shared')]
  return { sections, dropped, pluginSections: pluginSectionsOf(engine.map(s => s.id)) }
}

export type Layout = 'lean' | 'full' | 'unknown'

export const layoutOf = (ids: readonly string[]): Layout => (ids.includes('lean_body') ? 'lean' : ids.includes('intro') ? 'full' : 'unknown')

// ---- Which sessions -----------------------------------------------------------------------

export type Kind = 'swap' | 'teammate' | 'headless'

// claudecode is whether CLAUDECODE is set (not empty) in this CLI's own environment.
// reportSurface is the surface this session's hook report gives ('desktop', 'ssh', 'other'), or
// '' when there is no readable report. Both are only consulted for a Desktop session that
// composes without surfaces.
export const sessionKind = (e: Pick<PromptComposeInput, 'surfaces' | 'traits'>, entrypoint: string, claudecode: boolean, reportSurface = ''): Kind => {
  // An in-process teammate's job comes from the prompt its lead spawned it with.
  if (e.traits.includes('teammate')) return 'teammate'
  // Terminal, background sessions, VS Code and, most of the time, Desktop report where they draw.
  if (e.surfaces.length > 0) return 'swap'
  // surfaces lists the clients attached when this render ran, whatever the CLI version: of 21
  // Desktop sessions on Desktop 19.9903.1 with CLI 2.1.345, 14 composed with ["desktop"] and 7
  // with [] (a session claimed from a prewarmed spare, a session started by another session).
  // Without surfaces a Desktop session carries the `print` trait like `-p` and the SDK (the
  // CLI's stdout is a pipe), and a `claude -p` started in a Desktop session's Bash tool inherits
  // the claude-desktop entrypoint, so neither tells the two apart.
  if (entrypoint !== 'claude-desktop') return 'headless'
  // Claude Code sets CLAUDECODE in the environment of the commands a session runs, its Bash
  // tool among them; the Desktop app starts its CLI without it.
  if (claudecode) return 'headless'
  // The hook's report is the second signal: it tells the Desktop app's CLI from any other by
  // the executable's path. Without a report the session is taken for the Desktop app's.
  return reportSurface === 'other' ? 'headless' : 'swap'
}

export type Why = 'ok' | 'off' | 'no-config-dir' | 'teammate' | 'headless' | 'no-prompt' | 'blank-prompt' | 'unreadable-prompt'

type Decision = { why: Why; body?: string; drop?: string[]; error?: string }

async function decide($: Api, dir: string, e: PromptComposeInput, entrypoint: string, claudecode: boolean, id: string): Promise<Decision> {
  if (dir === '') return { why: 'no-config-dir' }
  if (await exists($, `${dir}/off`)) return { why: 'off' }
  // The report is read only where sessionKind looks at it.
  const surface = e.surfaces.length === 0 && entrypoint === 'claude-desktop' && !claudecode ? await reportSurface($, dir, id) : ''
  const kind = sessionKind(e, entrypoint, claudecode, surface)
  if (kind !== 'swap') return { why: kind }
  const prompt = await readFile($, `${dir}/prompt.md`)
  if (prompt.state === 'missing') return { why: 'no-prompt' }
  if (prompt.state === 'unreadable') return { why: 'unreadable-prompt', error: prompt.error }
  if (prompt.text.trim() === '') return { why: 'blank-prompt' }
  const drop = await readFile($, `${dir}/drop-sections`)
  return { why: 'ok', body: prompt.text, drop: drop.state === 'ok' ? parseDropList(drop.text) : [] }
}

// websearch.md in front of a search query: WebSearch hands its query to a small model that does the
// searching, and the query is the only part of that model's prompt a mod can reach. The text goes
// in as it stands, whitespace around it trimmed, followed by a blank line. A query that already
// starts that way (one this put together on an earlier pass) is left alone, and so is a blank
// query: it goes on as it came.
export const withSearchText = (text: string, query: string): string => {
  const head = text.trim()
  if (head === '' || query.trim() === '' || query.startsWith(`${head}\n\n`)) return query
  return `${head}\n\n${query}`
}

async function searchText($: Api): Promise<string> {
  const dir = await configDir($)
  if (dir === '' || (await exists($, `${dir}/off`))) return ''
  const file = await readFile($, `${dir}/websearch.md`)
  return file.state === 'ok' ? file.text : ''
}

// Whether this CLI is the Desktop app's, from this session's hook report. The answer belongs to
// the process (its executable never changes), so once a report gives it, it holds for every
// later session id in this process, including after that report is pruned.
let desktopCli: boolean | undefined

async function reportSurface($: Api, dir: string, id: string): Promise<string> {
  if (desktopCli !== undefined) return desktopCli ? 'desktop' : 'other'
  if (id === '') return ''
  const report = await readJson($, `${dir}/state/sessions/${id}.json`)
  if (report.state !== 'ok') return ''
  const surface = str(report.value.surface)
  if (surface === 'desktop' || surface === 'ssh') desktopCli = true
  else if (surface === 'other') desktopCli = false
  return surface
}

// ---- Host access that never throws --------------------------------------------------------

// A session id becomes a file name; anything outside this set is never used as one (the hook
// applies the same rule to its reports).
const SESSION_ID = /^[A-Za-z0-9_-]{1,128}$/
const KEEP_RECORDS = 200
const LOG_LINES = 5
// The largest config file read, as in the Go reader; the engine refuses larger reads anyway.
const MAX_FILE = 4 << 20
// How much of the end of the shim log status reads.
const LOG_TAIL = 64 << 10

const message = (err: unknown): string => {
  const text = (err instanceof Error ? err.message : String(err)).trim().replace(/\s+/g, ' ')
  return text.length > 300 ? `${text.slice(0, 300)}...` : text
}

// Go's path.Clean for slash-separated paths, so the mod names the directory exactly as the
// hook and the shim do.
export const cleanPath = (p: string): string => {
  if (p === '') return '.'
  const rooted = p.startsWith('/')
  const out: string[] = []
  for (const part of p.split('/')) {
    if (part === '' || part === '.') continue
    if (part === '..') {
      if (out.length > 0 && out[out.length - 1] !== '..') out.pop()
      else if (!rooted) out.push('..')
      continue
    }
    out.push(part)
  }
  const s = (rooted ? '/' : '') + out.join('/')
  return s === '' ? '.' : s
}

// internal/config.Dir: $SOUFFLEUR_DIR when it is absolute (a leading ~/ expanded against
// HOME), else $HOME/.claude/souffleur. A relative value is ignored, since every process would
// resolve it against its own working directory. The mod cannot reach the account database the
// Go side falls back on, so with no HOME there is no directory: ''.
export const resolveConfigDir = (souffleurDir: string, home: string): string => {
  let d = souffleurDir
  if (d.startsWith('~/') && home !== '') d = `${home}/${d.slice(2)}`
  if (d.startsWith('/')) return cleanPath(d)
  return home === '' ? '' : cleanPath(`${home}/.claude/souffleur`)
}

async function configDir($: Api): Promise<string> {
  try {
    const dir = (await $.env.get('SOUFFLEUR_DIR')) ?? ''
    const home = (await $.env.get('HOME')) ?? ''
    return resolveConfigDir(dir, home)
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

// Whether CLAUDECODE is set, and not empty, in this CLI's environment (see sessionKind).
async function claudecodeOf($: Api): Promise<boolean> {
  try {
    return ((await $.env.get('CLAUDECODE')) ?? '') !== ''
  } catch {
    return false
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

async function now($: Api): Promise<number> {
  try {
    return await $.clock.now()
  } catch {
    return 0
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

// Every config file is read the way the Go side reads one (design.md, "Config directory"): a
// regular file of at most 4 MiB, a leading UTF-8 BOM dropped. The read asks for a byte range,
// which the engine serves only from a regular file and refuses at once for a FIFO or a device,
// so a FIFO left where prompt.md belongs can never hang a request. With tail, only that many
// bytes from the end are read, and the line they cut into is dropped.
async function readFile($: Api, path: string, tail = 0): Promise<FileRead> {
  try {
    const st = await $.fs.stat(path)
    if (st.kind !== 'file') return { state: 'unreadable', error: 'not a regular file' }
    const offset = tail > 0 ? Math.max(0, st.size - tail) : 0
    if (st.size - offset > MAX_FILE) return { state: 'unreadable', error: 'larger than 4 MiB' }
    let text = await $.fs.read(path, { offset, length: MAX_FILE })
    if (offset > 0) text = text.slice(text.indexOf('\n') + 1)
    return { state: 'ok', text: text.startsWith('\uFEFF') ? text.slice(1) : text }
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

// What $.fs.remove says when it does not exist: it arrived in Claude Code 2.1.345.
const NO_REMOVE = 'this version of Claude Code cannot delete files from a mod; 2.1.345 can'

// '' once the file is gone, else why it is still there. On older versions the method does not
// exist and calling it throws a TypeError.
export async function removeFile($: Api, path: string): Promise<string> {
  try {
    await $.fs.remove(path)
    return ''
  } catch (err) {
    if (err instanceof TypeError) return NO_REMOVE
    return (await exists($, path)) ? message(err) : ''
  }
}

async function listDir($: Api, path: string): Promise<FsEntry[]> {
  try {
    return await $.fs.list(path)
  } catch {
    return []
  }
}

// For telling "compose has not run yet" from "compose is being skipped": it is skipped when a
// request has gone out from this process (the transcript grew since session.start; a resumed
// session starts with turns but has sent nothing yet) and compose never ran here. After /clear
// the id is new and compose has run before, so the new id simply has no record yet.
let composedHere = false
let turnsAtStart = 0
// When session.start ran in this process, by the host's clock; 0 when it has not.
let startedAt = 0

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
  // Every id the engine composed, in order.
  sections: string[]
  // The engine ids that were left out: the body, and what drop-sections names.
  dropped: string[]
  // The sections other plugins added; they go out whatever souffleur does.
  pluginSections: string[]
  layout: Layout
  swapped: boolean
  why: Why
}

// The engine composes for every request; the record is written again only when the facts
// change, or when the file is gone (the hook and other sessions prune the newest 200).
let lastRecord = ''
// Per session id this process composed for: '' once its record was written, else why not.
const recordWrites = new Map<string, string>()

// What this process composed for a session id at the first request that is sent. The engine
// composes for every request, but a thread that is already open keeps the prompt of its first
// request until it is compacted, so the latest compose (the record) is not always what goes out.
export type FirstComposed = { swapped: boolean; why: string }
const firstComposed = new Map<string, FirstComposed>()

async function writeRecord($: Api, path: string, id: string, rec: Omit<ComposeRecord, 'v' | 'at'>): Promise<void> {
  const key = `${path}\n${JSON.stringify(rec)}`
  if (key === lastRecord && (await exists($, path))) return
  try {
    const at = new Date(await $.clock.now()).toISOString()
    const full: ComposeRecord = { v: 1, at, ...rec }
    await $.fs.write(path, `${JSON.stringify(full, null, 2)}\n`)
    lastRecord = key
    recordWrites.set(id, '')
  } catch (err) {
    // The record serves /souffleur status; losing one never changes the prompt.
    recordWrites.set(id, message(err))
  }
}

// The records to delete so that `keep` remain counting `spare`, the current session's, which is
// never among them however old: the newest keep - 1 others stay, as the hook's prune keeps them.
export const staleRecords = (entries: readonly FsEntry[], keep: number, spare = ''): string[] =>
  entries
    .filter(f => f.kind === 'file' && f.name.endsWith('.json') && f.name !== spare)
    .sort((a, b) => b.mtimeMs - a.mtimeMs || (a.name < b.name ? -1 : 1))
    .slice(Math.max(0, keep - 1))
    .map(f => f.name)

async function pruneRecords($: Api, dir: string, id: string): Promise<void> {
  for (const name of staleRecords(await listDir($, dir), KEEP_RECORDS, id === '' ? '' : `${id}.json`)) {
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

// What a state/heal/<key>.json says about its Desktop version directory (internal/hook/heal.go):
// 'stopped' when the hook has stopped trying, 'counting' while it counts failures in a row, and ''
// when the file only holds the times of fresh installs, which every successful fresh install writes.
export type HealVerdict = 'stopped' | 'counting' | ''

// The hook stops after 3 failures in a row at one step, and stops a third fresh install when the
// first of the last two was less than 7 days ago. A clock the mod cannot read gives 0, which counts
// as inside the window.
const HEAL_STOP_FAILURES = 3
const HEAL_GIVE_UP_WINDOW_MS = 7 * 24 * 60 * 60 * 1000

export const healVerdict = (heal: Record<string, unknown>, nowMs: number): HealVerdict => {
  const failures = typeof heal.failures === 'number' ? heal.failures : 0
  if (failures >= HEAL_STOP_FAILURES) return 'stopped'
  const fresh = strings(heal.freshInstalls)
  const first = fresh.length >= 2 ? Date.parse(fresh[fresh.length - 2] ?? '') : Number.NaN
  if (!Number.isNaN(first) && nowMs - first < HEAL_GIVE_UP_WINDOW_MS) return 'stopped'
  return failures > 0 ? 'counting' : ''
}

type HealLeft = { path: string; verdict: Exclude<HealVerdict, ''> }

// Deletes every state/heal/<key>.json, so a version directory the hook gave up on is tried
// again. Answers the files still there that say the hook stopped or is counting failures, and why
// the last of them stayed.
async function clearHeal($: Api, dir: string): Promise<{ left: HealLeft[]; why: string }> {
  const heal = `${dir}/state/heal`
  const left: HealLeft[] = []
  let why = ''
  for (const entry of await listDir($, heal)) {
    if (entry.kind !== 'file' || !entry.name.endsWith('.json')) continue
    const path = `${heal}/${entry.name}`
    const failed = await removeFile($, path)
    if (failed === '') continue
    // A file that stays is only worth a word where it says something: a record that cannot be read
    // or holds only fresh installs does not make the hook stop.
    const read = await readJson($, path)
    const verdict = read.state === 'ok' ? healVerdict(read.value, await now($)) : ''
    if (verdict === '') continue
    left.push({ path, verdict })
    why = failed
  }
  return { left, why }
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
  const lines = ['Desktop: opted in. The next Desktop session installs the shim into the CLI it runs from; sessions started after that run through it.']
  // The hook installs nothing while off exists, so the promise above waits for /souffleur on.
  if (await exists($, `${dir}/off`)) lines.push(`souffleur is off (${dir}/off exists), so the install waits until /souffleur on.`)
  lines.push('On a host that Desktop reaches over SSH, run `souffleur install` there instead. /souffleur desktop off undoes it.')
  const heal = await clearHeal($, dir)
  if (heal.left.length > 0) {
    const stopped = heal.left.filter(h => h.verdict === 'stopped').length
    const counting = heal.left.length - stopped
    const versions = (n: number) => (n === 1 ? 'one Desktop version' : `${n} Desktop versions`)
    const had = [
      ...(stopped > 0 ? [`stopped retrying ${versions(stopped)}`] : []),
      ...(counting > 0 ? [`been counting failed installs of ${versions(counting)}`] : []),
    ].join(' and ')
    lines.push(
      `The hook had ${had}, and ${heal.why === NO_REMOVE ? NO_REMOVE : `the record could not be deleted (${heal.why})`}. Delete it by hand to ${stopped > 0 ? 'let the hook try again' : 'start its count over'}:`,
      `  rm ${heal.left.map(h => quote(h.path)).join(' ')}`,
    )
  }
  return lines.join('\n')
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
  const lines = ['Desktop: opted out. The next session started from each installed Desktop version restores its CLI.']
  if (await exists($, `${dir}/off`)) lines.push('souffleur is off, which does not hold the restore back.')
  lines.push('To restore every version at once, run `souffleur uninstall` in a terminal.')
  return lines.join('\n')
}

// ---- /souffleur status -----------------------------------------------------------------------

export type StatusFacts = {
  dir: string
  build: string
  off: boolean
  prompt: FileRead
  append: FileRead
  drop: FileRead
  search: FileRead
  consent: boolean
  uninstall: boolean
  session: string
  // CLAUDECODE is set in this CLI's environment. It belongs to the process, so compose saw the
  // same value when it decided.
  claudecode: boolean
  // A request went out from this process and prompt.compose never ran (see composedHere).
  skipped: boolean
  // This process composed for this session id: '' when it wrote the record, else why it could
  // not; undefined when it never composed for this id.
  recordWrite: string | undefined
  // What this process composed for this session id at its first sent request; undefined when it
  // never composed for this id.
  firstComposed: FirstComposed | undefined
  compose: JsonRead
  report: JsonRead
  // The report is missing and state/sessions is full of newer ones: it was pruned.
  reportPruned: boolean
  shimLog: string[]
}

// Whether newer sessions pushed this session's report out of state/sessions: the hook keeps the
// newest 200, so a missing report was pruned when 200 are there and none is older than this
// session (a report is written within a few seconds of the session's start).
async function reportPruned($: Api, dir: string): Promise<boolean> {
  const reports = (await listDir($, `${dir}/state/sessions`)).filter(f => f.kind === 'file' && f.name.endsWith('.json'))
  if (reports.length < KEEP_RECORDS) return false
  const oldest = Math.min(...reports.map(f => f.mtimeMs))
  return startedAt === 0 || oldest >= startedAt - 60_000
}

async function gatherStatus($: Api, dir: string): Promise<StatusFacts> {
  const session = await sessionId($)
  const none: JsonRead = { state: 'missing' }
  const build = await readFile($, `${$.plugin.root}/dist/BUILD`)
  const log = await readFile($, `${dir}/log/shim.log`, LOG_TAIL)
  const report = session === '' ? none : await readJson($, `${dir}/state/sessions/${session}.json`)
  return {
    dir,
    build: build.state === 'ok' ? build.text.trim() : '',
    off: await exists($, `${dir}/off`),
    prompt: await readFile($, `${dir}/prompt.md`),
    append: await readFile($, `${dir}/append.md`),
    drop: await readFile($, `${dir}/drop-sections`),
    search: await readFile($, `${dir}/websearch.md`),
    consent: await exists($, `${dir}/consent`),
    uninstall: await exists($, `${dir}/uninstall`),
    session,
    claudecode: await claudecodeOf($),
    skipped: !composedHere && (await turnCount($)) > turnsAtStart,
    recordWrite: recordWrites.get(session),
    firstComposed: firstComposed.get(session),
    compose: session === '' ? none : await readJson($, `${dir}/state/compose/${session}.json`),
    report,
    reportPruned: report.state === 'missing' && session !== '' && (await reportPruned($, dir)),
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
const strings = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])
const obj = (v: unknown): Record<string, unknown> => (typeof v === 'object' && v !== null && !Array.isArray(v) ? (v as Record<string, unknown>) : {})

const fileLine = (name: string, file: FileRead, ok: (chars: number) => string, missing: string, blank: string): string => {
  if (file.state === 'missing') return `${name}: missing, ${missing}`
  if (file.state === 'unreadable') return `${name}: unreadable (${file.error})`
  return file.text.trim() === '' ? `${name}: only whitespace, ${blank}` : `${name}: ${ok(file.text.length)}`
}

// 'no-report' is no longer written: earlier builds recorded it for a Desktop session that composed
// without surfaces and had no hook report, and passed it through. Their records can still be there.
const WHY: Record<Why | 'no-report', string> = {
  ok: 'swapped in',
  off: 'not swapped: souffleur is off',
  'no-config-dir': 'not swapped: SOUFFLEUR_DIR is not an absolute path and HOME is not set',
  teammate: 'not swapped: a teammate keeps the prompt its lead spawned it with',
  headless: 'not swapped: -p runs and Agent SDK sessions bring their own system prompt',
  'no-report':
    'not swapped, by an earlier souffleur build that passed a Desktop session without surfaces through when its hook report was missing; this build no longer waits for the report there, and the next request writes a new record',
  'no-prompt': 'not swapped: prompt.md is missing',
  'blank-prompt': 'not swapped: prompt.md holds only whitespace',
  'unreadable-prompt': 'not swapped: prompt.md could not be read',
}

const whyText = (why: string): string => WHY[why as Why | 'no-report'] ?? `not swapped (${why || 'no reason recorded'})`

// Why compose passed a session through as headless. For the claude-desktop entrypoint it looked at
// CLAUDECODE first and the hook report second (sessionKind).
const headlessDetail = (f: StatusFacts, entrypoint: string): string => {
  if (entrypoint !== 'claude-desktop') return ` (entrypoint ${entrypoint || 'unset'})`
  if (f.claudecode) {
    return " (entrypoint claude-desktop, but CLAUDECODE is set in this CLI's environment, as Claude Code sets it for the commands a session runs: a claude started inside another session, such as a claude -p from a Desktop session's Bash tool)"
  }
  if (f.report.state === 'ok' && str(f.report.value.surface) === 'other') {
    return " (entrypoint claude-desktop, but this session's hook report says its CLI is not the Desktop app's: a claude that inherited the entrypoint)"
  }
  // A record another process wrote for this session id (a resumed session), or a report gone since.
  return " (entrypoint claude-desktop, but CLAUDECODE was set or this session's hook report said its CLI is not the Desktop app's: a claude started inside another session)"
}

const composeLines = (f: StatusFacts): string[] => {
  const c = f.compose
  if (c.state === 'unreadable') return [`Prompt: the compose record could not be read (${c.error})`]
  if (c.state === 'missing') {
    if (f.recordWrite === '') return ['Prompt: composed, but the record was pruned since (souffleur keeps the newest 200); the next request writes it again']
    if (f.recordWrite !== undefined) return [`Prompt: composed, but the record could not be written (${f.recordWrite})`]
    if (!f.skipped) return ['Prompt: not composed yet; no request has gone out in this session']
    return [
      'Prompt: prompt.compose never ran in this session, although /souffleur did.',
      '  The likely cause is a guard such as sec-default@builtin, which skips prompt.compose hooks but not commands.',
    ]
  }
  const r = c.value
  const why = str(r.why) as Why | 'no-report'
  const layout = str(r.layout)
  const detail = why === 'headless' ? headlessDetail(f, str(r.entrypoint)) : ''
  const head = `Prompt: ${whyText(why)}${detail}`
  const lines = [`${head}; layout ${layout || 'unknown'}, model ${str(r.model) || 'unknown'}`]
  // The record is the latest compose; an open thread sends the first one's prompt until it is compacted.
  const first = f.firstComposed
  if (first !== undefined && (first.why !== why || first.swapped !== (r.swapped === true))) {
    lines.push(
      `  Earlier in this session the prompt was composed as: ${whyText(first.why)}. The latest request composed: ${whyText(why)}. A thread that is already open keeps the prompt of its first request until it is compacted; prompt_snapshot in the transcript shows what went out.`,
    )
  }
  const extra = strings(r.dropped).filter(id => !BODY_IDS.has(id))
  if (extra.length > 0) lines.push(`  Also dropped (drop-sections): ${extra.join(', ')}`)
  const plugins = strings(r.pluginSections)
  if (plugins.length > 0) {
    lines.push(`  Sections other plugins added, sent with it: ${plugins.join(', ')}`)
    for (const id of plugins.filter(p => p.endsWith(':body'))) {
      lines.push(`  Warning: ${id} looks like another mod's prompt body, so two bodies go out. Disable that mod to send prompt.md alone.`)
    }
  }
  if (layout === 'unknown') {
    lines.push(
      `  Warning: Claude Code composed a layout souffleur does not know (sections: ${strings(r.sections).join(', ') || 'none'}).`,
      '  prompt.md is still swapped in; check that sessions behave as expected and look for a souffleur update.',
    )
  }
  return lines
}

const ACTIONS: Record<string, string> = {
  none: 'nothing to do',
  off: 'souffleur is off, so the hook installs and upgrades nothing (a pending /souffleur desktop off still restores)',
  'no-consent': 'the shim is not installed because Desktop is not opted in; /souffleur desktop on opts in',
  spare: 'this session started before the shim was installed (Desktop keeps one CLI ready); the next one runs through it',
  installed: 'installed the shim; sessions started from now on run through it',
  upgraded: 'upgraded the shim; sessions started from now on run the new build',
  uninstalled: 'restored the CLI of this Desktop version',
  busy: 'another session held the install lock; the next session tries again',
  'gave-up': 'stopped trying to install into this Desktop version',
}

// The marker state the hook classified (design.md, "The marker"). A report from before marker
// states had only present and valid.
const markerState = (m: Record<string, unknown>): string => str(m.state) || (m.present !== true ? 'none' : m.valid === true ? 'ours' : 'inherited')

const markerLines = (report: Record<string, unknown>): string[] => {
  const m = obj(report.marker)
  const state = markerState(m)
  switch (state) {
    case 'none':
      return ['Shim: not in use for this session']
    case 'inherited':
      return ["Shim: not in use; the marker in this CLI's environment was inherited from the process that started it"]
    case 'unknown-protocol': {
      // Any marker v other than the one this build speaks lands here, from a shim newer or older
      // than the plugin, so neither direction is claimed.
      const v = typeof m.v === 'number' ? ` with marker protocol v=${m.v}` : ' with a marker protocol this build does not know'
      return [`Shim: a shim${v} runs this session, and souffleur leaves it alone; update the plugin or the shim so both speak the same protocol`]
    }
    case 'newer-schema': {
      const schema = typeof m.schema === 'number' ? ` (${m.schema})` : ''
      return [`Shim: a newer shim that understands a newer config schema${schema} runs this session, and souffleur leaves it alone; update the plugin`]
    }
    case 'ours': {
      const build = str(m.build)
      const older = build !== '' && build !== str(report.build) ? `; the plugin is at ${str(report.build)}` : ''
      // The hook's error, shown above, names the two directories when they differ. A marker
      // without dir (a shim older than the key) gives no sameDir, and nothing is said.
      const elsewhere =
        m.sameDir === false
          ? '; it reads another config directory than this session (SOUFFLEUR_DIR reaches it only from the environment Desktop starts with)'
          : ''
      const why = str(m.why)
      // Every Desktop session is a stream-json one, so a shim that saw no such arguments, or could
      // not read them, met a way of starting the CLI it does not know.
      const unrecognised =
        why === 'not-stream' || why === 'args-env-unparsed'
          ? [
              '  Warning: Desktop started this CLI in a way the shim does not recognise, so the text Desktop appends went through unchanged.',
              '  Look for a souffleur update.',
            ]
          : []
      return [`Shim: build ${build || 'unknown'}, mode ${str(m.mode) || 'unknown'} (${why || 'no reason'})${older}${elsewhere}`, ...unrecognised]
    }
    default:
      return [`Shim: marker state ${state}`]
  }
}

const hookLines = (f: StatusFacts): string[] => {
  const h = f.report
  if (h.state === 'unreadable') return [`Hook: the report could not be read (${h.error})`]
  if (h.state === 'missing') {
    if (f.reportPruned) {
      return ['Hook: the report for this session was pruned: souffleur keeps the newest 200, and newer sessions have pushed this one out']
    }
    return [
      'Hook: no report for this session. The SessionStart hook did not run: plugin hooks may be off',
      '  (Desktop sessions over SSH can leave them out), or there is no souffleur binary for this platform.',
    ]
  }
  const r = h.value
  const surface = str(r.surface)
  const action = str(r.action)
  const step = str(r.step)
  const error = str(r.error)
  const desktop = surface === 'desktop' || surface === 'ssh'
  const where = desktop ? ` ${surface === 'ssh' ? 'Desktop over SSH' : 'Desktop'} CLI ${str(r.key) || str(r.cli)}:` : ''
  // A failure comes first: the hook may have failed before it could tell which CLI this is.
  if (action === 'failed') {
    return [`Hook:${where} failed at ${step || 'an unnamed step'}: ${error || 'no message'}`, ...(desktop ? markerLines(r) : [])]
  }
  // A provisional report's step is what the hook was about to run, which the action line names.
  const prefix = step === '' || action === 'installing' ? '' : `${step}: `
  const errorLines = error === '' ? [] : [`  ${prefix}${error}`]
  if (surface === 'other') return ["Hook: ran; this CLI is not the Desktop app's, so there is nothing to install", ...errorLines]
  return [`Hook:${where} ${actionWords(action, surface, markerState(obj(r.marker)), step)}`, ...errorLines, ...(desktop ? markerLines(r) : [])]
}

// What the hook did, in words; `none` says why there was nothing to do where the marker tells.
// `installing` is a provisional report: its step is the install, upgrade or uninstall the hook was
// stopped in.
const actionWords = (action: string, surface: string, marker: string, step: string): string => {
  if (action === 'installing') return `the hook was stopped mid-${step || 'install'}; the next Desktop session tries again`
  if (action !== 'none') return ACTIONS[action] ?? `action ${action || 'unknown'}`
  if (marker === 'unknown-protocol' || marker === 'newer-schema') return 'left alone'
  // An SSH host is set up by hand, so the hook never installs there.
  if (surface === 'ssh' && marker === 'none') return 'the shim is not installed on this host; run `souffleur install` there'
  return ACTIONS.none ?? 'nothing to do'
}

const desktopLine = (f: StatusFacts): string => {
  if (f.uninstall) {
    const off = f.off ? ', even while souffleur is off' : ''
    return `Desktop: opting out; the next session from each installed Desktop version restores its CLI${off}`
  }
  if (f.consent) return f.off ? 'Desktop: opted in; the install waits until /souffleur on' : 'Desktop: opted in'
  return 'Desktop: not opted in (/souffleur desktop on)'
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
  ]
  // While off exists the shim passes everything through, so the block Desktop appends stays as it is.
  const appended = f.off
    ? {
        ok: (n: number) => `${n} characters; the block Desktop appends is left as it is until /souffleur on`,
        blank: 'so the block Desktop appends is removed once souffleur is on; until then it is left as it is',
      }
    : { ok: (n: number) => `${n} characters, replacing the block Desktop appends`, blank: 'so the block Desktop appends is removed' }
  lines.push(fileLine('append.md', f.append, appended.ok, 'so the block Desktop appends is left as it is', appended.blank))
  // Absent by default, so only shown when there is one.
  if (f.drop.state === 'unreadable') lines.push(`drop-sections: unreadable (${f.drop.error}), so only the body is dropped`)
  if (f.drop.state === 'ok') {
    const ids = parseDropList(f.drop.text)
    lines.push(`drop-sections: ${ids.length === 0 ? 'no ids' : ids.join(', ')}`)
    const unmatched = unmatchableDrops(ids)
    if (unmatched.length > 0) {
      lines.push(`  Warning: ${unmatched.join(', ')} can never match: an id with ':' belongs to another plugin, and souffleur never drops those.`)
    }
  }
  if (f.search.state !== 'missing') {
    const used = f.off
      ? (n: number) => `${n} characters; WebSearch queries are left as they are until /souffleur on`
      : (n: number) => `${n} characters, put before each WebSearch query`
    lines.push(fileLine('websearch.md', f.search, used, '', 'so WebSearch queries are left as they are'))
  }
  lines.push(desktopLine(f), '')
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
  if (dir === '') return 'souffleur has no config directory: SOUFFLEUR_DIR is not an absolute path and HOME is not set.'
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
    const id = await sessionId($)
    const decision = await decide($, dir, e, entrypoint, await claudecodeOf($), id)
    const ids = engine.sections.map(s => s.id)
    const layout = layoutOf(ids)
    const swap = decision.body === undefined ? undefined : swapBody(engine.sections, decision.body, decision.drop)
    // An in-process teammate's render and a measuring render (/context) are not what this
    // session sends, so they leave its record alone.
    const sent = !e.traits.includes('teammate') && !e.traits.includes('analysis')
    if (id !== '' && sent && !firstComposed.has(id)) firstComposed.set(id, { swapped: swap !== undefined, why: decision.why })
    if (dir !== '' && id !== '' && sent) {
      await writeRecord($, `${dir}/state/compose/${id}.json`, id, {
        entrypoint,
        surfaces: [...e.surfaces],
        traits: [...e.traits],
        model: e.model,
        sections: ids,
        dropped: swap?.dropped ?? [],
        pluginSections: swap?.pluginSections ?? pluginSectionsOf(ids),
        layout,
        swapped: swap !== undefined,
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
    if (swap === undefined) return engine
    if (layout === 'unknown') {
      warnOnce(
        $,
        `${id}:layout`,
        `Claude Code composed a system prompt layout souffleur does not know (sections: ${ids.join(', ')}). prompt.md was swapped in anyway; run /souffleur status, and look for a souffleur update.`,
      )
    }
    return { sections: swap.sections }
  })

  // In every session and subagent, -p included: this is about a tool, not the session's prompt.
  on('tool.call', { tool: 'WebSearch' }, async ($, e, next) => next({ ...e, query: withSearchText(await searchText($), e.query) })).catch(
    ($, e, next) => next(e),
  )

  on('session.start', async ($, e, next) => {
    turnsAtStart = Math.max(0, await turnCount($))
    startedAt = await now($)
    const dir = await configDir($)
    if (dir !== '') await pruneRecords($, `${dir}/state/compose`, await sessionId($))
    // Last: a registration that throws would skip everything after it in this hook.
    await registerCommand($)
    return next(e)
  })

  on('command.run', { command: 'souffleur' }, async ($, e) => ({ text: await runCommand($, e.args) })).catch(
    ($, e, next) => ({ text: `/souffleur failed (${next.error?.kind ?? 'error'}): ${next.error?.message ?? 'no message'}` }),
  )
}
