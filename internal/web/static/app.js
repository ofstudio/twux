(function () {
  'use strict';

  var bridge = window.vkBridge || window.vkConnect;

  // Нейтральная заглушка для посторонних: только эмодзи на экране, VK получает VKWebAppInit.
  if (document.getElementById('stub')) {
    if (bridge) bridge.send('VKWebAppInit').catch(function () {});
    return;
  }

  var root = document.getElementById('app');
  if (!root) return;

  var token = root.getAttribute('data-token');
  var csrf = root.getAttribute('data-csrf');
  var appId = Number(root.getAttribute('data-app-id'));
  var defaultScope = root.getAttribute('data-scope') || 'video,wall';
  var apiVersion = root.getAttribute('data-api-version') || '5.131';
  var launchQuery = window.location.search.replace(/^\?/, '');

  var jobQueue = Promise.resolve();
  var pendingJobs = 0;
  var startFormBusy = false;
  var lastState = null;
  var lastActiveKey = null;
  var lastHistoryKey = null;
  var groupsInitialized = false;

  var noticeEl = document.getElementById('notice');
  var activeSection = document.getElementById('active-section');
  var activeContent = document.getElementById('active-content');
  var startSection = document.getElementById('start-section');
  var startForm = document.getElementById('start-form');
  var startSubmit = document.getElementById('start-submit');
  var groupSelect = document.getElementById('group-select');
  var refreshGroupsBtn = document.getElementById('refresh-groups-btn');
  var historyList = document.getElementById('history-list');
  var historyEmpty = document.getElementById('history-empty');
  var userChip = document.getElementById('vk-user-chip');

  function el(tag, cls, text) {
    var n = document.createElement(tag);
    if (cls) n.className = cls;
    if (text !== undefined && text !== null) n.textContent = String(text);
    return n;
  }

  function clear(node) {
    while (node.firstChild) node.removeChild(node.firstChild);
  }

  function setLoading(on) {
    if (on) {
      clear(noticeEl);
      noticeEl.className = 'status-loading';
      noticeEl.appendChild(el('span', 'loading-bar'));
    } else if (noticeEl.className === 'status-loading') {
      noticeEl.className = '';
      clear(noticeEl);
    }
  }

  function showStatusError(text) {
    noticeEl.className = 'error';
    noticeEl.textContent = text || '';
  }

  function bridgeErrorCode(e) {
    if (!e) return 0;
    var fields = [e.error_data, e.error, e.data, e];
    for (var i = 0; i < fields.length; i++) {
      var code = fields[i] && fields[i].error_code;
      if (/^[1-9][0-9]{0,5}$/.test(code)) return Number(code);
    }
    return 0;
  }

  function errorText(e) {
    if (e instanceof Error) return e.message.slice(0, 300);
    var code = bridgeErrorCode(e);
    return code ? 'Ошибка VK Bridge (код ' + code + ')' : 'Неизвестная ошибка VK Bridge';
  }

  function apiFetch(path, method, payload) {
    var headers = {
      'Authorization': 'Bearer ' + token,
      'X-CSRF-Token': csrf
    };
    if (payload !== undefined) headers['Content-Type'] = 'application/json';
    return fetch(path, {
      method: method,
      headers: headers,
      credentials: 'same-origin',
      body: payload !== undefined ? JSON.stringify(payload) : undefined
    }).then(function (resp) {
      if (resp.ok) return resp.json();
      return resp.json().catch(function () { return {}; }).then(function (data) {
        var err = new Error((data && data.error) || ('HTTP ' + resp.status));
        err.status = resp.status;
        throw err;
      });
    });
  }

  function postJSON(path, payload) {
    return apiFetch(path, 'POST', payload || {});
  }

  function callApi(accessToken, method, params) {
    var p = {};
    for (var k in params) p[k] = params[k];
    p.access_token = accessToken;
    p.v = apiVersion;
    return bridge.send('VKWebAppCallAPIMethod', { method: method, params: p }).then(function (data) {
      return data && data.response !== undefined ? data.response : data;
    });
  }

  function getToken(scope) {
    return bridge.send('VKWebAppGetAuthToken', { app_id: appId, scope: scope }).then(function (data) {
      if (!data || !data.access_token) throw new Error('VK не вернул ключ доступа');
      return data.access_token;
    });
  }

  function isAuthOrScopeError(e) {
    if (!e) return false;
    if ([5, 7, 15, 27].indexOf(bridgeErrorCode(e)) !== -1) return true;
    var detail = e.error_data || e.error || e;
    var msg = String(detail.error_msg || detail.message || e.message || '').toLowerCase();
    return msg.indexOf('access_token') !== -1 || msg.indexOf('access denied') !== -1;
  }

  // Silent token first, explicit consent scope on auth/scope error.
  async function withBridgeToken(fn) {
    try {
      return await fn(await getToken(''));
    } catch (e) {
      if (!isAuthOrScopeError(e)) throw e;
      return fn(await getToken(defaultScope));
    }
  }

  function fetchGroups(accessToken) {
    return callApi(accessToken, 'groups.get', { filter: 'admin', extended: 1, count: 200 }).then(function (res) {
      var items = (res && res.items) || [];
      return items.map(function (g) { return { id: g.id, name: g.name || '' }; });
    });
  }

  function fetchUserName(accessToken) {
    return callApi(accessToken, 'users.get', {}).then(function (users) {
      if (Array.isArray(users) && users[0]) {
        return ((users[0].first_name || '') + ' ' + (users[0].last_name || '')).trim();
      }
      return '';
    }).catch(function () { return ''; });
  }

  function completeJob(ticket, payload) {
    var body = { ticket: ticket, launch_query: launchQuery, ok: true };
    for (var k in payload) body[k] = payload[k];
    return postJSON('/api/vk/bridge/complete', body);
  }

  function completeJobWithRetry(ticket, payload) {
    return completeJob(ticket, payload).catch(function (err) {
      // A truncated success response is ambiguous too. Reuse the same ticket.
      if (!err || (err.status && err.status < 500)) throw err;
      return new Promise(function (resolve) { setTimeout(resolve, 500); }).then(function () {
        return completeJob(ticket, payload);
      });
    });
  }

  // Serialize issued tickets even if the previous job failed. A stop request
  // can still cancel a pending server-side start while VK is creating a live.
  function runBridgeJob(ticket) {
    pendingJobs++;
    var job = jobQueue.then(function () { return executeBridgeJob(ticket); })
      .finally(function () { pendingJobs--; });
    jobQueue = job.catch(function () {});
    return job;
  }

  async function executeBridgeJob(ticket) {
    if (!bridge) throw new Error('VK Bridge недоступен: откройте приложение внутри VK.');
    var spec = await postJSON('/api/vk/bridge/job', { ticket: ticket, launch_query: launchQuery });
    if (spec.state === 'done') return { done: true };

    var created;
    var res;
    try {
      var payload;
      if (spec.kind === 'refresh') {
        var profile = await withBridgeToken(function (t) {
          return Promise.all([fetchGroups(t), fetchUserName(t)]);
        });
        payload = { groups: profile[0], name: profile[1] };
      } else if (spec.kind === 'start') {
        var params = { group_id: spec.group_id, name: spec.title, wallpost: spec.wallpost ? 1 : 0 };
        if (spec.description) params.description = spec.description;
        var live = await withBridgeToken(function (t) {
          return callApi(t, 'video.startStreaming', params);
        });
        // Keep only verified public coordinates for failure reports, never RTMP keys.
        if (live && Number(live.owner_id) === -spec.group_id && Number.isSafeInteger(Number(live.video_id)) && live.video_id > 0) {
          created = { owner_id: -spec.group_id, video_id: Number(live.video_id) };
        }
        if (!created || !live.stream || !live.stream.url || !live.stream.key) {
          throw new Error('VK вернул неполный ответ при создании эфира');
        }
        payload = { stream: {
          owner_id: created.owner_id, video_id: created.video_id,
          rtmp_server: live.stream.url, rtmp_key: live.stream.key
        } };
      } else if (spec.kind === 'stop') {
        await withBridgeToken(function (t) {
          return callApi(t, 'video.stopStreaming', { group_id: spec.group_id, video_id: spec.video_id });
        });
        payload = { stream: { video_id: spec.video_id } };
      } else {
        throw new Error('Неизвестный тип задачи VK');
      }
      res = await completeJobWithRetry(ticket, payload);
    } catch (e) {
      if (spec.kind === 'stop' && payload) throw e; // VK already confirmed closure.
      // A lost response may hide a successful start. Only close after the
      // server confirms rejection for this exact ticket.
      res = await completeJobWithRetry(ticket, { ok: false, error_code: bridgeErrorCode(e), stream: created });
      if (!res.done && !res.cancelled) throw e;
    }

    if (res.cancelled && res.broadcast_id && res.video_id) {
      try {
        var close = await postJSON('/api/broadcast/vk-close', { broadcast_id: res.broadcast_id });
        // Part of the current job. Enqueuing behind ourselves would deadlock.
        if (close.ticket) await executeBridgeJob(close.ticket);
        else if (!close.done) throw new Error('Сервер не подтвердил закрытие.');
      } catch (e) {
        throw new Error('Не удалось закрыть эфир в VK. Повторите закрытие из истории. ' + errorText(e));
      }
    } else if (!res.done) {
      throw new Error(res.message || 'Не удалось завершить задачу VK');
    }
    return res;
  }

  function statusLabel(s) {
    return {
      starting: 'Запуск',
      live: 'В эфире',
      stopping: 'Остановка',
      ended: 'Завершено',
      failed: 'Ошибка'
    }[s] || s;
  }

  function fmtTime(ts) {
    if (!ts) return '—';
    return new Date(ts * 1000).toLocaleString('ru-RU', {
      day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit'
    });
  }

  function liveLink(b) {
    if (!b.vk_url) return el('span', null, b.title);
    var a = el('a', null, b.title);
    a.href = b.vk_url;
    a.addEventListener('click', function (ev) {
      ev.preventDefault();
      openLinkModal(b.vk_url);
    });
    return a;
  }

  var linkModal = document.getElementById('link-modal');
  var linkModalUrl = document.getElementById('link-modal-url');
  var linkModalHint = document.getElementById('link-modal-hint');
  var linkModalClose = document.getElementById('link-modal-close');
  var linkModalCopy = document.getElementById('link-modal-copy');
  var linkModalGo = document.getElementById('link-modal-go');
  var currentLinkURL = '';
  var copyResetTimer = null;

  function closeLinkModal() {
    linkModal.hidden = true;
    if (copyResetTimer) {
      clearTimeout(copyResetTimer);
      copyResetTimer = null;
    }
  }

  function openLinkModal(url) {
    currentLinkURL = url;
    linkModalUrl.textContent = url;
    linkModalHint.textContent = '';
    linkModalHint.hidden = true;
    linkModalCopy.textContent = '📋 Скопировать';
    linkModal.hidden = false;
  }

  function fallbackCopyText(text) {
    return new Promise(function (resolve, reject) {
      var ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.position = 'fixed';
      ta.style.top = '0';
      ta.style.left = '0';
      ta.style.opacity = '0';
      document.body.appendChild(ta);
      ta.focus();
      ta.select();
      ta.setSelectionRange(0, ta.value.length);
      var ok = false;
      try {
        ok = document.execCommand('copy');
      } catch (_) {
        ok = false;
      }
      document.body.removeChild(ta);
      if (ok) resolve();
      else reject(new Error('copy failed'));
    });
  }

  function bridgeCopyText(text) {
    return new Promise(function (resolve, reject) {
      var timer = setTimeout(function () {
        reject(new Error('VKWebAppCopyText timeout'));
      }, 1500);
      bridge.send('VKWebAppCopyText', { text: text }).then(function (res) {
        clearTimeout(timer);
        if (res && res.result === true) resolve();
        else reject(new Error('VKWebAppCopyText failed'));
      }, function (err) {
        clearTimeout(timer);
        reject(err);
      });
    });
  }

  function webCopyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text).catch(function () {
        return fallbackCopyText(text);
      });
    }
    return fallbackCopyText(text);
  }

  function copyLink(text) {
    if (bridge && bridge.supports) {
      try {
        if (bridge.supports('VKWebAppCopyText')) {
          return bridgeCopyText(text).catch(function () {
            return webCopyText(text);
          });
        }
      } catch (_) {}
    }
    return webCopyText(text);
  }

  function openExternalLink(url) {
    var link = document.createElement('a');
    link.href = url;
    link.setAttribute('target', '_blank');
    link.setAttribute('rel', 'noopener noreferrer');
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
  }

  linkModalCopy.addEventListener('click', function () {
    if (!currentLinkURL) return;
    copyLink(currentLinkURL).then(function () {
      linkModalHint.hidden = true;
      linkModalCopy.textContent = 'Скопировано ✓';
      if (copyResetTimer) clearTimeout(copyResetTimer);
      copyResetTimer = setTimeout(function () {
        linkModalCopy.textContent = '📋 Скопировать';
        copyResetTimer = null;
      }, 2000);
    }).catch(function () {
      linkModalHint.textContent = 'Автоматическое копирование недоступно — выделите ссылку выше и скопируйте вручную.';
      linkModalHint.hidden = false;
    });
  });

  linkModalGo.addEventListener('click', function () {
    if (!currentLinkURL) return;
    openExternalLink(currentLinkURL);
  });

  linkModalClose.addEventListener('click', closeLinkModal);
  linkModal.addEventListener('click', function (ev) {
    if (ev.target === linkModal) closeLinkModal();
  });
  document.addEventListener('keydown', function (ev) {
    if (ev.key === 'Escape' && !linkModal.hidden) closeLinkModal();
  });

  function renderGroups(groups, defaultGroupID) {
    var prev = groupSelect.value;
    clear(groupSelect);
    var ph = el('option', null, 'Выберите сообщество');
    ph.value = '';
    groupSelect.appendChild(ph);

    var foundPrev = false;
    for (var i = 0; i < groups.length; i++) {
      var opt = el('option', null, groups[i].name);
      opt.value = String(groups[i].id);
      groupSelect.appendChild(opt);
      if (prev && String(groups[i].id) === prev) foundPrev = true;
    }

    if (groupsInitialized && prev && foundPrev) {
      groupSelect.value = prev;
    } else if (defaultGroupID && groups.some(function (g) { return g.id === defaultGroupID; })) {
      groupSelect.value = String(defaultGroupID);
    }
    groupsInitialized = true;
  }

  function renderActive(b) {
    var key = JSON.stringify(b || null);
    if (key === lastActiveKey) return;
    lastActiveKey = key;
    clear(activeContent);

    if (!b) {
      activeSection.hidden = true;
      return;
    }
    activeSection.hidden = false;

    var h2 = el('h2', null, 'Текущая трансляция ');
    h2.appendChild(el('span', 'badge status-' + b.status, statusLabel(b.status)));
    activeContent.appendChild(h2);

    var line = el('p');
    line.appendChild(document.createTextNode('Twitch: '));
    line.appendChild(el('strong', null, b.channel));
    line.appendChild(document.createTextNode(' → VK: '));
    line.appendChild(liveLink(b));
    activeContent.appendChild(line);

    var times = 'Создана: ' + fmtTime(b.created_at);
    if (b.started_at) times += ' · выход в эфир: ' + fmtTime(b.started_at);
    activeContent.appendChild(el('p', 'muted', times));

    if (b.status === 'stopping') {
      activeContent.appendChild(el('p', 'muted', 'Остановка рестрима…'));
    } else if (b.status === 'starting') {
      activeContent.appendChild(el('p', 'muted', 'Создаётся эфир в VK. Можно отменить запуск.'));
      var cancelBtn = el('button', 'danger', 'Отменить запуск');
      cancelBtn.type = 'button';
      cancelBtn.onclick = function () { stopBroadcast(b.id, cancelBtn); };
      activeContent.appendChild(cancelBtn);
    } else {
      var stopBtn = el('button', 'danger', 'Остановить трансляцию');
      stopBtn.type = 'button';
      stopBtn.onclick = function () { stopBroadcast(b.id, stopBtn); };
      activeContent.appendChild(stopBtn);
    }

    if (b.logs && b.logs.length) {
      activeContent.appendChild(el('h3', null, 'Лог пайплайна'));
      activeContent.appendChild(el('pre', 'logs', b.logs.join('\n')));
    }
  }

  function renderHistory(list) {
    var key = JSON.stringify(list || []);
    if (key === lastHistoryKey) return;
    lastHistoryKey = key;
    clear(historyList);
    var items = list || [];
    historyEmpty.hidden = items.length > 0;

    items.forEach(function (b) {
      var item = el('div', 'history-item');
      item.appendChild(el('span', 'badge status-' + b.status, statusLabel(b.status)));
      item.appendChild(liveLink(b));
      item.appendChild(el('div', 'muted', 'Twitch: ' + b.channel + ' · ' + fmtTime(b.started_at || b.created_at) + ' → ' + fmtTime(b.ended_at)));
      if (b.error) item.appendChild(el('div', 'err-text', b.error));

      if (b.vk_video_id && !b.vk_closed && !b.active) {
        var wrap = el('div', 'history-actions');
        var closeBtn = el('button', 'small-btn', 'Закрыть в VK');
        closeBtn.type = 'button';
        closeBtn.onclick = function () { closeVK(b.id, closeBtn); };
        wrap.appendChild(closeBtn);
        item.appendChild(wrap);
      }
      historyList.appendChild(item);
    });
  }

  function renderState(st) {
    lastState = st;
    if (st.vk_user_id) {
      userChip.textContent = (st.vk_name || ('id' + st.vk_user_id)) + ' (id' + st.vk_user_id + ')';
    }
    renderGroups(st.groups || [], st.selected_group_id);
    renderActive(st.active);
    renderHistory(st.history);
    renderChannels(st.channels || []);
    startSection.hidden = !!st.active;
    startSubmit.disabled = startFormBusy || !!st.active || pendingJobs > 0;
  }

  function refreshState() {
    return apiFetch('/api/state', 'GET').then(renderState).catch(function (e) {
      if (e && e.status === 401) window.location.reload();
    });
  }

  function refreshGroups(isAuto) {
    refreshGroupsBtn.disabled = true;
    setLoading(true);
    return postJSON('/api/groups/refresh', {}).then(function (r) {
      return runBridgeJob(r.ticket);
    }).then(function () {
      setLoading(false);
      return refreshState();
    }).catch(function (e) {
      if (isAuto) {
        showStatusError('Не удалось автоматически загрузить сообщества: ' + errorText(e) + '. Нажмите кнопку обновления рядом со списком.');
      } else {
        showStatusError('Ошибка обновления списка: ' + errorText(e));
      }
    }).finally(function () {
      refreshGroupsBtn.disabled = false;
    });
  }

  function stopBroadcast(id, btn) {
    if (btn) btn.disabled = true;
    setLoading(true);
    postJSON('/api/broadcast/stop', { broadcast_id: id }).then(function (r) {
      if (r.ticket) return runBridgeJob(r.ticket);
      return null;
    }).then(function () {
      setLoading(false);
      return refreshState();
    }).catch(function (e) {
      showStatusError('Ошибка остановки: ' + errorText(e));
      return refreshState();
    }).finally(function () {
      if (btn) btn.disabled = false;
    });
  }

  function closeVK(id, btn) {
    btn.disabled = true;
    setLoading(true);
    postJSON('/api/broadcast/vk-close', { broadcast_id: id }).then(function (r) {
      if (r.ticket) return runBridgeJob(r.ticket);
      return null;
    }).then(function () {
      setLoading(false);
      return refreshState();
    }).catch(function (e) {
      showStatusError('Не удалось закрыть эфир в VK: ' + errorText(e));
      return refreshState();
    }).finally(function () {
      btn.disabled = false;
    });
  }

  startForm.addEventListener('submit', function (ev) {
    ev.preventDefault();
    if (startFormBusy || pendingJobs > 0) return;

    var fd = new FormData(startForm);
    var payload = {
      channel: String(fd.get('channel') || ''),
      title: String(fd.get('title') || ''),
      description: String(fd.get('description') || ''),
      wall_post: fd.get('wall_post') !== null,
      group_id: Number(groupSelect.value || 0)
    };

    startFormBusy = true;
    startSubmit.disabled = true;
    setLoading(true);
    postJSON('/api/broadcast/start', payload).then(function (r) {
      return runBridgeJob(r.ticket);
    }).then(function (res) {
      if (res && res.cancelled) {
        showStatusError(res.message || 'Запуск отменён.');
      } else {
        setLoading(false);
      }
      return refreshState();
    }).catch(function (e) {
      showStatusError(errorText(e));
      return refreshState();
    }).finally(function () {
      startFormBusy = false;
      startSubmit.disabled = lastState ? !!lastState.active : false;
    });
  });

  refreshGroupsBtn.addEventListener('click', function () { refreshGroups(false); });

  function applyBridgeTheme(cfg) {
    if (!cfg) return;
    var s = String(cfg.scheme || cfg.appearance || '');
    if (!s) return;
    var isDark = s === 'client_dark' || s === 'space_gray' || s === 'vkcom_dark';
    document.documentElement.setAttribute('data-scheme', isDark ? 'dark' : 'light');
  }

  var renderChannels = (function initChannelCombo() {
    var input = document.getElementById('channel');
    var combo = document.getElementById('channel-combo');
    var toggle = document.getElementById('channel-toggle');
    var list = document.getElementById('channel-list');
    if (!input || !combo || !toggle || !list) return function () {};
    var options = Array.prototype.slice.call(list.querySelectorAll('.combo-option'));

    function closeList() {
      list.hidden = true;
      combo.className = 'combo';
      toggle.setAttribute('aria-expanded', 'false');
    }

    function openList(filter) {
      var query = filter ? input.value.trim().toLowerCase() : '';
      var visible = 0;
      options.forEach(function (opt) {
        var value = opt.getAttribute('data-value') || '';
        var match = !query || value.toLowerCase().indexOf(query) !== -1;
        opt.hidden = !match;
        if (match) visible++;
      });
      if (!visible) {
        closeList();
        return;
      }
      list.hidden = false;
      combo.className = 'combo open';
      toggle.setAttribute('aria-expanded', 'true');
    }

    toggle.addEventListener('click', function () {
      if (list.hidden) {
        input.focus();
        openList(false);
      } else {
        closeList();
      }
    });
    input.addEventListener('focus', function () { openList(true); });
    input.addEventListener('input', function () { openList(true); });
    input.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape') closeList();
    });

    function bindOption(opt) {
      opt.addEventListener('pointerdown', function (ev) { ev.preventDefault(); });
      opt.addEventListener('click', function () {
        input.value = opt.getAttribute('data-value') || '';
        input.focus();
        closeList();
      });
    }
    options.forEach(bindOption);

    document.addEventListener('click', function (ev) {
      if (!combo.contains(ev.target)) closeList();
    });

    return function (channels) {
      if (channels.length === options.length && channels.every(function (ch, i) {
        return options[i].getAttribute('data-value') === ch;
      })) return;

      closeList();
      toggle.hidden = !channels.length;
      clear(list);
      options = channels.map(function (ch) {
        var opt = el('button', 'combo-option', ch);
        opt.type = 'button';
        opt.setAttribute('data-value', ch);
        bindOption(opt);
        list.appendChild(opt);
        return opt;
      });
    };
  })();

  if (!bridge) {
    showStatusError('VK Bridge недоступен. Откройте Twux как мини-приложение внутри ВКонтакте.');
    return;
  }

  var initPromise = bridge.send('VKWebAppInit').catch(function () {});
  initPromise.then(function () {
    if (bridge.subscribe) {
      bridge.subscribe(function (e) {
        if (e && e.detail && e.detail.type === 'VKWebAppUpdateConfig') applyBridgeTheme(e.detail.data);
      });
    }
    bridge.send('VKWebAppGetConfig').then(applyBridgeTheme).catch(function () {});

    refreshState().then(function () {
      return refreshGroups(true);
    });

    setInterval(function () {
      if (!document.hidden && pendingJobs === 0) refreshState();
    }, 4000);
    document.addEventListener('visibilitychange', function () {
      if (!document.hidden) refreshState();
    });
  });
})();
