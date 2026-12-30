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
const taskGroupName = `ui-group-${suffix}`;
const renamedTaskGroupName = `ui-group-renamed-${suffix}`;
const taskGroupDescription = 'created by ui_test.mjs';
const createdTaskIDs = [];
const createdGroupIDs = [];

const mockNotifyHubRequests = [];
let mockNotifyHubFail = false;
const mockNotifyHub = createServer((req, res) => {
  mockNotifyHubRequests.push({ method: req.method, url: req.url, key: req.headers['x-api-key'] });
  if (!mockNotifyHubFail && req.method === 'GET' && req.url === '/api/v1/send/context' &&
      req.headers['x-api-key'] === 'nh_send_ui_test_secret') {
    res.writeHead(200, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify({
      route_id: 'route-ui-main',
      route_name: 'UI alerts',
      route_enabled: true,
      channels: [
        { id: 'ch-ui-mail', name: 'ops-mail', type: 'email', min_severity: 'warning' },
        { id: 'ch-ui-webhook', name: 'ops-webhook', type: 'webhook', min_severity: 'info' },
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
await context.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: base });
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

async function waitForRunAlertStatus(runID, wantStatus, timeoutMs = 10000) {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    const { data } = await api('GET', `/api/v1/runs/${runID}`);
    if (!['queued', 'running'].includes(data.status) && data.alert_status === wantStatus) return data;
    if (Date.now() > deadline) {
      throw new Error(`run ${runID} alert_status=${JSON.stringify(data.alert_status)} did not become ${wantStatus}`);
    }
    await new Promise((resolve) => setTimeout(resolve, 100));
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
  const row = page.locator('#tasks-body tr.task-row', { hasText: name });
  await row.waitFor({ state: 'visible' });
  return row;
}

function waitForRunsList(expected = {}) {
  return page.waitForResponse((response) => {
    const url = new URL(response.url());
    if (url.pathname !== '/api/v1/runs' || response.request().method() !== 'GET') return false;
    return Object.entries(expected).every(([key, value]) => {
      if (value === null) return !url.searchParams.has(key);
      return url.searchParams.get(key) === value;
    });
  });
}

try {
  await page.goto(`${base}/ui/?view=failures`);
  await page.locator('#login-view').waitFor({ state: 'visible' });

  // Login and session cookie attributes; an unauthenticated failures deep link
  // must survive the login redirect and open the failure pool.
  await login(adminUsername, adminPassword);
  assert.equal((await page.locator('#role-label').textContent()).trim(), 'admin');
  await page.locator('#view-failures').waitFor({ state: 'visible', timeout: 5000 });
  assert.equal(await page.locator('#tab-failures').getAttribute('aria-selected'), 'true',
    'login should preserve the failures deep link view');
  await page.click('#tab-tasks');
  await page.locator('#view-tasks').waitFor({ state: 'visible' });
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
  assert.equal(await page.locator('#alert-notify-hub-channels-list').isHidden(), true,
    'route channel list should start empty');
  await page.locator('#alert-notify-hub-channels-message').waitFor({ state: 'visible' });
  assert.match(await page.locator('#alert-notify-hub-channels-message').textContent(), /发送密钥/);

  // First save the URL/key as a disabled draft; route channels load afterwards.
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
  assert.equal(Object.hasOwn(alertDraft.notify_hub, 'channels'), false,
    'alert settings must not include channel selection');
  assert.equal((await alertChannelsLoadPromise).status(), 200, 'channel list load should return 200');
  await page.waitForFunction(
    () => document.querySelectorAll('#alert-notify-hub-channels-list .alert-channel-item').length === 2,
    null,
    { timeout: 10000 },
  );
  const channelListText = await page.locator('#alert-notify-hub-channels-list').textContent();
  assert.match(channelListText, /ops-mail/);
  assert.match(channelListText, /最低级别 warning/);
  assert.match(channelListText, /ops-webhook/);
  assert.match(channelListText, /最低级别 info/);
  assert.equal(await page.locator('#alert-notify-hub-channels-list input').count(), 0,
    'route channel list must be read-only');
  await page.waitForFunction(
    () => document.querySelector('#alert-notify-hub-send-key')?.value === '',
    null,
    { timeout: 10000 },
  );
  await page.locator('#alert-notify-hub-key-help').waitFor({ state: 'visible' });

  // Enable notify-hub without selecting channels; routing stays in notify-hub.
  await page.check('#alert-notify-hub-enabled');
  const alertSavePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts` && response.request().method() === 'PUT',
  );
  await page.click('#alert-settings-form button[type=submit]');
  const alertSaveResponse = await alertSavePromise;
  assert.equal(alertSaveResponse.status(), 200, 'alert settings save should return 200');
  const savedAlerts = await alertSaveResponse.json();
  assert.equal(savedAlerts.notify_hub.send_key, '***', 'saved send key must be masked');
  assert.equal(Object.hasOwn(savedAlerts.notify_hub, 'channels'), false,
    'saved alert settings must not include channels');
  assert.equal(savedAlerts.notify_hub.enabled, true);
  await page.waitForFunction(
    () => document.querySelector('#alert-notify-hub-send-key')?.value === '',
    null,
    { timeout: 10000 },
  );
  assert.equal(await page.evaluate(() => localStorage.length + sessionStorage.length), 0,
    'alert settings must not be written to browser storage');
  assert.ok(mockNotifyHubRequests.some((req) =>
    req.method === 'GET' && req.url === '/api/v1/send/context' && req.key === 'nh_send_ui_test_secret'),
    'backend must request notify-hub send context with the stored send key');

  // A failed channel reload clears the read-only list and shows a sanitized error.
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
    await page.locator('#alert-notify-hub-channels-list .alert-channel-item').count(), 0,
    'read-only route channel list should clear after a failed reload',
  );
  assert.equal(await page.locator('#alert-notify-hub-channels-list').isHidden(), true,
    'empty route channel list should be hidden');

  // Manual refresh recovers the read-only route channel list.
  mockNotifyHubFail = false;
  const retryChannelsPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/settings/alerts/notify-hub/channels` && response.request().method() === 'GET',
  );
  await page.click('#alert-notify-hub-channels-refresh');
  assert.equal((await retryChannelsPromise).status(), 200, 'channel refresh should recover');
  await page.waitForFunction(
    () => document.querySelectorAll('#alert-notify-hub-channels-list .alert-channel-item').length === 2,
    null,
    { timeout: 10000 },
  );
  assert.equal(await page.locator('#alert-notify-hub-channels-list').isVisible(), true);

  const alertCleanup = await api('PUT', '/api/v1/settings/alerts', {
    notify_hub: {
      enabled: false,
      url: '',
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
    assert.equal(await fixture.evaluate((node) => node.open), false,
      'checkin card should start collapsed');
    assert.equal(await fixture.locator('.checkin-detail').isVisible(), false,
      'collapsed checkin card should hide details');
    assert.equal((await fixture.locator('.checkin-title').textContent()).trim(), 'UI Fixture');
    await fixture.locator('.checkin-summary').click();
    assert.equal(await fixture.evaluate((node) => node.open), true,
      'clicking checkin title should expand card');
    await fixture.locator('.checkin-detail').waitFor({ state: 'visible' });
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
    const reloadedFixture = page.locator('.checkin-card', { hasText: 'UI Fixture' });
    await reloadedFixture.waitFor({ state: 'visible' });
    assert.equal(await reloadedFixture.evaluate((node) => node.open), true,
      'saved checkin card should remain expanded after reload');
    const checkinCleanup = await api('DELETE', `/api/v1/tasks/${savedFixture.task_id}`);
    const checkinCleanupIndex = createdTaskIDs.indexOf(savedFixture.task_id);
    if (checkinCleanupIndex >= 0) createdTaskIDs.splice(checkinCleanupIndex, 1);
    assert.equal(checkinCleanup.status, 204, 'checkin task cleanup should return 204');
  }

  await page.click('#tab-tasks');
  await page.locator('#view-tasks').waitFor({ state: 'visible' });

  // Task groups: admin creates a group through the management panel.
  const taskHeaders = (await page.locator('#view-tasks > .panel:last-child thead th').allTextContents()).map((text) => text.trim());
  assert.deepEqual(taskHeaders, ['名称', '类型', '调度', '状态', '下次运行', '操作'],
    'grouped tasks table should not repeat the task group column');
  await page.locator('#task-groups-manage-btn').waitFor({ state: 'visible' });
  await page.click('#task-groups-manage-btn');
  await page.locator('#task-groups-panel').waitFor({ state: 'visible' });
  await page.fill('#task-group-name', taskGroupName);
  await page.fill('#task-group-description', taskGroupDescription);
  const groupCreatePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/task-groups` && response.request().method() === 'POST',
  );
  await page.click('#task-group-submit');
  const groupCreateResponse = await groupCreatePromise;
  assert.equal(groupCreateResponse.status(), 201, 'task group creation should return 201');
  const group = await groupCreateResponse.json();
  createdGroupIDs.push(group.id);
  assert.equal(group.name, taskGroupName);
  assert.equal(group.description, taskGroupDescription);
  assert.equal(group.task_count, 0);
  const groupItem = page.locator(`.task-group-item[data-group-id="${group.id}"]`);
  await groupItem.waitFor({ state: 'visible' });
  assert.match(await groupItem.textContent(), new RegExp(taskGroupName));
  assert.match(await groupItem.textContent(), /created by ui_test\.mjs/);
  assert.match(await groupItem.textContent(), /0 个任务/);
  await page.click('#task-groups-close');
  await page.locator('#task-groups-panel').waitFor({ state: 'hidden' });
  const emptyGroupHeader = page.locator(`#tasks-body .task-group-header-row[data-task-group-key="${group.id}"]`);
  await emptyGroupHeader.waitFor({ state: 'visible' });
  assert.equal((await emptyGroupHeader.locator('.task-group-name').textContent()).trim(), taskGroupName);
  assert.match(await emptyGroupHeader.textContent(), /0 个任务/);
  assert.equal((await page.locator(`#tasks-body .task-group-empty-row[data-task-group-key="${group.id}"]`).textContent()).trim(),
    '该任务组暂无任务。');

  // Create an interval task through the UI.
  await page.click('#new-task-btn');
  await page.locator('#task-form-panel').waitFor({ state: 'visible' });
  assert.equal(await page.locator('#task-alert-enabled').isChecked(), true,
    'new task form should enable alerts by default');
  assert.equal(await page.locator('#task-alert-on-success').isChecked(), false,
    'new task form should disable success notifications by default');
  assert.equal(await page.locator('#task-alert-on-success').isDisabled(), false,
    'success notification option should be editable while alerts are enabled');
  await page.check('#task-alert-on-success');
  await page.fill('#task-name', taskName);
  await page.fill('#task-description', 'created by ui_test.mjs');
  await page.selectOption('#task-schedule-kind', 'interval');
  await page.fill('#task-interval', '3600');
  await page.selectOption('#task-group-select', group.id);
  await page.fill('#task-config', JSON.stringify({ command: 'echo ui-e2e-ok' }, null, 2));
  const createPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks` && response.request().method() === 'POST',
  );
  await page.click('#task-form button[type=submit]');
  const createResponse = await createPromise;
  assert.equal(createResponse.status(), 201, 'task creation should return 201');
  const createRequest = createResponse.request().postDataJSON();
  assert.equal(createRequest.group_id, group.id, 'task creation should submit the selected group_id');
  assert.equal(createRequest.alert_on_success, true, 'task creation should submit alert_on_success');
  const task = await createResponse.json();
  assert.equal(task.alert_enabled, true, 'created task should have alerts enabled');
  assert.equal(task.alert_on_success, true, 'created task should notify on success');
  assert.equal(task.group_id, group.id, 'created task should belong to the selected group');
  assert.equal(task.group_name, taskGroupName, 'created task should return group_name');
  createdTaskIDs.push(task.id);
  const createdRow = await taskRow(taskName);
  assert.equal(await createdRow.getAttribute('data-group-id'), group.id,
    'task row should be rendered inside its task group section');
  const createdGroupHeader = page.locator(`#tasks-body .task-group-header-row[data-task-group-key="${group.id}"]`);
  await createdGroupHeader.waitFor({ state: 'visible' });
  assert.equal((await createdGroupHeader.locator('.task-group-name').textContent()).trim(), taskGroupName,
    'task group header should display the group name');
  assert.match(await createdGroupHeader.textContent(), /1 个任务/,
    'task group header should show task count');
  assert.match(await createdGroupHeader.textContent(), /created by ui_test\.mjs/,
    'task group header should show group description');
  const groupToggle = createdGroupHeader.locator('.task-group-toggle');
  assert.equal(await groupToggle.getAttribute('aria-expanded'), 'true');
  await groupToggle.click();
  assert.equal(await groupToggle.getAttribute('aria-expanded'), 'false');
  assert.equal(await createdRow.isHidden(), true, 'collapsed task group should hide its task rows');
  await groupToggle.click();
  await createdRow.waitFor({ state: 'visible' });

  // Task detail is available to both roles.
  await page.getByRole('button', { name: taskName, exact: true }).click();
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#task-detail-config').textContent(), /ui-e2e-ok/);
  const detailMeta = await page.locator('#task-detail-meta').textContent();
  assert.match(detailMeta, /告警: 开启/);
  assert.match(detailMeta, /成功通知: 开启/);
  assert.ok(detailMeta.includes(`任务组: ${taskGroupName}`), 'task detail should display the group name');
  await mkdir(screenshotDir, { recursive: true });
  await page.screenshot({ path: `${screenshotDir}/task-detail.png`, fullPage: true });
  await page.click('#task-detail-close');
  await page.locator('#task-detail').waitFor({ state: 'hidden' });

  // Edit the task; a description-only edit must keep the interval schedule and group.
  const originalNextRun = task.next_run_at;
  let row = await taskRow(taskName);
  await row.getByRole('button', { name: '编辑', exact: true }).click();
  await page.locator('#task-form-panel').waitFor({ state: 'visible' });
  assert.equal(await page.inputValue('#task-name'), taskName);
  assert.equal(await page.locator('#task-alert-enabled').isChecked(), true,
    'edit task form should reflect enabled alerts');
  assert.equal(await page.locator('#task-alert-on-success').isChecked(), true,
    'edit task form should reflect success notifications');
  assert.equal(await page.inputValue('#task-group-select'), group.id,
    'edit task form should preselect the current group');
  await page.selectOption('#task-group-select', group.id);
  await page.fill('#task-description', 'edited by ui_test.mjs');
  await page.uncheck('#task-alert-on-success');
  await page.uncheck('#task-alert-enabled');
  assert.equal(await page.locator('#task-alert-on-success').isDisabled(), true,
    'success notification option should be disabled when alerts are off');
  const patchPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}` && response.request().method() === 'PATCH',
  );
  await page.click('#task-form button[type=submit]');
  const patchResponse = await patchPromise;
  assert.equal(patchResponse.status(), 200, 'task update should return 200');
  const patchRequest = patchResponse.request().postDataJSON();
  assert.equal(patchRequest.group_id, group.id, 'task edit should submit group_id');
  assert.equal(patchRequest.alert_on_success, false, 'task edit should submit alert_on_success');
  const patched = await patchResponse.json();
  assert.equal(patched.next_run_at, originalNextRun, 'editing metadata should not move the schedule');
  assert.equal(patched.alert_enabled, false, 'PATCH should persist alert_enabled=false');
  assert.equal(patched.alert_on_success, false, 'PATCH should persist alert_on_success=false');
  assert.equal(patched.group_id, group.id, 'PATCH should preserve the task group');
  assert.equal(patched.group_name, taskGroupName, 'PATCH response should include group_name');
  await page.locator('#task-form-panel').waitFor({ state: 'hidden' });

  // Reopen task detail and verify the alert switch state.
  row = await taskRow(taskName);
  assert.equal(await row.getAttribute('data-group-id'), group.id,
    'edited task row should stay in its task group');
  await row.getByRole('button', { name: taskName, exact: true }).click();
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#task-detail-meta').textContent(), /告警: 关闭/);
  assert.match(await page.locator('#task-detail-meta').textContent(), /成功通知: 关闭/);
  await page.click('#task-detail-close');
  await page.locator('#task-detail').waitFor({ state: 'hidden' });

  // Filter tasks by group and by ungrouped; the filter options include the group.
  assert.equal(await page.locator(`#tasks-group-filter option[value="${group.id}"]`).count(), 1,
    'task group filter should include the created group');
  let filterResponse = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/tasks/grouped' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('group_id') === group.id;
  });
  await page.selectOption('#tasks-group-filter', group.id);
  assert.equal((await filterResponse).status(), 200, 'group filter load should return 200');
  await taskRow(taskName);
  assert.equal(await page.locator('#tasks-body tr.task-row').count(), 1,
    'group filter should only show the grouped task');
  assert.equal(await page.locator('#tasks-body .task-group-header-row').count(), 1,
    'group filter should show one group header');
  assert.equal((await page.locator('#tasks-body .task-group-name').textContent()).trim(), taskGroupName);
  filterResponse = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/tasks/grouped' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('group_id') === 'none';
  });
  await page.selectOption('#tasks-group-filter', 'none');
  assert.equal((await filterResponse).status(), 200, 'ungrouped filter load should return 200');
  await page.locator('#tasks-body tr.task-row', { hasText: taskName }).waitFor({ state: 'detached' });
  assert.equal(await page.locator('#tasks-body tr.task-row', { hasText: taskName }).count(), 0,
    'grouped task should not appear in ungrouped filter');
  const ungroupedHeader = page.locator('#tasks-body .task-group-header-row[data-task-group-key="none"]');
  await ungroupedHeader.waitFor({ state: 'visible' });
  assert.equal((await ungroupedHeader.locator('.task-group-name').textContent()).trim(), '未分组');
  filterResponse = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/tasks/grouped' &&
      response.request().method() === 'GET' &&
      !url.searchParams.has('group_id');
  });
  await page.selectOption('#tasks-group-filter', '');
  assert.equal((await filterResponse).status(), 200, 'all-tasks filter load should return 200');
  await taskRow(taskName);

  // Rename the group from the management panel; task rows and detail follow.
  await page.click('#task-groups-manage-btn');
  await page.locator('#task-groups-panel').waitFor({ state: 'visible' });
  const editGroupItem = page.locator(`.task-group-item[data-group-id="${group.id}"]`);
  await editGroupItem.waitFor({ state: 'visible' });
  await editGroupItem.locator('.task-group-edit').click();
  assert.equal(await page.inputValue('#task-group-name'), taskGroupName,
    'edit group form should be prefilled with the group name');
  assert.equal(await page.inputValue('#task-group-description'), taskGroupDescription,
    'edit group form should be prefilled with the group description');
  assert.equal(await page.locator('#task-group-edit-cancel').isVisible(), true,
    'cancel edit button should be visible while editing');
  await page.click('#task-group-edit-cancel');
  assert.equal(await page.inputValue('#task-group-name'), '',
    'cancel edit should clear the group form');
  assert.equal(await page.locator('#task-group-edit-cancel').isHidden(), true,
    'cancel edit should return to create mode');
  await editGroupItem.locator('.task-group-edit').click();
  await page.fill('#task-group-name', renamedTaskGroupName);
  const groupPatchPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/task-groups/${group.id}` &&
      response.request().method() === 'PATCH',
  );
  await page.click('#task-group-submit');
  const groupPatchResponse = await groupPatchPromise;
  assert.equal(groupPatchResponse.status(), 200, 'task group update should return 200');
  const groupPatchRequest = groupPatchResponse.request().postDataJSON();
  assert.equal(groupPatchRequest.name, renamedTaskGroupName);
  assert.equal(groupPatchRequest.description, taskGroupDescription);
  const renamedGroup = await groupPatchResponse.json();
  assert.equal(renamedGroup.name, renamedTaskGroupName);
  await page.waitForFunction(({ id, name }) => {
    const item = [...document.querySelectorAll('.task-group-item')]
      .find((node) => node.getAttribute('data-group-id') === id);
    return item && item.textContent.includes(name) && item.textContent.includes('1 个任务');
  }, { id: group.id, name: renamedTaskGroupName });
  await page.waitForFunction(({ id, groupName, taskId }) => {
    const header = [...document.querySelectorAll('#tasks-body .task-group-header-row')]
      .find((node) => node.getAttribute('data-task-group-key') === id);
    const task = [...document.querySelectorAll('#tasks-body tr.task-row')]
      .find((node) => node.getAttribute('data-task-id') === taskId);
    return header && header.querySelector('.task-group-name')?.textContent.trim() === groupName &&
      task && task.getAttribute('data-group-id') === id;
  }, { id: group.id, groupName: renamedTaskGroupName, taskId: task.id });
  assert.equal(await page.inputValue('#task-group-name'), '', 'group form should reset after saving');
  assert.equal(await page.locator('#task-group-edit-cancel').isHidden(), true,
    'cancel edit button should hide after saving');
  row = await taskRow(taskName);
  assert.equal(await row.getAttribute('data-group-id'), group.id,
    'task row should follow the renamed group');
  await row.getByRole('button', { name: taskName, exact: true }).click();
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.ok((await page.locator('#task-detail-meta').textContent()).includes(`任务组: ${renamedTaskGroupName}`),
    'task detail should show the renamed group');
  await page.click('#task-detail-close');
  await page.locator('#task-detail').waitFor({ state: 'hidden' });

  // Select the group filter, then delete that selected group; the filter resets
  // to all groups and tasks reload with the surviving task shown as ungrouped.
  const selectedFilterResponse = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/tasks/grouped' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('group_id') === group.id;
  });
  await page.selectOption('#tasks-group-filter', group.id);
  assert.equal((await selectedFilterResponse).status(), 200,
    'selected group filter load should return 200');
  assert.equal(await page.inputValue('#tasks-group-filter'), group.id,
    'group filter should be selected before deleting the group');

  // Delete the group; the task remains and becomes ungrouped.
  const groupDeletePromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/task-groups/${group.id}` &&
      response.request().method() === 'DELETE',
  );
  const deleteTasksReloadPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/tasks/grouped' &&
      response.request().method() === 'GET' &&
      !url.searchParams.has('group_id');
  });
  const deleteDialogPromise = new Promise((resolve, reject) => {
    page.once('dialog', (dialog) => {
      const message = dialog.message();
      dialog.accept().then(() => resolve(message), reject);
    });
  });
  await page.locator(`.task-group-item[data-group-id="${group.id}"] .task-group-delete`).click();
  const deleteDialogMessage = await deleteDialogPromise;
  assert.match(deleteDialogMessage, /组内 1 个任务将变为未分组，不会删除任务/);
  const groupDeleteResponse = await groupDeletePromise;
  assert.equal(groupDeleteResponse.status(), 204, 'task group deletion should return 204');
  const deletedGroupIndex = createdGroupIDs.indexOf(group.id);
  if (deletedGroupIndex >= 0) createdGroupIDs.splice(deletedGroupIndex, 1);
  const reloadedTasksResponse = await deleteTasksReloadPromise;
  assert.equal(reloadedTasksResponse.status(), 200,
    'tasks should reload after deleting the selected group');
  const reloadedTasks = await reloadedTasksResponse.json();
  const reloadedTask = [
    ...(reloadedTasks.groups || []).flatMap((groupItem) => groupItem.tasks || []),
    ...((reloadedTasks.ungrouped && reloadedTasks.ungrouped.tasks) || []),
  ].find((item) => item.id === task.id);
  assert.ok(reloadedTask, 'reloaded tasks should include the surviving task');
  assert.equal(reloadedTask.group_id, null, 'reloaded surviving task should be ungrouped');
  assert.equal(reloadedTask.group_name, '', 'reloaded ungrouped task should have empty group_name');
  await page.waitForFunction((id) => {
    const item = [...document.querySelectorAll('.task-group-item')]
      .some((node) => node.getAttribute('data-group-id') === id);
    const option = document.querySelector(`#tasks-group-filter option[value="${id}"]`);
    const filter = document.querySelector('#tasks-group-filter');
    return !item && !option && filter && filter.value === '';
  }, group.id);
  assert.equal(await page.inputValue('#tasks-group-filter'), '',
    'deleting the selected group should reset the filter to all groups');
  assert.equal(
    await page.locator('#tasks-group-filter').evaluate((select) =>
      select.selectedOptions[0]?.textContent.trim() ?? ''),
    '全部任务组',
    'deleted group filter should display all task groups',
  );
  await page.waitForFunction(({ name, deletedGroupId }) => {
    const task = [...document.querySelectorAll('#tasks-body tr.task-row')]
      .find((node) => node.textContent.includes(name));
    const deletedHeader = document.querySelector(`#tasks-body .task-group-header-row[data-task-group-key="${deletedGroupId}"]`);
    const ungroupedHeader = document.querySelector('#tasks-body .task-group-header-row[data-task-group-key="none"]');
    return task && task.getAttribute('data-group-id') === 'none' && !deletedHeader && ungroupedHeader;
  }, { name: taskName, deletedGroupId: group.id });
  row = await taskRow(taskName);
  assert.equal(await page.locator('#tasks-body tr.task-row', { hasText: taskName }).count(), 1,
    'deleting a group must keep its tasks');
  await row.getByRole('button', { name: taskName, exact: true }).click();
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.ok((await page.locator('#task-detail-meta').textContent()).includes('任务组: 未分组'),
    'task detail should show ungrouped after group deletion');
  await page.click('#task-detail-close');
  await page.locator('#task-detail').waitFor({ state: 'hidden' });
  await page.click('#task-groups-close');
  await page.locator('#task-groups-panel').waitFor({ state: 'hidden' });

  // External API task group changes are picked up by grouped task polling.
  const polledGroupName = `ui-poll-group-${suffix}`;
  const polledGroupCreate = await api('POST', '/api/v1/task-groups', { name: polledGroupName });
  assert.equal(polledGroupCreate.status, 201, 'polled task group creation should return 201');
  const polledGroup = polledGroupCreate.data;
  createdGroupIDs.push(polledGroup.id);
  await page.waitForFunction(({ id, name }) => {
    const header = document.querySelector(`#tasks-body .task-group-header-row[data-task-group-key="${id}"]`);
    return header && header.querySelector('.task-group-name')?.textContent.trim() === name;
  }, { id: polledGroup.id, name: polledGroupName }, { timeout: 25000 });

  // Pause and resume through the UI.
  row = await taskRow(taskName);
  let actionPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}/pause`,
  );
  await row.getByRole('button', { name: '暂停', exact: true }).click();
  assert.equal((await actionPromise).status(), 200);
  await page.locator('#tasks-body tr.task-row', { hasText: taskName }).locator('.badge.paused').waitFor();

  row = await taskRow(taskName);
  actionPromise = page.waitForResponse(
    (response) => response.url() === `${base}/api/v1/tasks/${task.id}/resume`,
  );
  await row.getByRole('button', { name: '恢复', exact: true }).click();
  assert.equal((await actionPromise).status(), 200);
  await page.locator('#tasks-body tr.task-row', { hasText: taskName }).locator('.badge.active').waitFor();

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
  assert.deepEqual(runHeaders, ['时间', '任务', '状态', '通知', '触发', '尝试', '耗时', '操作'],
    `runs table should include the notification column`);
  await page.click('#refresh-runs-btn');
  const runRow = page.locator('#runs-body tr', { hasText: taskName }).first();
  await runRow.waitFor({ state: 'visible' });
  assert.equal((await runRow.locator('.badge.succeeded').textContent()).trim(), '成功',
    'run status should use a Chinese label');
  assert.equal((await runRow.locator('td').nth(4).textContent()).trim(), '手动',
    'run trigger should use a Chinese label');
  assert.equal((await runRow.locator('.run-id-copy').textContent()).trim(), `#${run.run_id.slice(0, 8)}`,
    'run row should show a short run id');
  await runRow.getByRole('button', { name: '日志', exact: true }).click();
  await page.locator('#run-detail').waitFor({ state: 'visible' });
  await page.waitForFunction(
    () => (document.querySelector('#run-log')?.textContent || '').includes('ui-e2e-ok'),
    null,
    { timeout: 10000 },
  );
  const firstRunMeta = await page.locator('#run-detail-meta').textContent();
  assert.match(firstRunMeta, new RegExp(`Run ID: ${run.run_id}`), 'run detail should show the full run id');
  assert.match(firstRunMeta, /状态: 成功/);
  assert.match(firstRunMeta, /触发: 手动/);
  assert.match(await page.locator('#run-result-detail').textContent(), /退出码: 0/,
    'run detail should show the execution result block');
  await page.fill('#run-log-search', 'ui-e2e-ok');
  assert.match(await page.locator('#run-log-match-count').textContent(), /^\d+ \/ \d+$/,
    'log search should report match count');
  assert.ok(await page.locator('#run-log mark').count() >= 1, 'log search should highlight matches');
  await page.fill('#run-log-search', '');
  await page.uncheck('#run-log-wrap');
  assert.equal(await page.locator('#run-log').evaluate((node) => node.classList.contains('nowrap')), true,
    'disabling auto wrap should switch log to no-wrap mode');
  await page.check('#run-log-wrap');
  const logTailPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === `/api/v1/runs/${run.run_id}/log` &&
      url.searchParams.get('tail_lines') === '200';
  });
  await page.selectOption('#run-log-lines', '200');
  assert.equal((await logTailPromise).status(), 200, 'changing log tail size should reload the log');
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
  const settledAlertRun = await waitForRunAlertStatus(alertTrigger.data.run_id, 'disabled');
  assert.equal(settledAlertRun.alert_status, 'disabled',
    `alert test run alert_status should be disabled, got ${settledAlertRun.alert_status}`);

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
  await alertRunRow.locator('.badge.alert-disabled', { hasText: '通知关闭' }).waitFor();
  assert.match(await alertRunRow.textContent(), /通知关闭/, 'notification-disabled run row should show 通知关闭');
  assert.equal(await alertRunRow.locator('.badge.alert-disabled').getAttribute('title'), '失败告警：通知关闭',
    'notification badge should include notification type in title');
  assert.equal((await alertRunRow.locator('.badge.failed').textContent()).trim(), '失败');
  assert.equal((await alertRunRow.locator('td').nth(4).textContent()).trim(), '手动');
  assert.equal((await alertRunRow.locator('.run-id-copy').textContent()).trim(), `#${alertRun.id.slice(0, 8)}`);
  assert.equal(await alertRunRow.getByRole('button', { name: '再次运行', exact: true }).count(), 1,
    'run row should provide a rerun action');
  const errorNote = alertRunRow.locator('.run-note');
  assert.equal((await errorNote.textContent()).trim(), alertRun.error, 'run row should show an error summary');
  assert.equal(await errorNote.getAttribute('title'), alertRun.error);

  await page.waitForFunction(() => document.querySelector('#run-summary-total')?.textContent === '2');
  assert.equal((await page.locator('#run-summary-running').textContent()).trim(), '0');
  assert.equal((await page.locator('#run-summary-succeeded').textContent()).trim(), '1');
  assert.equal((await page.locator('#run-summary-failed').textContent()).trim(), '1');
  assert.equal((await page.locator('#run-summary-alert-abnormal').textContent()).trim(), '0');

  // Clicking the row opens details; the task name navigates back to the task page.
  await alertRunRow.locator('td').first().click();
  await page.waitForFunction((id) => {
    const meta = document.querySelector('#run-detail-meta')?.textContent || '';
    return meta.includes(`Run ID: ${id}`) && meta.includes('通知类型: 失败告警');
  }, alertRun.id);
  await page.locator('#run-alert-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#run-alert-list').textContent(), /任务未开启通知/,
    'run notification detail should explain notifications are disabled');
  assert.match(await page.locator('#run-detail-meta').textContent(), /通知: 通知关闭/);
  await page.click('#run-copy-id-btn');
  await page.waitForFunction(() => {
    const toast = document.querySelector('#toast');
    return toast && !toast.hidden && toast.textContent.includes('已复制 Run ID');
  });
  assert.equal(await page.evaluate(() => navigator.clipboard.readText()), alertRun.id,
    'copy run id button should copy the full run id');
  await page.locator('#run-detail-meta .name-link').click();
  await page.locator('#view-tasks').waitFor({ state: 'visible' });
  await page.locator('#task-detail').waitFor({ state: 'visible' });
  assert.equal((await page.locator('#task-detail-title').textContent()).trim(), alertTaskName,
    'task name in run detail should open the task detail');
  await page.click('#tab-runs');
  await page.locator('#view-runs').waitFor({ state: 'visible' });

  // Quick status views, filters, summary and auto-refresh controls.
  let runsPromise = waitForRunsList({ status: 'failed,timed_out' });
  await page.click('[data-runs-quick="failed"]');
  assert.equal((await runsPromise).status(), 200, 'failed quick view should load');
  assert.equal(await page.inputValue('#runs-status-filter'), 'failed,timed_out');
  assert.equal(await page.locator('[data-runs-quick="failed"]').getAttribute('aria-pressed'), 'true');
  await page.waitForFunction((name) => {
    const rows = [...document.querySelectorAll('#runs-body tr')];
    return rows.length === 1 && rows[0].textContent.includes(name);
  }, alertTaskName);

  runsPromise = waitForRunsList({ status: 'queued,running' });
  await page.click('[data-runs-quick="running"]');
  assert.equal((await runsPromise).status(), 200);
  await page.locator('#runs-empty').waitFor({ state: 'visible' });
  assert.equal((await page.locator('#runs-empty-text').textContent()).trim(), '当前筛选条件下没有运行记录。');
  assert.equal(await page.locator('#runs-clear-filters').isVisible(), true);

  runsPromise = waitForRunsList({ status: null, alert_status: null, trigger: null, from: null, page_size: '20' });
  await page.click('#runs-clear-filters');
  assert.equal((await runsPromise).status(), 200);
  await page.locator('#runs-empty').waitFor({ state: 'hidden' });
  assert.equal(await page.locator('#runs-body tr').count(), 2);
  assert.equal(await page.locator('[data-runs-quick="all"]').getAttribute('aria-pressed'), 'true');

  runsPromise = waitForRunsList({ alert_status: 'failed,partial,dropped', status: null });
  await page.click('[data-runs-quick="alert_abnormal"]');
  assert.equal((await runsPromise).status(), 200);
  assert.equal(await page.inputValue('#runs-alert-status-filter'), 'failed,partial,dropped');
  await page.locator('#runs-empty').waitFor({ state: 'visible' });

  runsPromise = waitForRunsList({ alert_status: null, status: null, trigger: null, from: null, page_size: '20' });
  await page.click('#runs-reset-filters');
  assert.equal((await runsPromise).status(), 200);
  await page.waitForFunction(() => document.querySelectorAll('#runs-body tr').length === 2);
  assert.equal(await page.inputValue('#runs-alert-status-filter'), '');

  runsPromise = waitForRunsList({ trigger: 'manual' });
  await page.selectOption('#runs-trigger-filter', 'manual');
  assert.equal((await runsPromise).status(), 200);
  await page.waitForFunction(() => document.querySelectorAll('#runs-body tr').length === 2);
  runsPromise = waitForRunsList({ trigger: null, page_size: '20' });
  await page.click('#runs-reset-filters');
  await runsPromise;

  runsPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/runs' && response.request().method() === 'GET' &&
      !url.searchParams.has('trigger') && url.searchParams.has('from');
  });
  await page.selectOption('#runs-range-filter', '1h');
  assert.equal((await runsPromise).status(), 200);
  runsPromise = waitForRunsList({ from: null, page_size: '20' });
  await page.selectOption('#runs-range-filter', 'custom');
  assert.equal((await runsPromise).status(), 200);
  await page.locator('#runs-custom-range').waitFor({ state: 'visible' });
  runsPromise = waitForRunsList({ from: null, page_size: '20' });
  await page.click('#runs-reset-filters');
  await runsPromise;
  await page.locator('#runs-custom-range').waitFor({ state: 'hidden' });

  runsPromise = waitForRunsList({ page_size: '50' });
  await page.selectOption('#runs-page-size-filter', '50');
  assert.equal((await runsPromise).status(), 200);
  assert.match((await page.locator('#runs-page-label').textContent()).trim(), /^1 \/ /);
  runsPromise = waitForRunsList({ page_size: '20' });
  await page.click('#runs-reset-filters');
  await runsPromise;

  await page.click('#runs-auto-refresh-toggle');
  assert.equal((await page.locator('#runs-auto-refresh-toggle').textContent()).trim(), '继续自动刷新');
  assert.equal(await page.locator('#runs-auto-refresh-toggle').getAttribute('aria-pressed'), 'false');
  assert.match(await page.locator('#runs-last-refresh').textContent(), /自动刷新已暂停/);
  runsPromise = waitForRunsList({ page_size: '20' });
  await page.click('#runs-auto-refresh-toggle');
  assert.equal((await page.locator('#runs-auto-refresh-toggle').textContent()).trim(), '暂停自动刷新');
  assert.equal(await page.locator('#runs-auto-refresh-toggle').getAttribute('aria-pressed'), 'true');
  await runsPromise;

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

  // Keep a group assigned to the task so operator sessions can see group info.
  const operatorGroupName = `ui-op-group-${suffix}`;
  const operatorGroupCreate = await api('POST', '/api/v1/task-groups', {
    name: operatorGroupName,
    description: 'operator visibility group',
  });
  assert.equal(operatorGroupCreate.status, 201, 'operator visibility group creation should return 201');
  const operatorGroup = operatorGroupCreate.data;
  createdGroupIDs.push(operatorGroup.id);
  const operatorTaskAssign = await api('PATCH', `/api/v1/tasks/${task.id}`, { group_id: operatorGroup.id });
  assert.equal(operatorTaskAssign.status, 200, 'assigning task group for operator check should return 200');
  assert.equal(operatorTaskAssign.data.group_id, operatorGroup.id);
  assert.equal(operatorTaskAssign.data.group_name, operatorGroupName);

  // Failure task pool: final failures enter the pool and support actions.
  // Let the rate-limit token bucket recover after the preceding filter burst.
  await new Promise((resolve) => setTimeout(resolve, 1200));
  const failureTaskName = `ui-failure-${suffix}`;
  const failureTaskCreate = await api('POST', '/api/v1/tasks', {
    name: failureTaskName,
    type: 'shell',
    schedule: { kind: 'interval', interval_seconds: 3600 },
    config: { command: 'echo ui-failure-test >&2; exit 1' },
    alert_enabled: false,
  });
  const failureTask = failureTaskCreate.data;
  createdTaskIDs.push(failureTask.id);
  const failureTrigger = await api('POST', `/api/v1/tasks/${failureTask.id}/run`);
  const failureRun = await waitForRun(failureTrigger.data.run_id);
  assert.equal(failureRun.status, 'failed', `failure pool test run should fail, got ${failureRun.status}`);
  const poolLookup = await api('GET', `/api/v1/failure-pool?task_id=${failureTask.id}`);
  assert.equal(poolLookup.data.total, 1, 'failed task should enter the failure pool');
  const failureItem = poolLookup.data.items[0];
  assert.equal(failureItem.state, 'open');
  assert.equal(failureItem.failure_count, 1);
  assert.equal(failureItem.error_summary, failureRun.error);

  assert.equal(await page.locator('#tab-failures').isVisible(), true,
    'admin should see the failure pool tab');
  const failurePoolLoadPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/failure-pool' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('state') === 'open' &&
      !url.searchParams.has('group_id');
  });
  await page.click('#tab-failures');
  await page.locator('#view-failures').waitFor({ state: 'visible' });
  assert.equal((await failurePoolLoadPromise).status(), 200, 'failure pool load should return 200');
  let failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
  await failureRow.waitFor({ state: 'visible' });
  const failureRowText = await failureRow.textContent();
  assert.ok(failureRowText.includes(failureTaskName), 'failure row should show task name');
  assert.ok(failureRowText.includes(failureRun.error), 'failure row should show error summary');
  assert.match(failureRowText, /待处理/);
  assert.match(failureRowText, /1 次/);
  const openPoolSummary = await api('GET', '/api/v1/failure-pool?state=open&page_size=1');
  await page.waitForFunction((count) => {
    const badge = document.querySelector('#failure-pool-badge');
    return badge && !badge.hidden && badge.textContent === String(count);
  }, openPoolSummary.data.total, { timeout: 10000 });

  const failureRunDetailPromise = page.waitForResponse((response) =>
    response.url() === `${base}/api/v1/runs/${failureRun.id}` &&
    response.request().method() === 'GET');
  await failureRow.getByRole('button', { name: '运行详情', exact: true }).click();
  assert.equal((await failureRunDetailPromise).status(), 200, 'failure row run detail should load');
  await page.locator('#view-runs').waitFor({ state: 'visible' });
  await page.locator('#run-detail').waitFor({ state: 'visible' });
  assert.match(await page.locator('#run-detail-meta').textContent(),
    new RegExp(`Run ID: ${failureRun.id}`), 'failure row should open run detail');
  await page.click('#tab-failures');
  await page.locator('#view-failures').waitFor({ state: 'visible' });
  failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
  await failureRow.waitFor({ state: 'visible' });

  let failureActionPromise = page.waitForResponse((response) =>
    response.url() === `${base}/api/v1/failure-pool/${failureItem.id}/ignore` &&
    response.request().method() === 'POST');
  await failureRow.getByRole('button', { name: '忽略', exact: true }).click();
  assert.equal((await failureActionPromise).status(), 200, 'ignore action should return 200');
  await failureRow.waitFor({ state: 'detached' });

  let failureListPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/failure-pool' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('state') === 'ignored';
  });
  await page.selectOption('#failure-pool-state-filter', 'ignored');
  assert.equal((await failureListPromise).status(), 200, 'ignored filter should load');
  failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
  await failureRow.waitFor({ state: 'visible' });
  assert.match(await failureRow.textContent(), /已忽略/);

  failureActionPromise = page.waitForResponse((response) =>
    response.url() === `${base}/api/v1/failure-pool/${failureItem.id}/restore` &&
    response.request().method() === 'POST');
  await failureRow.getByRole('button', { name: '恢复监控', exact: true }).click();
  assert.equal((await failureActionPromise).status(), 200, 'restore action should return 200');
  await failureRow.waitFor({ state: 'detached' });

  failureListPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/failure-pool' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('state') === 'open';
  });
  await page.selectOption('#failure-pool-state-filter', 'open');
  assert.equal((await failureListPromise).status(), 200, 'open filter should load');
  failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
  await failureRow.waitFor({ state: 'visible' });

  failureActionPromise = page.waitForResponse((response) =>
    response.url() === `${base}/api/v1/failure-pool/${failureItem.id}/handle` &&
    response.request().method() === 'POST');
  await failureRow.getByRole('button', { name: '已处理', exact: true }).click();
  assert.equal((await failureActionPromise).status(), 200, 'handle action should return 200');
  await failureRow.waitFor({ state: 'detached' });

  failureListPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/failure-pool' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('state') === 'handled';
  });
  await page.selectOption('#failure-pool-state-filter', 'handled');
  assert.equal((await failureListPromise).status(), 200, 'handled filter should load');
  failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
  await failureRow.waitFor({ state: 'visible' });
  assert.match(await failureRow.textContent(), /已处理/);

  failureActionPromise = page.waitForResponse((response) =>
    response.url() === `${base}/api/v1/failure-pool/${failureItem.id}/restore` &&
    response.request().method() === 'POST');
  await failureRow.getByRole('button', { name: '恢复监控', exact: true }).click();
  assert.equal((await failureActionPromise).status(), 200, 'restore from handled should return 200');
  await failureRow.waitFor({ state: 'detached' });
  failureListPromise = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === '/api/v1/failure-pool' &&
      response.request().method() === 'GET' &&
      url.searchParams.get('state') === 'open';
  });
  await page.selectOption('#failure-pool-state-filter', 'open');
  await failureListPromise;
  await page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`).waitFor({ state: 'visible' });

  // Deep link /ui/?view=failures opens the failure pool after restoring session,
  // including after a transient rate-limit response on the session probe.
  let failSessionOnce = true;
  await page.route(`${base}/api/v1/session`, async (route) => {
    if (route.request().method() === 'GET' && failSessionOnce) {
      failSessionOnce = false;
      await route.fulfill({
        status: 429,
        contentType: 'application/json',
        body: JSON.stringify({ error: { code: 'rate_limited', message: 'too many requests' } }),
      });
      return;
    }
    await route.continue();
  });
  await page.goto(`${base}/ui/?view=failures`);
  await page.locator('#app').waitFor({ state: 'visible' });
  await page.unroute(`${base}/api/v1/session`);
  await page.locator('#view-failures').waitFor({ state: 'visible' });
  assert.equal(await page.locator('#tab-failures').getAttribute('aria-selected'), 'true',
    'deep link should activate the failure pool tab');
  failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
  await failureRow.waitFor({ state: 'visible' });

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
  assert.equal(await page.locator('#run-result-detail').isHidden(), true, 'logout must hide run result detail');
  assert.equal((await page.locator('#run-result-list').textContent()).trim(), '', 'logout must clear run result list');
  assert.equal(await page.inputValue('#run-log-search'), '', 'logout must clear run log search');
  assert.equal((await page.locator('#run-summary-total').textContent()).trim(), '—',
    'logout must clear run summary');
  assert.equal((await page.locator('#runs-last-refresh').textContent()).trim(), '',
    'logout must clear last refresh label');
  assert.equal((await page.locator('#task-groups-list').textContent()).trim(), '', 'logout must clear task groups list');
  assert.equal(await page.locator('#tasks-group-filter option').count(), 0,
    'logout must clear task group filter options');
  assert.equal(await page.locator('#task-groups-panel').isHidden(), true, 'logout must hide task group panel');
  assert.equal((await page.locator('#failure-pool-body').textContent()).trim(), '',
    'logout must clear failure pool rows');
  assert.equal(await page.locator('#failure-pool-badge').isHidden(), true,
    'logout must hide failure pool badge');

  // Operator sessions can view and trigger, but not create/edit/delete.
  if (operatorPassword) {
    await login(operatorUsername, operatorPassword);
    assert.equal((await page.locator('#role-label').textContent()).trim(), 'operator');
    assert.equal(await page.locator('#new-task-btn').isHidden(), true, 'operator must not see the create button');
    assert.equal(await page.locator('#task-groups-manage-btn').isHidden(), true,
      'operator must not see the task group management button');
    assert.equal(await page.locator('#task-groups-panel').isHidden(), true,
      'operator must not see the task group management panel');
    assert.equal(await page.locator('#tab-alerts').isHidden(), true, 'operator must not see alert settings tab');
    assert.equal(await page.locator('#tasks-group-filter').isVisible(), true,
      'operator should see the task group filter');
    assert.equal(await page.locator('#tasks-group-filter').isEnabled(), true,
      'operator should be able to use the task group filter');
    const operatorRow = await taskRow(taskName);
    assert.equal(await operatorRow.getAttribute('data-group-id'), operatorGroup.id,
      'operator should see the task in its task group');
    assert.equal(await operatorRow.getByRole('button', { name: '编辑', exact: true }).count(), 0);
    assert.equal(await operatorRow.getByRole('button', { name: '删除', exact: true }).count(), 0);
    const operatorGroupHeader = page.locator(
      `#tasks-body .task-group-header-row[data-task-group-key="${operatorGroup.id}"]`);
    await operatorGroupHeader.waitFor({ state: 'visible' });
    assert.equal((await operatorGroupHeader.locator('.task-group-name').textContent()).trim(), operatorGroupName,
      'operator should see the task group header');
    const operatorFilterOptions = await page.locator('#tasks-group-filter option').evaluateAll((options) =>
      options.map((option) => ({ value: option.value, label: option.textContent.trim() })));
    assert.ok(
      operatorFilterOptions.some((option) => option.value === operatorGroup.id && option.label === operatorGroupName),
      'operator should see task groups in the filter',
    );
    const operatorFilterPromise = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.pathname === '/api/v1/tasks/grouped' &&
        response.request().method() === 'GET' &&
        url.searchParams.get('group_id') === operatorGroup.id;
    });
    await page.selectOption('#tasks-group-filter', operatorGroup.id);
    assert.equal((await operatorFilterPromise).status(), 200, 'operator group filter should return 200');
    const filteredOperatorRow = await taskRow(taskName);
    await filteredOperatorRow.getByRole('button', { name: taskName, exact: true }).click();
    await page.locator('#task-detail').waitFor({ state: 'visible' });
    assert.ok((await page.locator('#task-detail-meta').textContent()).includes(`任务组: ${operatorGroupName}`),
      'operator should see the task group in task detail');
    await page.click('#task-detail-close');
    await page.locator('#task-detail').waitFor({ state: 'hidden' });

    assert.equal(await page.locator('#tab-failures').isVisible(), true,
      'operator should see the failure pool tab');
    const operatorFailureLoad = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.pathname === '/api/v1/failure-pool' &&
        response.request().method() === 'GET' &&
        url.searchParams.get('state') === 'open';
    });
    await page.click('#tab-failures');
    await page.locator('#view-failures').waitFor({ state: 'visible' });
    assert.equal((await operatorFailureLoad).status(), 200, 'operator failure pool load should return 200');
    failureRow = page.locator(`#failure-pool-body tr[data-failure-id="${failureItem.id}"]`);
    await failureRow.waitFor({ state: 'visible' });
    assert.match(await failureRow.textContent(), /待处理/);
    const operatorIgnorePromise = page.waitForResponse((response) =>
      response.url() === `${base}/api/v1/failure-pool/${failureItem.id}/ignore` &&
      response.request().method() === 'POST');
    await failureRow.getByRole('button', { name: '忽略', exact: true }).click();
    assert.equal((await operatorIgnorePromise).status(), 200, 'operator ignore action should return 200');
    await failureRow.waitFor({ state: 'detached' });
  }

  // Deleting the test task removes it from the failure pool.
  const failureTaskCleanup = await api('DELETE', `/api/v1/tasks/${failureTask.id}`);
  assert.equal(failureTaskCleanup.status, 204, 'failure task cleanup should return 204');
  const failureTaskCleanupIndex = createdTaskIDs.indexOf(failureTask.id);
  if (failureTaskCleanupIndex >= 0) createdTaskIDs.splice(failureTaskCleanupIndex, 1);
  const failurePoolAfterCleanup = await api('GET',
    `/api/v1/failure-pool?task_id=${failureTask.id}&state=open,ignored,handled,resolved`);
  assert.equal(failurePoolAfterCleanup.data.total, 0,
    'deleted task should disappear from the failure pool');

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
  for (const groupID of createdGroupIDs) {
    await api('DELETE', `/api/v1/task-groups/${groupID}`).catch(() => {});
  }
  await context.close();
  await browser.close();
  mockNotifyHub.closeAllConnections?.();
  await new Promise((resolve) => mockNotifyHub.close(() => resolve()));
}
