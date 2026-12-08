'use strict';

// Browser acceptance for the embedded screen, against the real binary. It is a test harness only: it
// ships nothing and uses the same /api/v1 as a local agent. Exit 0 on success, 1 on a failed check,
// 77 when Playwright is unavailable, so a Go test can skip with a clear reason.
//
// Env: BASE (http://127.0.0.1:port), SCENARIO (main|readonly|down), SHOTS_DIR (optional),
//      PLAYWRIGHT_CHROMIUM (optional executable path), SHUTDOWN_MARKER (main scenario).

const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');

const BASE = process.env.BASE;
const SCENARIO = process.env.SCENARIO || 'main';
const SHOTS_DIR = process.env.SHOTS_DIR || '';

let playwright;
try {
  playwright = require('playwright');
} catch {
  console.error('skip: the playwright module is not resolvable (set NODE_PATH to its node_modules)');
  process.exit(77);
}

if (!BASE) {
  console.error('fail: BASE is required');
  process.exit(1);
}

const PASS = [];

function ok(name) {
  PASS.push(name);
  console.log('ok - ' + name);
}

function check(condition, message) {
  if (!condition) throw new Error(message);
}

// --- API and browser helpers ------------------------------------------------

async function api(method, endpoint, body) {
  const headers = { Accept: 'application/json' };
  if (method !== 'GET') {
    headers['Content-Type'] = 'application/json';
    headers['X-Local-Request'] = '1';
    headers.Origin = BASE;
  }
  const res = await fetch(BASE + '/api/v1' + endpoint, {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await res.json().catch(() => null);
  return { status: res.status, data };
}

async function until(what, fn, timeout = 12000) {
  const deadline = Date.now() + timeout;
  for (;;) {
    if (await fn()) return;
    if (Date.now() > deadline) throw new Error('timeout: ' + what);
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
}

async function textOf(page, selector) {
  return ((await page.locator(selector).textContent()) || '').trim();
}

async function tabTo(page, id) {
  await page.evaluate(() => document.body.focus());
  for (let i = 0; i < 60; i++) {
    await page.keyboard.press('Tab');
    if (await page.evaluate((wanted) => document.activeElement && document.activeElement.id === wanted, id)) return true;
  }
  return false;
}

async function waitText(page, selector, want, timeout = 12000) {
  await until(selector + ' = ' + want, async () => (await textOf(page, selector)) === want, timeout);
}

async function fillJob(page, job) {
  await page.evaluate(() => document.querySelector('#job-form').reset());
  await page.fill('#job-name', job.name);
  await page.fill('#job-schedule', job.schedule);
  await page.selectOption('#job-type', job.type);
  await page.fill('#job-command', job.command);
  if (job.args) await page.fill('#job-args', job.args.join('\n'));
  if (job.env) await page.fill('#job-env', job.env);
  if (job.timeout) await page.fill('#job-timeout', job.timeout);
  if (job.workdir) await page.fill('#job-workdir', job.workdir);
  if (job.interpreter) await page.fill('#job-interpreter', job.interpreter);
}

async function submit(page) {
  await page.click('#job-submit');
}

async function finishedRuns(job) {
  const { data } = await api('GET', '/runs?limit=100');
  return (data.items || []).filter((run) => run.job === job && run.state === 'finished');
}

async function runningRuns(job) {
  const { data } = await api('GET', '/runs?limit=100');
  return (data.items || []).filter((run) => run.job === job && run.state === 'running');
}

// --- scenarios --------------------------------------------------------------

async function mainScenario(page) {
  // Home, with the initial daily-only job file: no run exists yet.
  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  check((await textOf(page, '#status-jobs')) === '1', 'expected one job in the file');
  check((await textOf(page, '#status-writable')) === 'Ligada', 'creation should be on');
  check((await page.locator('#writable-note').isHidden()), 'the readonly note should be hidden');
  ok('home shows the service state, the job count and writable');

  await page.goto(BASE + '/#/execucoes');
  await until('empty runs', async () => (await textOf(page, '#runs-empty')) === 'Nenhuma execução ainda.');
  ok('empty run history is explained');

  // A local agent, literally curl, creates a job through the same contract; the screen must show it.
  const payload = { name: 'do-agente', schedule: '@every 1s', type: 'command', command: 'echo', args: ['do-agente'] };
  const status = execFileSync('curl', [
    '-sS', '-o', '/dev/null', '-w', '%{http_code}',
    '-H', 'Origin: ' + BASE, '-H', 'X-Local-Request: 1', '-H', 'Content-Type: application/json',
    '-d', JSON.stringify(payload), BASE + '/api/v1/jobs',
  ], { encoding: 'utf8' });
  check(status === '201', 'curl create answered ' + status);
  await page.goto(BASE + '/#/execucoes');
  await until('the agent run in the list', async () => (await page.locator('#runs-body').textContent()).includes('do-agente'));
  ok('a curl-created job appears on the screen');

  // Keyboard only: tab into the form, type and press Enter (the response is delayed to prove the
  // screen waits for it before confirming).
  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  await page.evaluate(() => document.body.focus());
  let reached = false;
  for (let i = 0; i < 40 && !reached; i++) {
    await page.keyboard.press('Tab');
    reached = await page.evaluate(() => document.activeElement && document.activeElement.id === 'job-name');
  }
  check(reached, 'tabbing never reached the name field');
  const focus = await page.evaluate(() => {
    const style = getComputedStyle(document.activeElement);
    return { outline: style.outlineStyle, width: style.outlineWidth };
  });
  check(focus.outline !== 'none' && focus.width !== '0px', 'no visible focus ring after Tab');
  ok('tab order reaches the form and the focus ring is visible');

  await page.keyboard.type('pela-tela');
  await page.keyboard.press('Tab');
  await page.keyboard.type('@daily');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Tab');
  await page.keyboard.type('echo');

  await page.route('**/api/v1/jobs', async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 700));
    await route.continue();
  });
  await page.keyboard.press('Enter');
  await page.waitForTimeout(250);
  const pending = await page.evaluate(() => ({
    hidden: document.querySelector('#form-result').hidden,
    label: document.querySelector('#job-submit').textContent,
    disabled: document.querySelector('#job-submit').disabled,
  }));
  check(pending.hidden, 'the screen confirmed before the API answered');
  check(pending.label === 'Enviando…' && pending.disabled, 'the form did not show a pending state');
  await until('the success message', async () => !(await page.locator('#form-result').isHidden()), 12000);
  check((await textOf(page, '#form-result')).includes('criado'), 'wrong success message: ' + (await textOf(page, '#form-result')));
  await page.unroute('**/api/v1/jobs');
  ok('creation is confirmed only after the API answers (keyboard submit)');

  // The same job again: 200, "already existed", not a conflict.
  await fillJob(page, { name: 'pela-tela', schedule: '@daily', type: 'command', command: 'echo' });
  await submit(page);
  await until('the equivalent message', async () => (await textOf(page, '#form-result')).includes('Já existia'));
  ok('an equivalent job answers 200 and says nothing changed');

  // Same name, another definition: 409 name_conflict.
  await fillJob(page, { name: 'pela-tela', schedule: '@daily', type: 'command', command: 'true' });
  await submit(page);
  await until('the conflict message', async () => (await textOf(page, '#form-problem')).includes('Já existe um job com esse nome'));
  ok('a name conflict is shown as 409');

  // A bad schedule: 422 with the field next to the input.
  await fillJob(page, { name: 'ruim', schedule: 'nao e cron', type: 'command', command: 'echo' });
  await submit(page);
  await until('the field error', async () => (await textOf(page, '#error-schedule')).includes('Expressão de agendamento inválida'));
  check((await page.locator('#job-schedule').getAttribute('aria-invalid')) === 'true', 'schedule is not marked invalid');
  check(await page.evaluate(() => document.activeElement && document.activeElement.id === 'job-schedule'), 'focus did not move to the field, activeElement=' + await page.evaluate(() => document.activeElement && document.activeElement.id));
  check(await page.locator('#form-problem').isHidden(), 'a field error was also shown as a form problem');
  ok('a failed validation points at the field and marks it');

  // HTML in a job name and in the output must stay text.
  const injected = '<img src=x onerror="window.__pwned=true">';
  const made = await api('POST', '/jobs', {
    name: 'saida-html', schedule: '@every 1s', type: 'command', command: 'echo',
    args: [injected, '<script>window.__pwned=true</script>'],
  });
  check(made.status === 201, 'noise job answered ' + made.status);
  await until('a finished run of saida-html', async () => (await finishedRuns('saida-html')).length > 0);
  await page.goto(BASE + '/#/execucoes');
  await until('the noise row', async () => (await page.locator('#runs-body').textContent()).includes('saida-html'));
  await page.locator('#runs-body tr', { hasText: 'saida-html' }).first().locator('a').click();
  await until('the run output', async () => !(await page.locator('#run-output').isHidden()));
  const stdout = await textOf(page, '#run-stdout');
  check(stdout.includes(injected), 'the output was altered: ' + stdout);
  check((await page.locator('#run-stdout img').count()) === 0, 'the output created an element');
  check((await page.evaluate(() => window.__pwned)) === false, 'script from the output ran');
  check((await textOf(page, '#run-meta')).includes('Código de saída'), 'the exit code is missing');
  ok('job output and names are escaped as text');

  // A running job shows as running and later gets its output without a reload.
  const slow = await api('POST', '/jobs', {
    name: 'lento', schedule: '@every 2s', type: 'command', command: 'sh', args: ['-c', 'sleep 1.5; echo fim'],
  });
  check(slow.status === 201, 'slow job answered ' + slow.status);
  await until('a running lento run', async () => (await runningRuns('lento')).length > 0, 20000);
  const running = (await runningRuns('lento'))[0];
  await page.goto(BASE + '/#/execucoes/' + encodeURIComponent(running.id));
  await until('the running detail', async () => (await textOf(page, '#run-meta')).includes('em andamento'));
  check(await page.locator('#run-output').isHidden(), 'a running job showed output');
  await until('the finished detail', async () => !(await page.locator('#run-output').isHidden()), 15000);
  check((await textOf(page, '#run-stdout')).includes('fim'), 'the output did not appear after the run ended');
  ok('a running execution shows as running and completes without a manual reload');

  // Pause: confirmation with the restart warning, no runs during the pause, then resume.
  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  await page.click('#pause-button');
  check(!(await page.locator('#pause-confirm').isHidden()), 'the pause confirmation did not open');
  check((await textOf(page, '#pause-confirm-note')).includes('reiniciar'), 'the confirmation does not warn about a restart');
  check(await page.evaluate(() => document.activeElement && document.activeElement.id === 'pause-confirm-yes'), 'focus did not move to the confirmation');
  await page.keyboard.press('Escape');
  check(await page.locator('#pause-confirm').isHidden(), 'Escape did not close the confirmation');
  check(await page.evaluate(() => document.activeElement && document.activeElement.id === 'pause-button'), 'focus did not return to the pause button');
  await page.click('#pause-button');
  await page.click('#pause-confirm-yes');
  await waitText(page, '#status-state', 'Pausado');
  await page.waitForTimeout(300);
  const before = (await finishedRuns('do-agente')).length;
  await page.waitForTimeout(2600);
  check((await finishedRuns('do-agente')).length === before, 'a run happened during the pause');
  await page.click('#pause-button');
  await waitText(page, '#status-state', 'Ativo');
  await until('runs after resuming', async () => (await finishedRuns('do-agente')).length > before, 12000);
  ok('pause asks for confirmation, blocks runs and resume brings them back');

  // The service log, including the two failure branches the ring only reaches after 1.000 records.
  await page.goto(BASE + '/#/log');
  await until('log rows', async () => (await page.locator('#logs-body tr').count()) > 0);
  const realRows = await page.locator('#logs-body tr').count();
  check(realRows > 0, 'no log rows');
  ok('the service log lists records');

  await page.route('**/api/v1/logs**', async (route) => {
    const url = route.request().url();
    if (url.includes('before=')) {
      await route.fulfill({
        status: 410, contentType: 'application/json',
        body: JSON.stringify({ code: 'cursor_expired', message: 'O cursor expirou: recomece pela primeira página', request_id: 'r1' }),
      });
      return;
    }
    await route.fulfill({
      status: 200, contentType: 'application/json',
      body: JSON.stringify({ items: [{ id: 'l1', time: new Date().toISOString(), level: 'info', message: 'registro', attributes: '', truncated: false }], next: 'fim', dropped: true }),
    });
  });
  await page.goto(BASE + '/#/');
  await page.goto(BASE + '/#/log');
  await until('the dropped notice', async () => !(await page.locator('#logs-dropped').isHidden()));
  await page.click('#logs-more');
  await until('the expired cursor message', async () => (await textOf(page, '#logs-problem')).includes('cursor expirou'));
  check(!(await page.locator('#logs-reset').isHidden()), 'no restart option after an expired cursor');
  await page.unroute('**/api/v1/logs**');
  await page.click('#logs-reset');
  await until('logs after restart', async () => (await page.locator('#logs-body tr').count()) > 0);
  ok('the ring warning and the expired cursor have a message and a restart');

  // A run that already left the ring: 404 with a way back.
  await page.goto(BASE + '/#/execucoes/nao-existe');
  await until('the missing run message', async () => (await textOf(page, '#run-problem')).includes('não está mais no histórico'));
  check(!(await page.locator('#run-back').isHidden()), 'no way back from a missing run');
  ok('an expired execution explains itself and offers the way back');

  // A malformed escape in the hash is a run that cannot exist, not a broken screen.
  await page.goto(BASE + '/#/execucoes/%ZZ');
  await until('the malformed hash message', async () => (await textOf(page, '#run-problem')).includes('não está mais no histórico'));
  await page.click('#run-reload');
  await until('the list after the malformed hash', async () => (await page.locator('#runs-body tr').count()) > 0);
  ok('a malformed hash opens the missing-run screen and the list still works');

  // A "__proto__" env key is data like any other and must reach the API.
  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  await fillJob(page, { name: 'env-proto', schedule: '@daily', type: 'command', command: 'echo', args: ['ok'], env: '__proto__=valor' });
  await submit(page);
  await until('the env job', async () => (await textOf(page, '#form-result')).includes('criado'));
  const afterEnv = await api('GET', '/scheduler');
  check(afterEnv.data.jobs > 0, 'the env job did not reach the service');
  ok('an env key __proto__ reaches the API');

  if (SHOTS_DIR) {
    await capture(page);
    ok('screenshots written to ' + SHOTS_DIR);
  }

  // Escape cancels the shutdown without touching the service.
  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  await page.click('#shutdown-button');
  check(!(await page.locator('#shutdown-confirm').isHidden()), 'the shutdown confirmation did not open');
  const warning = await textOf(page, '#shutdown-confirm-note');
  for (const phrase of ['sair do ar', 'prazo', 'iniciar o processo de novo']) {
    check(warning.includes(phrase), 'the shutdown confirmation lacks ' + phrase);
  }
  check(await page.evaluate(() => document.activeElement && document.activeElement.id === 'shutdown-confirm-yes'), 'focus did not move to the shutdown confirmation');
  await page.keyboard.press('Escape');
  check(await page.locator('#shutdown-confirm').isHidden(), 'Escape did not close the shutdown confirmation');
  check(await page.evaluate(() => document.activeElement && document.activeElement.id === 'shutdown-button'), 'focus did not return to the shutdown button');
  check((await api('GET', '/scheduler')).status === 200, 'Escape shut the service down');
  ok('Escape cancels the shutdown and leaves the service running');

  // Keyboard-only shutdown while a job is running. The marker proves the job finished.
  const marker = process.env.SHUTDOWN_MARKER;
  check(Boolean(marker), 'SHUTDOWN_MARKER is required for the main scenario');
  const slowShutdown = await api('POST', '/jobs', {
    name: 'desligando', schedule: '@every 2s', type: 'command', command: 'sh', args: ['-c', 'sleep 6; touch ' + marker],
  });
  check(slowShutdown.status === 201, 'the shutdown job answered ' + slowShutdown.status);
  await until('a running shutdown job', async () => (await runningRuns('desligando')).length > 0, 15000);

  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  const requests = [];
  page.on('request', (request) => {
    if (request.url().includes('/api/v1/')) requests.push(request.url());
  });
  await page.route('**/api/v1/shutdown', async (route) => {
    await new Promise((resolve) => setTimeout(resolve, 700));
    await route.continue();
  });
  check(await tabTo(page, 'shutdown-button'), 'tabbing never reached the shutdown button');
  const ring = await page.evaluate(() => {
    const style = getComputedStyle(document.activeElement);
    return { outline: style.outlineStyle, width: style.outlineWidth };
  });
  check(ring.outline !== 'none' && ring.width !== '0px', 'no visible focus ring on the shutdown button');
  await page.keyboard.press('Enter');
  check(!(await page.locator('#shutdown-confirm').isHidden()), 'the keyboard did not open the confirmation');
  check(await page.evaluate(() => document.activeElement && document.activeElement.id === 'shutdown-confirm-yes'), 'focus is not on the confirmation');
  await page.keyboard.press('Enter');
  await page.waitForTimeout(250);
  check((await textOf(page, '#shutdown-button')) !== 'Desligando…', 'the screen said Desligando… before the 202');
  check(await page.locator('#shutdown-button').isDisabled(), 'the shutdown button stayed enabled while waiting');
  await until('the final shutdown state', async () => !(await page.locator('#shutdown-final').isHidden()), 15000);
  await page.unroute('**/api/v1/shutdown');
  check((await textOf(page, '#status-state')) === 'Encerrando', 'the final badge is not Encerrando');
  check((await textOf(page, '#shutdown-button')).includes('Desligando'), 'the shutdown button did not reach Desligando…');
  for (const id of ['pause-button', 'shutdown-button', 'job-submit', 'job-name']) {
    check(await page.locator('#' + id).isDisabled(), id + ' is not disabled after the shutdown');
  }
  check(await page.locator('#shutdown-confirm').isHidden(), 'the confirmation stayed open after the shutdown');
  await page.waitForTimeout(300);
  const settled = requests.length;
  await page.waitForTimeout(4500);
  check(requests.length === settled, 'requests after shutdown: ' + requests.slice(settled).join(', '));
  ok('the keyboard shutdown waits for the 202, finishes the running job and leaves a static screen with no requests');
}

async function readonlyScenario(page) {
  await page.goto(BASE + '/#/');
  await waitText(page, '#status-state', 'Ativo');
  check((await textOf(page, '#status-writable')) === 'Desligada', 'writable should be off');
  check(!(await page.locator('#writable-note').isHidden()), 'the reason is not shown');
  for (const id of ['job-name', 'job-schedule', 'job-type', 'job-command', 'job-args', 'job-env', 'job-timeout', 'job-workdir', 'job-interpreter', 'job-submit']) {
    check(await page.locator('#' + id).isDisabled(), id + ' is not disabled');
  }
  check(!(await page.locator('#pause-button').isDisabled()), 'pause should keep working');
  check(!(await page.locator('#shutdown-button').isDisabled()), 'shutdown should keep working');
  ok('with the job file readonly the form is off, with the reason, and pause and shutdown still work');
}

async function downScenario(page) {
  // The API never answers: a clear error, not a final state.
  await page.route('**/api/v1/**', (route) => route.abort('connectionrefused'));
  await page.goto(BASE + '/#/');
  await until('the unavailable status', async () => (await textOf(page, '#status-state')) === 'sem resposta');
  await page.click('#shutdown-button');
  check(!(await page.locator('#shutdown-confirm').isHidden()), 'the confirmation did not open');
  await page.click('#shutdown-confirm-yes');
  await until('the clear shutdown error', async () => (await textOf(page, '#shutdown-problem')).length > 0);
  check((await textOf(page, '#shutdown-problem')).includes('Não foi possível falar com o serviço'), 'the error is not clear');
  check(await page.locator('#shutdown-final').isHidden(), 'a failed request showed the final state');
  check(!(await page.locator('#shutdown-button').isDisabled()), 'the button did not come back after the error');
  await page.unroute('**/api/v1/**');
  ok('a shutdown with no answer shows a clear error and no final state');

  // 503 stopping: the service is already going; same static end, no error shown.
  await page.route('**/api/v1/scheduler', (route) => route.fulfill({
    status: 200, contentType: 'application/json', body: JSON.stringify({ paused: false, jobs: 1, writable: true }),
  }));
  await page.route('**/api/v1/shutdown', (route) => route.fulfill({
    status: 503, contentType: 'application/json',
    body: JSON.stringify({ code: 'stopping', message: 'O serviço está encerrando', request_id: 'r1' }),
  }));
  await page.goto(BASE + '/#/');
  await page.reload();
  await waitText(page, '#status-state', 'Ativo');
  await page.click('#shutdown-button');
  await page.click('#shutdown-confirm-yes');
  await until('the stopping final state', async () => !(await page.locator('#shutdown-final').isHidden()));
  check((await textOf(page, '#shutdown-final')).includes('já estava encerrando'), 'the 503 message is wrong');
  check(await page.locator('#shutdown-problem').isHidden(), 'a 503 stopping was shown as an error');
  await page.unroute('**/api/v1/scheduler');
  await page.unroute('**/api/v1/shutdown');
  ok('a 503 stopping is treated as the shutdown state, not an error');

  // A network cut with the API up this session is the expected end: the port closed after the 202.
  await page.goto(BASE + '/#/');
  await page.reload();
  await waitText(page, '#status-state', 'Ativo');
  const requests = [];
  page.on('request', (request) => {
    if (request.url().includes('/api/v1/')) requests.push(request.url());
  });
  await page.route('**/api/v1/shutdown', (route) => route.abort('connectionreset'));
  await page.click('#shutdown-button');
  await page.click('#shutdown-confirm-yes');
  await until('the cut final state', async () => !(await page.locator('#shutdown-final').isHidden()));
  check((await textOf(page, '#shutdown-final')).includes('Serviço desligado'), 'a cut was not treated as the end');
  check(await page.locator('#shutdown-problem').isHidden(), 'a cut after the 202 was shown as an error');
  await page.waitForTimeout(300);
  const settled = requests.length;
  await page.waitForTimeout(2600);
  check(requests.length === settled, 'requests after the cut: ' + requests.slice(settled).join(', '));
  await page.unroute('**/api/v1/shutdown');
  ok('a connection cut after the 202 is the expected end, with no error and no polling');
}

async function shoot(page, name, width, height) {
  await page.setViewportSize({ width, height });
  await page.waitForTimeout(150);
  await page.screenshot({ path: path.join(SHOTS_DIR, name), fullPage: true });
}

async function capture(page) {
  fs.mkdirSync(SHOTS_DIR, { recursive: true });
  await page.goto(BASE + '/#/');
  await page.reload();
  await waitText(page, '#status-state', 'Ativo');
  await shoot(page, 'inicio-pc.png', 1280, 900);
  await shoot(page, 'inicio-estreito.png', 390, 844);
  await page.goto(BASE + '/#/execucoes');
  await page.reload();
  await until('run rows for the screenshot', async () => (await page.locator('#runs-body tr').count()) > 0);
  await shoot(page, 'execucoes-pc.png', 1280, 900);
  await shoot(page, 'execucoes-estreito.png', 390, 844);
  await page.goto(BASE + '/#/log');
  await page.reload();
  await until('log rows for the screenshot', async () => (await page.locator('#logs-body tr').count()) > 0);
  await shoot(page, 'log-pc.png', 1280, 900);
  await shoot(page, 'log-estreito.png', 390, 844);
  await page.setViewportSize({ width: 1280, height: 900 });
  await page.goto(BASE + '/#/');
  await page.reload();
  await waitText(page, '#status-state', 'Ativo');
}

// --- run --------------------------------------------------------------------

(async () => {
  const launch = { headless: true };
  if (process.env.PLAYWRIGHT_CHROMIUM) launch.executablePath = process.env.PLAYWRIGHT_CHROMIUM;
  const browser = await playwright.chromium.launch(launch);
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 }, locale: 'pt-BR' });
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (err) => errors.push('pageerror: ' + err.message));
  page.on('console', (msg) => {
    // Chromium logs every 4xx fetch as "Failed to load resource"; those are the expected API errors.
    if (msg.type() === 'error' && !msg.text().startsWith('Failed to load resource:')) {
      errors.push('console: ' + msg.text());
    }
  });
  await page.addInitScript(() => {
    window.__pwned = false;
  });

  try {
    if (SCENARIO === 'readonly') await readonlyScenario(page);
    else if (SCENARIO === 'down') await downScenario(page);
    else await mainScenario(page);
    check(errors.length === 0, 'browser errors: ' + errors.join(' | '));
    ok('no browser console or page errors');
    console.log('PASS ' + PASS.length + ' checks (' + SCENARIO + ')');
  } finally {
    await browser.close();
  }
})().catch((err) => {
  console.error('FAIL: ' + (err && err.stack ? err.stack : err));
  process.exit(1);
});
