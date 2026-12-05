import test from 'node:test';
import assert from 'node:assert/strict';
import { decide, isCPath, tokenize, expand } from './deny-c-writes.mjs';

const env = {
  USERPROFILE: 'C:\\Users\\adrds',
  TEMP: 'D:\\agent-cache\\tmp',
  LOCALAPPDATA: 'C:\\Users\\adrds\\AppData\\Local',
  SystemDrive: 'C:',
};
const cwd = 'D:\\Claude\\rustright';
const call = (tool_name, tool_input) => decide({ tool_name, tool_input, cwd }, env);

test('Write and Edit to a C: path are refused, D: allowed', () => {
  assert.match(call('Write', { file_path: 'C:\\Users\\adrds\\x.txt' }), /C: drive/);
  assert.match(call('Edit', { file_path: 'c:/Windows/x' }), /C: drive/);
  assert.match(call('NotebookEdit', { notebook_path: '/c/Users/adrds/n.ipynb' }), /C: drive/);
  assert.match(call('Write', { file_path: '~\\.claude\\settings.json' }), /C: drive/);
  assert.equal(call('Write', { file_path: 'D:\\Claude\\rustright\\a.rs' }), null);
  assert.equal(call('Write', { file_path: 'src\\a.rs' }), null);
});

test('relative path resolves against a C: cwd', () => {
  assert.match(decide({ tool_name: 'Write', tool_input: { file_path: 'a.txt' }, cwd: 'C:\\Users\\adrds' }, env), /C: drive/);
});

test('the LocalAppData Low folder is the named exception', () => {
  assert.equal(isCPath('C:\\Users\\adrds\\AppData\\Local\\Low\\x', cwd, env), false);
  assert.equal(isCPath('C:\\Users\\adrds\\AppData\\Local\\Lowdown\\x', cwd, env), true);
});

test('unresolvable variables refuse rather than guess', () => {
  assert.equal(isCPath('%NOPE%\\x', cwd, env), null);
  assert.match(call('Write', { file_path: '$env:NOPE\\x' }), /cannot be resolved/);
});

test('redirects to C: are refused, to D: or null devices allowed', () => {
  assert.match(call('Bash', { command: 'echo hi > C:\\Users\\adrds\\x.txt' }), /redirect/);
  assert.match(call('Bash', { command: 'echo hi >> /c/Users/adrds/x.txt' }), /redirect/);
  assert.match(call('PowerShell', { command: 'Get-Date > "$env:USERPROFILE\\d.txt"' }), /redirect/);
  assert.match(call('Bash', { command: 'echo hi > $UNKNOWN/x' }), /cannot be resolved/);
  assert.equal(call('Bash', { command: 'echo hi > out.txt' }), null);
  assert.equal(call('Bash', { command: 'cargo test 2>&1 | tee D:\\scratch\\log.txt' }), null);
  assert.equal(call('Bash', { command: 'cmd 2>/dev/null >NUL' }), null);
  assert.equal(call('PowerShell', { command: 'x 2>$null; y > $null' }), null);
  assert.equal(call('Bash', { command: 'echo "a > C:\\x" ' }), null);
  assert.equal(call('Bash', { command: 'echo %TEMP% > %TEMP%\\t.txt' }), null);
});

test('write cmdlets and commands with C: targets are refused', () => {
  assert.match(call('PowerShell', { command: 'Out-File -FilePath C:\\x.txt' }), /C: drive/);
  assert.match(call('PowerShell', { command: '"x" | Set-Content C:\\Users\\adrds\\a' }), /C: drive/);
  assert.match(call('PowerShell', { command: 'New-Item -ItemType File -Path:C:\\x' }), /C: drive/);
  assert.match(call('PowerShell', { command: 'Copy-Item D:\\a.txt -Destination C:\\b.txt' }), /C: drive/);
  assert.match(call('PowerShell', { command: 'Move-Item C:\\a.txt D:\\b.txt' }), /C: drive/);
  assert.match(call('Bash', { command: 'cp a.txt /c/Users/adrds/' }), /C: drive/);
  assert.match(call('Bash', { command: 'mkdir -p "%USERPROFILE%\\new"' }), /C: drive/);
  assert.match(call('Bash', { command: 'ls && touch C:\\x' }), /C: drive/);
});

test('reading from C: is not a write', () => {
  assert.equal(call('PowerShell', { command: 'Copy-Item C:\\Users\\adrds\\a.txt D:\\scratch\\a.txt' }), null);
  assert.equal(call('Bash', { command: 'cp /c/Users/adrds/a.txt D:/scratch/' }), null);
  assert.equal(call('Bash', { command: 'cat C:\\Windows\\win.ini | head' }), null);
  assert.equal(call('Bash', { command: 'git -C C:\\repo status' }), null);
});

test('nested shell wrappers are inspected', () => {
  assert.match(call('Bash', { command: 'powershell -NoProfile -Command "Set-Content C:\\x.txt hi"' }), /C: drive/);
  assert.match(call('Bash', { command: 'cmd /c "echo x > C:\\x.txt"' }), /redirect|C: drive/);
});

test('apply_patch paths are checked', () => {
  const patch = '*** Begin Patch\n*** Add File: C:\\Users\\adrds\\n.txt\n+x\n*** End Patch';
  assert.match(call('apply_patch', { input: patch }), /C: drive/);
  assert.equal(call('apply_patch', { input: '*** Begin Patch\n*** Update File: D:\\a.rs\n*** End Patch' }), null);
});

test('other tools and malformed calls pass', () => {
  assert.equal(call('Read', { file_path: 'C:\\Windows\\win.ini' }), null);
  assert.equal(call('Grep', { pattern: 'x', path: 'C:\\' }), null);
  assert.equal(decide({}, env), null);
});

test('tokenizer keeps operators inside quotes literal and splits statements', () => {
  const statements = tokenize('echo "a > b"; ls 2>&1 | tee out.txt');
  assert.equal(statements.length, 3);
  assert.deepEqual(statements[0].redirects, []);
  assert.deepEqual(statements[1].tokens, ['ls']);
});

test('expand handles the common spellings', () => {
  assert.equal(expand('%USERPROFILE%\\a', env), 'C:\\Users\\adrds\\a');
  assert.equal(expand('$env:temp\\a', env), 'D:\\agent-cache\\tmp\\a');
  assert.equal(expand('~/a', env), 'C:\\Users\\adrds/a');
});
