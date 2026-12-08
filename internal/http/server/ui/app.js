'use strict';

// Routing and polling for the local screen. Hash routes keep the browser's back button working and
// make a run detail linkable; the visible view is the only one that polls, once every two seconds.

import { $, state } from './core.js';
import {
  loadStatus, openConfirm, closeConfirm, setPaused, submitJob,
  loadRuns, loadOlderRuns, resetRuns, loadRun, loadLogs, loadOlderLogs, resetLogs,
} from './views.js';

const POLL_MS = 2000;
const VIEWS = { home: 'view-home', runs: 'view-runs', run: 'view-run', logs: 'view-logs' };

function showView(initial) {
  for (const [view, id] of Object.entries(VIEWS)) $(id).hidden = view !== state.view;
  const section = state.view === 'run' ? 'runs' : state.view;
  for (const link of document.querySelectorAll('nav a[data-route]')) {
    if (link.dataset.route === section) link.setAttribute('aria-current', 'page');
    else link.removeAttribute('aria-current');
  }
  if (state.view !== 'home') closeConfirm(false);
  if (!initial) $(VIEWS[state.view]).querySelector('h2').focus();
}

function loadView() {
  if (state.view === 'home') loadStatus();
  else if (state.view === 'run') loadRun();
  else if (state.view === 'logs') loadLogs();
  else {
    state.runs = { items: [], next: null, paged: false };
    loadRuns();
  }
}

function route(initial = false) {
  const parts = location.hash.replace(/^#\/?/, '').split('/').filter(Boolean);
  if (parts[0] === 'execucoes') {
    state.view = parts[1] ? 'run' : 'runs';
    state.runId = parts[1] ? decodeURIComponent(parts[1]) : null;
  } else if (parts[0] === 'log') {
    state.view = 'logs';
  } else {
    state.view = 'home';
    state.runId = null;
  }
  showView(initial);
  loadView();
}

let polling = false;

async function poll() {
  if (document.visibilityState !== 'visible' || state.busy || polling) return;
  polling = true;
  try {
    if (state.view === 'home') await loadStatus({ silent: true });
    else if (state.view === 'runs') await loadRuns({ silent: true });
    else if (state.view === 'run') await loadRun({ silent: true });
    else if (state.view === 'logs') await loadLogs({ silent: true });
  } catch {
    // A failed poll stays quiet; opening the view reports the problem.
  } finally {
    polling = false;
  }
}

function init() {
  $('pause-button').addEventListener('click', () => {
    if (state.status && state.status.paused) setPaused(false);
    else openConfirm();
  });
  $('pause-confirm-yes').addEventListener('click', () => setPaused(true));
  $('pause-confirm-no').addEventListener('click', () => closeConfirm(true));
  $('pause-confirm').addEventListener('keydown', (event) => {
    if (event.key === 'Escape') {
      event.preventDefault();
      closeConfirm(true);
    }
  });
  $('job-form').addEventListener('submit', submitJob);
  $('runs-more').addEventListener('click', loadOlderRuns);
  $('runs-reset').addEventListener('click', resetRuns);
  $('logs-more').addEventListener('click', loadOlderLogs);
  $('logs-reset').addEventListener('click', resetLogs);
  $('run-reload').addEventListener('click', () => loadRun());
  window.addEventListener('hashchange', () => route(false));
  route(true);
  setInterval(poll, POLL_MS);
}

init();
