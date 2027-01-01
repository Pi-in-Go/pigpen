// What each Piglet Binary is driven through in a real terminal. One entry per Piglet: the environment it needs, and the
// steps that exercise its main features, written the way a user would type them. `ok` is the one-turn answer of PiG's
// test-faux provider, which makes every Piglet complete a real turn with no network and no credentials.
//
// A step is `{ say, expect }` (type a line, wait for text), `{ key, expect }` (press keys, wait for text) or
// `{ run: async (t) => {} }` for anything that needs more. An entry may also carry `prepare(home)` (the environment the
// Binary needs, made before it starts), `run(t)` (after the steps) and `cleanup(t)`. The offline rule applies: no step
// may need the network, a credential or another program (mpv, yt-dlp, a browser).
import { chmodSync, mkdirSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:net';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { isolatedPath } from './tmux.mjs';

const fakeMpv = fileURLToPath(new URL('./fake-mpv.mjs', import.meta.url));

export const FAUX_TURN = 'reply with exactly: ok';

/** The lines of a pane that are the answer `ok`, and nothing else. */
export const answerLines = (screen) => screen.split('\n').filter((line) => line.trim() === 'ok');

/**
 * A stand-in for herdr's socket. herdr is told about a pane's agent by newline-delimited JSON requests over
 * HERDR_SOCKET_PATH (`pane.report_agent`, `pane.release_agent`), one request per connection, and answers each with one
 * JSON line. The server records every request in order. It is listening when this returns, before the Binary starts.
 */
export function fakeHerdr(path) {
  const requests = [];
  const open = new Set(); // net.Server.close waits for open connections: a run that failed must not keep the test process alive
  const server = createServer((socket) => {
    let pending = '';
    open.add(socket);
    socket.on('close', () => open.delete(socket));
    socket.setEncoding('utf8');
    socket.on('error', () => {});
    socket.on('data', (chunk) => {
      pending += chunk;
      for (let end = pending.indexOf('\n'); end >= 0; end = pending.indexOf('\n')) {
        const line = pending.slice(0, end);
        pending = pending.slice(end + 1);
        if (line === '') continue;
        try { requests.push(JSON.parse(line)); } catch { requests.push({ unparsed: line }); }
        socket.write('{"result":{}}\n');
      }
    });
  });
  server.listen(path);
  return { requests, close: () => { for (const socket of open) socket.destroy(); server.close(); } };
}

/** What a fake herdr was told, in order: the reported state, or `release-agent` for the release on quit. */
export const herdrStates = (requests) => requests.map((request) => (request.method === 'pane.release_agent' ? 'release-agent' : (request.params?.state ?? request.method ?? 'unparsed')));

const gameOverlay = (command, title, started, done) => async (t) => {
  await t.say(command);
  await t.waitFor(title);
  t.key('Space');
  await t.waitFor(started, 20_000);
  t.key('q');
  await t.waitFor(done);
  await t.waitGone(title);
};

/**
 * pig-music checks the machine before it opens: mpv and a current yt-dlp. These stand-ins answer `--version` (yt-dlp with
 * today's date; mpv answers its IPC socket and plays nothing) so the player opens on any machine without either program;
 * nothing is played or searched.
 */
const musicTools = (home) => {
  const bin = join(home, 'fakebin');
  mkdirSync(bin, { recursive: true });
  const date = new Date().toISOString().slice(0, 10).replaceAll('-', '.');
  writeFileSync(join(bin, 'yt-dlp'), `#!/bin/sh
case "$1" in --version) echo ${date};; *) echo "[debug] yt-dlp version ${date}" >&2; exit 2;; esac
`);
  writeFileSync(join(bin, 'mpv'), `#!${process.execPath}\nimport(${JSON.stringify(fakeMpv)});\n`);
  chmodSync(join(bin, 'yt-dlp'), 0o755);
  chmodSync(join(bin, 'mpv'), 0o755);
  return { PATH: `${bin}:${isolatedPath(home)}` };
};

const music = async (t) => {
  await t.say('/music');
  await t.waitFor('Press / to search YouTube Music.');
  t.key('Tab');
  await t.waitFor('the library needs your YouTube account');
  t.key('q');
  await t.waitGone('space play');
};

export const piglets = {
  'pig-essentials': {
    steps: [
      { say: '/tasks', expect: 'View all tasks (0)' },
      { key: ['Escape'], gone: 'View all tasks (0)' },
      { say: '/agents', expect: 'Agent types:' },
      { run: async (t) => { await t.waitFor(/ponytail: .*FULL/); } },
    ],
  },
  'pig-popular': {
    steps: [
      { say: '/todos', expect: 'No todos yet.' },
      { say: '/goal-list', expect: 'No open goals.' },
      { run: async (t) => { await t.waitFor(/Test Faux \| think:off/); } },
    ],
  },
  'pig-with-batteries': {
    prepare: musicTools,
    steps: [
      { say: '/cost', expect: 'Session Cost (Main Agent)' },
      { say: '/tools', expect: /✓ a2a_agents/ },
      { say: '/a2a', expect: 'a2a: listener off' },
      { say: '/jev', expect: 'Jev is off. Nothing is judged and nothing is sent.' },
      { run: gameOverlay('/runner', 'PiG RUNNER', /PiG RUNNER {2}score 0*[1-9]/, /PiG Runner score \d/) },
      { run: gameOverlay('/pig-snake', 'PIG SNAKE', /PIG SNAKE {2}score/, /Pig Snake score \d/) },
      { run: music },
    ],
  },
};
