// Tests for components/harness-port (pigpen-harness-port Skill + Python/POSIX tools).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const repo = join(dirname(fileURLToPath(import.meta.url)), '..');
const pkgRoot = join(repo, 'components', 'harness-port');
const skillRoot = join(pkgRoot, 'skills', 'pigpen-harness-port');
const pyTestFile = join(pkgRoot, 'tests', 'test_tools.py');

const python = (() => {
  for (const bin of ['python3', 'python']) {
    const res = spawnSync(bin, ['--version'], { encoding: 'utf8' });
    if (!res.error && res.status === 0 && /Python 3\./.test(res.stdout + res.stderr)) return bin;
  }
  return null;
})();

test('harness-port Skill ships its tools, schemas, prompt templates, and worked example', () => {
  const required = [
    'SKILL.md',
    'scripts/frontier.py',
    'scripts/parity.py',
    'scripts/real_home.sh',
    'scripts/verify.py',
    'scripts/scrub.py',
    'references/inventory-row.schema.json',
    'references/status.schema.json',
    'references/inventory-agent-prompt.md',
    'references/port-agent-prompt.md',
    'references/integration-agent-prompt.md',
    'references/EXAMPLE.md',
  ];
  for (const rel of required) {
    assert.ok(existsSync(join(skillRoot, rel)), `missing ${rel}`);
  }
  for (const schema of ['references/inventory-row.schema.json', 'references/status.schema.json']) {
    const parsed = JSON.parse(readFileSync(join(skillRoot, schema), 'utf8'));
    assert.equal(parsed.type, 'object');
    assert.ok(Array.isArray(parsed.required) && parsed.required.length > 0);
  }
});

test('harness-port Python tool suite passes without tmux', { skip: !python ? 'python3 not available' : false }, () => {
  const res = spawnSync(python, ['-m', 'unittest', '-v', pyTestFile], { encoding: 'utf8' });
  assert.ifError(res.error);
  assert.equal(res.status, 0, `${res.stdout}\n${res.stderr}`);
});
