(() => {
  'use strict';

  const API = '/api/v1';
  const PAGE_SIZE = 20;
  const POLL_MS = 5000;
  const TASKS_POLL_MS = 15000;
  const FAILURES_POLL_MS = 30000;

  const state = {
    csrf: '',
    role: '',
    username: '',
    mustChangePassword: false,
    passwordMode: '',
    tasks: [],
    taskGroups: [],
    taskGroupsLoaded: false,
    taskGroupsSignature: '',
    tasksRenderSignature: '',
    lastTasksPollAt: 0,
    taskOptions: [],
    tasksGroup: '',
    tasksRequestId: 0,
    collapsedTaskGroups: new Set(),
    editingGroupId: null,
    runsPage: 1,
    runsTotal: 0,
    runsTask: '',
    runsStatus: '',
    runsAlertStatus: '',
    runsTrigger: '',
    runsRange: '',
    runsFrom: '',
    runsTo: '',
    runsPageSize: PAGE_SIZE,
    runsAutoRefreshPaused: false,
    runsLoaded: false,
    runsRequestId: 0,
    runSummaryRequestId: 0,
    failurePool: [],
    failurePoolState: 'open',
    failurePoolGroup: '',
    failurePoolPage: 1,
    failurePoolTotal: 0,
    failurePoolOpenTotal: 0,
    failurePoolRequestId: 0,
    failurePoolLoaded: false,
    failurePoolLoading: false,
    lastFailurePoolPollAt: 0,
    lastFailurePoolBadgeAt: 0,
    failurePoolBadgeRequestId: 0,
    checkins: [],
    expandedCheckins: new Set(),
    checkinsLoaded: false,
    checkinsLoading: false,
    currentView: 'tasks',
    editingTaskId: null,
    detailTask: null,
    currentRun: null,
    runRequestId: 0,
    runRefreshInFlight: false,
    runLogRunId: '',
    runLogLoaded: false,
    runLogText: '',
    runLogLines: 500,
    runLogSearch: '',
    runLogMatchIndex: 0,
    runLogMatchCount: 0,
    runLogWrap: true,
    pollHandle: null,
    loading: false,
    alertChannelOptions: [],
    alertHasSavedKey: false,
    alertSavedURL: '',
    alertSettingsRequestId: 0,
    alertChannelsRequestId: 0,
  };

  const $ = (id) => document.getElementById(id);

  const DEFAULT_CONFIG = {
    shell: { command: 'echo hello' },
    http: { method: 'GET', url: 'https://example.com/' },
  };

  function el(tag, className, text) {
    const node = document.createElement(tag);
    if (className) node.className = className;
    if (text !== undefined && text !== null) node.textContent = String(text);
    return node;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function fmtDate(value) {
    if (!value) return '—';
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return value;
    return d.toLocaleString();
  }

  function fmtDuration(ms) {
    if (ms === undefined || ms === null) return '—';
    if (ms < 1000) return `${ms} ms`;
    if (ms < 60000) return `${(ms / 1000).toFixed(1)} s`;
    return `${Math.floor(ms / 60000)}m ${Math.round((ms % 60000) / 1000)}s`;
  }

  function fmtBytes(bytes) {
    if (bytes === undefined || bytes === null) return '—';
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
    return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
  }

  const RUN_STATUS_LABELS = {
    queued: '排队中',
    running: '运行中',
    succeeded: '成功',
    failed: '失败',
    timed_out: '超时',
    canceled: '已取消',
    skipped: '已跳过',
    interrupted: '已中断',
  };

  const TRIGGER_LABELS = {
    schedule: '定时',
    manual: '手动',
    retry: '重试',
  };

  const REASON_LABELS = {
    queue_full: '队列已满',
    task_disabled: '任务已停用',
    misfire: '错过触发',
    manual_cancel: '手动取消',
    shutdown: '进程关闭',
    process_restart: '进程重启',
    timeout: '执行超时',
    log_write_failed: '日志写入失败',
  };

  function runStatusLabel(status) {
    return RUN_STATUS_LABELS[status] || String(status || '未知');
  }

  function triggerLabel(trigger) {
    return TRIGGER_LABELS[trigger] || String(trigger || '—');
  }

  function reasonLabel(reason) {
    return REASON_LABELS[reason] || String(reason || '—');
  }

  const ALERT_STATUS_LABELS = {
    '': '—',
    disabled: '通知关闭',
    unconfigured: '未配置通知',
    pending: '发送中',
    sent: '已发送',
    partial: '部分失败',
    failed: '发送失败',
    dropped: '队列已满丢弃',
  };

  const ALERT_DELIVERY_STATUS_LABELS = {
    success: '已发送',
    failed: '发送失败',
    dropped: '已丢弃',
  };

  const ALERT_SUMMARY_NOTES = {
    disabled: '任务未开启通知',
    unconfigured: '未配置通知目标',
    pending: '等待投递',
    dropped: '队列已满被丢弃',
    failed: '无目标投递明细',
  };

  const FAILURE_STATE_LABELS = {
    open: '待处理',
    ignored: '已忽略',
    handled: '已处理',
    resolved: '已恢复',
  };

  function failureStateLabel(state) {
    return FAILURE_STATE_LABELS[state] || String(state || '未知');
  }

  function notificationTypeLabel(run) {
    if (!run || !run.alert_status) return '';
    if (run.status === 'succeeded') return '成功通知';
    if (run.status === 'failed' || run.status === 'timed_out') return '失败告警';
    if (run.status === 'interrupted') return '中断告警';
    return '通知';
  }

  function alertStatusLabel(status) {
    const key = status || '';
    return ALERT_STATUS_LABELS[key] || String(status);
  }

  function alertDeliveryStatusLabel(status) {
    return ALERT_DELIVERY_STATUS_LABELS[status] || String(status || '—');
  }

  function alertStatusBadge(status, run) {
    if (!status) {
      const dash = el('span', 'muted', '—');
      dash.title = '无通知事件';
      return dash;
    }
    const safe = String(status).replace(/[^a-z_]/g, '');
    const badge = el('span', `badge alert-${safe}`, alertStatusLabel(status));
    const type = notificationTypeLabel(run);
    badge.title = type ? `${type}：${alertStatusLabel(status)}` : alertStatusLabel(status);
    return badge;
  }

  function alertSummaryNote(status) {
    return ALERT_SUMMARY_NOTES[status] || alertStatusLabel(status);
  }

  function statusBadge(status) {
    const safe = String(status || 'unknown').replace(/[^a-z_]/g, '');
    const badge = el('span', `badge ${safe}`, runStatusLabel(status));
    if (status) badge.title = String(status);
    return badge;
  }

  function metaItem(label, value) {
    const item = el('span');
    item.appendChild(el('strong', '', `${label}: `));
    item.appendChild(document.createTextNode(value));
    return item;
  }

  async function copyText(text) {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return;
    }
    const area = document.createElement('textarea');
    area.value = text;
    area.setAttribute('readonly', '');
    area.style.position = 'fixed';
    area.style.opacity = '0';
    document.body.appendChild(area);
    area.select();
    let ok = false;
    try {
      ok = document.execCommand('copy');
    } finally {
      document.body.removeChild(area);
    }
    if (!ok) throw new Error('浏览器不支持剪贴板复制');
  }

  function taskState(task) {
    if (task.paused) return 'paused';
    if (task.enabled) return 'active';
    return 'disabled';
  }

  function scheduleText(schedule) {
    if (!schedule) return '—';
    if (schedule.kind === 'cron') return `cron ${schedule.cron}`;
    if (schedule.kind === 'interval') return `每 ${schedule.interval_seconds}s`;
    if (schedule.kind === 'once') return `once ${fmtDate(schedule.run_at)}`;
    return schedule.kind;
  }

  function setLoginError(message) {
    const node = $('login-error');
    node.textContent = message || '';
    node.hidden = !message;
  }

  function toast(message, isError) {
    const node = $('toast');
    node.textContent = message;
    node.className = isError ? 'toast error' : 'toast';
    node.hidden = false;
    window.clearTimeout(toast.timer);
    toast.timer = window.setTimeout(() => { node.hidden = true; }, 3500);
  }

  function stopPolling() {
    if (state.pollHandle) {
      window.clearInterval(state.pollHandle);
      state.pollHandle = null;
    }
  }

  function startPolling() {
    stopPolling();
    state.pollHandle = window.setInterval(() => {
      if (document.hidden || state.loading) return;
      const now = Date.now();
      if (now - state.lastFailurePoolBadgeAt >= FAILURES_POLL_MS) {
        state.lastFailurePoolBadgeAt = now;
        loadFailurePoolBadge().catch((err) => {
          if (err.message !== 'unauthorized') console.error(err);
        });
      }
      if (state.currentView === 'checkins' || state.currentView === 'alerts') return;
      if (state.currentView === 'failures') {
        if (state.failurePoolLoading) return;
        if (now - state.lastFailurePoolPollAt < FAILURES_POLL_MS) return;
        loadFailurePool().catch((err) => {
          if (err.message !== 'unauthorized') console.error(err);
        });
        return;
      }
      if (state.currentView === 'runs') {
        if (state.runsAutoRefreshPaused) return;
        loadRuns().catch((err) => {
          if (err.message !== 'unauthorized') console.error(err);
        });
        refreshCurrentRunIfActive().catch((err) => {
          if (err.message !== 'unauthorized') console.error(err);
        });
        return;
      }
      if (now - state.lastTasksPollAt < TASKS_POLL_MS) return;
      state.lastTasksPollAt = now;
      loadTasks().catch((err) => {
        if (err.message !== 'unauthorized') console.error(err);
      });
    }, POLL_MS);
  }

  function showLogin(message) {
    stopPolling();
    state.csrf = '';
    state.role = '';
    state.username = '';
    state.mustChangePassword = false;
    state.passwordMode = '';
    state.currentRun = null;
    state.editingTaskId = null;
    state.detailTask = null;
    state.tasks = [];
    state.taskGroups = [];
    state.taskGroupsLoaded = false;
    state.taskGroupsSignature = '';
    state.tasksRenderSignature = '';
    state.lastTasksPollAt = 0;
    state.tasksGroup = '';
    state.editingGroupId = null;
    state.taskOptions = [];
    state.tasksRequestId += 1;
    state.collapsedTaskGroups = new Set();
    state.runsPage = 1;
    state.runsTotal = 0;
    state.runsTask = '';
    state.runsStatus = '';
    state.runsAlertStatus = '';
    state.runsTrigger = '';
    state.runsRange = '';
    state.runsFrom = '';
    state.runsTo = '';
    state.runsPageSize = PAGE_SIZE;
    state.runsAutoRefreshPaused = false;
    state.runsLoaded = false;
    state.runsRequestId += 1;
    state.runSummaryRequestId += 1;
    state.failurePool = [];
    state.failurePoolState = 'open';
    state.failurePoolGroup = '';
    state.failurePoolPage = 1;
    state.failurePoolTotal = 0;
    state.failurePoolOpenTotal = 0;
    state.failurePoolRequestId += 1;
    state.failurePoolBadgeRequestId += 1;
    state.failurePoolLoaded = false;
    state.failurePoolLoading = false;
    state.lastFailurePoolPollAt = 0;
    state.lastFailurePoolBadgeAt = 0;
    state.runRequestId += 1;
    state.runRefreshInFlight = false;
    state.runLogRunId = '';
    state.runLogLoaded = false;
    state.runLogText = '';
    state.runLogLines = 500;
    state.runLogSearch = '';
    state.runLogMatchIndex = 0;
    state.runLogMatchCount = 0;
    state.runLogWrap = true;
    state.loading = false;
    state.checkins = [];
    state.expandedCheckins = new Set();
    state.checkinsLoaded = false;
    state.checkinsLoading = false;
    clear($('tasks-body'));
    clear($('task-groups-list'));
    clear($('tasks-group-filter'));
    clear($('task-group-select'));
    clear($('runs-body'));
    clear($('failure-pool-body'));
    clear($('checkins-list'));
    $('failure-pool-empty').hidden = true;
    $('failure-pool-error').hidden = true;
    $('failure-pool-error').textContent = '';
    $('failure-pool-page-label').textContent = '';
    $('failure-pool-last-refresh').textContent = '';
    $('failure-pool-badge').hidden = true;
    $('failure-pool-badge').textContent = '';
    $('failure-pool-open-count').hidden = true;
    $('failure-pool-open-count').textContent = '';
    $('failure-pool-state-filter').value = 'open';
    $('failure-pool-prev').disabled = true;
    $('failure-pool-next').disabled = true;
    renderFailureGroupOptions();
    $('task-groups-panel').hidden = true;
    $('task-groups-manage-btn').hidden = true;
    $('task-groups-manage-btn').setAttribute('aria-expanded', 'false');
    $('task-group-form').reset();
    $('task-group-name').value = '';
    $('task-group-description').value = '';
    $('task-group-error').hidden = true;
    $('task-group-error').textContent = '';
    $('task-group-submit').textContent = '添加';
    $('task-group-edit-cancel').hidden = true;
    $('checkins-error').hidden = true;
    $('checkins-error').textContent = '';
    $('checkins-empty').hidden = true;
    $('tasks-empty').hidden = true;
    $('runs-empty').hidden = true;
    $('runs-empty-text').textContent = '没有运行记录。';
    $('runs-clear-filters').hidden = true;
    $('runs-page-label').textContent = '';
    syncRunFilterControls();
    $('runs-last-refresh').textContent = '';
    $('runs-auto-refresh-toggle').textContent = '暂停自动刷新';
    $('runs-auto-refresh-toggle').setAttribute('aria-pressed', 'true');
    clearRunSummary();
    $('task-form-panel').hidden = true;
    $('task-form-error').hidden = true;
    $('task-form-error').textContent = '';
    $('task-detail').hidden = true;
    $('run-detail').hidden = true;
    $('task-detail-title').textContent = '任务详情';
    clear($('task-detail-meta'));
    $('task-detail-config').textContent = '';
    $('run-detail-title').textContent = '运行详情';
    clear($('run-detail-meta'));
    $('run-result-detail').hidden = true;
    clear($('run-result-list'));
    $('run-log').textContent = '';
    $('run-log').classList.remove('nowrap');
    $('run-log-search').value = '';
    $('run-log-match-count').textContent = '';
    $('run-log-prev-match').disabled = true;
    $('run-log-next-match').disabled = true;
    $('run-log-lines').value = '500';
    $('run-log-wrap').checked = true;
    $('run-log-copy-btn').disabled = true;
    $('run-log-download-btn').disabled = true;
    $('run-log-refresh-btn').disabled = true;
    $('run-cancel-btn').hidden = true;
    $('run-alert-detail').hidden = true;
    clear($('run-alert-list'));
    $('task-form').reset();
    $('task-alert-enabled').checked = true;
    $('task-alert-on-success').checked = false;
    syncAlertOnSuccessOption();
    $('task-config').value = '';
    $('task-form-title').textContent = '新建任务';
    $('alert-notify-hub-enabled').checked = false;
    $('alert-notify-hub-url').value = '';
    $('alert-notify-hub-timeout').value = '25';
    $('alert-notify-hub-send-key').value = '';
    $('alert-notify-hub-send-key').placeholder = 'nh_send_...';
    $('alert-notify-hub-key-help').hidden = true;
    $('alert-settings-error').hidden = true;
    $('alert-settings-error').textContent = '';
    state.alertChannelOptions = [];
    state.alertHasSavedKey = false;
    state.alertSavedURL = '';
    state.alertSettingsRequestId += 1;
    state.alertChannelsRequestId += 1;
    clear($('alert-notify-hub-channels-list'));
    $('alert-notify-hub-channels-list').hidden = true;
    setAlertChannelMessage('', false);
    $('toast').hidden = true;
    window.clearTimeout(toast.timer);
    $('app').hidden = true;
    $('password-view').hidden = true;
    $('password-form').reset();
    $('password-error').hidden = true;
    $('password-error').textContent = '';
    $('login-view').hidden = false;
    $('username').value = '';
    $('password').value = '';
    setLoginError(message || '');
    window.setTimeout(() => $('username').focus(), 0);
  }

  function applySession(data) {
    state.csrf = data.csrf_token || '';
    state.role = data.role || '';
    state.username = data.username || '';
    state.mustChangePassword = !!data.must_change_password;
  }

  function setPasswordError(message) {
    const node = $('password-error');
    node.textContent = message || '';
    node.hidden = !message;
  }

  function showPasswordChange(forced) {
    stopPolling();
    state.passwordMode = forced ? 'forced' : 'voluntary';
    $('app').hidden = true;
    $('login-view').hidden = true;
    $('password-view').hidden = false;
    $('password-title').textContent = forced ? '首次登录：设置新密码' : '修改密码';
    $('password-hint').textContent = forced
      ? '当前使用的是初始密码或重置密码，请先设置自己的新密码再继续。'
      : '请输入当前密码，然后设置新密码。';
    $('password-cancel').hidden = forced;
    $('password-logout').hidden = !forced;
    $('password-form').reset();
    setPasswordError('');
    window.setTimeout(() => $('current-password').focus(), 0);
  }

  function cancelPasswordChange() {
    if (state.passwordMode === 'forced') return;
    $('password-view').hidden = true;
    $('app').hidden = false;
    state.passwordMode = '';
    startPolling();
  }

  async function submitPasswordChange(event) {
    event.preventDefault();
    const current = $('current-password').value;
    const next = $('new-password').value;
    const confirmation = $('confirm-password').value;
    if (!current) {
      setPasswordError('请输入当前密码。');
      return;
    }
    if (next.length < 12) {
      setPasswordError('新密码至少 12 个字符。');
      return;
    }
    if (next !== confirmation) {
      setPasswordError('两次输入的新密码不一致。');
      return;
    }
    if (next === current) {
      setPasswordError('新密码不能与当前密码相同。');
      return;
    }
    const mode = state.passwordMode;
    const button = $('password-form').querySelector('button[type=submit]');
    button.disabled = true;
    setPasswordError('');
    try {
      const data = await api('/session/password', {
        method: 'POST',
        body: { current_password: current, new_password: next },
      });
      applySession(data);
      $('password-form').reset();
      $('password-view').hidden = true;
      state.passwordMode = '';
      await enterApp();
      toast(mode === 'forced' ? '密码已更新' : '密码已修改');
    } catch (err) {
      if (err.message !== 'unauthorized') setPasswordError(err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function api(path, options = {}) {
    const method = (options.method || 'GET').toUpperCase();
    const headers = new Headers(options.headers || {});
    let body = options.body;
    if (body !== undefined && body !== null && typeof body !== 'string') {
      headers.set('Content-Type', 'application/json');
      body = JSON.stringify(body);
    }
    if (state.csrf && !['GET', 'HEAD', 'OPTIONS'].includes(method)) {
      headers.set('X-CSRF-Token', state.csrf);
    }
    const resp = await fetch(API + path, {
      method,
      credentials: 'same-origin',
      headers,
      body,
    });
    if (resp.status === 401) {
      showLogin('会话已失效，请重新登录。');
      throw new Error('unauthorized');
    }
    const text = await resp.text();
    let data = null;
    if (text) {
      try { data = JSON.parse(text); } catch { data = text; }
    }
    if (!resp.ok) {
      const message = data && data.error ? data.error.message : `请求失败（HTTP ${resp.status}）`;
      const err = new Error(message);
      err.status = resp.status;
      throw err;
    }
    return data;
  }

  async function login(event) {
    event.preventDefault();
    const username = $('username').value.trim();
    const password = $('password').value;
    if (!username || !password) return;
    setLoginError('');
    const button = $('login-form').querySelector('button[type=submit]');
    button.disabled = true;
    try {
      const resp = await fetch(API + '/session', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, password }),
      });
      const text = await resp.text();
      let data = null;
      if (text) {
        try { data = JSON.parse(text); } catch { data = null; }
      }
      if (!resp.ok) {
        const message = data && data.error ? data.error.message : `登录失败（HTTP ${resp.status}）`;
        throw new Error(message);
      }
      if (!data || !data.csrf_token) {
        throw new Error('登录响应格式异常');
      }
      applySession(data);
      $('password').value = '';
      if (state.mustChangePassword) {
        showPasswordChange(true);
        return;
      }
      await enterApp();
    } catch (err) {
      setLoginError(err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function logout() {
    try {
      await api('/session', { method: 'DELETE' });
    } catch (err) {
      if (err.message !== 'unauthorized') {
        toast('退出登录失败：' + err.message, true);
        return;
      }
    }
    if (window.location.search) window.history.replaceState(null, '', '/ui/');
    showLogin('');
  }

  async function loadSession(attempt = 0) {
    try {
      const resp = await fetch(API + '/session', { credentials: 'same-origin' });
      if (resp.status === 401) {
        showLogin('');
        return;
      }
      if ((resp.status === 429 || resp.status >= 500) && attempt < 2) {
        await new Promise((resolve) => window.setTimeout(resolve, 1000 * (attempt + 1)));
        return loadSession(attempt + 1);
      }
      const data = await resp.json();
      if (!resp.ok) throw new Error(data.error ? data.error.message : '无法恢复会话');
      applySession(data);
      if (state.mustChangePassword) {
        showPasswordChange(true);
        return;
      }
      await enterApp();
    } catch (err) {
      showLogin(err.message);
    }
  }

  async function enterApp() {
    $('login-view').hidden = true;
    $('password-view').hidden = true;
    $('app').hidden = false;
    $('role-label').textContent = state.role;
    $('role-label').title = state.username || '';
    applyRole();
    setLoginError('');
    const initialView = new URLSearchParams(window.location.search).get('view') === 'failures'
      ? 'failures'
      : 'tasks';
    showView(initialView);
    await refreshTaskOptions();
    try {
      await loadRuns();
    } catch (err) {
      if (err.message === 'unauthorized') return;
      console.error(err);
    }
    if (initialView !== 'failures') {
      loadFailurePoolBadge().catch((err) => {
        if (err.message !== 'unauthorized') console.error(err);
      });
    }
    startPolling();
  }

  function isAdmin() {
    return state.role === 'admin';
  }

  function applyRole() {
    $('new-task-btn').hidden = !isAdmin();
    $('task-groups-manage-btn').hidden = !isAdmin();
    $('tab-checkins').hidden = !isAdmin();
    $('tab-alerts').hidden = !isAdmin();
    $('tab-failures').hidden = false;
    if (!isAdmin()) {
      $('task-form-panel').hidden = true;
      closeTaskGroupsPanel();
    }
  }

  function showView(view, options = {}) {
    if ((view === 'checkins' || view === 'alerts') && !isAdmin()) view = 'tasks';
    state.currentView = view;
    $('tab-tasks').classList.toggle('active', view === 'tasks');
    $('tab-runs').classList.toggle('active', view === 'runs');
    $('tab-failures').classList.toggle('active', view === 'failures');
    $('tab-checkins').classList.toggle('active', view === 'checkins');
    $('tab-alerts').classList.toggle('active', view === 'alerts');
    $('tab-tasks').setAttribute('aria-selected', view === 'tasks' ? 'true' : 'false');
    $('tab-runs').setAttribute('aria-selected', view === 'runs' ? 'true' : 'false');
    $('tab-failures').setAttribute('aria-selected', view === 'failures' ? 'true' : 'false');
    $('tab-checkins').setAttribute('aria-selected', view === 'checkins' ? 'true' : 'false');
    $('tab-alerts').setAttribute('aria-selected', view === 'alerts' ? 'true' : 'false');
    $('view-tasks').hidden = view !== 'tasks';
    $('view-runs').hidden = view !== 'runs';
    $('view-failures').hidden = view !== 'failures';
    $('view-checkins').hidden = view !== 'checkins';
    $('view-alerts').hidden = view !== 'alerts';
    if (view === 'tasks' && !options.skipLoad) {
      loadTasks().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    }
    if (view === 'runs') {
      loadRuns().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    }
    if (view === 'failures') {
      loadFailurePool().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    }
    if (view === 'checkins') {
      loadCheckins().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    }
    if (view === 'alerts') {
      loadAlertSettings();
    }
  }

  async function refreshTaskOptions() {
    try {
      const all = [];
      for (let page = 1; page <= 1000; page += 1) {
        const data = await api(`/tasks?page=${page}&page_size=100`);
        const items = data.items || [];
        all.push(...items);
        if (items.length === 0 || all.length >= (data.total || 0)) break;
      }
      state.taskOptions = all;
      const select = $('runs-task-filter');
      const current = state.runsTask;
      clear(select);
      select.appendChild(new Option('全部任务', ''));
      for (const task of state.taskOptions) {
        select.appendChild(new Option(task.name, task.id));
      }
      select.value = current;
      if (select.value !== current) {
        select.value = '';
        state.runsTask = '';
      }
    } catch (err) {
      if (err.message !== 'unauthorized') console.error(err);
    }
  }

  function taskGroupLabel(task) {
    return task && task.group_name ? task.group_name : '未分组';
  }

  function renderTaskGroupOptions() {
    const filter = $('tasks-group-filter');
    clear(filter);
    filter.appendChild(new Option('全部任务组', ''));
    filter.appendChild(new Option('未分组', 'none'));
    for (const group of state.taskGroups) {
      filter.appendChild(new Option(group.name, group.id));
    }
    filter.value = state.tasksGroup;
    if (filter.value !== state.tasksGroup) {
      state.tasksGroup = '';
      filter.value = '';
    }

    const select = $('task-group-select');
    const current = select.value;
    clear(select);
    select.appendChild(new Option('未分组', ''));
    for (const group of state.taskGroups) {
      select.appendChild(new Option(group.name, group.id));
    }
    select.value = current;
    if (select.value !== current) select.value = '';
  }

  function renderTaskGroups() {
    renderTaskGroupOptions();
    renderFailureGroupOptions();
    const list = $('task-groups-list');
    clear(list);
    if (!state.taskGroups.length) {
      list.appendChild(el('p', 'empty', '还没有任务组。'));
    }
    for (const group of state.taskGroups) {
      const item = el('div', 'task-group-item panel-head');
      item.setAttribute('data-group-id', group.id);
      const info = el('div');
      info.appendChild(el('strong', '', group.name));
      info.appendChild(el('div', 'muted', group.description || '无描述'));
      info.appendChild(el('div', 'muted', `${group.task_count} 个任务`));
      const actions = el('div', 'actions');
      const edit = el('button', 'small ghost task-group-edit', '编辑');
      edit.type = 'button';
      edit.addEventListener('click', () => startEditTaskGroup(group));
      const del = el('button', 'small danger task-group-delete', '删除');
      del.type = 'button';
      del.addEventListener('click', () => deleteTaskGroup(group));
      actions.append(edit, del);
      item.append(info, actions);
      list.appendChild(item);
    }
    syncTaskDetailGroup();
  }

  function syncTaskDetailGroup() {
    if (!state.detailTask) return;
    const detail = state.detailTask;
    let changed = false;
    if (detail.group_id) {
      const group = state.taskGroups.find((item) => item.id === detail.group_id);
      if (!group) {
        detail.group_id = null;
        if (detail.group_name) {
          detail.group_name = '';
          changed = true;
        }
      } else if (detail.group_name !== group.name) {
        detail.group_name = group.name;
        changed = true;
      }
    } else if (detail.group_name) {
      detail.group_name = '';
      changed = true;
    }
    if (changed) renderTaskDetail(detail);
  }

  function taskGroupMeta(groups) {
    return (groups || []).map((group) => ({
      id: group.id,
      name: group.name,
      description: group.description || '',
      task_count: Number(group.task_count) || 0,
      created_at: group.created_at || '',
      updated_at: group.updated_at || '',
    }));
  }

  function applyTaskGroups(groups) {
    const meta = taskGroupMeta(groups);
    const signature = JSON.stringify(meta);
    if (state.taskGroupsLoaded && signature === state.taskGroupsSignature) return false;
    state.taskGroups = meta;
    state.taskGroupsLoaded = true;
    state.taskGroupsSignature = signature;
    renderTaskGroups();
    return true;
  }

  async function loadTaskGroups() {
    const data = await api('/task-groups');
    const groups = Array.isArray(data && data.items) ? data.items : [];
    const changed = applyTaskGroups(groups);
    if (changed && (state.tasks.length > 0 || $('tasks-body').childElementCount > 0)) {
      renderTasks();
    }
    return state.taskGroups;
  }

  async function fetchGroupedTasks() {
    const params = new URLSearchParams();
    if (state.tasksGroup) params.set('group_id', state.tasksGroup);
    const suffix = params.toString() ? `?${params.toString()}` : '';
    return api(`/tasks/grouped${suffix}`);
  }

  async function loadTasks() {
    const requestId = ++state.tasksRequestId;
    state.lastTasksPollAt = Date.now();
    state.loading = true;
    try {
      const requestedGroup = state.tasksGroup;
      const data = await fetchGroupedTasks();
      if (requestId !== state.tasksRequestId) return;
      const groups = Array.isArray(data && data.groups) ? data.groups : [];
      const groupsChanged = applyTaskGroups(groups);
      if (state.tasksGroup !== requestedGroup) {
        state.loading = false;
        return loadTasks();
      }
      const tasks = [];
      for (const group of groups) {
        if (Array.isArray(group.tasks)) tasks.push(...group.tasks);
      }
      const ungrouped = data && data.ungrouped && typeof data.ungrouped === 'object'
        ? data.ungrouped
        : { task_count: 0, tasks: [] };
      if (Array.isArray(ungrouped.tasks)) tasks.push(...ungrouped.tasks);
      state.tasks = tasks;
      const renderSignature = JSON.stringify({
        filter: state.tasksGroup,
        groups: groups.map((group) => ({
          id: group.id,
          name: group.name,
          description: group.description || '',
          task_count: Number(group.task_count) || 0,
          created_at: group.created_at || '',
          updated_at: group.updated_at || '',
          tasks: Array.isArray(group.tasks) ? group.tasks : [],
        })),
        ungrouped: {
          task_count: Number(ungrouped.task_count) || 0,
          tasks: Array.isArray(ungrouped.tasks) ? ungrouped.tasks : [],
        },
      });
      if (groupsChanged || renderSignature !== state.tasksRenderSignature) {
        state.tasksRenderSignature = renderSignature;
        renderTasks();
      }
    } finally {
      if (requestId === state.tasksRequestId) state.loading = false;
    }
  }

  function toggleTaskGroupCollapsed(key) {
    if (state.collapsedTaskGroups.has(key)) {
      state.collapsedTaskGroups.delete(key);
    } else {
      state.collapsedTaskGroups.add(key);
    }
    renderTasks();
  }

  function buildTaskSections() {
    const knownGroups = new Map(state.taskGroups.map((group) => [group.id, group]));
    const byGroup = new Map();
    const ungrouped = [];
    for (const task of state.tasks) {
      if (task.group_id && knownGroups.has(task.group_id)) {
        if (!byGroup.has(task.group_id)) byGroup.set(task.group_id, []);
        byGroup.get(task.group_id).push(task);
      } else {
        ungrouped.push(task);
      }
    }
    if (state.tasksGroup === 'none') {
      return [{ key: 'none', name: '未分组', description: '', tasks: ungrouped }];
    }
    if (state.tasksGroup) {
      const group = knownGroups.get(state.tasksGroup);
      if (!group) return [];
      return [{
        key: group.id,
        name: group.name,
        description: group.description || '',
        tasks: byGroup.get(group.id) || [],
      }];
    }
    const sections = state.taskGroups.map((group) => ({
      key: group.id,
      name: group.name,
      description: group.description || '',
      tasks: byGroup.get(group.id) || [],
    }));
    if (ungrouped.length > 0) {
      sections.push({ key: 'none', name: '未分组', description: '', tasks: ungrouped });
    }
    return sections;
  }

  function renderTaskRow(task) {
    const row = document.createElement('tr');
    row.className = 'task-row';
    row.dataset.taskId = task.id;
    row.dataset.groupId = task.group_id || 'none';
    const name = el('td');
    const nameButton = el('button', 'name-link', task.name);
    nameButton.type = 'button';
    nameButton.title = '查看任务详情';
    nameButton.addEventListener('click', () => showTaskDetail(task));
    name.appendChild(nameButton);
    if (task.description) {
      name.appendChild(el('div', 'muted', task.description));
    }
    const type = el('td', '', task.type);
    const schedule = el('td', '', scheduleText(task.schedule));
    const status = el('td');
    status.appendChild(el('span', `badge ${taskState(task)}`, taskState(task)));
    const next = el('td', '', task.enabled ? fmtDate(task.next_run_at) : '—');
    const actions = el('td', 'right run-actions');
    const run = el('button', 'small ghost', '运行');
    run.addEventListener('click', () => runTask(task));
    actions.appendChild(run);
    if (isAdmin()) {
      const exhaustedOnce = task.schedule && task.schedule.kind === 'once' && !task.enabled && !task.paused;
      const pause = el('button', 'small ghost', task.paused ? '恢复' : task.enabled ? '暂停' : '启用');
      pause.disabled = exhaustedOnce;
      pause.title = exhaustedOnce ? '一次性任务已执行，无法再次启用' : '';
      pause.addEventListener('click', () => toggleTask(task));
      const edit = el('button', 'small ghost', '编辑');
      edit.addEventListener('click', () => openTaskForm(task));
      const del = el('button', 'small danger', '删除');
      del.addEventListener('click', () => deleteTask(task));
      actions.append(pause, edit, del);
    }
    const history = el('button', 'small ghost', '记录');
    history.addEventListener('click', () => showTaskRuns(task.id));
    actions.appendChild(history);
    row.append(name, type, schedule, status, next, actions);
    return row;
  }

  function renderTasks() {
    const body = $('tasks-body');
    clear(body);
    const sections = buildTaskSections();
    for (const section of sections) {
      const collapsed = state.collapsedTaskGroups.has(section.key);
      const headerRow = document.createElement('tr');
      headerRow.className = 'task-group-header-row';
      headerRow.dataset.taskGroupKey = section.key;
      const headerCell = document.createElement('td');
      headerCell.colSpan = 6;
      const header = el('div', 'task-group-header');
      const toggle = el('button', 'task-group-toggle');
      toggle.type = 'button';
      toggle.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
      toggle.title = collapsed ? '展开任务组' : '折叠任务组';
      toggle.append(
        el('span', 'task-group-arrow', collapsed ? '▸' : '▾'),
        el('strong', 'task-group-name', section.name),
      );
      toggle.addEventListener('click', () => toggleTaskGroupCollapsed(section.key));
      header.appendChild(toggle);
      header.appendChild(el('span', 'badge task-group-count', `${section.tasks.length} 个任务`));
      if (section.description) {
        const description = el('span', 'muted task-group-description', section.description);
        description.title = section.description;
        header.appendChild(description);
      }
      headerCell.appendChild(header);
      headerRow.appendChild(headerCell);
      body.appendChild(headerRow);

      if (section.tasks.length === 0) {
        const emptyRow = document.createElement('tr');
        emptyRow.className = 'task-group-empty-row';
        emptyRow.dataset.taskGroupKey = section.key;
        emptyRow.hidden = collapsed;
        const emptyCell = el('td', 'task-group-empty',
          section.key === 'none' ? '没有未分组任务。' : '该任务组暂无任务。');
        emptyCell.colSpan = 6;
        emptyRow.appendChild(emptyCell);
        body.appendChild(emptyRow);
        continue;
      }
      for (const task of section.tasks) {
        const row = renderTaskRow(task);
        row.hidden = collapsed;
        body.appendChild(row);
      }
    }
    $('tasks-empty').hidden = sections.length !== 0;

    if (state.detailTask) {
      const current = state.tasks.find((task) => task.id === state.detailTask.id);
      if (!current) {
        hideTaskDetail();
      } else if (current.revision !== state.detailTask.revision) {
        showTaskDetail(current);
      } else if (current.group_id !== state.detailTask.group_id ||
        (current.group_name || '') !== (state.detailTask.group_name || '')) {
        state.detailTask.group_id = current.group_id || null;
        state.detailTask.group_name = current.group_name || '';
        renderTaskDetail(state.detailTask);
      }
    }
  }

  async function showTaskDetail(task) {
    try {
      const detail = await api(`/tasks/${task.id}`);
      state.detailTask = detail;
      renderTaskDetail(detail);
      $('task-detail').hidden = false;
      $('task-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  function hideTaskDetail() {
    state.detailTask = null;
    $('task-detail').hidden = true;
  }

  function renderTaskDetail(task) {
    state.detailTask = task;
    $('task-detail-title').textContent = task.name;
    const meta = $('task-detail-meta');
    clear(meta);
    const add = (label, value) => {
      const item = el('span');
      item.appendChild(el('strong', '', `${label}: `));
      item.appendChild(document.createTextNode(value));
      meta.appendChild(item);
    };
    add('状态', taskState(task));
    add('类型', task.type);
    add('任务组', taskGroupLabel(task));
    add('调度', scheduleText(task.schedule));
    add('下次运行', task.enabled ? fmtDate(task.next_run_at) : '—');
    add('超时', `${task.timeout_seconds}s`);
    add('最大尝试', String(task.max_attempts));
    add('重试退避', `${task.retry_backoff_seconds}s`);
    add('Jitter', `${task.jitter_seconds}s`);
    add('并发策略', task.concurrency_policy);
    add('错过触发', task.misfire_policy);
    add('幂等', task.idempotent ? '是' : '否');
    add('告警', task.alert_enabled ? '开启' : '关闭');
    add('成功通知', task.alert_on_success ? '开启' : '关闭');
    add('版本', String(task.revision));
    add('创建时间', fmtDate(task.created_at));
    add('更新时间', fmtDate(task.updated_at));
    if (task.description) add('描述', task.description);
    $('task-detail-config').textContent = JSON.stringify(task.config, null, 2);
    $('task-detail-edit').hidden = !isAdmin();
  }

  async function runTask(task) {
    try {
      const result = await api(`/tasks/${task.id}/run`, { method: 'POST' });
      toast(`已触发 ${task.name}（${result.run_id.slice(0, 8)}）`);
      showTaskRuns(task.id);
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  async function toggleTask(task) {
    const exhaustedOnce = task.schedule && task.schedule.kind === 'once' && !task.enabled && !task.paused;
    if (exhaustedOnce) {
      toast('一次性任务已执行，请新建任务', true);
      return;
    }
    const action = task.paused || !task.enabled ? 'resume' : 'pause';
    try {
      await api(`/tasks/${task.id}/${action}`, { method: 'POST' });
      toast(action === 'pause' ? '任务已暂停' : '任务已恢复');
      await Promise.all([loadTasks(), refreshTaskOptions()]);
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  async function deleteTask(task) {
    if (!window.confirm(`确定删除任务「${task.name}」？运行记录和日志会一并删除。`)) return;
    try {
      await api(`/tasks/${task.id}`, { method: 'DELETE' });
      if (state.editingTaskId === task.id) hideTaskForm();
      if (state.detailTask && state.detailTask.id === task.id) hideTaskDetail();
      toast('任务已删除');
      await Promise.all([loadTasks(), loadRuns(), refreshTaskOptions(), loadTaskGroups()]);
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  function setTaskGroupError(message) {
    const node = $('task-group-error');
    node.textContent = message || '';
    node.hidden = !message;
  }

  function resetTaskGroupForm() {
    state.editingGroupId = null;
    $('task-group-form').reset();
    $('task-group-name').value = '';
    $('task-group-description').value = '';
    $('task-group-submit').textContent = '添加';
    $('task-group-edit-cancel').hidden = true;
    setTaskGroupError('');
  }

  function closeTaskGroupsPanel() {
    $('task-groups-panel').hidden = true;
    $('task-groups-manage-btn').setAttribute('aria-expanded', 'false');
    resetTaskGroupForm();
  }

  function startEditTaskGroup(group) {
    if (!isAdmin()) return;
    state.editingGroupId = group.id;
    $('task-group-name').value = group.name;
    $('task-group-description').value = group.description || '';
    $('task-group-submit').textContent = '保存修改';
    $('task-group-edit-cancel').hidden = false;
    setTaskGroupError('');
    $('task-group-name').focus();
  }

  async function submitTaskGroup(event) {
    event.preventDefault();
    if (!isAdmin()) return;
    setTaskGroupError('');
    const name = $('task-group-name').value.trim();
    const description = $('task-group-description').value.trim();
    try {
      if (!name) throw new Error('任务组名称不能为空');
      const editingId = state.editingGroupId;
      if (editingId) {
        await api(`/task-groups/${encodeURIComponent(editingId)}`, {
          method: 'PATCH',
          body: { name, description },
        });
        toast('任务组已更新');
      } else {
        await api('/task-groups', {
          method: 'POST',
          body: { name, description },
        });
        toast('任务组已创建');
      }
      resetTaskGroupForm();
      await Promise.all([loadTaskGroups(), loadTasks(), refreshTaskOptions()]);
    } catch (err) {
      if (err.message === 'unauthorized') return;
      setTaskGroupError(err.message);
    }
  }

  async function deleteTaskGroup(group) {
    if (!isAdmin()) return;
    const count = Number.isFinite(group.task_count) ? group.task_count : 0;
    const message = `确定删除任务组「${group.name}」？组内 ${count} 个任务将变为未分组，不会删除任务。`;
    if (!window.confirm(message)) return;
    try {
      await api(`/task-groups/${encodeURIComponent(group.id)}`, { method: 'DELETE' });
      if (state.editingGroupId === group.id) resetTaskGroupForm();
      toast('任务组已删除');
      await loadTaskGroups();
      await Promise.all([loadTasks(), refreshTaskOptions()]);
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  function syncScheduleFields() {
    const kind = $('task-schedule-kind').value;
    $('schedule-cron-row').hidden = kind !== 'cron';
    $('schedule-interval-row').hidden = kind !== 'interval';
    $('schedule-once-row').hidden = kind !== 'once';
  }

  function defaultTimezone() {
    try {
      return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
    } catch {
      return 'UTC';
    }
  }

  function configText(type) {
    return JSON.stringify(DEFAULT_CONFIG[type] || DEFAULT_CONFIG.shell, null, 2);
  }

  function toLocalInput(value) {
    if (!value) return '';
    const d = new Date(value);
    if (Number.isNaN(d.getTime())) return '';
    const pad = (n) => String(n).padStart(2, '0');
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  async function openTaskForm(task) {
    if (!isAdmin()) {
      toast('运维密钥只能查看和触发任务', true);
      return;
    }
    if (task && !task.config) {
      try {
        task = await api(`/tasks/${task.id}`);
      } catch (err) {
        if (err.message !== 'unauthorized') toast(err.message, true);
        return;
      }
    }
    if (!state.taskGroupsLoaded) {
      try {
        await loadTaskGroups();
      } catch (err) {
        if (err.message !== 'unauthorized') toast(err.message, true);
        return;
      }
    }
    state.editingTaskId = task ? task.id : null;
    hideTaskDetail();
    $('task-form-title').textContent = task ? `编辑任务：${task.name}` : '新建任务';
    $('task-name').value = task ? task.name : '';
    $('task-description').value = task ? task.description || '' : '';
    const groupSelect = $('task-group-select');
    const groupId = task && task.group_id ? task.group_id : '';
    groupSelect.value = groupId;
    if (groupSelect.value !== groupId) groupSelect.value = '';
    $('task-type').value = task ? task.type : 'shell';
    const schedule = task ? task.schedule : { kind: 'cron', timezone: defaultTimezone() };
    $('task-schedule-kind').value = schedule.kind || 'cron';
    $('task-cron').value = schedule.cron || '';
    $('task-interval').value = schedule.interval_seconds || 60;
    $('task-run-at').value = schedule.run_at ? toLocalInput(schedule.run_at) : '';
    $('task-timezone').value = schedule.timezone || defaultTimezone();
    $('task-config').value = task ? JSON.stringify(task.config, null, 2) : configText('shell');
    $('task-timeout').value = task ? task.timeout_seconds : 300;
    $('task-max-attempts').value = task ? task.max_attempts : 1;
    $('task-retry-backoff').value = task ? task.retry_backoff_seconds : 30;
    $('task-jitter').value = task ? task.jitter_seconds : 0;
    $('task-concurrency').value = task ? task.concurrency_policy : 'forbid';
    $('task-misfire').value = task ? task.misfire_policy : 'skip';
    $('task-idempotent').checked = task ? !!task.idempotent : false;
    $('task-alert-enabled').checked = task ? task.alert_enabled !== false : true;
    $('task-alert-on-success').checked = task ? task.alert_on_success === true : false;
    syncAlertOnSuccessOption();
    $('task-form-error').hidden = true;
    $('task-form-error').textContent = '';
    syncScheduleFields();
    $('task-form-panel').hidden = false;
    $('task-form-panel').scrollIntoView({ behavior: 'smooth', block: 'start' });
  }

  function hideTaskForm() {
    state.editingTaskId = null;
    $('task-form-panel').hidden = true;
    $('task-form-error').hidden = true;
    $('task-form-error').textContent = '';
  }

  async function submitTask(event) {
    event.preventDefault();
    if (!isAdmin()) return;
    const errorNode = $('task-form-error');
    errorNode.hidden = true;
    errorNode.textContent = '';
    try {
      const name = $('task-name').value.trim();
      if (!name) throw new Error('任务名称不能为空');
      if (!/^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$/.test(name)) {
        throw new Error('任务名称只能包含字母、数字、点、短横线和下划线，不能以点开头，最长 64 字符');
      }
      const kind = $('task-schedule-kind').value;
      const timezone = $('task-timezone').value.trim() || 'UTC';
      const schedule = { kind, timezone };
      if (kind === 'cron') {
        const cron = $('task-cron').value.trim();
        if (!cron) throw new Error('请输入 cron 表达式');
        schedule.cron = cron;
      } else if (kind === 'interval') {
        const seconds = Number($('task-interval').value);
        if (!Number.isInteger(seconds) || seconds < 1) throw new Error('间隔必须是正整数秒');
        schedule.interval_seconds = seconds;
      } else {
        const runAt = $('task-run-at').value;
        if (!runAt) throw new Error('请选择执行时间');
        const d = new Date(runAt);
        if (Number.isNaN(d.getTime())) throw new Error('执行时间不合法');
        schedule.run_at = d.toISOString();
      }
      let config;
      try {
        config = JSON.parse($('task-config').value);
      } catch {
        throw new Error('执行配置必须是合法 JSON');
      }
      if (!config || typeof config !== 'object' || Array.isArray(config)) {
        throw new Error('执行配置必须是 JSON 对象');
      }
      const payload = {
        name,
        description: $('task-description').value.trim(),
        group_id: $('task-group-select').value || null,
        type: $('task-type').value,
        schedule,
        config,
        timeout_seconds: Number($('task-timeout').value),
        max_attempts: Number($('task-max-attempts').value),
        retry_backoff_seconds: Number($('task-retry-backoff').value),
        jitter_seconds: Number($('task-jitter').value),
        concurrency_policy: $('task-concurrency').value,
        misfire_policy: $('task-misfire').value,
        idempotent: $('task-idempotent').checked,
        alert_enabled: $('task-alert-enabled').checked,
        alert_on_success: $('task-alert-on-success').checked,
      };
      if (state.editingTaskId) {
        await api(`/tasks/${state.editingTaskId}`, { method: 'PATCH', body: payload });
        toast('任务已更新');
      } else {
        await api('/tasks', { method: 'POST', body: payload });
        toast('任务已创建');
      }
      hideTaskForm();
      await Promise.all([loadTaskGroups(), loadTasks(), refreshTaskOptions()]);
    } catch (err) {
      if (err.message === 'unauthorized') return;
      errorNode.textContent = err.message;
      errorNode.hidden = false;
    }
  }

  function activeRunQuickView() {
    if (!state.runsAlertStatus) {
      if (state.runsStatus === 'queued,running') return 'running';
      if (state.runsStatus === 'succeeded') return 'succeeded';
      if (state.runsStatus === 'failed,timed_out') return 'failed';
      if (state.runsStatus === 'canceled') return 'canceled';
    }
    if (!state.runsStatus && state.runsAlertStatus === 'failed,partial,dropped') return 'alert_abnormal';
    if (!state.runsStatus && !state.runsAlertStatus) return 'all';
    return '';
  }

  function updateRunQuickChips() {
    const active = activeRunQuickView();
    document.querySelectorAll('[data-runs-quick]').forEach((chip) => {
      const isActive = chip.dataset.runsQuick === active;
      chip.classList.toggle('active', isActive);
      chip.setAttribute('aria-pressed', isActive ? 'true' : 'false');
    });
  }

  function syncRunFilterControls() {
    const taskFilter = $('runs-task-filter');
    taskFilter.value = state.runsTask;
    if (taskFilter.value !== state.runsTask) {
      state.runsTask = '';
      taskFilter.value = '';
    }
    const statusFilter = $('runs-status-filter');
    statusFilter.value = state.runsStatus;
    if (statusFilter.value !== state.runsStatus) statusFilter.value = '';
    const alertFilter = $('runs-alert-status-filter');
    alertFilter.value = state.runsAlertStatus;
    if (alertFilter.value !== state.runsAlertStatus) alertFilter.value = '';
    $('runs-trigger-filter').value = state.runsTrigger;
    $('runs-range-filter').value = state.runsRange;
    $('runs-custom-range').hidden = state.runsRange !== 'custom';
    $('runs-from-filter').value = state.runsFrom;
    $('runs-to-filter').value = state.runsTo;
    $('runs-page-size-filter').value = String(state.runsPageSize);
    updateRunQuickChips();
  }

  function hasActiveRunFilters() {
    return !!(state.runsTask || state.runsStatus || state.runsAlertStatus ||
      state.runsTrigger || state.runsRange);
  }

  function buildRunQueryParams(options = {}) {
    const { page = 1, includeStatus = true, includePaging = true } = options;
    const params = new URLSearchParams();
    if (includePaging) {
      params.set('page', String(page));
      params.set('page_size', String(state.runsPageSize));
    }
    if (state.runsTask) params.set('task_id', state.runsTask);
    if (state.runsTrigger) params.set('trigger', state.runsTrigger);
    let from = null;
    let to = null;
    if (state.runsRange === '1h' || state.runsRange === '24h' || state.runsRange === '7d') {
      const hours = state.runsRange === '1h' ? 1 : state.runsRange === '24h' ? 24 : 24 * 7;
      from = new Date(Date.now() - hours * 3600 * 1000);
    } else if (state.runsRange === 'custom') {
      if (state.runsFrom) {
        const value = new Date(state.runsFrom);
        if (Number.isNaN(value.getTime())) throw new Error('开始时间不合法');
        from = value;
      }
      if (state.runsTo) {
        const value = new Date(state.runsTo);
        if (Number.isNaN(value.getTime())) throw new Error('结束时间不合法');
        value.setSeconds(59, 999);
        to = value;
      }
      if (from && to && from.getTime() > to.getTime()) throw new Error('开始时间不能晚于结束时间');
    }
    if (from) params.set('from', from.toISOString());
    if (to) params.set('to', to.toISOString());
    if (includeStatus) {
      if (state.runsStatus) params.set('status', state.runsStatus);
      if (state.runsAlertStatus) params.set('alert_status', state.runsAlertStatus);
    }
    return params;
  }

  function renderRunSummary(summary) {
    $('run-summary-total').textContent = String(summary.total || 0);
    $('run-summary-running').textContent = String(summary.running || 0);
    $('run-summary-succeeded').textContent = String(summary.succeeded || 0);
    $('run-summary-failed').textContent = String(summary.failed || 0);
    $('run-summary-avg').textContent = fmtDuration(summary.avg_duration_ms || 0);
    $('run-summary-alert-abnormal').textContent = String(summary.alert_abnormal || 0);
  }

  function clearRunSummary() {
    ['run-summary-total', 'run-summary-running', 'run-summary-succeeded',
      'run-summary-failed', 'run-summary-avg', 'run-summary-alert-abnormal']
      .forEach((id) => { $(id).textContent = '—'; });
  }

  function loadRunSummary() {
    const requestId = ++state.runSummaryRequestId;
    let params;
    try {
      params = buildRunQueryParams({ includeStatus: false, includePaging: false });
    } catch (err) {
      return Promise.resolve();
    }
    return api(`/runs/summary?${params.toString()}`).then((data) => {
      if (requestId !== state.runSummaryRequestId) return;
      renderRunSummary(data || {});
    }).catch((err) => {
      if (err.message !== 'unauthorized') console.error(err);
    });
  }

  function updateRunsLastRefresh() {
    let label = `上次刷新 ${new Date().toLocaleTimeString()}`;
    if (state.runsAutoRefreshPaused) label += ' · 自动刷新已暂停';
    $('runs-last-refresh').textContent = label;
  }

  function updateAutoRefreshButton() {
    const paused = state.runsAutoRefreshPaused;
    const button = $('runs-auto-refresh-toggle');
    button.textContent = paused ? '继续自动刷新' : '暂停自动刷新';
    button.setAttribute('aria-pressed', paused ? 'false' : 'true');
    if ($('runs-last-refresh').textContent) updateRunsLastRefresh();
  }

  function setRunsAutoRefreshPaused(paused) {
    state.runsAutoRefreshPaused = !!paused;
    updateAutoRefreshButton();
    if (!state.runsAutoRefreshPaused) {
      loadRuns().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
      refreshCurrentRunIfActive().catch((err) => {
        if (err.message !== 'unauthorized') console.error(err);
      });
    }
  }

  function showTaskRuns(taskId) {
    state.runsTask = taskId || '';
    state.runsStatus = '';
    state.runsAlertStatus = '';
    state.runsTrigger = '';
    state.runsRange = '';
    state.runsFrom = '';
    state.runsTo = '';
    state.runsPage = 1;
    syncRunFilterControls();
    showView('runs');
  }

  function applyRunQuickView(view) {
    const presets = {
      all: ['', ''],
      running: ['queued,running', ''],
      succeeded: ['succeeded', ''],
      failed: ['failed,timed_out', ''],
      canceled: ['canceled', ''],
      alert_abnormal: ['', 'failed,partial,dropped'],
    };
    if (!Object.prototype.hasOwnProperty.call(presets, view)) return Promise.resolve();
    const [status, alertStatus] = presets[view];
    state.runsStatus = status;
    state.runsAlertStatus = alertStatus;
    state.runsPage = 1;
    syncRunFilterControls();
    return loadRuns(1);
  }

  function resetRunFilters() {
    state.runsTask = '';
    state.runsStatus = '';
    state.runsAlertStatus = '';
    state.runsTrigger = '';
    state.runsRange = '';
    state.runsFrom = '';
    state.runsTo = '';
    state.runsPageSize = PAGE_SIZE;
    state.runsPage = 1;
    syncRunFilterControls();
    return loadRuns(1);
  }

  async function loadRuns(page = state.runsPage) {
    const requestId = ++state.runsRequestId;
    const params = buildRunQueryParams({ page });
    state.loading = true;
    if (!state.runsLoaded && !$('runs-body').childElementCount) {
      $('runs-empty-text').textContent = '加载中…';
      $('runs-clear-filters').hidden = true;
      $('runs-empty').hidden = false;
    }
    const summaryJob = loadRunSummary();
    try {
      const data = await api(`/runs?${params.toString()}`);
      if (requestId !== state.runsRequestId) return;
      state.runsPage = data.page || page;
      state.runsTotal = data.total || 0;
      if ((data.items || []).length === 0 && state.runsPage > 1 && state.runsTotal > 0) {
        state.loading = false;
        return loadRuns(state.runsPage - 1);
      }
      state.runsLoaded = true;
      renderRuns(data.items || []);
      updateRunsLastRefresh();
    } catch (err) {
      if (requestId === state.runsRequestId && !state.runsLoaded) {
        $('runs-empty-text').textContent = '加载运行记录失败。';
        $('runs-empty').hidden = false;
      }
      throw err;
    } finally {
      if (requestId === state.runsRequestId) state.loading = false;
    }
    await summaryJob;
  }

  function renderRuns(runs) {
    const body = $('runs-body');
    clear(body);
    const hasFilters = hasActiveRunFilters();
    for (const run of runs) {
      const row = document.createElement('tr');
      row.className = 'run-row';
      row.tabIndex = 0;
      row.dataset.runId = run.id;
      const openDetail = () => showRun(run.id);
      row.addEventListener('click', (event) => {
        if (event.target.closest('button, a')) return;
        openDetail();
      });
      row.addEventListener('keydown', (event) => {
        if (event.key !== 'Enter' && event.key !== ' ') return;
        if (event.target.closest('button, a')) return;
        event.preventDefault();
        openDetail();
      });

      const time = el('td', '', fmtDate(run.created_at));
      time.title = fmtDate(run.created_at);
      const task = el('td');
      task.appendChild(el('strong', '', run.task_name || run.task_id));
      const taskMeta = el('div', 'muted');
      taskMeta.appendChild(document.createTextNode(`${run.task_type} · `));
      const idButton = el('button', 'run-id-copy', `#${String(run.id).slice(0, 8)}`);
      idButton.type = 'button';
      idButton.title = '点击复制完整 Run ID';
      idButton.addEventListener('click', async (event) => {
        event.stopPropagation();
        try {
          await copyText(run.id);
          toast('已复制 Run ID');
        } catch (err) {
          toast(`复制失败：${err.message}`, true);
        }
      });
      taskMeta.appendChild(idButton);
      task.appendChild(taskMeta);
      const noteText = run.error || (run.reason ? reasonLabel(run.reason) : '');
      if (noteText) {
        const note = el('div', `run-note${run.error ? ' error-text' : ''}`, noteText);
        note.title = run.error || run.reason || noteText;
        task.appendChild(note);
      }

      const status = el('td');
      status.appendChild(statusBadge(run.status));
      const alert = el('td');
      alert.appendChild(alertStatusBadge(run.alert_status, run));
      const trigger = el('td', '', triggerLabel(run.trigger));
      trigger.title = run.trigger || '';
      const attempt = el('td', '', String(run.attempt));
      const duration = el('td', '', fmtDuration(run.duration_ms));
      const actions = el('td', 'right run-actions');
      const log = el('button', 'small ghost', '日志');
      log.addEventListener('click', (event) => {
        event.stopPropagation();
        showRun(run.id);
      });
      const rerun = el('button', 'small ghost', '再次运行');
      rerun.title = '再次手动运行任务';
      rerun.addEventListener('click', (event) => {
        event.stopPropagation();
        rerunTask(run);
      });
      actions.append(log, rerun);
      if (run.status === 'queued' || run.status === 'running') {
        const cancel = el('button', 'small danger', '取消');
        cancel.addEventListener('click', (event) => {
          event.stopPropagation();
          cancelRun(run.id);
        });
        actions.appendChild(cancel);
      }
      row.append(time, task, status, alert, trigger, attempt, duration, actions);
      body.appendChild(row);
    }
    $('runs-empty').hidden = runs.length !== 0;
    $('runs-empty-text').textContent = hasFilters ? '当前筛选条件下没有运行记录。' : '没有运行记录。';
    $('runs-clear-filters').hidden = !hasFilters;
    $('runs-page-label').textContent = `${state.runsPage} / ${Math.max(1, Math.ceil(state.runsTotal / state.runsPageSize))} 页 · 共 ${state.runsTotal} 条`;
    $('runs-prev').disabled = state.runsPage <= 1;
    $('runs-next').disabled = state.runsPage * state.runsPageSize >= state.runsTotal;
  }

  async function rerunTask(run) {
    try {
      const result = await api(`/tasks/${encodeURIComponent(run.task_id)}/run`, { method: 'POST' });
      toast(`已触发 ${run.task_name || run.task_id}（${String(result.run_id || '').slice(0, 8)}）`);
      await loadRuns();
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  function clearRunAlertDetail() {
    $('run-alert-detail').hidden = true;
    clear($('run-alert-list'));
  }

  function clearRunResultDetail() {
    $('run-result-detail').hidden = true;
    clear($('run-result-list'));
  }

  function clearRunDetail() {
    clear($('run-detail-meta'));
    clearRunResultDetail();
    clearRunAlertDetail();
    $('run-log').textContent = '';
    $('run-log').classList.toggle('nowrap', !state.runLogWrap);
    $('run-log-search').value = '';
    $('run-log-match-count').textContent = '';
    $('run-log-prev-match').disabled = true;
    $('run-log-next-match').disabled = true;
    $('run-cancel-btn').hidden = true;
    state.runLogRunId = '';
    state.runLogLoaded = false;
    state.runLogText = '';
    state.runLogSearch = '';
    state.runLogMatchIndex = 0;
    state.runLogMatchCount = 0;
    syncRunLogButtons();
  }

  function closeRunDetail() {
    state.runRequestId += 1;
    state.currentRun = null;
    state.runRefreshInFlight = false;
    $('run-detail').hidden = true;
    $('run-detail-title').textContent = '运行详情';
    clearRunDetail();
  }

  function renderRunDetail(run, nextRetry) {
    const meta = $('run-detail-meta');
    clear(meta);

    const taskItem = el('span');
    taskItem.appendChild(el('strong', '', '任务: '));
    const taskButton = el('button', 'name-link', run.task_name || run.task_id);
    taskButton.type = 'button';
    taskButton.title = '查看任务详情';
    taskButton.addEventListener('click', () => openTaskFromRun(run.task_id));
    taskItem.appendChild(taskButton);
    taskItem.appendChild(document.createTextNode(`（${run.task_type}）`));
    meta.appendChild(taskItem);

    const idItem = el('span');
    idItem.appendChild(el('strong', '', 'Run ID: '));
    idItem.appendChild(el('code', '', run.id));
    const copyButton = el('button', 'small ghost', '复制');
    copyButton.type = 'button';
    copyButton.id = 'run-copy-id-btn';
    copyButton.style.marginLeft = '6px';
    copyButton.addEventListener('click', async () => {
      try {
        await copyText(run.id);
        toast('已复制 Run ID');
      } catch (err) {
        toast(`复制失败：${err.message}`, true);
      }
    });
    idItem.appendChild(copyButton);
    meta.appendChild(idItem);

    const add = (label, value) => meta.appendChild(metaItem(label, value));
    add('状态', runStatusLabel(run.status));
    if (run.alert_status) add('通知类型', notificationTypeLabel(run));
    add('通知', alertStatusLabel(run.alert_status));
    add('触发', triggerLabel(run.trigger));
    add('尝试', String(run.attempt));
    if (run.retry_of_run_id || nextRetry) {
      const chain = el('span');
      chain.appendChild(el('strong', '', '重试链: '));
      if (run.retry_of_run_id) {
        const previous = el('button', 'small ghost', `上一次 #${run.retry_of_run_id.slice(0, 8)}`);
        previous.type = 'button';
        previous.addEventListener('click', () => showRun(run.retry_of_run_id));
        chain.appendChild(previous);
      }
      if (nextRetry) {
        if (run.retry_of_run_id) chain.appendChild(document.createTextNode(' '));
        const next = el('button', 'small ghost', `下一次 #${nextRetry.id.slice(0, 8)}`);
        next.type = 'button';
        next.addEventListener('click', () => showRun(nextRetry.id));
        chain.appendChild(next);
      }
      meta.appendChild(chain);
    }
    if (run.misfire) add('错过调度', '是');
    add('计划时间', fmtDate(run.scheduled_at));
    add('开始', fmtDate(run.started_at));
    add('结束', fmtDate(run.finished_at));
    add('耗时', fmtDuration(run.duration_ms));

    const resultList = $('run-result-list');
    clear(resultList);
    const resultAdd = (label, value) => resultList.appendChild(metaItem(label, value));
    let hasResult = false;
    if (run.exit_code !== undefined && run.exit_code !== null) {
      resultAdd('退出码', String(run.exit_code));
      hasResult = true;
    }
    if (run.http_status !== undefined && run.http_status !== null) {
      resultAdd('HTTP 状态', String(run.http_status));
      hasResult = true;
    }
    if (run.reason) {
      resultAdd('原因', reasonLabel(run.reason));
      hasResult = true;
    }
    if (run.error) {
      resultAdd('错误', run.error);
      hasResult = true;
    }
    if (run.log_available) {
      resultAdd('日志大小', fmtBytes(run.log_size));
      hasResult = true;
      if (run.log_truncated) resultAdd('日志截断', '是');
    }
    $('run-result-detail').hidden = !hasResult;

    const alertDetail = $('run-alert-detail');
    const alertList = $('run-alert-list');
    clear(alertList);
    const deliveries = Array.isArray(run.alert_deliveries) ? run.alert_deliveries : [];
    if (run.alert_status || deliveries.length) {
      if (deliveries.length) {
        for (const delivery of deliveries) {
          const item = el('span');
          item.appendChild(el('strong', '', `${delivery.target || '—'}: `));
          item.appendChild(document.createTextNode(alertDeliveryStatusLabel(delivery.status)));
          if (delivery.status === 'failed' && delivery.error) {
            item.appendChild(document.createTextNode(`（${delivery.error}）`));
          }
          alertList.appendChild(item);
        }
      } else {
        alertList.appendChild(el('span', '', alertSummaryNote(run.alert_status)));
      }
      alertDetail.hidden = false;
    } else {
      alertDetail.hidden = true;
    }
    $('run-cancel-btn').hidden = !(run.status === 'queued' || run.status === 'running');
    $('run-log-lines').value = String(state.runLogLines);
    $('run-log-wrap').checked = state.runLogWrap;
    $('run-log').classList.toggle('nowrap', !state.runLogWrap);
  }

  function updateRunLogMatchUI(count, current, capped) {
    state.runLogMatchCount = count;
    const label = $('run-log-match-count');
    const previous = $('run-log-prev-match');
    const next = $('run-log-next-match');
    if (!state.runLogSearch.trim()) {
      label.textContent = '';
      previous.disabled = true;
      next.disabled = true;
      return;
    }
    if (count === 0) {
      label.textContent = '无匹配';
      previous.disabled = true;
      next.disabled = true;
      return;
    }
    label.textContent = `${current} / ${count}${capped ? '+' : ''}`;
    previous.disabled = count <= 1;
    next.disabled = count <= 1;
  }

  function renderRunLog() {
    const pre = $('run-log');
    clear(pre);
    const text = state.runLogText;
    if (!text) {
      pre.textContent = '（无日志）';
      updateRunLogMatchUI(0, 0, false);
      return;
    }
    const query = state.runLogSearch.trim();
    if (!query) {
      pre.textContent = text;
      updateRunLogMatchUI(0, 0, false);
      return;
    }
    const lower = text.toLowerCase();
    const needle = query.toLowerCase();
    const maxMatches = 1000;
    let cursor = 0;
    let count = 0;
    let capped = false;
    while (cursor < text.length) {
      const index = lower.indexOf(needle, cursor);
      if (index === -1) break;
      if (index > cursor) pre.appendChild(document.createTextNode(text.slice(cursor, index)));
      pre.appendChild(el('mark', '', text.slice(index, index + needle.length)));
      count += 1;
      cursor = index + needle.length;
      if (count >= maxMatches) {
        capped = true;
        break;
      }
    }
    if (cursor < text.length) pre.appendChild(document.createTextNode(text.slice(cursor)));
    if (count === 0) {
      pre.textContent = text;
      updateRunLogMatchUI(0, 0, false);
      return;
    }
    if (state.runLogMatchIndex >= count) state.runLogMatchIndex = 0;
    if (state.runLogMatchIndex < 0) state.runLogMatchIndex = count - 1;
    const marks = pre.querySelectorAll('mark');
    if (marks[state.runLogMatchIndex]) marks[state.runLogMatchIndex].classList.add('current');
    updateRunLogMatchUI(count, state.runLogMatchIndex + 1, capped);
  }

  function scrollToRunLogMatch() {
    const mark = $('run-log').querySelector('mark.current');
    if (mark) mark.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }

  function stepRunLogMatch(delta) {
    const count = state.runLogMatchCount;
    if (count <= 0) return;
    state.runLogMatchIndex = (state.runLogMatchIndex + delta + count) % count;
    renderRunLog();
    scrollToRunLogMatch();
  }

  function syncRunLogButtons() {
    const hasLog = !!state.runLogText;
    $('run-log-copy-btn').disabled = !hasLog;
    $('run-log-download-btn').disabled = !hasLog;
    $('run-log-refresh-btn').disabled = !state.currentRun || state.currentRun.log_available === false;
  }

  function setRunLogContent(text) {
    state.runLogText = text || '';
    renderRunLog();
    syncRunLogButtons();
  }

  async function fetchRunLogText(id) {
    const resp = await fetch(
      `${API}/runs/${encodeURIComponent(id)}/log?tail_lines=${state.runLogLines}`,
      { credentials: 'same-origin' },
    );
    if (resp.status === 401) {
      showLogin('会话已失效，请重新登录。');
      throw new Error('unauthorized');
    }
    if (!resp.ok) {
      const text = await resp.text();
      let message = `日志读取失败（HTTP ${resp.status}）`;
      try {
        const data = JSON.parse(text);
        if (data.error && data.error.message) message = data.error.message;
      } catch { /* text response */ }
      throw new Error(message);
    }
    return resp.text();
  }

  async function refreshRunLog() {
    if (!state.currentRun) return;
    const run = state.currentRun;
    if (run.log_available === false) {
      setRunLogContent('');
      return;
    }
    const token = state.runRequestId;
    $('run-log').textContent = '加载日志中…';
    syncRunLogButtons();
    try {
      const text = await fetchRunLogText(run.id);
      if (token !== state.runRequestId || !state.currentRun || state.currentRun.id !== run.id) return;
      state.runLogRunId = run.id;
      state.runLogLoaded = true;
      setRunLogContent(text);
    } catch (err) {
      if (err.message === 'unauthorized') return;
      if (token === state.runRequestId && state.currentRun && state.currentRun.id === run.id) {
        renderRunLog();
        syncRunLogButtons();
        toast(err.message, true);
      }
    }
  }

  async function refreshCurrentRunIfActive() {
    const run = state.currentRun;
    if (!run || state.runRefreshInFlight) return;
    if (!(run.status === 'queued' || run.status === 'running' || run.alert_status === 'pending')) return;
    await showRun(run.id, { silent: true });
  }

  async function showRun(id, opts = {}) {
    const silent = !!opts.silent;
    if (silent && state.runRefreshInFlight) return;
    const token = ++state.runRequestId;
    if (silent) state.runRefreshInFlight = true;
    const previousRunId = state.currentRun ? state.currentRun.id : '';
    const isNewRun = previousRunId !== id;
    if (!silent && isNewRun) {
      state.runLogSearch = '';
      state.runLogMatchIndex = 0;
      state.runLogMatchCount = 0;
      $('run-log-search').value = '';
      $('run-log-match-count').textContent = '';
      $('run-log-prev-match').disabled = true;
      $('run-log-next-match').disabled = true;
      state.runLogRunId = '';
      state.runLogLoaded = false;
      state.runLogText = '';
      clearRunAlertDetail();
      clearRunResultDetail();
    }
    try {
      const [run, retryPage] = await Promise.all([
        api(`/runs/${encodeURIComponent(id)}`),
        api(`/runs?retry_of_run_id=${encodeURIComponent(id)}&page_size=1`).catch((err) => {
          if (err.message === 'unauthorized') throw err;
          return null;
        }),
      ]);
      if (token !== state.runRequestId) return;
      const nextRetry = retryPage && Array.isArray(retryPage.items) ? retryPage.items[0] : null;
      state.currentRun = run;
      $('run-detail').hidden = false;
      $('run-detail-title').textContent = `运行 ${run.id.slice(0, 8)}`;
      renderRunDetail(run, nextRetry);
      const log = $('run-log');
      const oldScroll = log.scrollTop;
      const wasAtBottom = log.scrollHeight - log.scrollTop - log.clientHeight < 8;
      if (!silent) {
        log.textContent = '加载日志中…';
        syncRunLogButtons();
      }
      if (run.log_available === false) {
        state.runLogRunId = id;
        state.runLogLoaded = true;
        setRunLogContent('');
      } else {
        try {
          const text = await fetchRunLogText(id);
          if (token !== state.runRequestId) return;
          state.runLogRunId = id;
          state.runLogLoaded = true;
          setRunLogContent(text);
          if (silent) {
            if (wasAtBottom) log.scrollTop = log.scrollHeight;
            else log.scrollTop = oldScroll;
          }
        } catch (err) {
          if (err.message === 'unauthorized') return;
          if (token !== state.runRequestId) return;
          state.runLogRunId = id;
          state.runLogLoaded = true;
          state.runLogText = '';
          log.textContent = `日志加载失败：${err.message}`;
          syncRunLogButtons();
          if (!silent) throw err;
          console.error(err);
        }
      }
      if (!silent) $('run-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
    } catch (err) {
      if (err.message !== 'unauthorized') {
        if (silent) console.error(err);
        else toast(err.message, true);
      }
    } finally {
      if (silent) state.runRefreshInFlight = false;
    }
  }

  async function openTaskFromRun(taskId) {
    try {
      const task = await api(`/tasks/${encodeURIComponent(taskId)}`);
      showView('tasks', { skipLoad: true });
      await loadTasks();
      state.detailTask = task;
      renderTaskDetail(task);
      $('task-detail').hidden = false;
      $('task-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  async function cancelRun(id) {
    try {
      await api(`/runs/${id}/cancel`, { method: 'POST' });
      toast('已请求取消');
      await loadRuns();
      if (state.currentRun && state.currentRun.id === id) await showRun(id);
    } catch (err) {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }
  }

  function setCheckinsError(message) {
    const node = $('checkins-error');
    node.textContent = message || '';
    node.hidden = !message;
  }

  function checkinScheduleText(schedule) {
    if (!schedule) return '—';
    const tz = schedule.timezone ? `（${schedule.timezone}）` : '';
    if (schedule.kind === 'cron') return `cron ${schedule.cron}${tz}`;
    if (schedule.kind === 'interval') return `每 ${schedule.interval_seconds}s${tz}`;
    if (schedule.kind === 'once') return `一次性${tz}`;
    return schedule.kind || '—';
  }

  async function loadCheckins() {
    if (state.checkinsLoading) return;
    state.checkinsLoading = true;
    setCheckinsError('');
    try {
      const data = await api('/checkins');
      state.checkins = data.items || [];
      state.checkinsLoaded = true;
      renderCheckins();
      if (data.warnings && data.warnings.length) {
        setCheckinsError(`部分插件加载失败：${data.warnings.join('；')}`);
      } else {
        setCheckinsError('');
      }
    } catch (err) {
      if (err.message !== 'unauthorized') {
        state.checkins = [];
        state.checkinsLoaded = true;
        renderCheckins();
        setCheckinsError(err.message);
      }
    } finally {
      state.checkinsLoading = false;
    }
  }

  function renderCheckins() {
    const list = $('checkins-list');
    clear(list);
    const present = new Set(state.checkins.map((plugin) => plugin.id));
    for (const pluginId of state.expandedCheckins) {
      if (!present.has(pluginId)) state.expandedCheckins.delete(pluginId);
    }
    $('checkins-empty').hidden = state.checkins.length !== 0;
    for (const plugin of state.checkins) {
      list.appendChild(renderCheckinCard(plugin));
    }
  }

  function renderCheckinCard(plugin) {
    const card = document.createElement('details');
    card.className = 'panel checkin-card';
    card.dataset.pluginId = plugin.id;
    card.open = state.expandedCheckins.has(plugin.id);
    card.addEventListener('toggle', () => {
      if (card.open) {
        state.expandedCheckins.add(plugin.id);
      } else {
        state.expandedCheckins.delete(plugin.id);
      }
    });

    const summary = document.createElement('summary');
    summary.className = 'checkin-summary';
    summary.appendChild(el('span', 'checkin-title', plugin.name));
    const chevron = el('span', 'checkin-chevron', '▸');
    chevron.setAttribute('aria-hidden', 'true');
    summary.appendChild(chevron);
    card.appendChild(summary);

    const detail = el('div', 'checkin-detail');
    if (plugin.description) {
      detail.appendChild(el('p', 'muted checkin-description', plugin.description));
    }

    const meta = el('div', 'meta');
    const configured = el('span');
    configured.appendChild(el('strong', '', '状态: '));
    configured.appendChild(el('span', `badge ${plugin.configured ? 'active' : 'disabled'}`,
      plugin.configured ? '已配置' : '未配置'));
    meta.appendChild(configured);
    if (plugin.paused) {
      const paused = el('span');
      paused.appendChild(el('strong', '', '调度: '));
      paused.appendChild(el('span', 'badge paused', '已暂停'));
      meta.appendChild(paused);
    }
    const schedule = el('span');
    schedule.appendChild(el('strong', '', '调度: '));
    schedule.appendChild(document.createTextNode(checkinScheduleText(plugin.schedule)));
    meta.appendChild(schedule);
    const next = el('span');
    next.appendChild(el('strong', '', '下次运行: '));
    next.appendChild(document.createTextNode(
      plugin.configured && plugin.enabled && !plugin.paused ? fmtDate(plugin.next_run_at) : '—',
    ));
    meta.appendChild(next);
    if (plugin.last_run) {
      const last = el('span', 'checkin-status');
      last.appendChild(el('strong', '', '最近运行: '));
      last.appendChild(statusBadge(plugin.last_run.status));
      last.appendChild(document.createTextNode(` ${fmtDate(plugin.last_run.created_at)}`));
      if (plugin.last_run.error) last.title = plugin.last_run.error;
      meta.appendChild(last);
    }
    detail.appendChild(meta);

    const form = document.createElement('form');
    form.className = 'checkin-form';
    const fields = el('div', 'checkin-fields');
    for (const field of plugin.fields || []) {
      const wrap = el('div', 'field');
      const id = `checkin-${plugin.id}-${field.key}`;
      const label = el('label', '', field.label || field.key);
      label.htmlFor = id;
      if (field.required) label.appendChild(el('span', 'muted', ' *'));
      wrap.appendChild(label);

      const savedSecret = !!field.secret && plugin.values && plugin.values[field.key] === '***';
      const savedValue = !savedSecret && plugin.values && Object.prototype.hasOwnProperty.call(plugin.values, field.key)
        ? String(plugin.values[field.key] ?? '')
        : '';
      const defaultValue = field.default || '';
      let input;
      if (field.type === 'select') {
        input = document.createElement('select');
        if (!defaultValue) {
          input.appendChild(new Option(field.required ? '请选择' : '未选择', ''));
        }
        for (const option of field.options || []) {
          input.appendChild(new Option(option.label || option.value, option.value));
        }
        input.value = savedValue || defaultValue;
        if (savedValue && input.value !== savedValue) {
          input.appendChild(new Option(`${savedValue}（当前不可用）`, savedValue));
          input.value = savedValue;
        }
        input.required = !!field.required && !savedSecret;
        input.disabled = false;
      } else if (field.type === 'checkbox') {
        input = document.createElement('input');
        input.type = 'checkbox';
        input.className = 'checkin-checkbox';
        const effective = savedValue !== '' ? savedValue : (defaultValue || 'false');
        input.checked = effective.toLowerCase() === 'true';
        input.required = !!field.required;
      } else if (field.type === 'textarea') {
        input = document.createElement('textarea');
        input.rows = 3;
        input.spellcheck = false;
        input.value = savedSecret ? '' : (savedValue !== '' ? savedValue : defaultValue);
        input.placeholder = savedSecret ? '已保存，留空保持不变' : (field.placeholder || '');
      } else {
        input = document.createElement('input');
        input.type = field.secret || field.type === 'password' ? 'password' : 'text';
        input.value = savedSecret ? '' : (savedValue !== '' ? savedValue : defaultValue);
        input.placeholder = savedSecret ? '已保存，留空保持不变' : (field.placeholder || (savedSecret ? '' : defaultValue));
        input.autocomplete = field.secret ? 'new-password' : 'off';
      }
      input.id = id;
      input.name = field.key;
      if (field.type !== 'select' && field.type !== 'checkbox') {
        input.required = !!field.required && !savedSecret;
      }
      wrap.appendChild(input);
      if (field.help) wrap.appendChild(el('div', 'checkin-help', field.help));
      if (savedSecret) wrap.appendChild(el('div', 'checkin-help', '已保存；留空保持不变。'));
      fields.appendChild(wrap);
    }
    form.appendChild(fields);

    const actions = el('div', 'checkin-actions');
    const save = el('button', 'primary', plugin.configured ? '保存修改' : '保存并启用');
    save.type = 'submit';
    actions.appendChild(save);
    if (plugin.configured) {
      const run = el('button', 'ghost', '立即签到');
      run.type = 'button';
      run.addEventListener('click', () => runCheckin(plugin).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      }));
      const history = el('button', 'ghost', '运行记录');
      history.type = 'button';
      history.addEventListener('click', () => showCheckinRuns(plugin).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      }));
      actions.append(run, history);
    }
    form.appendChild(actions);

    const formError = el('p', 'error');
    formError.hidden = true;
    form.appendChild(formError);
    form.addEventListener('submit', async (event) => {
      event.preventDefault();
      formError.hidden = true;
      formError.textContent = '';
      const values = {};
      for (const field of plugin.fields || []) {
        const node = form.elements.namedItem(field.key);
        if (!node) {
          values[field.key] = '';
        } else if (field.type === 'checkbox') {
          values[field.key] = node.checked ? 'true' : 'false';
        } else {
          values[field.key] = node.value;
        }
      }
      save.disabled = true;
      try {
        await api(`/checkins/${encodeURIComponent(plugin.id)}`, {
          method: 'PUT',
          body: { values },
        });
        toast('签到配置已保存');
        await refreshTaskOptions();
        await loadCheckins();
      } catch (err) {
        if (err.message !== 'unauthorized') {
          formError.textContent = err.message;
          formError.hidden = false;
        }
      } finally {
        save.disabled = false;
      }
    });
    detail.appendChild(form);
    card.appendChild(detail);
    return card;
  }

  async function runCheckin(plugin) {
    const result = await api(`/checkins/${encodeURIComponent(plugin.id)}/run`, { method: 'POST' });
    toast(`已触发 ${plugin.name}（${result.run_id.slice(0, 8)}）`);
    await refreshTaskOptions();
    showTaskRuns(plugin.task_id || '');
  }

  async function showCheckinRuns(plugin) {
    if (!plugin.task_id) return;
    await refreshTaskOptions();
    showTaskRuns(plugin.task_id);
  }

  function syncAlertOnSuccessOption() {
    $('task-alert-on-success').disabled = !$('task-alert-enabled').checked;
  }

  function setAlertSettingsError(message) {
    const node = $('alert-settings-error');
    node.textContent = message || '';
    node.hidden = !message;
  }

  function setAlertChannelMessage(message, isError) {
    const node = $('alert-notify-hub-channels-message');
    node.textContent = message || '';
    node.hidden = !message;
    node.classList.toggle('error-text', !!isError);
  }

  function renderAlertChannelList() {
    const container = $('alert-notify-hub-channels-list');
    clear(container);
    const channels = Array.isArray(state.alertChannelOptions) ? state.alertChannelOptions : [];
    for (const channel of channels) {
      const name = String((channel && (channel.name || channel.id)) || '').trim();
      if (!name) continue;
      const item = el('div', 'alert-channel-item');
      item.appendChild(el('span', 'alert-channel-name', name));
      const meta = [];
      if (channel.type) meta.push(String(channel.type));
      if (channel.min_severity) meta.push(`最低级别 ${channel.min_severity}`);
      if (channel.id && channel.id !== name) meta.push(`ID: ${channel.id}`);
      if (meta.length) item.appendChild(el('span', 'alert-channel-meta', meta.join(' · ')));
      container.appendChild(item);
    }
    container.hidden = !container.childElementCount;
  }

  async function loadAlertChannelList() {
    const requestId = ++state.alertChannelsRequestId;
    if (!state.alertHasSavedKey || !state.alertSavedURL) {
      state.alertChannelOptions = [];
      renderAlertChannelList();
      setAlertChannelMessage('保存 notify-hub 地址和发送密钥后可加载渠道列表', false);
      return;
    }
    setAlertChannelMessage('正在加载渠道…', false);
    try {
      const data = await api('/settings/alerts/notify-hub/channels');
      if (requestId !== state.alertChannelsRequestId) return;
      state.alertChannelOptions = Array.isArray(data && data.items) ? data.items : [];
      renderAlertChannelList();
      if (!state.alertChannelOptions.length) {
        setAlertChannelMessage('notify-hub 任务路由未返回可用渠道', false);
      } else {
        setAlertChannelMessage('', false);
      }
    } catch (err) {
      if (requestId !== state.alertChannelsRequestId || err.message === 'unauthorized') return;
      state.alertChannelOptions = [];
      renderAlertChannelList();
      setAlertChannelMessage(`加载渠道失败：${err.message}`, true);
    }
  }

  async function loadAlertSettings() {
    setAlertSettingsError('');
    const requestId = ++state.alertSettingsRequestId;
    state.alertChannelsRequestId += 1;
    try {
      const data = await api('/settings/alerts');
      if (requestId !== state.alertSettingsRequestId) return;
      const config = (data && data.notify_hub) || {};
      $('alert-notify-hub-enabled').checked = !!config.enabled;
      $('alert-notify-hub-url').value = config.url || '';
      $('alert-notify-hub-timeout').value = config.timeout_seconds || 25;
      const keyInput = $('alert-notify-hub-send-key');
      keyInput.value = '';
      const saved = config.send_key === '***';
      keyInput.placeholder = saved ? '已保存，留空保持不变' : 'nh_send_...';
      $('alert-notify-hub-key-help').hidden = !saved;
      state.alertHasSavedKey = saved;
      state.alertSavedURL = config.url || '';
      state.alertChannelOptions = [];
      renderAlertChannelList();
      await loadAlertChannelList();
    } catch (err) {
      if (requestId !== state.alertSettingsRequestId) return;
      if (err.message !== 'unauthorized') {
        setAlertSettingsError(err.message);
      }
    }
  }

  function renderFailureGroupOptions() {
    const select = $('failure-pool-group-filter');
    if (!select) return;
    const current = state.failurePoolGroup;
    clear(select);
    select.appendChild(new Option('全部任务组', ''));
    select.appendChild(new Option('未分组', 'none'));
    for (const group of state.taskGroups) {
      select.appendChild(new Option(group.name, group.id));
    }
    const valid = current === '' || current === 'none' ||
      state.taskGroups.some((group) => group.id === current);
    select.value = valid ? current : '';
    if (!valid) state.failurePoolGroup = '';
  }

  function setFailurePoolError(message) {
    const node = $('failure-pool-error');
    node.textContent = message || '';
    node.hidden = !message;
  }

  function updateFailurePoolBadge(count) {
    state.failurePoolOpenTotal = count;
    const badge = $('failure-pool-badge');
    badge.textContent = String(count);
    badge.hidden = count <= 0;
    const pageCount = $('failure-pool-open-count');
    pageCount.textContent = `${count} 个待处理`;
    pageCount.hidden = count <= 0;
  }

  async function loadFailurePoolBadge() {
    const requestId = ++state.failurePoolBadgeRequestId;
    state.lastFailurePoolBadgeAt = Date.now();
    const data = await api('/failure-pool?state=open&page_size=1');
    if (requestId !== state.failurePoolBadgeRequestId) return;
    updateFailurePoolBadge(Number(data && data.total) || 0);
  }

  async function loadFailurePool(page = state.failurePoolPage) {
    const requestId = ++state.failurePoolRequestId;
    state.failurePoolLoading = true;
    state.lastFailurePoolPollAt = Date.now();
    setFailurePoolError('');
    try {
      if (!state.taskGroupsLoaded) {
        try {
          await loadTaskGroups();
        } catch (err) {
          if (err.message === 'unauthorized') throw err;
        }
      }
      renderFailureGroupOptions();
      const targetPage = Math.max(1, Number(page) || 1);
      const params = new URLSearchParams();
      if (state.failurePoolState) params.set('state', state.failurePoolState);
      if (state.failurePoolGroup) params.set('group_id', state.failurePoolGroup);
      params.set('page', String(targetPage));
      params.set('page_size', String(PAGE_SIZE));
      const data = await api(`/failure-pool?${params.toString()}`);
      if (requestId !== state.failurePoolRequestId) return;
      const items = Array.isArray(data && data.items) ? data.items : [];
      const total = Number(data && data.total) || 0;
      const currentPage = Number(data && data.page) || targetPage;
      if (items.length === 0 && currentPage > 1 && total > 0) {
        state.failurePoolLoading = false;
        return loadFailurePool(currentPage - 1);
      }
      state.failurePool = items;
      state.failurePoolPage = currentPage;
      state.failurePoolTotal = total;
      state.failurePoolLoaded = true;
      renderFailurePool();
      $('failure-pool-last-refresh').textContent = `上次刷新：${new Date().toLocaleTimeString()}`;
      if (state.failurePoolState === 'open' && !state.failurePoolGroup) {
        updateFailurePoolBadge(total);
      }
    } catch (err) {
      if (requestId === state.failurePoolRequestId) {
        setFailurePoolError(err.message || '加载失败任务池失败');
        if (!state.failurePoolLoaded) {
          clear($('failure-pool-body'));
          $('failure-pool-empty').hidden = true;
        }
      }
      throw err;
    } finally {
      if (requestId === state.failurePoolRequestId) state.failurePoolLoading = false;
    }
  }

  function renderFailurePool() {
    const body = $('failure-pool-body');
    clear(body);
    for (const item of state.failurePool) {
      const row = document.createElement('tr');
      row.dataset.failureId = item.id;
      row.dataset.taskId = item.task_id;

      const taskCell = el('td');
      const nameButton = el('button', 'name-link', item.task_name || item.task_id);
      nameButton.type = 'button';
      nameButton.addEventListener('click', () => {
        showView('tasks', { skipLoad: true });
        showTaskDetail({ id: item.task_id });
      });
      taskCell.appendChild(nameButton);
      taskCell.appendChild(el('div', 'muted', item.task_type || ''));

      const groupCell = el('td', '', item.group_name || '未分组');
      const stateCell = el('td');
      const stateBadge = el('span', `badge failure-state-${item.state}`, failureStateLabel(item.state));
      stateBadge.title = `失败处理状态：${failureStateLabel(item.state)}`;
      stateCell.appendChild(stateBadge);
      if (item.status) {
        stateCell.appendChild(el('div', 'muted', runStatusLabel(item.status)));
      }

      const lastCell = el('td', '', fmtDate(item.last_failed_at));
      lastCell.title = fmtDate(item.last_failed_at);
      const countCell = el('td', '', `${item.failure_count} 次`);
      const errorCell = el('td');
      const error = el('div', 'failure-error-cell', item.error_summary || '—');
      error.title = item.error_summary || '';
      errorCell.appendChild(error);

      const actions = el('td', 'right failure-actions');
      if (item.latest_run_id) {
        const runButton = el('button', 'small ghost', '运行详情');
        runButton.type = 'button';
        runButton.addEventListener('click', () => {
          showView('runs');
          showRun(item.latest_run_id);
        });
        actions.appendChild(runButton);
      }
      if (item.state === 'open') {
        const ignore = el('button', 'small ghost', '忽略');
        ignore.type = 'button';
        ignore.addEventListener('click', () => performFailurePoolAction(item, 'ignore'));
        const handle = el('button', 'small ghost', '已处理');
        handle.type = 'button';
        handle.addEventListener('click', () => performFailurePoolAction(item, 'handle'));
        actions.append(ignore, handle);
      } else if (item.state === 'ignored' || item.state === 'handled') {
        const restore = el('button', 'small ghost', '恢复监控');
        restore.type = 'button';
        restore.addEventListener('click', () => performFailurePoolAction(item, 'restore'));
        actions.appendChild(restore);
      }
      if (actions.childElementCount === 0) actions.appendChild(el('span', 'muted', '—'));

      row.append(taskCell, groupCell, stateCell, lastCell, countCell, errorCell, actions);
      body.appendChild(row);
    }
    const empty = $('failure-pool-empty');
    empty.hidden = state.failurePool.length !== 0;
    const isDefaultFilter = state.failurePoolState === 'open' && !state.failurePoolGroup;
    empty.textContent = isDefaultFilter ? '当前没有待处理异常任务。' : '当前筛选条件下没有失败任务。';
    const pages = Math.max(1, Math.ceil(state.failurePoolTotal / PAGE_SIZE));
    $('failure-pool-page-label').textContent =
      `${state.failurePoolPage} / ${pages} 页 · 共 ${state.failurePoolTotal} 条`;
    $('failure-pool-prev').disabled = state.failurePoolPage <= 1;
    $('failure-pool-next').disabled = state.failurePoolPage * PAGE_SIZE >= state.failurePoolTotal;
  }

  async function performFailurePoolAction(item, action) {
    try {
      const updated = await api(`/failure-pool/${encodeURIComponent(item.id)}/${action}`, { method: 'POST' });
      const message = action === 'ignore' ? '已忽略该任务异常'
        : action === 'handle' ? '已标记为已处理' : '已恢复监控';
      if (updated && item.state !== 'open' && updated.state === 'open') {
        updateFailurePoolBadge(state.failurePoolOpenTotal + 1);
      } else if (updated && item.state === 'open' && updated.state !== 'open') {
        updateFailurePoolBadge(Math.max(0, state.failurePoolOpenTotal - 1));
      }
      const states = String(state.failurePoolState || '').split(',').map((value) => value.trim());
      if (updated && states.includes(updated.state)) {
        const index = state.failurePool.findIndex((entry) => entry.id === updated.id);
        if (index >= 0) {
          state.failurePool[index] = updated;
        } else {
          state.failurePool = [updated, ...state.failurePool];
          state.failurePoolTotal += 1;
        }
      } else {
        const before = state.failurePool.length;
        state.failurePool = state.failurePool.filter((entry) => entry.id !== item.id);
        if (state.failurePool.length < before) {
          state.failurePoolTotal = Math.max(0, state.failurePoolTotal - 1);
        }
      }
      renderFailurePool();
      toast(message);
    } catch (err) {
      if (err.message !== 'unauthorized') {
        setFailurePoolError(err.message);
        toast(err.message, true);
      }
    }
  }

  async function submitAlertSettings(event) {
    event.preventDefault();
    if (!isAdmin()) return;
    setAlertSettingsError('');
    const body = {
      notify_hub: {
        enabled: $('alert-notify-hub-enabled').checked,
        url: $('alert-notify-hub-url').value.trim(),
        timeout_seconds: Number($('alert-notify-hub-timeout').value),
        send_key: $('alert-notify-hub-send-key').value,
      },
    };
    try {
      await api('/settings/alerts', { method: 'PUT', body });
      toast('告警设置已保存');
      await loadAlertSettings();
    } catch (err) {
      if (err.message !== 'unauthorized') {
        setAlertSettingsError(err.message);
      }
    } finally {
      $('alert-notify-hub-send-key').value = '';
    }
  }

  function bindEvents() {
    $('login-form').addEventListener('submit', login);
    $('password-form').addEventListener('submit', submitPasswordChange);
    $('password-cancel').addEventListener('click', cancelPasswordChange);
    $('password-logout').addEventListener('click', logout);
    $('change-password-btn').addEventListener('click', () => showPasswordChange(false));
    $('logout-btn').addEventListener('click', logout);
    $('tab-tasks').addEventListener('click', () => showView('tasks'));
    $('tab-runs').addEventListener('click', () => showView('runs'));
    $('tab-failures').addEventListener('click', () => showView('failures'));
    $('tab-checkins').addEventListener('click', () => showView('checkins'));
    $('tab-alerts').addEventListener('click', () => showView('alerts'));
    $('refresh-failures-btn').addEventListener('click', () => {
      loadTaskGroups()
        .then(() => loadFailurePool(state.failurePoolPage))
        .catch((err) => {
          if (err.message !== 'unauthorized') toast(err.message, true);
        });
    });
    $('failure-pool-state-filter').addEventListener('change', () => {
      state.failurePoolState = $('failure-pool-state-filter').value;
      state.failurePoolPage = 1;
      loadFailurePool(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('failure-pool-group-filter').addEventListener('change', () => {
      state.failurePoolGroup = $('failure-pool-group-filter').value;
      state.failurePoolPage = 1;
      loadFailurePool(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('failure-pool-prev').addEventListener('click', () => {
      if (state.failurePoolPage > 1) {
        loadFailurePool(state.failurePoolPage - 1).catch((err) => {
          if (err.message !== 'unauthorized') toast(err.message, true);
        });
      }
    });
    $('failure-pool-next').addEventListener('click', () => {
      if (state.failurePoolPage * PAGE_SIZE < state.failurePoolTotal) {
        loadFailurePool(state.failurePoolPage + 1).catch((err) => {
          if (err.message !== 'unauthorized') toast(err.message, true);
        });
      }
    });
    $('refresh-checkins-btn').addEventListener('click', () => loadCheckins().catch((err) => {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }));
    $('refresh-alerts-btn').addEventListener('click', () => loadAlertSettings());
    $('alert-settings-form').addEventListener('submit', submitAlertSettings);
    $('task-alert-enabled').addEventListener('change', syncAlertOnSuccessOption);
    $('alert-notify-hub-channels-refresh').addEventListener('click', () => {
      loadAlertChannelList();
    });
    $('refresh-tasks-btn').addEventListener('click', () => {
      loadTaskGroups()
        .then(() => loadTasks())
        .catch((err) => {
          if (err.message !== 'unauthorized') toast(err.message, true);
        });
    });
    $('tasks-group-filter').addEventListener('change', () => {
      state.tasksGroup = $('tasks-group-filter').value;
      if (state.tasksGroup) state.collapsedTaskGroups.delete(state.tasksGroup);
      loadTasks().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('task-groups-manage-btn').addEventListener('click', () => {
      const panel = $('task-groups-panel');
      if (!panel.hidden) {
        closeTaskGroupsPanel();
        return;
      }
      panel.hidden = false;
      $('task-groups-manage-btn').setAttribute('aria-expanded', 'true');
      setTaskGroupError('');
      loadTaskGroups().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('task-groups-close').addEventListener('click', closeTaskGroupsPanel);
    $('task-group-form').addEventListener('submit', submitTaskGroup);
    $('task-group-edit-cancel').addEventListener('click', resetTaskGroupForm);
    $('new-task-btn').addEventListener('click', () => openTaskForm(null));
    $('task-detail-close').addEventListener('click', hideTaskDetail);
    $('task-detail-edit').addEventListener('click', () => {
      if (state.detailTask) openTaskForm(state.detailTask);
    });
    $('task-detail-run').addEventListener('click', () => {
      if (state.detailTask) runTask(state.detailTask);
    });
    $('task-form-cancel').addEventListener('click', hideTaskForm);
    $('task-form-cancel-2').addEventListener('click', hideTaskForm);
    $('task-form').addEventListener('submit', submitTask);
    $('task-schedule-kind').addEventListener('change', syncScheduleFields);
    $('task-type').addEventListener('change', () => {
      if (!state.editingTaskId) $('task-config').value = configText($('task-type').value);
    });
    $('refresh-runs-btn').addEventListener('click', () => {
      loadRuns().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
      if (state.currentRun) showRun(state.currentRun.id, { silent: true });
    });
    $('runs-auto-refresh-toggle').addEventListener('click', () => {
      setRunsAutoRefreshPaused(!state.runsAutoRefreshPaused);
    });
    document.querySelectorAll('[data-runs-quick]').forEach((chip) => {
      chip.addEventListener('click', () => {
        applyRunQuickView(chip.dataset.runsQuick).catch((err) => {
          if (err.message !== 'unauthorized') toast(err.message, true);
        });
      });
    });
    $('runs-task-filter').addEventListener('change', () => {
      state.runsTask = $('runs-task-filter').value;
      state.runsPage = 1;
      updateRunQuickChips();
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-status-filter').addEventListener('change', () => {
      state.runsStatus = $('runs-status-filter').value;
      state.runsPage = 1;
      updateRunQuickChips();
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-alert-status-filter').addEventListener('change', () => {
      state.runsAlertStatus = $('runs-alert-status-filter').value;
      state.runsPage = 1;
      updateRunQuickChips();
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-trigger-filter').addEventListener('change', () => {
      state.runsTrigger = $('runs-trigger-filter').value;
      state.runsPage = 1;
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-range-filter').addEventListener('change', () => {
      state.runsRange = $('runs-range-filter').value;
      $('runs-custom-range').hidden = state.runsRange !== 'custom';
      if (state.runsRange !== 'custom') {
        state.runsFrom = '';
        state.runsTo = '';
        $('runs-from-filter').value = '';
        $('runs-to-filter').value = '';
      }
      state.runsPage = 1;
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    const onCustomRangeChange = () => {
      state.runsFrom = $('runs-from-filter').value;
      state.runsTo = $('runs-to-filter').value;
      state.runsPage = 1;
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    };
    $('runs-from-filter').addEventListener('change', onCustomRangeChange);
    $('runs-to-filter').addEventListener('change', onCustomRangeChange);
    $('runs-page-size-filter').addEventListener('change', () => {
      const value = Number($('runs-page-size-filter').value);
      state.runsPageSize = Number.isFinite(value) && value > 0 ? value : PAGE_SIZE;
      state.runsPage = 1;
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    const resetFiltersAction = () => resetRunFilters().catch((err) => {
      if (err.message !== 'unauthorized') toast(err.message, true);
    });
    $('runs-reset-filters').addEventListener('click', resetFiltersAction);
    $('runs-clear-filters').addEventListener('click', resetFiltersAction);
    $('runs-prev').addEventListener('click', () => {
      if (state.runsPage > 1) loadRuns(state.runsPage - 1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-next').addEventListener('click', () => {
      if (state.runsPage * state.runsPageSize < state.runsTotal) loadRuns(state.runsPage + 1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('run-close-btn').addEventListener('click', closeRunDetail);
    $('run-cancel-btn').addEventListener('click', () => {
      if (state.currentRun) cancelRun(state.currentRun.id);
    });
    $('run-log-search').addEventListener('input', () => {
      state.runLogSearch = $('run-log-search').value;
      state.runLogMatchIndex = 0;
      renderRunLog();
      scrollToRunLogMatch();
    });
    $('run-log-prev-match').addEventListener('click', () => stepRunLogMatch(-1));
    $('run-log-next-match').addEventListener('click', () => stepRunLogMatch(1));
    $('run-log-lines').addEventListener('change', () => {
      const value = Number($('run-log-lines').value);
      state.runLogLines = Number.isFinite(value) && value > 0 ? value : 500;
      refreshRunLog();
    });
    $('run-log-refresh-btn').addEventListener('click', () => {
      refreshRunLog();
    });
    $('run-log-copy-btn').addEventListener('click', async () => {
      if (!state.runLogText) {
        toast('没有可复制的日志', true);
        return;
      }
      try {
        await copyText(state.runLogText);
        toast('日志已复制');
      } catch (err) {
        toast(`复制失败：${err.message}`, true);
      }
    });
    $('run-log-download-btn').addEventListener('click', () => {
      if (!state.runLogText) {
        toast('没有可下载的日志', true);
        return;
      }
      const blob = new Blob([state.runLogText], { type: 'text/plain;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const link = document.createElement('a');
      link.href = url;
      link.download = `run-${state.currentRun ? state.currentRun.id : 'log'}.log`;
      document.body.appendChild(link);
      link.click();
      link.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 0);
      toast('日志已开始下载');
    });
    $('run-log-wrap').addEventListener('change', () => {
      state.runLogWrap = $('run-log-wrap').checked;
      $('run-log').classList.toggle('nowrap', !state.runLogWrap);
    });
  }

  window.addEventListener('DOMContentLoaded', () => {
    bindEvents();
    loadSession();
  });
})();
