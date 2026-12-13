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
    taskOptions: [],
    tasksPage: 1,
    tasksTotal: 0,
    runsPage: 1,
    runsTotal: 0,
    runsTask: '',
    runsStatus: '',
    currentView: 'tasks',
    editingTaskId: null,
    detailTask: null,
    currentRun: null,
    pollHandle: null,
    loading: false,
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
    state.taskOptions = [];
    state.tasksPage = 1;
    state.tasksTotal = 0;
    state.runsPage = 1;
    state.runsTotal = 0;
    state.runsTask = '';
    state.runsStatus = '';
    clear($('tasks-body'));
    clear($('runs-body'));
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
      // The session may already be gone; the UI still returns to login.
      if (err.message !== 'unauthorized') console.error(err);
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
    if (!isAdmin()) {
      $('task-form-panel').hidden = true;
    }
  }

  function showView(view) {
    state.currentView = view;
    $('tab-tasks').classList.toggle('active', view === 'tasks');
    $('tab-runs').classList.toggle('active', view === 'runs');
    $('view-tasks').hidden = view !== 'tasks';
    $('view-runs').hidden = view !== 'runs';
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

  async function loadTasks(page = state.tasksPage) {
    state.loading = true;
    try {
      const data = await api(`/tasks?page=${page}&page_size=${PAGE_SIZE}`);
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
      row.append(name, type, schedule, status, next, actions);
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
    add('调度', scheduleText(task.schedule));
    add('下次运行', task.enabled ? fmtDate(task.next_run_at) : '—');
    add('超时', `${task.timeout_seconds}s`);
    add('最大尝试', String(task.max_attempts));
    add('重试退避', `${task.retry_backoff_seconds}s`);
    add('Jitter', `${task.jitter_seconds}s`);
    add('并发策略', task.concurrency_policy);
    add('错过触发', task.misfire_policy);
    add('幂等', task.idempotent ? '是' : '否');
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
    if (!window.confirm(`确定删除任务「${task.name}」？运行历史和日志会保留。`)) return;
    try {
      await api(`/tasks/${task.id}`, { method: 'DELETE' });
      if (state.editingTaskId === task.id) hideTaskForm();
      if (state.detailTask && state.detailTask.id === task.id) hideTaskDetail();
      toast('任务已删除');
      await Promise.all([loadTasks(), loadRuns(), refreshTaskOptions()]);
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
    state.editingTaskId = task ? task.id : null;
    hideTaskDetail();
    $('task-form-title').textContent = task ? `编辑任务：${task.name}` : '新建任务';
    $('task-name').value = task ? task.name : '';
    $('task-description').value = task ? task.description || '' : '';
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
      };
      if (state.editingTaskId) {
        await api(`/tasks/${state.editingTaskId}`, { method: 'PATCH', body: payload });
        toast('任务已更新');
      } else {
        await api('/tasks', { method: 'POST', body: payload });
        toast('任务已创建');
      }
      hideTaskForm();
      await Promise.all([loadTasks(), refreshTaskOptions()]);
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
      row.append(time, task, status, trigger, attempt, duration, actions);
      body.appendChild(row);
    }
    $('runs-empty').hidden = runs.length !== 0;
    $('runs-page-label').textContent = `${state.runsPage} / ${Math.max(1, Math.ceil(state.runsTotal / PAGE_SIZE))} 页 · 共 ${state.runsTotal} 条`;
    $('runs-prev').disabled = state.runsPage <= 1;
    $('runs-next').disabled = state.runsPage * PAGE_SIZE >= state.runsTotal;
  }

  async function showRun(id) {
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

  function bindEvents() {
    $('login-form').addEventListener('submit', login);
    $('password-form').addEventListener('submit', submitPasswordChange);
    $('password-cancel').addEventListener('click', cancelPasswordChange);
    $('password-logout').addEventListener('click', logout);
    $('change-password-btn').addEventListener('click', () => showPasswordChange(false));
    $('logout-btn').addEventListener('click', logout);
    $('tab-tasks').addEventListener('click', () => showView('tasks'));
    $('tab-runs').addEventListener('click', () => showView('runs'));
    $('refresh-tasks-btn').addEventListener('click', () => loadTasks().catch((err) => {
      if (err.message !== 'unauthorized') toast(err.message, true);
    }));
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
