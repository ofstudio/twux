'use strict';

const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { join } = require('node:path');
const { test } = require('node:test');
const { runInNewContext } = require('node:vm');
const { setImmediate: flush } = require('node:timers/promises');

const source = readFileSync(join(__dirname, 'static/app.js'), 'utf8');

class Element {
  children = [];
  attrs = {};
  value = '';
  hidden = true;
  get firstChild() { return this.children[0]; }
  appendChild(child) { this.children.push(child); }
  removeChild(child) { this.children.splice(this.children.indexOf(child), 1); }
  getAttribute(name) { return this.attrs[name]; }
  setAttribute(name, value) { this.attrs[name] = value; }
  addEventListener(name, fn) { this['on' + name] = fn; }
  focus() { this.onfocus(); }
  querySelectorAll() { return this.children; }
}

const live = { owner_id: -10, video_id: 77, stream: { url: 'rtmps://example.com', key: 'test-key' } };
const cancelled = { cancelled: true, broadcast_id: 1, group_id: 10, video_id: 77 };
const ok = data => ({ ok: true, json: async () => data });

// Run the actual dashboard script, including automatic group refresh and UI handlers.
async function dashboard({ state = {}, vk = () => live, complete = () => ok({ done: true }) } = {}) {
  const elements = {};
  const requests = [];
  const calls = [];
  const scopes = [];
  const document = {
    getElementById: id => id === 'stub' ? null : (elements[id] ??= new Element()),
    createElement: () => new Element(),
    createTextNode: String,
    addEventListener() {}
  };
  const vkBridge = {
    async send(command, args) {
      if (command === 'VKWebAppGetAuthToken') {
        scopes.push(args.scope);
        return { access_token: 'test-token' };
      }
      if (command === 'VKWebAppCallAPIMethod') {
        calls.push(args.method);
        return vk(args.method, args.params);
      }
    }
  };
  async function fetch(path, options) {
    const body = JSON.parse(options.body || '{}');
    requests.push({ path, body });
    switch (path) {
      case '/api/state': return ok(state);
      case '/api/groups/refresh': return ok({ ticket: 'refresh' });
      case '/api/broadcast/start': return ok({ ticket: 'start', broadcast_id: 1 });
      case '/api/broadcast/stop':
      case '/api/broadcast/vk-close': return ok({ ticket: 'stop' });
      case '/api/vk/bridge/job': return ok({ kind: body.ticket, group_id: 10, video_id: 77 });
      case '/api/vk/bridge/complete': return complete(body);
      default: throw new Error(path);
    }
  }
  let poll;
  runInNewContext(source, {
    document, window: { vkBridge, location: { search: '' } }, fetch,
    setTimeout: queueMicrotask, setInterval: fn => { poll = fn; },
    FormData: class { get() { return null; } }
  });
  await flush();
  return {
    elements, requests, calls, scopes, poll,
    reports: ticket => requests.filter(r => r.path.endsWith('/complete') && r.body.ticket === ticket).map(r => r.body),
    async submit() {
      elements['start-form'].onsubmit({ preventDefault() {} });
      await flush();
    }
  };
}

test('stop waits for a failed automatic refresh and keeps the displayed broadcast id', async () => {
  let rejectRefresh;
  const refresh = new Promise((_, reject) => { rejectRefresh = reject; });
  const app = await dashboard({
    state: { active: { status: 'live', id: 33 } },
    vk: method => method === 'groups.get' ? refresh : 1
  });
  app.elements['active-content'].children.find(child => child.onclick).onclick();
  await flush();
  assert.equal(app.requests.find(r => r.path.endsWith('/stop')).body.broadcast_id, 33);
  assert.ok(!app.calls.includes('video.stopStreaming'));
  rejectRefresh({ diagnostics: { access_token: 'private' }, message: 'private' });
  await flush();
  assert.ok(!JSON.stringify(app.requests).includes('private'));
  assert.equal(app.reports('refresh')[0].ok, false);
  assert.equal(app.calls.at(-1), 'video.stopStreaming');
  assert.equal(app.reports('stop')[0].ok, true);
});

test('VK Bridge code 7 requests explicit scope once', async () => {
  let attempts = 0;
  const app = await dashboard({
    vk(method) {
      if (method === 'video.startStreaming' && !attempts++) throw { error_data: { error_code: 7 } };
      return live;
    }
  });
  await app.submit();
  assert.deepEqual(app.scopes.slice(-2), ['', 'video,wall']);
  assert.equal(attempts, 2);
  assert.equal(app.reports('start')[0].ok, true);
});

for (const failure of ['incomplete', 'http400', 'truncated']) {
  test('close created live after ' + failure + ' response', async () => {
    let count = 0;
    const app = await dashboard({
      vk: () => failure === 'incomplete' ? { ...live, stream: {} } : live,
      complete(body) {
        if (body.ticket !== 'start') return ok({ done: true });
        if (count++ === 0) {
          if (failure === 'http400') return { ...ok({}), ok: false, status: 400 };
          if (failure === 'truncated') return { ok: true, json: async () => JSON.parse('{') };
        }
        return ok(cancelled);
      }
    });
    await app.submit();
    const reports = app.reports('start');
    if (failure === 'truncated') {
      assert.equal(reports.length, 2);
      assert.deepEqual(reports[0], reports[1]);
    } else {
      assert.equal(reports.at(-1).ok, false);
      assert.deepEqual(reports.at(-1).stream, { owner_id: -10, video_id: 77 });
    }
    assert.equal(app.calls.filter(m => m === 'video.startStreaming').length, 1);
    assert.equal(app.requests.find(r => r.path.endsWith('/vk-close')).body.broadcast_id, 1);
    assert.equal(app.reports('stop')[0].ok, true);
  });
}

test('failed cleanup is visible and only a safe code reaches the server', async () => {
  const app = await dashboard({
    vk(method) {
      if (method === 'video.stopStreaming') throw { error_data: { error_code: 100, error_msg: 'private' } };
      return live;
    },
    complete: body => ok(body.ticket === 'start' ? cancelled : { done: body.ok })
  });
  await app.submit();
  assert.match(app.elements.notice.textContent, /Повторите закрытие из истории/);
  assert.equal(app.reports('start').length, 1);
  assert.equal(app.reports('stop')[0].ok, false);
  assert.equal(app.reports('stop')[0].error_code, 100);
  assert.ok(!JSON.stringify(app.requests).includes('private'));
});

test('ambiguous start does not close an accepted live or resend credentials in a failure report', async () => {
  const app = await dashboard({
    complete(body) {
      if (body.ticket === 'start' && body.ok) throw new Error('connection lost');
      return ok({ done: true });
    }
  });
  await app.submit();
  const reports = app.reports('start');
  assert.equal(reports.length, 3);
  assert.equal(reports.at(-1).ok, false);
  assert.deepEqual(reports.at(-1).stream, { owner_id: -10, video_id: 77 });
  assert.ok(!app.calls.includes('video.stopStreaming'));
});

test('recent channels appear on poll and the arrow ignores the current filter', async () => {
  const state = { channels: [] };
  const { elements, poll } = await dashboard({ state });
  const input = elements.channel;
  const toggle = elements['channel-toggle'];
  const list = elements['channel-list'];
  assert.equal(toggle.hidden, true);
  state.channels = ['new', 'older'];
  poll();
  await flush();
  assert.equal(toggle.hidden, false);
  input.value = 'missing';
  input.focus();
  assert.equal(list.hidden, true);
  toggle.onclick();
  assert.equal(list.hidden, false);
  assert.deepEqual(list.children.map(child => child.textContent), state.channels);
  assert.ok(list.children.every(child => !child.hidden));
  poll();
  await flush();
  assert.equal(list.hidden, false);
  list.children[1].onclick();
  assert.equal(input.value, 'older');
  assert.equal(list.hidden, true);
  state.channels = ['latest'];
  poll();
  await flush();
  assert.deepEqual(list.children.map(child => child.textContent), ['latest']);
});
