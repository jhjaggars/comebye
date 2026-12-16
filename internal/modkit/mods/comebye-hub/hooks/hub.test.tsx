import { expect, test } from 'claude-code/testing'

import { splitArgs } from './argv'
import { bandText } from './band-model'
import { blocked, check } from './guard-rules'

const BAND = {
  plugin: 'comebye-hub',
  component: 'AbovePrompt',
  props: { hasSurvey: false },
} as const

const RAW = JSON.stringify({
  agent: 'lab/w1:p1',
  coordinator: false,
  todos: 2,
  first_todo: 'may the worker delete the old key?',
  queued: 1,
  handoff: { id: 'h1', status: 'running', progress: 'pushed, CI running', phase: 'ci', ci: 'running', landing: 'landed' },
})

function engine(on: any, stdout = RAW, calls: string[][] = [], toasts: string[] = []) {
  on('command.register', () => ({ value: { command: 'x' } }))
  on('clock.now', () => ({ value: 1_000_000 }))
  on('clock.every', () => ({ value: { cancel() {} } }))
  on('clock.after', () => ({ value: { cancel() {} } }))
  on('ui.toast', (_: any, e: any) => {
    toasts.push(JSON.stringify(e))
    return { value: undefined }
  })
  on('classic.Stop', () => ({}))
  on('process.run', (_: any, e: any) => {
    calls.push(e.argv ?? e)
    return { value: { exitCode: 0, stdout, stderr: '' } }
  })
}

test('the band shows what is pending, on every surface', async ($, on) => {
  const calls: string[][] = []
  engine(on, RAW, calls)
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })

  for (const surface of ['terminal', 'desktop', 'mobile'] as const) {
    const ui = await $.ui.mount({ ...BAND, surface })
    const line = await ui.find({ type: 'Text', text: /Comebye:/ })
    expect(line?.text).toContain('2 to-dos wait on you')
    expect(line?.text).toContain('1 notice queued')
    expect(line?.text).toContain('CI running')
    await ui.unmount()
  }
})

test('the band is not drawn when nothing is pending', async ($, on) => {
  engine(on, JSON.stringify({ agent: 'a', todos: 0, queued: 0 }))
  on('session.start', (_, e) => ({ cwd: e.cwd }))
  on('ui.render', ($, e) => {
    const { Text } = $.ui.resolve(e)
    return <Text>engine</Text>
  })
  await $.session.start({ cwd: '/', surface: 'terminal', isInteractive: true })
  const ui = await $.ui.mount({ ...BAND, surface: 'terminal' })
  expect(await ui.find({ type: 'Text', text: /Comebye:/ })).toBeFalsy()
  await ui.unmount()
})

test('a command runs the comebye CLI and shows its output, no model turn', async ($, on) => {
  const calls: string[][] = []
  engine(on, 'plain output', calls)
  const out = await $.command.run({ command: 'todo', args: 'add "may I?" --kind decision' })
  expect(out.text).toBe('plain output')
  const argv = calls.find(c => c[1] === 'todo')
  expect(argv).toEqual(['comebye', 'todo', 'add', 'may I?', '--kind', 'decision'])
  const bare = await $.command.run({ command: 'todo', args: '' })
  expect(calls.filter(c => c[1] === 'todo').pop()).toEqual(['comebye', 'todo', 'list'])
  expect(bare.text).toBe('plain output')
  // /todo from-last sends the questions in this agent's last message to the To do list.
  await $.command.run({ command: 'todo', args: 'from-last' })
  expect(calls.filter(c => c[1] === 'todo').pop()).toEqual(['comebye', 'todo', 'from-last'])
})

test('the guard warns in the band and does not block intent rules', async ($, on) => {
  const toasts: string[] = []
  engine(on, '{}', [], toasts)
  on('tool.call', () => ({ result: {} }))
  for (const command of ['git add -A', 'git push --force origin x', 'gh pr merge 3']) {
    const ran = await $.tool.call({ tool: 'Bash', command })
    expect((ran as any).deny).toBeUndefined()
  }
  expect(toasts.length).toBe(3)
  const quiet = await $.tool.call({ tool: 'Bash', command: 'git add a.go' })
  expect((quiet as any).deny).toBeUndefined()
  expect(toasts.length).toBe(3)
  const ui = await $.ui.mount({ ...BAND, surface: 'terminal' })
  expect((await ui.find({ type: 'Text', text: /gh pr merge/ }))?.text).toContain('needs the user')
  await ui.unmount()
})

test('the hook refuses the forbidden commands and names the alternative', async ($, on) => {
  const toasts: string[] = []
  engine(on, '{}', [], toasts)
  const ran: string[] = []
  on('tool.call', (_: any, e: any) => {
    ran.push(e.command)
    return { result: {} }
  })
  for (const [command, alt] of [
    ['git gc --prune=now', 'plain git gc'],
    ['cd /w && git prune --expire=now', 'git gc'],
    ['git reflog expire --expire=now --all', 'default expiry'],
    ['tmux new -s x', 'pty'],
  ]) {
    const out: any = await $.tool.call({ tool: 'Bash', command })
    expect(out.deny).toContain('Blocked')
    expect(out.deny).toContain(alt)
  }
  expect(ran).toEqual([])
  // A commit message that mentions them runs.
  const msg: any = await $.tool.call({ tool: 'Bash', command: 'git commit -m "never run git gc --prune=now or tmux"' })
  expect(msg.deny).toBeUndefined()
  expect(ran.length).toBe(1)
})

test('the Stop hook asks once for the questions to be filed', async ($, on) => {
  const calls: string[][] = []
  const reply = JSON.stringify({ decision: 'block', reason: 'file 2 questions' })
  engine(on, reply, calls)
  const base = { transcript_path: '/t.jsonl', last_assistant_message: 'Which one?\n\n1. a\n2. b' }
  const first: any = await $.classic.Stop({ ...base, stop_hook_active: false })
  expect(first.block).toBe('file 2 questions')
  expect(calls.filter(c => c[1] === 'hook' && c[2] === 'stop').length).toBe(1)
  // The Stop after the reminder (stop_hook_active) and a repeat of the same message: silence, no call.
  const again: any = await $.classic.Stop({ ...base, stop_hook_active: true })
  const same: any = await $.classic.Stop({ ...base, stop_hook_active: false })
  expect(again.block).toBeUndefined()
  expect(same.block).toBeUndefined()
  expect(calls.filter(c => c[1] === 'hook').length).toBe(1)
})

test('the Stop hook says nothing when the CLI has nothing to add', async ($, on) => {
  engine(on, '')
  const out: any = await $.classic.Stop({ transcript_path: '/t', last_assistant_message: 'Done.', stop_hook_active: false })
  expect(out.block).toBeUndefined()
})

test('splitArgs reads quotes', () => {
  expect(splitArgs(`a "b c" 'd e' f\\ g ""`)).toEqual(['a', 'b c', 'd e', 'f g', ''])
})

test('bandText is null when quiet', () => {
  expect(bandText(null)).toBeNull()
  expect(bandText({ coordinator: false, todos: 0, queued: 0 })).toBeNull()
  expect(bandText({ coordinator: true, todos: 0, queued: 0 })).toBeNull()
  expect(bandText({ coordinator: true, todos: 0, queued: 0, openTodos: 2 })).toBe('Comebye: 2 open to-dos')
})

const ctx = (url?: string, own: string[] = []) => ({ ownOwners: own, remoteUrl: async () => url })
const rules = async (c: string, url?: string, own: string[] = []) => (await check(c, ctx(url, own))).map(h => h.rule)

test('guard rules', async () => {
  expect(await rules('git add -A')).toEqual(['git-add-all'])
  expect(await rules('git add .')).toEqual(['git-add-all'])
  expect(await rules('git -C /x add --all')).toEqual(['git-add-all'])
  expect(await rules('git add src/a.go internal/b.go')).toEqual([])
  expect(await rules('git commit -m "do not git add -A"')).toEqual([])
  expect(await rules('git push --force-with-lease origin feat/x')).toEqual(['force-push'])
  expect(await rules('git push -f origin x')).toEqual(['force-push'])
  expect(await rules('git push origin +feat/x')).toEqual(['force-push'])
  expect(await rules('git push -u origin feat/x', 'git@github.com:me/r.git', ['me'])).toEqual([])
  expect(await rules('git push origin x', 'https://github.com/NVIDIA/OpenShell', ['me'])).toEqual(['upstream-push'])
  expect(await rules('git push upstream x', 'https://github.com/o/r')).toEqual(['upstream-push'])
  expect(await rules('git push origin x', 'https://github.com/o/r')).toEqual([])
  expect(await rules('gh pr comment 3 --body hi')).toEqual(['gh-pr-write'])
  expect(await rules('ls && gh pr merge 3 --squash')).toEqual(['gh-pr-write'])
  expect(await rules('gh pr view 3')).toEqual([])
})

const blocks = (c: string) => blocked(c).map(h => h.rule)

test('blocked rules: each command, quoted mentions and near misses', () => {
  // The forbidden commands, in the spellings an agent writes.
  expect(blocks('git gc --prune=now')).toEqual(['git-gc-prune-now'])
  expect(blocks('git gc --aggressive --prune=now')).toEqual(['git-gc-prune-now'])
  expect(blocks('git -C /w gc --prune now')).toEqual(['git-gc-prune-now'])
  expect(blocks('git gc --prune=all')).toEqual(['git-gc-prune-now'])
  expect(blocks('git prune --expire=now')).toEqual(['git-prune-now'])
  expect(blocks('git prune --expire now')).toEqual(['git-prune-now'])
  expect(blocks('git prune')).toEqual(['git-prune-now'])
  expect(blocks('git reflog expire --expire=now --all')).toEqual(['git-reflog-expire-now'])
  expect(blocks('git reflog expire --expire-unreachable=now --all')).toEqual(['git-reflog-expire-now'])
  expect(blocks('git reflog expire --expire=now --all && git gc --prune=now')).toEqual([
    'git-reflog-expire-now',
    'git-gc-prune-now',
  ])
  expect(blocks('tmux')).toEqual(['tmux'])
  expect(blocks('tmux new-session -d -s w')).toEqual(['tmux'])
  expect(blocks('/usr/bin/tmux ls')).toEqual(['tmux'])
  expect(blocks('sudo env TERM=xterm tmux attach')).toEqual(['tmux'])
  expect(blocks('make && tmux kill-server')).toEqual(['tmux'])
  expect(blocks('echo $(tmux ls)')).toEqual(['tmux'])
  expect(blocks('ls | tmux load-buffer -')).toEqual(['tmux'])
  // Quoted mentions are quiet.
  expect(blocks('git commit -m "do not run git gc --prune=now"')).toEqual([])
  expect(blocks("git commit -m 'no tmux; use a pty'")).toEqual([])
  expect(blocks('echo "tmux" && grep -rn "git prune" docs')).toEqual([])
  // Near misses run.
  expect(blocks('git gc')).toEqual([])
  expect(blocks('git gc --prune')).toEqual([])
  expect(blocks('git gc --prune=2.weeks.ago')).toEqual([])
  expect(blocks('git prune --expire=2.weeks.ago')).toEqual([])
  expect(blocks('git prune -n')).toEqual([])
  expect(blocks('git prune --dry-run --expire=now')).toEqual([])
  expect(blocks('git prune-packed')).toEqual([])
  expect(blocks('git remote prune origin')).toEqual([])
  expect(blocks('git fetch --prune')).toEqual([])
  expect(blocks('git worktree prune')).toEqual([])
  expect(blocks('git reflog expire --expire=90.days.ago --all')).toEqual([])
  expect(blocks('git reflog show')).toEqual([])
  expect(blocks('ls tmux-notes.txt')).toEqual([])
  expect(blocks('which tmux')).toEqual([])
  expect(blocks('grep tmux docs/agents.md')).toEqual([])
  expect(blocks('apt-get install tmux')).toEqual([])
  expect(blocks('cat ~/.tmux.conf')).toEqual([])
})
