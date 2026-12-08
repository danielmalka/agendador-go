'use strict';

// Shared core of the local screen: the API client, the DOM helpers and the state the views use. The
// screen speaks the same /api/v1 as a local agent and never fills the page with innerHTML.

export const API = '/api/v1';
export const PAGE = 50;

export const $ = (id) => document.getElementById(id);

export const FIELDS = [
  { field: 'name', input: 'job-name' },
  { field: 'schedule', input: 'job-schedule' },
  { field: 'type', input: 'job-type' },
  { field: 'command', input: 'job-command' },
  { field: 'args', input: 'job-args' },
  { field: 'env', input: 'job-env' },
  { field: 'timeout', input: 'job-timeout' },
  { field: 'workdir', input: 'job-workdir' },
  { field: 'interpreter', input: 'job-interpreter' },
];

export const state = {
  view: 'home',
  runId: null,
  runInvalid: false,
  status: null,
  stopping: false,
  shutdown: false,
  busy: false,
  formBusy: false,
  pauseOpen: false,
  shutdownOpen: false,
  pollTimer: null,
  runs: { items: [], next: null, paged: false },
  logs: { items: [], next: null, dropped: false, paged: false },
};

export class ApiError extends Error {
  constructor(status, problem) {
    super((problem && problem.message) || 'O serviço respondeu ' + status);
    this.status = status;
    this.code = problem && problem.code;
    this.field = problem && problem.field;
  }
}

// el builds a node with text or attributes; it never parses HTML.
export function el(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (value === false || value === null || value === undefined) continue;
    if (key === 'text') node.textContent = value;
    else if (key === 'class') node.className = value;
    else node.setAttribute(key, value === true ? '' : String(value));
  }
  node.append(...children.filter((child) => child !== null && child !== undefined && child !== false));
  return node;
}

export function announce(text) {
  $('announcer').textContent = '';
  $('announcer').textContent = text;
}

export function hide(id) {
  $(id).hidden = true;
}

export function showProblem(id, err) {
  const node = $(id);
  node.textContent = problemText(err);
  node.hidden = false;
}

export function problemText(err) {
  if (err instanceof ApiError) return err.message;
  return 'Não foi possível falar com o serviço. Verifique se ele está rodando.';
}

export async function request(method, path, body) {
  const headers = { Accept: 'application/json' };
  const init = { method, cache: 'no-store', headers };
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    headers['X-Local-Request'] = '1';
    init.body = JSON.stringify(body);
  }
  const res = await fetch(API + path, init);
  let data = null;
  try {
    data = await res.json();
  } catch {
    data = null;
  }
  if (!res.ok) throw new ApiError(res.status, data);
  return { status: res.status, data };
}

export function fmtTime(iso) {
  if (!iso) return '—';
  return new Date(iso).toLocaleString('pt-BR', { dateStyle: 'short', timeStyle: 'medium' });
}

export function fmtDuration(ms) {
  if (ms === null || ms === undefined) return '—';
  if (ms < 1000) return ms + ' ms';
  return (ms / 1000).toLocaleString('pt-BR', { maximumFractionDigits: 1 }) + ' s';
}

export function stateLabel(run) {
  return { running: 'em andamento', finished: 'concluída', failed: 'falhou', panicked: 'panic' }[run.state] || run.state;
}

export function inputFor(field) {
  const known = FIELDS.find((entry) => entry.field === field);
  return known ? known.input : null;
}
