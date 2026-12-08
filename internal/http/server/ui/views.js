'use strict';

// The three screens: the service state and the new-job form, the run list and its detail, and the
// service log. Every value that comes from the API is set with textContent.

import {
  $, el, announce, hide, showProblem, problemText, request, fmtTime, fmtDuration, stateLabel,
  FIELDS, PAGE, state, inputFor, ApiError, API,
} from './core.js';

function noteStopping(err) {
  if (err && err.code === 'stopping') {
    state.stopping = true;
    renderStatus();
  }
}

// --- status and pause -------------------------------------------------------

export async function loadStatus({ silent = false } = {}) {
  if (state.shutdown) return;
  try {
    const { data } = await request('GET', '/scheduler');
    state.status = data;
    state.stopping = false;
    if (!silent) hide('status-problem');
    renderStatus();
  } catch (err) {
    if (!silent && !state.shutdown) {
      showProblem('status-problem', err);
      $('status-state').textContent = 'sem resposta';
      $('status-state').dataset.kind = 'down';
    }
  }
}

function formControls() {
  return document.querySelectorAll('#job-form input, #job-form select, #job-form textarea, #job-form button');
}

export function renderStatus() {
  const status = state.status;
  if (!status && !state.shutdown) return;
  const kind = state.shutdown || state.stopping ? 'stopping' : status.paused ? 'paused' : 'active';
  const badge = $('status-state');
  badge.dataset.kind = kind;
  badge.textContent = { stopping: 'Encerrando', paused: 'Pausado', active: 'Ativo' }[kind];
  $('status-jobs').textContent = status ? String(status.jobs) : '—';
  $('status-writable').textContent = status ? (status.writable ? 'Ligada' : 'Desligada') : '—';
  $('stopping-note').hidden = !state.stopping || state.shutdown;
  $('writable-note').hidden = state.shutdown || (status ? status.writable : true);
  const pause = $('pause-button');
  pause.textContent = status && status.paused ? 'Retomar' : 'Pausar';
  pause.disabled = state.busy || state.shutdown || state.stopping;
  const shutdown = $('shutdown-button');
  shutdown.textContent = state.shutdown ? 'Desligando…' : 'Desligar';
  shutdown.disabled = state.busy || state.shutdown || state.stopping;
  const readonly = state.shutdown || !status || !status.writable;
  for (const node of formControls()) node.disabled = readonly;
  $('job-submit').textContent = state.formBusy ? 'Enviando…' : 'Criar job';
  // Only the button goes out of action during a submission: disabling the fields would drop focus
  // before an error can be shown next to them.
  if (readonly || state.formBusy || state.busy) $('job-submit').disabled = true;
}

export function openConfirm() {
  closeShutdownConfirm(false);
  state.pauseOpen = true;
  $('pause-confirm').hidden = false;
  $('pause-confirm-yes').focus();
}

export function closeConfirm(refocus) {
  if (!state.pauseOpen) return;
  state.pauseOpen = false;
  $('pause-confirm').hidden = true;
  if (refocus) $('pause-button').focus();
}

export async function setPaused(paused) {
  if (state.busy || state.shutdown) return;
  state.busy = true;
  renderStatus();
  try {
    const { data } = await request('PUT', '/scheduler/pause', { paused });
    state.status = Object.assign({}, state.status, { paused: data.paused });
    state.stopping = false;
    closeConfirm(false);
    hide('status-problem');
    announce(data.paused ? 'Serviço pausado. A pausa vale até o serviço reiniciar.' : 'Serviço retomado.');
    $('pause-button').focus();
  } catch (err) {
    noteStopping(err);
    showProblem('status-problem', err);
    closeConfirm(true);
  } finally {
    state.busy = false;
    renderStatus();
  }
}

// --- shutdown ---------------------------------------------------------------

export function openShutdownConfirm() {
  if (state.busy || state.shutdown) return;
  closeConfirm(false);
  state.shutdownOpen = true;
  hide('shutdown-problem');
  $('shutdown-confirm').hidden = false;
  $('shutdown-confirm-yes').focus();
}

export function closeShutdownConfirm(refocus) {
  if (!state.shutdownOpen) return;
  state.shutdownOpen = false;
  $('shutdown-confirm').hidden = true;
  if (refocus) $('shutdown-button').focus();
}

// enterShutdown is the final, static state: the poll timer stops, the navigation loses its targets
// and every control is disabled, so the screen sends no request after the service is gone.
function enterShutdown(alreadyStopping) {
  state.shutdown = true;
  state.busy = false;
  state.formBusy = false;
  state.pauseOpen = false;
  state.shutdownOpen = false;
  $('pause-confirm').hidden = true;
  $('shutdown-confirm').hidden = true;
  hide('shutdown-problem');
  hide('status-problem');
  hide('stopping-note');
  hide('writable-note');
  const message = alreadyStopping
    ? 'O serviço já estava encerrando. Esta tela não vai mais atualizar; para voltar, inicie o processo de novo.'
    : 'Serviço desligado. Esta tela não vai mais atualizar. Para voltar, inicie o processo de novo.';
  $('shutdown-final').querySelector('p').textContent = message;
  $('shutdown-final').hidden = false;
  for (const link of document.querySelectorAll('nav a[data-route]')) {
    link.removeAttribute('href');
    link.setAttribute('aria-disabled', 'true');
  }
  if (state.pollTimer !== null) {
    clearInterval(state.pollTimer);
    state.pollTimer = null;
  }
  renderStatus();
  announce(message);
}

export async function requestShutdown() {
  if (state.busy || state.shutdown) return;
  state.busy = true;
  hide('shutdown-problem');
  renderStatus();
  try {
    let res;
    try {
      res = await fetch(API + '/shutdown', {
        method: 'POST',
        cache: 'no-store',
        headers: { 'Content-Type': 'application/json', 'X-Local-Request': '1' },
        body: '{}',
      });
    } catch (err) {
      // The port can close right after the 202; if the API answered earlier in this session, this is
      // the expected end. With no answer ever, the caller gets a clear error instead.
      if (state.status) {
        enterShutdown(false);
        return;
      }
      throw err;
    }
    let data = null;
    try {
      data = await res.json();
    } catch {
      data = null;
    }
    if (res.status === 202) {
      enterShutdown(false);
      return;
    }
    if (res.status === 503 && data && data.code === 'stopping') {
      enterShutdown(true);
      return;
    }
    throw new ApiError(res.status, data);
  } catch (err) {
    state.busy = false;
    showProblem('shutdown-problem', err);
    announce(problemText(err));
    renderStatus();
  }
}

// --- new job ----------------------------------------------------------------

function clearFormProblems() {
  hide('form-problem');
  $('form-problem').textContent = '';
  for (const { input } of FIELDS) {
    $(input).removeAttribute('aria-invalid');
    const error = $('error-' + input.replace('job-', ''));
    error.hidden = true;
    error.textContent = '';
  }
}

function fieldProblem(field, text) {
  const input = inputFor(field);
  if (!input) return false;
  const error = $('error-' + input.replace('job-', ''));
  error.textContent = text;
  error.hidden = false;
  $(input).setAttribute('aria-invalid', 'true');
  $(input).focus();
  return true;
}

function buildJob() {
  const job = {
    name: $('job-name').value.trim(),
    schedule: $('job-schedule').value.trim(),
    type: $('job-type').value,
    command: $('job-command').value.trim(),
  };
  for (const key of ['name', 'schedule', 'command']) {
    if (!job[key]) return { field: key, error: 'Preencha este campo.' };
  }
  const args = $('job-args').value.split('\n');
  while (args.length && args[args.length - 1] === '') args.pop();
  if (args.length) job.args = args;
  const env = Object.create(null); // a "__proto__" key must reach the JSON, not the prototype
  for (const line of $('job-env').value.split('\n')) {
    if (line.trim() === '') continue;
    const at = line.indexOf('=');
    if (at < 1) return { field: 'env', error: 'Use CHAVE=VALOR, uma por linha.' };
    env[line.slice(0, at).trim()] = line.slice(at + 1);
  }
  if (Object.keys(env).length) job.env = env;
  for (const key of ['timeout', 'workdir', 'interpreter']) {
    const value = $(inputFor(key)).value.trim();
    if (value) job[key] = value;
  }
  return { job };
}

export async function submitJob(event) {
  event.preventDefault();
  if (state.busy || state.formBusy || state.shutdown) return;
  clearFormProblems();
  hide('form-result');
  const built = buildJob();
  if (built.error) {
    fieldProblem(built.field, built.error);
    announce(built.error);
    return;
  }
  state.busy = true;
  state.formBusy = true;
  renderStatus();
  try {
    const { status, data } = await request('POST', '/jobs', built.job);
    const message = status === 201
      ? 'Job “' + data.name + '” criado e publicado.'
      : 'Já existia um job igual a “' + data.name + '”; nada mudou.';
    // Only after the API answered: the screen never confirms a job before the file is written.
    $('form-result').textContent = message;
    $('form-result').hidden = false;
    announce(message);
    $('job-form').reset();
    $('job-name').focus();
    loadStatus({ silent: true });
  } catch (err) {
    noteStopping(err);
    if (!(err.field && fieldProblem(err.field, err.message))) {
      $('form-problem').textContent = problemText(err);
      $('form-problem').hidden = false;
    }
    announce(problemText(err));
  } finally {
    state.busy = false;
    state.formBusy = false;
    renderStatus();
  }
}

// --- runs -------------------------------------------------------------------

function runRow(run) {
  return el('tr', {},
    el('td', { 'data-label': 'Job', text: run.job }),
    el('td', { class: 'state-' + run.state, 'data-label': 'Estado', text: stateLabel(run) }),
    el('td', { class: 'num', 'data-label': 'Início', text: fmtTime(run.started_at) }),
    el('td', { class: 'num', 'data-label': 'Duração', text: fmtDuration(run.duration_ms) }),
    el('td', { class: 'num', 'data-label': 'Código', text: run.exit_code === null || run.exit_code === undefined ? '—' : String(run.exit_code) }),
    el('td', {}, el('a', { href: '#/execucoes/' + encodeURIComponent(run.id) }, 'Ver saída')),
  );
}

function renderRuns() {
  $('runs-body').replaceChildren(...state.runs.items.map(runRow));
  const any = state.runs.items.length > 0;
  $('runs-empty').hidden = any;
  $('runs-table').hidden = !any;
  $('runs-more').hidden = !state.runs.next;
  $('runs-more').disabled = state.busy;
}

export async function loadRuns({ silent = false } = {}) {
  try {
    const { data } = await request('GET', '/runs?limit=' + PAGE);
    const first = data.items || [];
    if (silent && state.runs.items.length) {
      const ids = new Set(first.map((run) => run.id));
      state.runs.items = first.concat(state.runs.items.filter((run) => !ids.has(run.id)));
      if (!state.runs.paged) state.runs.next = data.next;
    } else {
      state.runs.items = first;
      state.runs.next = data.next;
      state.runs.paged = false;
    }
    if (!silent) {
      hide('runs-problem');
      hide('runs-reset');
    }
    renderRuns();
  } catch (err) {
    if (!silent) showProblem('runs-problem', err);
  }
}

export async function loadOlderRuns() {
  if (!state.runs.next || state.busy || state.shutdown) return;
  state.busy = true;
  renderRuns();
  try {
    const { data } = await request('GET', '/runs?limit=' + PAGE + '&before=' + encodeURIComponent(state.runs.next));
    const ids = new Set(state.runs.items.map((run) => run.id));
    state.runs.items = state.runs.items.concat((data.items || []).filter((run) => !ids.has(run.id)));
    state.runs.next = data.next;
    state.runs.paged = true;
    hide('runs-problem');
    hide('runs-reset');
  } catch (err) {
    showProblem('runs-problem', err);
    $('runs-reset').hidden = false;
  } finally {
    state.busy = false;
    renderRuns();
  }
}

export function resetRuns() {
  state.runs = { items: [], next: null, paged: false };
  hide('runs-problem');
  hide('runs-reset');
  loadRuns();
}

function metaPair(name, value) {
  return [el('dt', { text: name }), el('dd', { text: value })];
}

function renderRun(run) {
  $('run-title').textContent = 'Execução de ' + run.job;
  const running = run.state === 'running';
  $('run-meta').replaceChildren(
    ...metaPair('Job', run.job),
    ...metaPair('Estado', stateLabel(run)),
    ...metaPair('Início', fmtTime(run.started_at)),
    ...metaPair('Fim', fmtTime(run.ended_at)),
    ...metaPair('Duração', fmtDuration(run.duration_ms)),
    ...metaPair('Código de saída', run.exit_code === null || run.exit_code === undefined ? '—' : String(run.exit_code)),
    ...metaPair('Motivo', run.error || '—'),
  );
  $('run-meta').hidden = false;
  $('run-running').hidden = !running;
  $('run-output').hidden = running;
  if (running) return;
  $('run-stdout').textContent = run.stdout ? run.stdout : '(vazio)';
  $('run-stderr').textContent = run.stderr ? run.stderr : '(vazio)';
  $('run-stdout-note').hidden = !run.stdout_truncated;
  $('run-stderr-note').hidden = !run.stderr_truncated;
}

// showRunUnavailable explains a run that is not in the history, including a malformed hash (a bad
// percent escape without a request). The reload button leads back to the list.
function showRunUnavailable() {
  $('run-meta').hidden = true;
  $('run-output').hidden = true;
  $('run-running').hidden = true;
  $('run-problem').textContent = 'Essa execução não está mais no histórico. Volte para a lista e recomece.';
  $('run-problem').hidden = false;
  $('run-reload').hidden = false;
  $('run-title').textContent = 'Execução';
}

export async function loadRun({ silent = false } = {}) {
  if (state.shutdown) return;
  if (state.runInvalid) {
    showRunUnavailable();
    return;
  }
  const id = state.runId;
  try {
    const { data } = await request('GET', '/runs/' + encodeURIComponent(id));
    if (state.runId !== id) return;
    hide('run-problem');
    hide('run-reload');
    renderRun(data);
  } catch (err) {
    if (silent) return;
    showRunUnavailable();
    if (err.status !== 404) $('run-problem').textContent = problemText(err);
  }
}

// --- service log ------------------------------------------------------------

function logRow(entry) {
  const cell = el('td', { 'data-label': 'Mensagem' }, el('span', { class: 'message', text: entry.message }));
  if (entry.attributes) cell.append(el('span', { class: 'attrs', text: entry.attributes }));
  if (entry.truncated) cell.append(el('span', { class: 'attrs', text: '(registro truncado em 12 KiB)' }));
  return el('tr', {},
    el('td', { class: 'num', 'data-label': 'Hora', text: fmtTime(entry.time) }),
    el('td', { class: 'level-' + entry.level, 'data-label': 'Nível', text: entry.level }),
    cell,
  );
}

function renderLogs() {
  $('logs-body').replaceChildren(...state.logs.items.map(logRow));
  const any = state.logs.items.length > 0;
  $('logs-empty').hidden = any;
  $('logs-table').hidden = !any;
  $('logs-more').hidden = !state.logs.next;
  $('logs-more').disabled = state.busy;
  $('logs-dropped').hidden = !state.logs.dropped;
}

export async function loadLogs({ silent = false } = {}) {
  try {
    const { data } = await request('GET', '/logs?limit=' + PAGE);
    const first = data.items || [];
    if (silent && state.logs.items.length) {
      const ids = new Set(first.map((entry) => entry.id));
      state.logs.items = first.concat(state.logs.items.filter((entry) => !ids.has(entry.id)));
      if (!state.logs.paged) state.logs.next = data.next;
    } else {
      state.logs.items = first;
      state.logs.next = data.next;
      state.logs.paged = false;
    }
    state.logs.dropped = Boolean(data.dropped);
    if (!silent) {
      hide('logs-problem');
      hide('logs-reset');
    }
    renderLogs();
  } catch (err) {
    if (!silent) showProblem('logs-problem', err);
  }
}

export async function loadOlderLogs() {
  if (!state.logs.next || state.busy || state.shutdown) return;
  state.busy = true;
  renderLogs();
  try {
    const { data } = await request('GET', '/logs?limit=' + PAGE + '&before=' + encodeURIComponent(state.logs.next));
    const ids = new Set(state.logs.items.map((entry) => entry.id));
    state.logs.items = state.logs.items.concat((data.items || []).filter((entry) => !ids.has(entry.id)));
    state.logs.next = data.next;
    state.logs.paged = true;
    hide('logs-problem');
    hide('logs-reset');
  } catch (err) {
    showProblem('logs-problem', err);
    $('logs-reset').hidden = false;
  } finally {
    state.busy = false;
    renderLogs();
  }
}

export function resetLogs() {
  state.logs = { items: [], next: null, dropped: false, paged: false };
  hide('logs-problem');
  hide('logs-reset');
  loadLogs();
}
