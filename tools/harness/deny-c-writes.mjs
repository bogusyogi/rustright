#!/usr/bin/env node
// PreToolUse hook (Claude Code and Codex): refuse tool calls that write to the C: drive (#93, defence in depth).
// The kernel-level Low-integrity block is the real control; this gives the agent a clear refusal first and
// covers hosts where the launcher is not in use. Reads the tool-call JSON on stdin.
// Exit 2 with the reason on stderr to block; exit 0 otherwise (including for input it cannot parse: it fails open
// because it is not the primary control).

import path from 'node:path';
import os from 'node:os';
import { pathToFileURL } from 'node:url';

const win = path.win32;

const FILE_TOOLS = new Set(['write', 'edit', 'multiedit', 'notebookedit']);
const SHELL_TOOLS = new Set(['bash', 'powershell', 'shell', 'local_shell', 'exec_command', 'shell_command']);
const PATCH_TOOLS = new Set(['apply_patch']);

const NULL_TARGETS = new Set(['nul', '$null', '/dev/null', '\\\\.\\nul', '/dev/stdout', '/dev/stderr']);

// First-token verbs that write. Value says which tokens count as targets.
//   all  = every non-flag argument is a possible target
//   dest = only the destination (last positional, or -Destination/-t value)
const WRITE_VERBS = new Map(
  Object.entries({
    'out-file': 'all', 'set-content': 'all', 'add-content': 'all', 'new-item': 'all', 'tee-object': 'all', 'rename-item': 'all',
    'remove-item': 'all', 'move-item': 'all', 'copy-item': 'dest', 'set-itemproperty': 'all', 'clear-content': 'all',
    ni: 'all', sc: 'all', ac: 'all', ri: 'all', rni: 'all', mi: 'all', cpi: 'dest', tee: 'all', touch: 'all', mkdir: 'all', md: 'all',
    rmdir: 'all', rd: 'all', rm: 'all', del: 'all', erase: 'all', mv: 'all', move: 'all', ren: 'all', rename: 'all', cp: 'dest',
    copy: 'dest', xcopy: 'dest', robocopy: 'dest', install: 'dest', ln: 'dest', mklink: 'all', dd: 'all', curl: 'all', wget: 'all',
    'invoke-webrequest': 'all', iwr: 'all', 'export-csv': 'all', 'out-string': 'none',
  }),
);
const SHELL_WRAPPERS = new Set(['powershell', 'pwsh', 'cmd', 'bash', 'sh', 'zsh']);

/** Expands ~, %VAR%, $env:VAR, $VAR and ${VAR}. Returns null when a variable cannot be resolved. */
export function expand(text, env = process.env) {
  let unresolved = false;
  const lookup = (name) => {
    const key = Object.keys(env).find((k) => k.toLowerCase() === name.toLowerCase());
    if (key === undefined && name.toLowerCase() === 'home') return env.USERPROFILE ?? os.homedir();
    if (key === undefined) {
      unresolved = true;
      return '';
    }
    return env[key];
  };
  let out = text;
  if (out === '~' || out.startsWith('~/') || out.startsWith('~\\')) out = (env.USERPROFILE ?? os.homedir()) + out.slice(1);
  out = out.replace(/%([A-Za-z_][A-Za-z0-9_()]*)%/g, (_, name) => lookup(name));
  out = out.replace(/\$env:([A-Za-z_][A-Za-z0-9_]*)/gi, (_, name) => lookup(name));
  out = out.replace(/\$\{([A-Za-z_][A-Za-z0-9_]*)\}/g, (_, name) => lookup(name));
  out = out.replace(/\$([A-Za-z_][A-Za-z0-9_]*)/g, (_, name) => lookup(name));
  return unresolved ? null : out;
}

/** Git-bash and WSL spellings of a drive path (/c/x, /mnt/c/x) become C:/x. */
function posixToDrive(p) {
  const m = p.match(/^\/(?:mnt\/)?([A-Za-z])(\/.*|)$/);
  return m ? `${m[1]}:${m[2] || '/'}` : p;
}

/** True when `p` (as the agent wrote it, relative to `cwd`) resolves to the C: drive. null = cannot tell. */
export function isCPath(p, cwd, env = process.env) {
  if (typeof p !== 'string' || p === '') return false;
  if (NULL_TARGETS.has(p.toLowerCase())) return false;
  const expanded = expand(p, env);
  if (expanded === null) return null;
  let candidate = expanded.replace(/^\\\\\?\\/, '').replace(/^\\\\\.\\/, '');
  if (NULL_TARGETS.has(candidate.toLowerCase())) return false;
  candidate = posixToDrive(candidate);
  if (candidate.startsWith('\\\\')) return false; // UNC share
  const cwdDrive = cwd ? posixToDrive(cwd) : '';
  const base = /^[A-Za-z]:/.test(cwdDrive) ? cwdDrive : (env.SystemDrive ?? 'C:') + '\\';
  const resolved = win.resolve(base, candidate);
  if (!/^c:/i.test(resolved)) return false;
  // %LOCALAPPDATA%\Low is the one profile folder a Low-integrity process may write.
  if (/^c:\\users\\[^\\]+\\appdata\\local\\low(\\|$)/i.test(resolved)) return false;
  return true;
}

/** Splits a shell command into statements of tokens and redirect targets. Operators inside quotes are literal. */
export function tokenize(command) {
  const statements = [];
  let tokens = [];
  let redirects = [];
  let current = '';
  let hasToken = false;
  let quote = null;
  const flush = () => {
    if (hasToken) tokens.push(current);
    current = '';
    hasToken = false;
  };
  const endStatement = () => {
    flush();
    if (tokens.length || redirects.length) statements.push({ tokens, redirects });
    tokens = [];
    redirects = [];
  };
  for (let i = 0; i < command.length; i += 1) {
    const ch = command[i];
    if (quote) {
      if (ch === quote) quote = null;
      else if (ch === '`' && quote === '"' && command[i + 1]) current += command[(i += 1)];
      else current += ch;
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
      hasToken = true;
    } else if (/\s/.test(ch)) {
      if (ch === '\n') endStatement();
      else flush();
    } else if (ch === ';' || ch === '|' || (ch === '&' && command[i + 1] !== '>' && command[i - 1] !== '>')) {
      if ((ch === '|' || ch === '&') && command[i + 1] === ch) i += 1;
      endStatement();
    } else if (ch === '>') {
      // A bare digit or `&` right before is a descriptor prefix (2>, &>), not an argument.
      if (hasToken && /^(\d+|&)$/.test(current)) {
        current = '';
        hasToken = false;
      } else flush();
      let j = i + 1;
      if (command[j] === '>') j += 1;
      if (command[j] === '|') j += 1;
      if (command[j] === '&') {
        // 2>&1: descriptor duplication, no file. Skip the descriptor token.
        j += 1;
        while (j < command.length && /[0-9-]/.test(command[j])) j += 1;
        i = j - 1;
        continue;
      }
      while (j < command.length && /[ \t]/.test(command[j])) j += 1;
      let target = '';
      let q = null;
      for (; j < command.length; j += 1) {
        const c = command[j];
        if (q) {
          if (c === q) q = null;
          else target += c;
        } else if (c === '"' || c === "'") q = c;
        else if (/[\s;|&<>]/.test(c)) break;
        else target += c;
      }
      if (target) redirects.push(target);
      i = j - 1;
    } else {
      current += ch;
      hasToken = true;
    }
  }
  endStatement();
  return statements;
}

const verbOf = (token) =>
  win.basename(token.replace(/\//g, '\\')).toLowerCase().replace(/\.(exe|cmd|bat|ps1)$/, '');

function destinationTokens(args) {
  for (let i = 0; i < args.length; i += 1) {
    if (/^-(destination|dest|target-directory|t|path)$/i.test(args[i]) && args[i + 1]) return [args[i + 1]];
    const joined = args[i].match(/^-(?:destination|dest|target-directory):(.+)$/i);
    if (joined) return [joined[1]];
  }
  const positional = args.filter((a) => !/^[-/][A-Za-z]/.test(a) || /^[A-Za-z]:/.test(a) || /^\/[A-Za-z]\//.test(a));
  return positional.length ? [positional[positional.length - 1]] : [];
}

function analyzeCommand(command, cwd, env, depth) {
  for (const { tokens, redirects } of tokenize(command)) {
    for (const target of redirects) {
      const verdict = isCPath(target, cwd, env);
      if (verdict === true) return `redirect to ${target} resolves to the C: drive`;
      if (verdict === null) return `redirect target ${target} cannot be resolved; refusing so C: cannot be written by accident`;
    }
    if (!tokens.length) continue;
    const verb = verbOf(tokens[0]);
    const args = tokens.slice(1);
    if (SHELL_WRAPPERS.has(verb) && depth < 3) {
      const payload = args.filter((a) => !/^-{1,2}[A-Za-z]+$/.test(a) && !/^\/[ckCK]$/.test(a)).join(' ');
      const nested = analyzeCommand(payload, cwd, env, depth + 1);
      if (nested) return nested;
      continue;
    }
    const mode = WRITE_VERBS.get(verb);
    if (!mode || mode === 'none') continue;
    const candidates = (mode === 'dest' ? destinationTokens(args) : args.filter((a) => !/^-[A-Za-z]+$/.test(a))).flatMap((a) => {
      const value = a.match(/^(?:-[A-Za-z]+[:=]|[A-Za-z]+=)(.+)$/);
      return value ? [value[1]] : [a];
    });
    for (const candidate of candidates) {
      if (isCPath(candidate, cwd, env) === true) return `${tokens[0]} targets ${candidate} on the C: drive`;
    }
  }
  return null;
}

/** Returns a reason string when the call must be blocked, otherwise null. */
export function decide(input, env = process.env) {
  const tool = String(input?.tool_name ?? '').toLowerCase();
  const args = input?.tool_input ?? {};
  const cwd = input?.cwd ?? process.cwd();
  if (FILE_TOOLS.has(tool)) {
    const target = args.file_path ?? args.notebook_path ?? args.path;
    const verdict = isCPath(target, cwd, env);
    if (verdict === true) return `${input.tool_name} to ${target} resolves to the C: drive; write under D: instead`;
    if (verdict === null) return `${input.tool_name} path ${target} cannot be resolved; refusing so C: cannot be written by accident`;
    return null;
  }
  if (PATCH_TOOLS.has(tool)) {
    const patch = typeof args === 'string' ? args : args.input ?? args.patch ?? args.command ?? '';
    const text = Array.isArray(patch) ? patch.join('\n') : String(patch);
    for (const match of text.matchAll(/^\*\*\* (?:Add File|Update File|Delete File|Move to):\s*(.+)$/gm)) {
      if (isCPath(match[1].trim(), cwd, env) !== false) return `patch touches ${match[1].trim()} on the C: drive`;
    }
    return null;
  }
  if (SHELL_TOOLS.has(tool)) {
    const raw = args.command ?? args.cmd ?? '';
    const command = Array.isArray(raw) ? raw.join(' ') : String(raw);
    const reason = analyzeCommand(command, args.cwd ?? args.workdir ?? cwd, env, 0);
    return reason ? `${reason}. The harness blocks writes to C:; use the D: work roots.` : null;
  }
  return null;
}

async function main() {
  let text = '';
  for await (const chunk of process.stdin) text += chunk;
  let input;
  try {
    input = JSON.parse(text);
  } catch {
    process.exit(0);
  }
  const reason = decide(input);
  if (reason) {
    process.stderr.write(`BLOCKED by deny-c-writes: ${reason}\n`);
    process.exit(2);
  }
  process.exit(0);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) await main();
