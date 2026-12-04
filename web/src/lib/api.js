// The server rejects state-changing requests that lack this header (CSRF guard).
const CLIENT_HEADER = { 'X-Mash-Client': '1' };

async function request(path, options = {}) {
  const res = await fetch(path, {
    ...options,
    headers: {
      'Content-Type': 'application/json',
      ...CLIENT_HEADER,
      ...(options.headers || {}),
    },
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    throw new Error(data.error || `Request failed (${res.status})`);
  }
  return data;
}

const post = (path, payload) =>
  request(path, {
    method: 'POST',
    body: payload === undefined ? undefined : JSON.stringify(payload),
  });

export const api = {
  authStatus: () => request('/api/auth/status'),
  status: () => request('/api/status'),
  saveCredentials: payload => post('/api/auth/credentials', payload),
  getAuthUrl: () => request('/api/auth/url'),
  manualCallback: callbackUrl =>
    post('/api/auth/manual-callback', { callbackUrl }),
  disconnect: () => post('/api/auth/disconnect'),

  listPlaylists: (refresh = false) =>
    request(`/api/playlists${refresh ? '?refresh=true' : ''}`),
  searchSources: q => request(`/api/search?q=${encodeURIComponent(q)}`),
  previewMash: payload => post('/api/preview', payload),

  listMashes: () => request('/api/mashes'),
  createMash: payload => post('/api/mashes', payload),
  syncAll: () => post('/api/mashes/sync-all'),
  updateMash: (id, payload) =>
    request(`/api/mashes/${id}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteMash: id => request(`/api/mashes/${id}`, { method: 'DELETE' }),
  toggleMash: (id, enabled) => post(`/api/mashes/${id}/toggle`, { enabled }),
  syncMash: (id, rebuild = false) =>
    post(`/api/mashes/${id}/sync?async=true${rebuild ? '&rebuild=true' : ''}`),
  cancelMash: id => post(`/api/mashes/${id}/cancel`),
  dryRun: (id, rebuild = false) =>
    post(`/api/mashes/${id}/dry-run${rebuild ? '?rebuild=true' : ''}`),
  listMashTracks: id => request(`/api/mashes/${id}/tracks`),
  listSyncLogs: id => request(`/api/mashes/${id}/logs`),

  getNtfy: () => request('/api/settings/ntfy'),
  saveNtfy: payload => post('/api/settings/ntfy', payload),
  testNtfy: ntfyUrl => post('/api/settings/ntfy/test', { ntfyUrl }),
  getSyncHours: () => request('/api/settings/sync-hours'),
  saveSyncHours: payload => post('/api/settings/sync-hours', payload),
  getBudget: () => request('/api/settings/budget'),
  saveBudget: payload => post('/api/settings/budget', payload),
  setSchedulerPaused: paused => post('/api/settings/scheduler', { paused }),

  importBackup: async file => {
    const form = new FormData();
    form.append('file', file);
    const res = await fetch('/api/backup/import', {
      method: 'POST',
      headers: CLIENT_HEADER,
      body: form,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || `Import failed (${res.status})`);
    }
    return data;
  },
};
