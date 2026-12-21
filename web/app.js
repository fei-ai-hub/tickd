(() => {
  'use strict';

  const API = '/api/v1';
  const PAGE_SIZE = 20;
  const POLL_MS = 5000;

  const state = {
    csrf: '',
    role: '',
    username: '',
    mustChangePassword: false,
    passwordMode: '',
    tasks: [],
    taskGroups: [],
    taskGroupsLoaded: false,
    taskOptions: [],
    tasksPage: 1,
    tasksTotal: 0,
    tasksGroup: '',
    editingGroupId: null,
    runsPage: 1,
    runsTotal: 0,
    runsTask: '',
    runsStatus: '',
    checkins: [],
    checkinsLoaded: false,
    checkinsLoading: false,
    currentView: 'tasks',
    editingTaskId: null,
    detailTask: null,
    currentRun: null,
    pollHandle: null,
    loading: false,
    alertChannelOptions: [],
    alertSelectedChannels: [],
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

  const ALERT_STATUS_LABELS = {
    '': '—',
    disabled: '已关闭',
    unconfigured: '未配置告警',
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
    disabled: '任务未开启告警',
    unconfigured: '未配置告警目标',
    pending: '等待投递',
    dropped: '队列已满被丢弃',
    failed: '无目标投递明细',
  };

  function alertStatusLabel(status) {
    const key = status || '';
    return ALERT_STATUS_LABELS[key] || String(status);
  }

  function alertDeliveryStatusLabel(status) {
    return ALERT_DELIVERY_STATUS_LABELS[status] || String(status || '—');
  }

  function alertStatusBadge(status) {
    if (!status) return el('span', 'muted', '—');
    const safe = String(status).replace(/[^a-z_]/g, '');
    return el('span', `badge alert-${safe}`, alertStatusLabel(status));
  }

  function alertSummaryNote(status) {
    return ALERT_SUMMARY_NOTES[status] || alertStatusLabel(status);
  }

  function statusBadge(status) {
    const safe = String(status || 'unknown').replace(/[^a-z_]/g, '');
    return el('span', `badge ${safe}`, status);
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
      if (state.currentView === 'checkins' || state.currentView === 'alerts') return;
      const job = state.currentView === 'runs' ? loadRuns() : loadTasks();
      job.catch((err) => {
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
    state.tasksGroup = '';
    state.editingGroupId = null;
    state.taskOptions = [];
    state.tasksPage = 1;
    state.tasksTotal = 0;
    state.runsPage = 1;
    state.runsTotal = 0;
    state.runsTask = '';
    state.runsStatus = '';
    state.checkins = [];
    state.checkinsLoaded = false;
    state.checkinsLoading = false;
    clear($('tasks-body'));
    clear($('task-groups-list'));
    clear($('tasks-group-filter'));
    clear($('task-group-select'));
    clear($('runs-body'));
    clear($('checkins-list'));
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
    $('tasks-page-label').textContent = '';
    $('runs-page-label').textContent = '';
    $('runs-task-filter').value = '';
    $('runs-status-filter').value = '';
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
    $('run-log').textContent = '';
    $('run-alert-detail').hidden = true;
    clear($('run-alert-list'));
    $('task-form').reset();
    $('task-alert-enabled').checked = true;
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
    state.alertSelectedChannels = [];
    state.alertHasSavedKey = false;
    state.alertSavedURL = '';
    state.alertSettingsRequestId += 1;
    state.alertChannelsRequestId += 1;
    clear($('alert-notify-hub-channels-options'));
    $('alert-notify-hub-channels-summary').textContent = '请选择渠道';
    closeAlertChannelDropdown();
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
    showLogin('');
  }

  async function loadSession() {
    try {
      const resp = await fetch(API + '/session', { credentials: 'same-origin' });
      if (resp.status === 401) {
        showLogin('');
        return;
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
    showView('tasks');
    await refreshTaskOptions();
    await loadRuns();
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
    if (!isAdmin()) {
      $('task-form-panel').hidden = true;
      closeTaskGroupsPanel();
    }
  }

  function showView(view) {
    if ((view === 'checkins' || view === 'alerts') && !isAdmin()) view = 'tasks';
    state.currentView = view;
    $('tab-tasks').classList.toggle('active', view === 'tasks');
    $('tab-runs').classList.toggle('active', view === 'runs');
    $('tab-checkins').classList.toggle('active', view === 'checkins');
    $('tab-alerts').classList.toggle('active', view === 'alerts');
    $('tab-tasks').setAttribute('aria-selected', view === 'tasks' ? 'true' : 'false');
    $('tab-runs').setAttribute('aria-selected', view === 'runs' ? 'true' : 'false');
    $('tab-checkins').setAttribute('aria-selected', view === 'checkins' ? 'true' : 'false');
    $('tab-alerts').setAttribute('aria-selected', view === 'alerts' ? 'true' : 'false');
    $('view-tasks').hidden = view !== 'tasks';
    $('view-runs').hidden = view !== 'runs';
    $('view-checkins').hidden = view !== 'checkins';
    $('view-alerts').hidden = view !== 'alerts';
    if (view === 'tasks') {
      loadTasks().catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    }
    if (view === 'runs') {
      loadRuns().catch((err) => {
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
    filter.style.width = 'auto';
    clear(filter);
    filter.appendChild(new Option('全部任务组', ''));
    filter.appendChild(new Option('未分组', 'none'));
    for (const group of state.taskGroups) {
      filter.appendChild(new Option(group.name, group.id));
    }
    filter.value = state.tasksGroup;
    if (filter.value !== state.tasksGroup) {
      state.tasksGroup = '';
      state.tasksPage = 1;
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

  async function loadTaskGroups() {
    const data = await api('/task-groups');
    state.taskGroups = Array.isArray(data && data.items) ? data.items : [];
    state.taskGroupsLoaded = true;
    if (state.tasksGroup && state.tasksGroup !== 'none' &&
      !state.taskGroups.some((group) => group.id === state.tasksGroup)) {
      state.tasksGroup = '';
      state.tasksPage = 1;
    }
    renderTaskGroups();
    return state.taskGroups;
  }

  async function ensureTaskGroups() {
    if (!state.taskGroupsLoaded) {
      await loadTaskGroups();
    }
  }

  async function loadTasks(page = state.tasksPage) {
    state.loading = true;
    try {
      await ensureTaskGroups();
      let path = `/tasks?page=${page}&page_size=${PAGE_SIZE}`;
      if (state.tasksGroup) {
        path += `&group_id=${encodeURIComponent(state.tasksGroup)}`;
      }
      const data = await api(path);
      state.tasksPage = data.page || page;
      state.tasksTotal = data.total || 0;
      state.tasks = data.items || [];
      if (state.tasks.length === 0 && state.tasksPage > 1 && state.tasksTotal > 0) {
        state.loading = false;
        return loadTasks(state.tasksPage - 1);
      }
      renderTasks();
    } finally {
      state.loading = false;
    }
  }

  function renderTasks() {
    const body = $('tasks-body');
    clear(body);
    for (const task of state.tasks) {
      const row = document.createElement('tr');
      const name = el('td');
      const nameButton = el('button', 'name-link', task.name);
      nameButton.type = 'button';
      nameButton.title = '查看任务详情';
      nameButton.addEventListener('click', () => showTaskDetail(task));
      name.appendChild(nameButton);
      if (task.description) {
        name.appendChild(el('div', 'muted', task.description));
      }
      const group = el('td', '', taskGroupLabel(task));
      const type = el('td', '', task.type);
      const schedule = el('td', '', scheduleText(task.schedule));
      const status = el('td');
      status.appendChild(el('span', `badge ${taskState(task)}`, taskState(task)));
      const next = el('td', '', task.enabled ? fmtDate(task.next_run_at) : '—');
      const actions = el('td', 'right');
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
      history.addEventListener('click', () => {
        state.runsTask = task.id;
        $('runs-task-filter').value = task.id;
        state.runsPage = 1;
        showView('runs');
      });
      actions.appendChild(history);
      row.append(name, group, type, schedule, status, next, actions);
      body.appendChild(row);
    }
    $('tasks-empty').hidden = state.tasks.length !== 0;
    $('tasks-page-label').textContent = `${state.tasksPage} / ${Math.max(1, Math.ceil(state.tasksTotal / PAGE_SIZE))} 页 · 共 ${state.tasksTotal} 条`;
    $('tasks-prev').disabled = state.tasksPage <= 1;
    $('tasks-next').disabled = state.tasksPage * PAGE_SIZE >= state.tasksTotal;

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
      state.runsTask = task.id;
      $('runs-task-filter').value = task.id;
      state.runsPage = 1;
      showView('runs');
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

  async function loadRuns(page = state.runsPage) {
    state.loading = true;
    try {
      const params = new URLSearchParams({
        page: String(page),
        page_size: String(PAGE_SIZE),
      });
      if (state.runsTask) params.set('task_id', state.runsTask);
      if (state.runsStatus) params.set('status', state.runsStatus);
      const data = await api(`/runs?${params.toString()}`);
      state.runsPage = data.page || page;
      state.runsTotal = data.total || 0;
      if ((data.items || []).length === 0 && state.runsPage > 1 && state.runsTotal > 0) {
        state.loading = false;
        return loadRuns(state.runsPage - 1);
      }
      renderRuns(data.items || []);
    } finally {
      state.loading = false;
    }
  }

  function renderRuns(runs) {
    const body = $('runs-body');
    clear(body);
    for (const run of runs) {
      const row = document.createElement('tr');
      const time = el('td', '', fmtDate(run.created_at));
      const task = el('td');
      task.appendChild(el('strong', '', run.task_name || run.task_id));
      task.appendChild(el('div', 'muted', run.task_type));
      const status = el('td');
      status.appendChild(statusBadge(run.status));
      const alert = el('td');
      alert.appendChild(alertStatusBadge(run.alert_status));
      const trigger = el('td', '', run.trigger);
      const attempt = el('td', '', String(run.attempt));
      const duration = el('td', '', fmtDuration(run.duration_ms));
      const actions = el('td', 'right');
      const log = el('button', 'small ghost', '日志');
      log.addEventListener('click', () => showRun(run.id));
      actions.appendChild(log);
      if (run.status === 'queued' || run.status === 'running') {
        const cancel = el('button', 'small danger', '取消');
        cancel.addEventListener('click', () => cancelRun(run.id));
        actions.appendChild(cancel);
      }
      row.append(time, task, status, alert, trigger, attempt, duration, actions);
      body.appendChild(row);
    }
    $('runs-empty').hidden = runs.length !== 0;
    $('runs-page-label').textContent = `${state.runsPage} / ${Math.max(1, Math.ceil(state.runsTotal / PAGE_SIZE))} 页 · 共 ${state.runsTotal} 条`;
    $('runs-prev').disabled = state.runsPage <= 1;
    $('runs-next').disabled = state.runsPage * PAGE_SIZE >= state.runsTotal;
  }

  function clearRunAlertDetail() {
    $('run-alert-detail').hidden = true;
    clear($('run-alert-list'));
  }

  async function showRun(id) {
    clearRunAlertDetail();
    try {
      const run = await api(`/runs/${id}`);
      state.currentRun = run;
      $('run-detail').hidden = false;
      $('run-detail-title').textContent = `运行 ${run.id.slice(0, 8)}`;
      const meta = $('run-detail-meta');
      clear(meta);
      const add = (label, value) => {
        const item = el('span');
        item.appendChild(el('strong', '', `${label}: `));
        item.appendChild(document.createTextNode(value));
        meta.appendChild(item);
      };
      add('任务', `${run.task_name}（${run.task_type}）`);
      add('状态', run.status);
      add('告警', alertStatusLabel(run.alert_status));
      add('触发', run.trigger);
      add('尝试', String(run.attempt));
      add('计划时间', fmtDate(run.scheduled_at));
      add('开始', fmtDate(run.started_at));
      add('结束', fmtDate(run.finished_at));
      add('耗时', fmtDuration(run.duration_ms));
      if (run.exit_code !== undefined) add('退出码', String(run.exit_code));
      if (run.http_status !== undefined) add('HTTP', String(run.http_status));
      if (run.reason) add('原因', run.reason);
      if (run.error) add('错误', run.error);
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
      const cancel = $('run-cancel-btn');
      cancel.hidden = !(run.status === 'queued' || run.status === 'running');
      const log = $('run-log');
      if (run.log_available === false) {
        log.textContent = '（无日志）';
        $('run-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
        return;
      }
      log.textContent = '加载日志中…';
      const resp = await fetch(`${API}/runs/${id}/log?tail_lines=500`, { credentials: 'same-origin' });
      if (resp.status === 401) {
        showLogin('会话已失效，请重新登录。');
        return;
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
      log.textContent = await resp.text();
      if (!log.textContent) log.textContent = '（无日志）';
      $('run-detail').scrollIntoView({ behavior: 'smooth', block: 'start' });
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
    $('checkins-empty').hidden = state.checkins.length !== 0;
    for (const plugin of state.checkins) {
      list.appendChild(renderCheckinCard(plugin));
    }
  }

  function renderCheckinCard(plugin) {
    const panel = el('div', 'panel checkin-card');
    const head = el('div', 'panel-head');
    const info = el('div');
    info.appendChild(el('h2', '', plugin.name));
    if (plugin.description) info.appendChild(el('p', 'muted', plugin.description));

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
    info.appendChild(meta);
    head.appendChild(info);
    panel.appendChild(head);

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
    panel.appendChild(form);
    return panel;
  }

  async function runCheckin(plugin) {
    const result = await api(`/checkins/${encodeURIComponent(plugin.id)}/run`, { method: 'POST' });
    toast(`已触发 ${plugin.name}（${result.run_id.slice(0, 8)}）`);
    await refreshTaskOptions();
    state.runsTask = plugin.task_id || '';
    $('runs-task-filter').value = state.runsTask;
    state.runsPage = 1;
    showView('runs');
  }

  async function showCheckinRuns(plugin) {
    if (!plugin.task_id) return;
    await refreshTaskOptions();
    state.runsTask = plugin.task_id;
    $('runs-task-filter').value = plugin.task_id;
    state.runsPage = 1;
    showView('runs');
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

  function closeAlertChannelDropdown() {
    const dropdown = $('alert-notify-hub-channels-dropdown');
    if (dropdown) dropdown.hidden = true;
    const toggle = $('alert-notify-hub-channels-toggle');
    if (toggle) toggle.setAttribute('aria-expanded', 'false');
  }

  function alertChannelValue(channel) {
    return String((channel && (channel.name || channel.id)) || '').trim();
  }

  function updateAlertChannelSummary() {
    const selected = state.alertSelectedChannels;
    const summary = $('alert-notify-hub-channels-summary');
    if (!selected.length) {
      summary.textContent = '请选择渠道';
    } else if (selected.length <= 2) {
      summary.textContent = selected.join('、');
    } else {
      summary.textContent = `${selected.slice(0, 2).join('、')} 等 ${selected.length} 个`;
    }
  }

  function renderAlertChannelOptions() {
    const container = $('alert-notify-hub-channels-options');
    clear(container);

    const options = [];
    const seen = new Set();
    for (const channel of state.alertChannelOptions) {
      const value = alertChannelValue(channel);
      if (!value) continue;
      const key = value.toLowerCase();
      if (seen.has(key)) continue;
      const meta = [channel.type || '', channel.id ? `ID: ${channel.id}` : '']
        .filter(Boolean)
        .join(' · ');
      options.push({ value, meta, unavailable: false });
      seen.add(key);
    }

    const canonicalSelected = [];
    const selectedKeys = new Set();
    for (const raw of state.alertSelectedChannels) {
      const trimmed = String(raw || '').trim();
      if (!trimmed) continue;
      const low = trimmed.toLowerCase();
      let matched = '';
      for (const channel of state.alertChannelOptions) {
        const value = alertChannelValue(channel);
        if (!value) continue;
        const id = String(channel.id || '').trim().toLowerCase();
        if (low === value.toLowerCase() || (id && low === id)) {
          matched = value;
          break;
        }
      }
      const finalValue = matched || trimmed;
      const key = finalValue.toLowerCase();
      if (selectedKeys.has(key)) continue;
      selectedKeys.add(key);
      canonicalSelected.push(finalValue);
      if (!matched && !seen.has(key)) {
        options.push({ value: finalValue, meta: '当前不可用', unavailable: true });
        seen.add(key);
      }
    }
    state.alertSelectedChannels = canonicalSelected;

    for (const option of options) {
      const label = el('label', 'multi-select-option');
      const checkbox = document.createElement('input');
      checkbox.type = 'checkbox';
      checkbox.value = option.value;
      checkbox.setAttribute('value', option.value);
      checkbox.checked = selectedKeys.has(option.value.toLowerCase());
      checkbox.addEventListener('change', () => {
        const key = option.value.toLowerCase();
        const next = state.alertSelectedChannels.filter((value) => value.toLowerCase() !== key);
        if (checkbox.checked) next.push(option.value);
        state.alertSelectedChannels = next;
        updateAlertChannelSummary();
      });
      const text = el('span', 'multi-select-option-text');
      text.appendChild(el('span', '', option.value));
      if (option.meta) text.appendChild(el('span', 'multi-select-option-meta', option.meta));
      label.append(checkbox, text);
      container.appendChild(label);
    }
    $('alert-notify-hub-channels-empty').hidden = options.length > 0;
    updateAlertChannelSummary();
  }

  async function loadAlertChannelList() {
    closeAlertChannelDropdown();
    const requestId = ++state.alertChannelsRequestId;
    if (!state.alertHasSavedKey || !state.alertSavedURL) {
      state.alertChannelOptions = [];
      renderAlertChannelOptions();
      setAlertChannelMessage('保存 notify-hub 地址和发送密钥后可加载渠道列表', false);
      return;
    }
    setAlertChannelMessage('正在加载渠道…', false);
    try {
      const data = await api('/settings/alerts/notify-hub/channels');
      if (requestId !== state.alertChannelsRequestId) return;
      state.alertChannelOptions = Array.isArray(data && data.items) ? data.items : [];
      renderAlertChannelOptions();
      if (!state.alertChannelOptions.length) {
        setAlertChannelMessage('notify-hub 未返回可用渠道', false);
      } else {
        setAlertChannelMessage('', false);
      }
    } catch (err) {
      if (requestId !== state.alertChannelsRequestId || err.message === 'unauthorized') return;
      state.alertChannelOptions = [];
      renderAlertChannelOptions();
      setAlertChannelMessage(`加载渠道失败：${err.message}`, true);
    }
  }

  async function loadAlertSettings() {
    setAlertSettingsError('');
    closeAlertChannelDropdown();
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
      state.alertSelectedChannels = Array.isArray(config.channels) ? config.channels.slice() : [];
      renderAlertChannelOptions();
      await loadAlertChannelList();
    } catch (err) {
      if (requestId !== state.alertSettingsRequestId) return;
      if (err.message !== 'unauthorized') {
        setAlertSettingsError(err.message);
      }
    }
  }

  async function submitAlertSettings(event) {
    event.preventDefault();
    if (!isAdmin()) return;
    setAlertSettingsError('');
    const channels = [];
    const seenChannels = new Set();
    for (const raw of state.alertSelectedChannels) {
      const value = String(raw || '').trim();
      if (!value) continue;
      const key = value.toLowerCase();
      if (seenChannels.has(key)) continue;
      seenChannels.add(key);
      channels.push(value);
    }
    const body = {
      notify_hub: {
        enabled: $('alert-notify-hub-enabled').checked,
        url: $('alert-notify-hub-url').value.trim(),
        channels,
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
    $('tab-checkins').addEventListener('click', () => showView('checkins'));
    $('tab-alerts').addEventListener('click', () => showView('alerts'));
    $('refresh-checkins-btn').addEventListener('click', () => loadCheckins().catch((err) => {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }));
    $('refresh-alerts-btn').addEventListener('click', () => loadAlertSettings());
    $('alert-settings-form').addEventListener('submit', submitAlertSettings);
    $('alert-notify-hub-channels-toggle').addEventListener('click', (event) => {
      event.stopPropagation();
      const dropdown = $('alert-notify-hub-channels-dropdown');
      const willOpen = dropdown.hidden;
      dropdown.hidden = !willOpen;
      $('alert-notify-hub-channels-toggle').setAttribute('aria-expanded', willOpen ? 'true' : 'false');
    });
    $('alert-notify-hub-channels-refresh').addEventListener('click', () => {
      loadAlertChannelList();
    });
    document.addEventListener('click', (event) => {
      const picker = $('alert-notify-hub-channels');
      if (picker && !picker.contains(event.target)) closeAlertChannelDropdown();
    });
    document.addEventListener('keydown', (event) => {
      if (event.key === 'Escape') closeAlertChannelDropdown();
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
      state.tasksPage = 1;
      loadTasks(1).catch((err) => {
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
    $('tasks-prev').addEventListener('click', () => {
      if (state.tasksPage > 1) loadTasks(state.tasksPage - 1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('tasks-next').addEventListener('click', () => {
      if (state.tasksPage * PAGE_SIZE < state.tasksTotal) loadTasks(state.tasksPage + 1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('refresh-runs-btn').addEventListener('click', () => loadRuns().catch((err) => {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }));
    $('runs-task-filter').addEventListener('change', () => {
      state.runsTask = $('runs-task-filter').value;
      state.runsPage = 1;
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-status-filter').addEventListener('change', () => {
      state.runsStatus = $('runs-status-filter').value;
      state.runsPage = 1;
      loadRuns(1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-prev').addEventListener('click', () => {
      if (state.runsPage > 1) loadRuns(state.runsPage - 1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('runs-next').addEventListener('click', () => {
      if (state.runsPage * PAGE_SIZE < state.runsTotal) loadRuns(state.runsPage + 1).catch((err) => {
        if (err.message !== 'unauthorized') toast(err.message, true);
      });
    });
    $('run-close-btn').addEventListener('click', () => {
      $('run-detail').hidden = true;
      state.currentRun = null;
    });
    $('run-cancel-btn').addEventListener('click', () => {
      if (state.currentRun) cancelRun(state.currentRun.id);
    });
  }

  window.addEventListener('DOMContentLoaded', () => {
    bindEvents();
    loadSession();
  });
})();
