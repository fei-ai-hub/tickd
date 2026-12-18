// Web UI end-to-end test. Requires a running tickd instance and Playwright.
//
//   TICKD_UI_URL=http://127.0.0.1:8080 \
//   TICKD_ADMIN_KEY=... TICKD_ADMIN_PASSWORD=... \
//   TICKD_OPERATOR_PASSWORD=... \
//   node scripts/ui_test.mjs
//
// Install dependencies once:
//   cd scripts && npm install && npx playwright install chromium

import assert from 'node:assert/strict';
import { chmod, mkdir, mkdtemp, writeFile } from 'node:fs/promises';
import { createServer } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { chromium } from 'playwright';

const base = (process.env.TICKD_UI_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');
const adminKey = process.env.TICKD_ADMIN_KEY || '';
const adminUsername = process.env.TICKD_ADMIN_USERNAME || 'admin';
const adminPassword = process.env.TICKD_ADMIN_PASSWORD || '';
const operatorUsername = process.env.TICKD_OPERATOR_USERNAME || 'operator';
const operatorPassword = process.env.TICKD_OPERATOR_PASSWORD || '';
const screenshotDir = process.env.UI_TEST_SCREENSHOT_DIR || await mkdtemp(join(tmpdir(), 'tickd-ui-test-'));
const headless = process.env.UI_TEST_HEADLESS !== 'false';

if (!adminKey) {
  throw new Error('TICKD_ADMIN_KEY is required for API cleanup');
}
if (!adminPassword) {
  throw new Error('TICKD_ADMIN_PASSWORD is required for UI login');
}

const suffix = `${Date.now()}-${Math.floor(Math.random() * 1000)}`;
const taskName = `ui-e2e-${suffix}`;
const csrfTaskName = `ui-csrf-${suffix}`;
const createdTaskIDs = [];

const mockNotifyHubRequests = [];
let mockNotifyHubFail = false;
const mockNotifyHub = createServer((req, res) => {
  mockNotifyHubRequests.push({ method: req.method, url: req.url, key: req.headers['x-api-key'] });
  if (!mockNotifyHubFail && req.method === 'GET' && req.url === '/api/v1/send/channels' &&
      req.headers['x-api-key'] === 'nh_send_ui_test_secret') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({
      items: [
        { id: 'ch-ui-mail', name: 'ops-mail', type: 'email' },
        { id: 'ch-ui-webhook', name: 'ops-webhook', type: 'webhook' },
      ],
    }));
    return;
  }
  res.writeHead(401, { 'Content-Type': 'application/json' });
  res.end(JSON.stringify({ error: { code: 'unauthorized', message: 'bad key' } }));
});
await new Promise((resolve) => mockNotifyHub.listen(0, '127.0.0.1', resolve));
const mockNotifyHubURL = `http://127.0.0.1:${mockNotifyHub.address().port}`;

const browser = await chromium.launch({
  headless,
  channel: process.env.UI_TEST_CHANNEL || 'chromium',
});
const context = await browser.newContext({
  baseURL: base,
  viewport: { width: 1440, height: 960 },
});
const page = await context.newPage();
const pageErrors = [];
page.on('pageerror', (err) => pageErrors.push(String(err)));
page.on('console', (msg) => {
  if (msg.type() === 'error' && !msg.text().startsWith('Failed to load resource')) {
    pageErrors.push(`console: ${msg.text()}`);
  }
});

async function api(method, path, body) {
  const response = await context.request.fetch(`${base}${path}`, {
    method,
    headers: {
      'X-API-Key': adminKey,
      ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
    },
    data: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await response.text();
  let data = null;
  if (text) {
    try { data = JSON.parse(text); } catch { data = text; }
  }
  if (!response.ok()) {
    throw new Error(`${method} ${path} -> ${response.status()} ${text}`);
  }
  return { status: response.status(), data };
}

async function waitForRun(runID, timeoutMs = 20000) {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const { data } = await api('GET', `/api/v1/runs/${runID}`);
    if (!['queued', 'running'].includes(data.status)) return data;
    if (Date.now() > deadline) throw new Error(`run ${runID} did not finish: ${data.status}`);
    await new Promise((resolve) => setTimeout(resolve, 250));
  }
}

async function completeForcedPasswordChange(currentPassword) {
  await page.locator('#password-view').waitFor({ state: 'visible' });
  const next = `tickd-ui-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
  await page.fill('#current-password', currentPassword);
  await page.fill('#new-password', next);
  await page.fill('#confirm-password', next);
  const responsePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/session/password` && response.request().method() === 'POST',
  );
  await page.click('#password-form button[type=submit]');
  const response = await responsePromise;
  assert.equal(response.status(), 200, 'forced password change should succeed');
  await page.locator('#app').waitFor({ state: 'visible' });
  return next;
}

async function login(username, password) {
  await page.locator('#login-view').waitFor({ state: 'visible' });
  await page.fill('#username', username);
  await page.fill('#password', password);
  const responsePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/session` && response.request().method() === 'POST',
  );
  await page.click('#login-form button[type=submit]');
  const response = await responsePromise;
  assert.equal(response.status(), 200, 'login should succeed');
  const data = await response.json();
  if (data.must_change_password) {
    password = await completeForcedPasswordChange(password);
  } else {
    await page.locator('#app').waitFor({ state: 'visible' });
  }
  return password;
}

async function taskRow(name) {
  const row = page.locator('#tasks-body tr', { hasText: name });
  await row.waitFor({ state: 'visible' });
  return row;
}

try {
  await page.goto(`${base}/ui/`);
  await page.locator('#login-view').waitFor({ state: 'visible' });

  // Login and session cookie attributes.
  await login(adminUsername, adminPassword);
  assert.equal((await page.locator('#role-label').textContent()).trim(), 'admin');
  const cookies = await context.cookies(base);
  const sessionCookie = cookies.find((cookie) => cookie.name === 'tickd_session');
  assert.ok(sessionCookie, 'session cookie should be set');
  assert.equal(sessionCookie.httpOnly, true, 'session cookie must be HttpOnly');
  assert.equal(sessionCookie.sameSite, 'Strict', 'session cookie must be SameSite=Strict');
  assert.equal(await page.evaluate(() => localStorage.length + sessionStorage.length), 0,
    'credentials must not be written to browser storage');

  // Alert settings page is admin-only and never round-trips the send key.
  assert.equal(await page.locator('#tab-alerts').isVisible(), true, 'admin should see alert settings tab');
  const alertLoadPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts` && response.request().method() === 'GET',
  );
  await page.click('#tab-alerts');
  await page.locator('#view-alerts').waitFor({ state: 'visible' });
  assert.equal((await alertLoadPromise).status(), 200, 'alert settings load should return 200');
  assert.equal(await page.locator('#alert-notify-hub-enabled').isChecked(), false,
    'notify-hub should start disabled');
  assert.equal(await page.inputValue('#alert-notify-hub-timeout'), '25', 'notify-hub timeout should default to 25');
  assert.equal(await page.inputValue('#alert-notify-hub-send-key'), '', 'send key input must start empty');
  assert.equal(await page.locator('#alert-notify-hub-channels-summary').textContent(), '请选择渠道');
  await page.locator('#alert-notify-hub-channels-message').waitFor({ state: 'visible' });
  assert.match(await page.locator('#alert-notify-hub-channels-message').textContent(), /发送密钥/);

  // First save the URL/key as a disabled draft; channels are loaded afterwards.
  await page.fill('#alert-notify-hub-url', mockNotifyHubURL);
  await page.fill('#alert-notify-hub-send-key', 'nh_send_ui_test_secret');
  const alertDraftSavePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts` && response.request().method() === 'PUT',
  );
  const alertChannelsLoadPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts/notify-hub/channels` && response.request().method() === 'GET',
  );
  await page.click('#alert-settings-form button[type=submit]');
  const alertDraftSaveResponse = await alertDraftSavePromise;
  assert.equal(alertDraftSaveResponse.status(), 200, 'draft alert settings save should return 200');
  const alertDraft = await alertDraftSaveResponse.json();
  assert.equal(alertDraft.notify_hub.send_key, '***', 'saved send key must be masked');
  assert.deepEqual(alertDraft.notify_hub.channels, [], 'draft save should have no channels yet');
  assert.equal((await alertChannelsLoadPromise).status(), 200, 'channel list load should return 200');
  await page.waitForFunction(
    () => document.querySelectorAll('#alert-notify-hub-channels-options input[type=checkbox]').length === 2,
    null,
    { timeout: 10000 },
  );
  await page.waitForFunction(
    () => document.querySelector('#alert-notify-hub-send-key')?.value === '',
    null,
    { timeout: 10000 },
  );
  await page.locator('#alert-notify-hub-key-help').waitFor({ state: 'visible' });
  await page.click('#alert-notify-hub-channels-toggle');
  await page.locator('#alert-notify-hub-channels-dropdown').waitFor({ state: 'visible' });
  await page.keyboard.press('Escape');
  assert.equal(await page.locator('#alert-notify-hub-channels-dropdown').isHidden(), true,
    'Escape should close the channel dropdown');
  await page.click('#alert-notify-hub-channels-toggle');
  await page.click('#view-alerts h1');
  assert.equal(await page.locator('#alert-notify-hub-channels-dropdown').isHidden(), true,
    'clicking outside should close the channel dropdown');
  await page.click('#alert-notify-hub-channels-toggle');
  await page.locator('#alert-notify-hub-channels-dropdown').waitFor({ state: 'visible' });
  await page.check('#alert-notify-hub-channels-options input[value="ops-mail"]');
  await page.check('#alert-notify-hub-channels-options input[value="ops-webhook"]');
  assert.match(await page.locator('#alert-notify-hub-channels-summary').textContent(), /ops-mail/);
  await page.check('#alert-notify-hub-enabled');
  const alertSavePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts` && response.request().method() === 'PUT',
  );
  await page.click('#alert-settings-form button[type=submit]');
  const alertSaveResponse = await alertSavePromise;
  assert.equal(alertSaveResponse.status(), 200, 'alert settings save should return 200');
  const savedAlerts = await alertSaveResponse.json();
  assert.equal(savedAlerts.notify_hub.send_key, '***', 'saved send key must be masked');
  assert.deepEqual(savedAlerts.notify_hub.channels, ['ops-mail', 'ops-webhook']);
  assert.equal(savedAlerts.notify_hub.enabled, true);
  await page.waitForFunction(
    () => document.querySelector('#alert-notify-hub-send-key')?.value === '',
    null,
    { timeout: 10000 },
  );
  assert.equal(await page.evaluate(() => localStorage.length + sessionStorage.length), 0,
    'alert settings must not be written to browser storage');
  assert.ok(mockNotifyHubRequests.some((req) =>
    req.method === 'GET' && req.url === '/api/v1/send/channels' && req.key === 'nh_send_ui_test_secret'),
    'backend must request notify-hub channels with the stored send key');

  // Saved channels missing from the live list stay selected and are marked unavailable.
  const legacySave = await api('PUT', '/api/v1/settings/alerts', {
    notify_hub: {
      enabled: true,
      url: mockNotifyHubURL,
      channels: ['ch-ui-mail', 'legacy-offline'],
      timeout_seconds: 25,
      send_key: '',
    },
  });
  assert.equal(legacySave.status, 200);
  const legacyReloadPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts` && response.request().method() === 'GET',
  );
  const legacyChannelsPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts/notify-hub/channels` && response.request().method() === 'GET',
  );
  await page.click('#refresh-alerts-btn');
  await legacyReloadPromise;
  await legacyChannelsPromise;
  await page.waitForFunction(
    () => document.querySelectorAll('#alert-notify-hub-channels-options input[type=checkbox]').length === 3,
    null,
    { timeout: 10000 },
  );
  assert.equal(await page.locator('#alert-notify-hub-channels-options input[value="ops-mail"]').isChecked(), true);
  assert.equal(await page.locator('#alert-notify-hub-channels-options input[value="legacy-offline"]').isChecked(), true);
  assert.match(
    await page.locator('#alert-notify-hub-channels-options label', { hasText: 'legacy-offline' }).textContent(),
    /当前不可用/,
  );

  // A failed channel reload keeps the saved selections and shows a sanitized error.
  mockNotifyHubFail = true;
  const failReloadPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts` && response.request().method() === 'GET',
  );
  const failChannelsPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts/notify-hub/channels` && response.request().method() === 'GET',
  );
  await page.click('#refresh-alerts-btn');
  await failReloadPromise;
  assert.equal((await failChannelsPromise).status(), 502, 'upstream failure should return 502');
  await page.waitForFunction(
    () => {
      const message = document.querySelector('#alert-notify-hub-channels-message');
      return message && !message.hidden && message.textContent.includes('加载渠道失败');
    },
    null,
    { timeout: 10000 },
  );
  const failMessage = await page.locator('#alert-notify-hub-channels-message').textContent();
  assert.doesNotMatch(failMessage, /nh_send_ui_test_secret/);
  assert.equal(
    await page.locator('#alert-notify-hub-channels-options input[type=checkbox]').count(), 2,
    'saved channels should remain after a failed channel reload',
  );
  assert.equal(await page.locator('#alert-notify-hub-channels-options input[value="ch-ui-mail"]').isChecked(), true);
  assert.equal(await page.locator('#alert-notify-hub-channels-options input[value="legacy-offline"]').isChecked(), true);

  const alertCleanup = await api('PUT', '/api/v1/settings/alerts', {
    notify_hub: {
      enabled: false,
      url: '',
      channels: [],
      timeout_seconds: 25,
      send_key: '',
    },
  });
  assert.equal(alertCleanup.status, 200, 'alert settings cleanup should return 200');

  // Check-in typed fields: select/checkbox/text defaults and save values.
  const checkinsLoadPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/checkins` && response.request().method() === 'GET',
  );
  await page.click('#tab-checkins');
  await page.locator('#view-checkins').waitFor({ state: 'visible' });
  const checkinsLoad = await checkinsLoadPromise;
  assert.equal(checkinsLoad.status(), 200, 'checkins list should return 200');
  const checkinData = await checkinsLoad.json();
  const fixtureWarnings = (checkinData.warnings || []).filter((warning) => String(warning).startsWith('ui-fixture:'));
  assert.deepEqual(fixtureWarnings, [], `ui-fixture should load without warnings: ${fixtureWarnings.join('; ')}`);
  const hasFixture = checkinData.items.some((plugin) => plugin.id === 'ui-fixture');
  if (process.env.TICKD_UI_EXPECT_CHECKIN_FIXTURE === '1') {
    assert.equal(hasFixture, true, 'ui-fixture plugin must be discovered when expected');
  }
  if (hasFixture) {
    const fixture = page.locator('.checkin-card', { hasText: 'UI Fixture' });
    await fixture.waitFor({ state: 'visible' });
    assert.equal(await fixture.locator('#checkin-ui-fixture-MODE').inputValue(), 'a',
      'select should use manifest default');
    assert.equal(await fixture.locator('#checkin-ui-fixture-ENABLED').isChecked(), true,
      'checkbox should use manifest default');
    assert.equal(await fixture.locator('#checkin-ui-fixture-NOTE').inputValue(), 'default-note',
      'text should use manifest default');
    await fixture.locator('#checkin-ui-fixture-MODE').selectOption('b');
    await fixture.locator('#checkin-ui-fixture-ENABLED').uncheck();
    await fixture.locator('#checkin-ui-fixture-NOTE').fill('updated-note');
    const checkinSavePromise = page.waitForResponse(
      (response) => response.url() === `${base}/api/v1/checkins/ui-fixture` && response.request().method() === 'PUT',
    );
    const checkinReloadPromise = page.waitForResponse(
      (response) => response.url() === `${base}/api/v1/checkins` && response.request().method() === 'GET',
    );
    await fixture.locator('button[type=submit]').click();
    const checkinSaveResponse = await checkinSavePromise;
    assert.equal(checkinSaveResponse.status(), 200, 'checkin save should return 200');
    const savedFixture = await checkinSaveResponse.json();
    assert.equal(savedFixture.values.MODE, 'b');
    assert.equal(savedFixture.values.ENABLED, 'false');
    assert.equal(savedFixture.values.NOTE, 'updated-note');
    assert.ok(savedFixture.task_id, 'checkin save should create a task');
    createdTaskIDs.push(savedFixture.task_id);
    await checkinReloadPromise;
    const checkinCleanup = await api('DELETE', `/api/v1/tasks/${savedFixture.task_id}`);
    const checkinCleanupIndex = createdTaskIDs.indexOf(savedFixture.task_id);
    if (checkinCleanupIndex >= 0) createdTaskIDs.splice(checkinCleanupIndex, 1);
    assert.equal(checkinCleanup.status, 204, 'checkin task cleanup should return 204');
  }

  await page.click('#tab-tasks');
  await page.locator('#view-tasks').waitFor({ state: 'visible' });

  // Create an interval task through the UI.
  await page.click('#new-task-btn');
  await page.locator('#task-form-panel').waitFor({ state: 'visible' });
  assert.equal(await page.locator('#task-alert-enabled').isChecked(), true,
    'new task form should enable alerts by default');
  await page.fill('#task-name', taskName);
  await page.fill('#task-description', 'created by ui_test.mjs');
  await page.selectOption('#task-schedule-kind', 'interval');
  await page.fill('#task-interval', '3600');
  await page.fill('#task-config', JSON.stringify({ command: 'echo ui-e2e-ok' }, null, 2));
  const createPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks` && response.request().method() === 'POST',
  );
  await page.click('#task-form button[type=submit]');
  const createResponse = await createPromise;
  assert.equal(createResponse.status(), 201, 'task creation should return 201');
  const task = await createResponse.json();
  assert.equal(task.alert_enabled, true, 'created task should have alerts enabled');
  createdTaskIDs.push(task.id);
  await taskRow(taskName);

  // Task detail is available to both roles.
  await page.getByRole('button', { name: taskName, exact: true }).click();
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#task-detail-config').textContent(), /ui-e2e-ok/);
  assert.match(await page.locator('#task-detail-meta').textContent(), /告警: 开启/);
  await mkdir(screenshotDir, { recursive: true });
  await page.screenshot({ path: `${screenshotDir}/task-detail.png`, fullPage: true });
  await page.click('#task-detail-close');
  await page.locator('#task-detail').waitFor({ state: 'hidden' });

  // Edit the task; a description-only edit must keep the interval schedule.
  const originalNextRun = task.next_run_at;
  let row = await taskRow(taskName);
  await row.getByRole('button', { name: '编辑', exact: true }).click();
  await page.locator('#task-form-panel').waitFor({ state: 'visible' });
  assert.equal(await page.inputValue('#task-name'), taskName);
  assert.equal(await page.locator('#task-alert-enabled').isChecked(), true,
    'edit task form should reflect enabled alerts');
  await page.fill('#task-description', 'edited by ui_test.mjs');
  await page.uncheck('#task-alert-enabled');
  const patchPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}` && response.request().method() === 'PATCH',
  );
  await page.click('#task-form button[type=submit]');
  const patchResponse = await patchPromise;
  assert.equal(patchResponse.status(), 200, 'task update should return 200');
  const patched = await patchResponse.json();
  assert.equal(patched.next_run_at, originalNextRun, 'editing metadata should not move the schedule');
  assert.equal(patched.alert_enabled, false, 'PATCH should persist alert_enabled=false');
  await page.locator('#task-form-panel').waitFor({ state: 'hidden' });

  // Reopen task detail and verify the alert switch state.
  row = await taskRow(taskName);
  await row.getByRole('button', { name: taskName, exact: true }).click();
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#task-detail-meta').textContent(), /告警: 关闭/);
  await page.click('#task-detail-close');
  await page.locator('#task-detail').waitFor({ state: 'hidden' });

  // Pause and resume through the UI.
  row = await taskRow(taskName);
  let actionPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}/pause`,
  );
  await row.getByRole('button', { name: '暂停', exact: true }).click();
  assert.equal((await actionPromise).status(), 200);
  await page.locator('#tasks-body tr', { hasText: taskName }).locator('.badge.paused').waitFor();

  row = await taskRow(taskName);
  actionPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}/resume`,
  );
  await row.getByRole('button', { name: '恢复', exact: true }).click();
  assert.equal((await actionPromise).status(), 200);
  await page.locator('#tasks-body tr', { hasText: taskName }).locator('.badge.active').waitFor();

  // Trigger the task and wait for the run to finish.
  row = await taskRow(taskName);
  const runPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}/run`,
  );
  await row.getByRole('button', { name: '运行', exact: true }).click();
  const runResponse = await runPromise;
  assert.equal(runResponse.status(), 202, 'manual trigger should return 202');
  const run = await runResponse.json();
  const finished = await waitForRun(run.run_id);
  assert.equal(finished.status, 'succeeded', `run should succeed, got ${finished.status}`);

  await page.locator('#view-runs').waitFor({ state: 'visible' });
  const runHeaders = (await page.locator('#view-runs thead th').allTextContents()).map((text) => text.trim());
  assert.deepEqual(runHeaders, ['时间', '任务', '状态', '告警', '触发', '尝试', '耗时', '操作'],
    `runs table should include the alert column`);
  await page.click('#refresh-runs-btn');
  const runRow = page.locator('#runs-body tr', { hasText: taskName }).first();
  await runRow.waitFor({ state: 'visible' });
  await runRow.getByRole('button', { name: '日志', exact: true }).click();
  await page.locator('#run-detail').waitFor({ state: 'visible' });
  await page.waitForFunction(
    () => (document.querySelector('#run-log')?.textContent || '').includes('ui-e2e-ok'),
    null,
    { timeout: 10000 },
  );

  // Alert-disabled failing task shows its alert status in the runs table and detail.
  const alertTaskName = `ui-alert-off-${suffix}`;
  const alertTaskCreate = await api('POST', '/api/v1/tasks', {
    name: alertTaskName,
    type: 'shell',
    schedule: { kind: 'interval', interval_seconds: 3600 },
    config: { command: 'exit 1' },
    alert_enabled: false,
  });
  const alertTask = alertTaskCreate.data;
  assert.equal(alertTask.alert_enabled, false, 'API-created task should have alert_enabled=false');
  createdTaskIDs.push(alertTask.id);
  const alertTrigger = await api('POST', `/api/v1/tasks/${alertTask.id}/run`);
  const alertRun = await waitForRun(alertTrigger.data.run_id);
  assert.equal(alertRun.status, 'failed', `alert test run should fail, got ${alertRun.status}`);
  assert.equal(alertRun.alert_status, 'disabled', `alert test run alert_status should be disabled, got ${alertRun.alert_status}`);

  const runsResponse = page.waitForResponse(
    (response) => {
      const url = new URL(response.url());
      return url.pathname === '/api/v1/runs' &&
        response.request().method() === 'GET' &&
        !url.searchParams.has('task_id');
    },
  );
  await page.selectOption('#runs-task-filter', '');
  await runsResponse;
  const alertRunRow = page.locator('#runs-body tr', { hasText: alertTaskName }).first();
  await alertRunRow.waitFor({ state: 'visible' });
  await alertRunRow.locator('.badge.alert-disabled', { hasText: '已关闭' }).waitFor();
  assert.match(await alertRunRow.textContent(), /已关闭/, 'alert-disabled run row should show 已关闭');
  await alertRunRow.getByRole('button', { name: '日志', exact: true }).click();
  await page.locator('#run-detail').waitFor({ state: 'visible' });
  await page.locator('#run-alert-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#run-alert-list').textContent(), /任务未开启告警/,
    'run alert detail should explain alerts are disabled');
  assert.match(await page.locator('#run-detail-meta').textContent(), /告警: 已关闭/);

  // Cookie-authenticated writes must require the CSRF token.
  const session = await page.evaluate(async () => {
    const response = await fetch('/api/v1/session', { credentials: 'same-origin' });
    return response.json();
  });
  assert.ok(session.csrf_token, 'session info should return a CSRF token');
  const csrfTaskBody = {
    name: csrfTaskName,
    type: 'shell',
    schedule: { kind: 'interval', interval_seconds: 3600 },
    config: { command: 'true' },
  };
  const missingCSRFStatus = await page.evaluate(async (body) => {
    const response = await fetch('/api/v1/tasks', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body),
    });
    return response.status;
  }, csrfTaskBody);
  assert.equal(missingCSRFStatus, 403, 'session POST without CSRF should be rejected');
  const csrfTask = await page.evaluate(async ({ body, token }) => {
    const response = await fetch('/api/v1/tasks', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': token },
      body: JSON.stringify(body),
    });
    return { status: response.status, body: await response.json() };
  }, { body: csrfTaskBody, token: session.csrf_token });
  assert.equal(csrfTask.status, 201, 'session POST with CSRF should succeed');
  createdTaskIDs.push(csrfTask.body.id);

  // Logout.
  const logoutPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/session` && response.request().method() === 'DELETE',
  );
  await page.click('#logout-btn');
  assert.equal((await logoutPromise).status(), 204);
  await page.locator('#login-view').waitFor({ state: 'visible' });
  assert.equal((await context.cookies(base)).some((cookie) => cookie.name === 'tickd_session'), false);
  assert.equal((await page.locator('#task-detail-config').textContent()).trim(), '', 'logout must clear task config DOM');
  assert.equal((await page.locator('#task-detail-meta').textContent()).trim(), '', 'logout must clear task detail meta');
  assert.equal((await page.locator('#run-log').textContent()).trim(), '', 'logout must clear run log DOM');
  assert.equal((await page.locator('#run-detail-meta').textContent()).trim(), '', 'logout must clear run detail meta');
  assert.equal(await page.locator('#run-alert-detail').isHidden(), true, 'logout must hide run alert detail');
  assert.equal((await page.locator('#run-alert-list').textContent()).trim(), '', 'logout must clear run alert list');

  // Operator sessions can view and trigger, but not create/edit/delete.
  if (operatorPassword) {
    await login(operatorUsername, operatorPassword);
    assert.equal((await page.locator('#role-label').textContent()).trim(), 'operator');
    assert.equal(await page.locator('#new-task-btn').isHidden(), true, 'operator must not see the create button');
    assert.equal(await page.locator('#tab-alerts').isHidden(), true, 'operator must not see alert settings tab');
    const operatorRow = await taskRow(taskName);
    assert.equal(await operatorRow.getByRole('button', { name: '编辑', exact: true }).count(), 0);
    assert.equal(await operatorRow.getByRole('button', { name: '删除', exact: true }).count(), 0);
  }

  await mkdir(screenshotDir, { recursive: true, mode: 0o700 });
  await chmod(screenshotDir, 0o700).catch(() => {});
  await page.screenshot({ path: `${screenshotDir}/ui-final.png`, fullPage: true });
  assert.deepEqual(pageErrors, [], `browser errors: ${pageErrors.join('\n')}`);
  console.log(`UI E2E passed: task=${taskName} run=${run.run_id}`);
} catch (err) {
  await mkdir(screenshotDir, { recursive: true, mode: 0o700 });
  await chmod(screenshotDir, 0o700).catch(() => {});
  await page.screenshot({ path: `${screenshotDir}/ui-failure.png`, fullPage: true }).catch(() => {});
  await writeFile(`${screenshotDir}/ui-failure.txt`, `${err.stack || err}\n`);
  throw err;
} finally {
  for (const taskID of createdTaskIDs) {
    await api('DELETE', `/api/v1/tasks/${taskID}`).catch(() => {});
  }
  await context.close();
  await browser.close();
  mockNotifyHub.closeAllConnections?.();
  await new Promise((resolve) => mockNotifyHub.close(() => resolve()));
}
