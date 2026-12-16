// Intent rules the sandbox cannot see. check() only warns: a hit is a line in
// the band and a toast. blocked() names the few commands the worker template
// forbids outright (the shared object store's prunes, tmux); the hook refuses
// those. Both match on the command's words with quoted text removed, so a
// commit message that mentions `git add -A` or `tmux` is quiet.
export type Hit = { rule: string; text: string }

export type GuardContext = {
  ownOwners: string[]
  // The URL of a git remote, or undefined when it is unknown.
  remoteUrl: (remote: string, dir?: string) => Promise<string | undefined>
}

const stripQuoted = (s: string) =>
  s.replace(/"(?:[^"\\]|\\.)*"/g, '""').replace(/'[^']*'/g, "''")

function segments(command: string): string[][] {
  return stripQuoted(command)
    .split(/&&|\|\||;|\||\n|\(|\)|`|\$\(/)
    .map(s => s.trim().split(/\s+/).filter(Boolean))
    .filter(w => w.length > 0)
}

// Words that run the command after them: `sudo git …`, `env A=b git …`.
const WRAPPERS = new Set(['sudo', 'env', 'command', 'exec', 'nohup', 'time', 'nice'])

// The index of the program a segment runs, past wrappers, their flags and
// VAR=value assignments.
function lead(w: string[]): number {
  let i = 0
  while (i < w.length) {
    if (WRAPPERS.has(w[i]) || /^[A-Za-z_][A-Za-z0-9_]*=/.test(w[i])) i++
    else if (i > 0 && WRAPPERS.has(w[i - 1]) && w[i].startsWith('-')) i++
    else break
  }
  return i
}

const program = (word: string | undefined) => (word ?? '').split('/').pop()

// `git [-C dir] [-c k=v …] <sub> args`; undefined when the words are not git.
function gitParts(w: string[]): { sub: string; args: string[]; dir?: string } | undefined {
  let i = lead(w)
  if (program(w[i]) !== 'git') return undefined
  i++
  let dir: string | undefined
  while (i < w.length && w[i].startsWith('-')) {
    if (w[i] === '-C' && i + 1 < w.length) dir = w[i + 1]
    i += w[i] === '-C' || w[i] === '-c' ? 2 : 1
  }
  if (i >= w.length) return undefined
  return { sub: w[i], args: w.slice(i + 1), dir }
}

export function ownerOf(url: string): string | undefined {
  const m = /github\.com[:/]+([^/\s]+)\/[^/\s]+/i.exec(url)
  return m ? m[1].toLowerCase() : undefined
}

// The value of `--name=v` or `--name v`; undefined when the flag is absent.
function flagValue(args: string[], name: string): string | undefined {
  for (let i = 0; i < args.length; i++) {
    if (args[i].startsWith(name + '=')) return args[i].slice(name.length + 1)
    if (args[i] === name) return args[i + 1] ?? ''
  }
  return undefined
}

// "now" in all the spellings git reads as "no grace period".
const isNow = (v: string | undefined) => v !== undefined && /^(now|all|0|0\.seconds?\.ago)$/i.test(v)

const SHARED_STORE =
  'the object store is shared with other worktrees and agents, and this can delete objects one of them, or a fetch in progress, still needs.'

// The commands refused outright, each with its alternative. Only Claude
// workers run this hook; other agent kinds keep the rule in their brief.
export function blocked(command: string): Hit[] {
  const hits: Hit[] = []
  for (const w of segments(command)) {
    if (program(w[lead(w)]) === 'tmux') {
      hits.push({
        rule: 'tmux',
        text: 'Blocked: tmux breaks inside herdr panes and leaves stray sessions. Drive the interactive program from a script over a pty (Python pty, or script) instead.',
      })
      continue
    }
    const g = gitParts(w)
    if (!g) continue
    const dry = g.args.includes('-n') || g.args.includes('--dry-run')
    if (g.sub === 'gc' && isNow(flagValue(g.args, '--prune')))
      hits.push({
        rule: 'git-gc-prune-now',
        text: `Blocked: git gc --prune=now: ${SHARED_STORE} Run plain git gc (it keeps the two-week grace period), or leave it to git.`,
      })
    // Without --expire, git prune removes every unreachable object at once.
    if (g.sub === 'prune' && !dry) {
      const exp = flagValue(g.args, '--expire')
      if (exp === undefined || isNow(exp))
        hits.push({
          rule: 'git-prune-now',
          text: `Blocked: git prune with no grace period: ${SHARED_STORE} Leave pruning to git gc's defaults.`,
        })
    }
    if (g.sub === 'reflog' && g.args[0] === 'expire' && !dry) {
      if (isNow(flagValue(g.args, '--expire')) || isNow(flagValue(g.args, '--expire-unreachable')))
        hits.push({
          rule: 'git-reflog-expire-now',
          text: `Blocked: git reflog expire --expire=now: ${SHARED_STORE} Leave the reflog to its default expiry.`,
        })
    }
  }
  return hits
}

export async function check(command: string, ctx: GuardContext): Promise<Hit[]> {
  const hits: Hit[] = []
  for (const w of segments(command)) {
    const g = gitParts(w)
    if (g?.sub === 'add') {
      const broad = g.args.some(
        a => a === '.' || a === '--all' || a === '*' || (/^-[A-Za-z]+$/.test(a) && a.includes('A')),
      )
      if (broad)
        hits.push({
          rule: 'git-add-all',
          text: 'git add -A / . stages everything, secrets and scratch files included: add files by name.',
        })
    }
    if (g?.sub === 'push') {
      const flags = g.args.filter(a => a.startsWith('-'))
      const isForce =
        flags.some(f => f === '--force' || f.startsWith('--force-with-lease') || f === '--force-if-includes' || f === '--mirror') ||
        flags.some(f => /^-[A-Za-z]*f[A-Za-z]*$/.test(f)) ||
        g.args.some(a => !a.startsWith('-') && a.startsWith('+'))
      if (isForce)
        hits.push({ rule: 'force-push', text: 'This push forces: it can rewrite history others have. Is that what was asked?' })
      const pos = g.args.filter(a => !a.startsWith('-'))
      const remote = pos[0] ?? 'origin'
      const url = /^[a-z+]+:\/\/|^git@/.test(remote) ? remote : await ctx.remoteUrl(remote, g.dir)
      const owner = url ? ownerOf(url) : undefined
      const isUpstream = ctx.ownOwners.length
        ? owner !== undefined && !ctx.ownOwners.includes(owner)
        : remote === 'upstream'
      if (isUpstream)
        hits.push({
          rule: 'upstream-push',
          text: `This pushes to ${owner ?? remote}, which is not yours: push to your fork and open a PR.`,
        })
    }
    const gh = program(w[lead(w)]) === 'gh' ? w.slice(lead(w)) : undefined
    if (gh && gh[1] === 'pr' && (gh[2] === 'comment' || gh[2] === 'merge'))
      hits.push({
        rule: 'gh-pr-write',
        text: `gh pr ${gh[2]} writes to a shared PR: it needs the user's OK (an answered to-do).`,
      })
  }
  return hits
}
