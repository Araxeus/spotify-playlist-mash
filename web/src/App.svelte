<script>
  import { onMount } from 'svelte';
  import AuthSetup from './components/AuthSetup.svelte';
  import DryRunModal from './components/DryRunModal.svelte';
  import MashDetailDrawer from './components/MashDetailDrawer.svelte';
  import MashModal from './components/MashModal.svelte';
  import SettingsModal from './components/SettingsModal.svelte';
  import { api } from './lib/api.js';
  import { fmtDuration } from './lib/format.js';

  let auth = $state(null);
  let mashes = $state([]);
  let status = $state(null);
  let playlists = $state([]);
  let loading = $state(true);
  let error = $state('');
  let toast = $state('');

  let showCreateModal = $state(false);
  let showSettingsModal = $state(false);
  let editingMash = $state(null);
  let detailMashId = $state(null);
  let dryRun = $state(null);
  let pendingIds = $state({});
  let syncingAll = $state(false);
  let nowMs = $state(Date.now());

  const detailMash = $derived(mashes.find(m => m.id === detailMashId) || null);
  const mashTargetIds = $derived(mashes.map(m => m.targetPlaylistId));
  const usage = $derived(status?.usage || null);

  onMount(() => {
    refreshAll();
    const timer = setInterval(() => {
      if (document.hidden) return;
      nowMs = Date.now();
      if (auth?.authenticated) loadMashes().catch(() => {});
    }, 2500);
    const onVisible = () => {
      if (!document.hidden && auth?.authenticated) {
        nowMs = Date.now();
        loadMashes().catch(() => {});
      }
    };
    document.addEventListener('visibilitychange', onVisible);
    return () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisible);
    };
  });

  async function refreshAll() {
    loading = true;
    error = '';
    try {
      auth = await api.authStatus();
      if (auth.authenticated) {
        await loadMashes();
        loading = false;
        try {
          await loadPlaylists();
        } catch (plErr) {
          // While Spotify is paused, the pause banner already explains this.
          if (!status?.pausedUntil) error = plErr.message;
        }
      }
    } catch (err) {
      error = err.message;
    } finally {
      loading = false;
    }
  }

  async function loadMashes() {
    const res = await api.listMashes();
    mashes = res.mashes || [];
    status = res.status || null;
  }

  async function loadPlaylists(refresh = false) {
    const res = await api.listPlaylists(refresh);
    playlists = res.playlists || [];
    if (res.warning && !status?.pausedUntil) {
      error = res.warning;
    }
  }

  function showToast(msg) {
    toast = msg;
    setTimeout(() => {
      if (toast === msg) toast = '';
    }, 4500);
  }

  async function withPending(mash, fn) {
    pendingIds = { ...pendingIds, [mash.id]: true };
    error = '';
    try {
      await fn();
    } catch (err) {
      error = `${mash.name}: ${err.message}`;
    } finally {
      const next = { ...pendingIds };
      delete next[mash.id];
      pendingIds = next;
      await loadMashes().catch(() => {});
    }
  }

  function syncNow(mash, rebuild = false) {
    return withPending(mash, async () => {
      await api.syncMash(mash.id, rebuild);
      showToast(`${mash.name}: ${rebuild ? 'rebuild' : 'sync'} queued`);
    });
  }

  function cancelSync(mash) {
    return withPending(mash, async () => {
      await api.cancelMash(mash.id);
      showToast(`${mash.name}: cancelled and paused. Resume it to continue.`);
    });
  }

  async function syncAllNow() {
    syncingAll = true;
    error = '';
    try {
      const res = await api.syncAll();
      showToast(res.message);
      await loadMashes();
    } catch (err) {
      error = err.message;
    } finally {
      syncingAll = false;
    }
  }

  async function toggleScheduler() {
    try {
      await api.setSchedulerPaused(!status?.schedulerPaused);
      await loadMashes();
    } catch (err) {
      error = err.message;
    }
  }

  function toggleEnabled(mash) {
    return withPending(mash, () => api.toggleMash(mash.id, !mash.enabled));
  }

  function removeMash(mash) {
    const running = mash.state !== 'idle' ? ' Its running sync will be stopped.' : '';
    if (!confirm(`Delete mash "${mash.name}"?${running} (Your Spotify playlist itself will NOT be deleted.)`)) {
      return;
    }
    return withPending(mash, () => api.deleteMash(mash.id));
  }

  async function disconnect() {
    if (!confirm('Disconnect your Spotify account from this server?')) return;
    await api.disconnect();
    mashes = [];
    playlists = [];
    await refreshAll();
  }

  function fmtInterval(sec) {
    if (sec < 60) return `${sec}s`;
    if (sec < 3600) return `${Math.round(sec / 60)}m`;
    return `${Math.round(sec / 3600)}h`;
  }

  function fmtRelative(iso) {
    if (!iso) return 'Never';
    const diff = Math.max(0, Math.floor((nowMs - new Date(iso).getTime()) / 1000));
    if (diff < 60) return 'Just now';
    if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
    if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
    return `${Math.floor(diff / 86400)}d ago`;
  }

  function fmtExact(iso) {
    if (!iso) return 'Never synced';
    return new Date(iso).toLocaleString();
  }

  function untilText(iso) {
    const diff = Math.floor((new Date(iso).getTime() - nowMs) / 1000);
    if (diff <= 0) return '';
    const at = new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
    return `${fmtDuration(diff)} (${at})`;
  }

  const pauseBanner = $derived.by(() => {
    if (!status?.pausedUntil) return '';
    const when = untilText(status.pausedUntil);
    if (!when) return '';
    const why = status.rateLimitUntil ? 'Spotify rate limit active' : 'Daily API budget used up';
    return `${why}. All syncs are paused and resume in ${when}.`;
  });

  const usageLevel = $derived.by(() => {
    if (!usage?.dailyBudget) return '';
    const ratio = usage.last24h / usage.dailyBudget;
    if (ratio >= 1) return 'full';
    if (ratio >= 0.8) return 'high';
    return '';
  });

  // Mirrors the server's retry backoff: doubles from 30s, capped at max(interval, 10 min).
  function retryDelaySec(mash) {
    const interval = Math.max(mash.syncIntervalSec, 30);
    const ceiling = Math.max(interval, 600);
    return Math.min(30 * 2 ** Math.min(mash.failCount - 1, 16), ceiling);
  }

  function fmtNextSync(mash) {
    if (!mash.enabled) return 'Paused';
    if (mash.state === 'running') return 'Syncing now';
    if (mash.state === 'queued') return 'Queued';
    if (status?.schedulerPaused) return 'Scheduler paused';
    if (!mash.lastSyncedAt) return 'Due now';
    let waitSec = mash.syncIntervalSec;
    if (mash.failCount > 0) waitSec = retryDelaySec(mash);
    else if (mash.rebuildNeeded) return 'Due now';
    const nextMs = new Date(mash.lastSyncedAt).getTime() + waitSec * 1000;
    const remSec = Math.floor((nextMs - nowMs) / 1000);
    if (remSec <= 0) return 'Due now';
    const label = mash.failCount > 0 ? 'Retry' : 'in';
    if (remSec < 60) return `${label} ${remSec}s`;
    if (remSec < 3600) return `${label} ${Math.ceil(remSec / 60)}m`;
    return `${label} ${Math.round(remSec / 3600)}h`;
  }

  function statusLabel(mash) {
    if (mash.state === 'running') return 'Syncing…';
    if (mash.state === 'queued') return 'Queued';
    if (!mash.enabled) return 'Paused';
    if (mash.failCount > 0) return `Failing (${mash.failCount})`;
    if (mash.rebuildNeeded) return 'Rebuild pending';
    return 'Active';
  }
</script>

<div class="app-shell">
  <header class="topbar">
    <div class="brand">
      <span class="logo-dot">♫</span>
      <div>
        <h1>Spotify Playlist Mash</h1>
        <span class="tagline">Auto-synced chronological playlist mixer</span>
      </div>
    </div>

    {#if auth?.authenticated}
      <div class="top-actions">
        <span class="user-pill">Connected as <strong>{auth.userName || auth.userId}</strong></span>
        {#if usage}
          <span
            class="user-pill usage {usageLevel}"
            title="Spotify API calls: {usage.last30s} in the last 30s, {usage.last24h} in the last 24h"
          >
            API {usage.last24h}{usage.dailyBudget ? ` / ${usage.dailyBudget}` : ''} · 24h
          </span>
        {/if}
        <button
          type="button"
          class="btn ghost"
          title="Stop or restart all scheduled syncs"
          onclick={toggleScheduler}
        >
          {status?.schedulerPaused ? '▶ Resume scheduler' : '⏸ Pause scheduler'}
        </button>
        {#if mashes.length > 0}
          <button type="button" class="btn secondary" disabled={syncingAll} onclick={syncAllNow}>
            {syncingAll ? 'Queuing...' : 'Sync All'}
          </button>
        {/if}
        <button type="button" class="btn ghost" onclick={() => (showSettingsModal = true)}>Settings &amp; Backup</button>
        <button type="button" class="btn primary" onclick={() => (showCreateModal = true)}>+ New Mash</button>
      </div>
    {/if}
  </header>

  <main class="main-content">
    {#if toast}
      <div class="toast">{toast}</div>
    {/if}
    {#if pauseBanner}
      <div class="alert warn">{pauseBanner}</div>
    {/if}
    {#if status?.schedulerPaused}
      <div class="alert warn">
        The scheduler is paused, so no automatic syncs will run. Manual syncs still work.
      </div>
    {/if}
    {#if error}
      <div class="alert error">{error}</div>
    {/if}

    {#if loading}
      <div class="empty-state">Loading...</div>
    {:else if !auth?.authenticated}
      <AuthSetup {auth} onUpdated={refreshAll} />
    {:else if mashes.length === 0}
      <div class="empty-card">
        <h2>No Playlist Mashes Yet</h2>
        <p>
          Combine playlists like <strong>metal</strong> + <strong>rap</strong> into a single auto-updating
          playlist ordered by original added date.
        </p>
        <button type="button" class="btn primary" onclick={() => (showCreateModal = true)}>
          Create Your First Mash
        </button>
      </div>
    {:else}
      <div class="mash-grid">
        {#each mashes as mash (mash.id)}
          {@const busy = mash.state !== 'idle'}
          {@const pending = pendingIds[mash.id]}
          {@const p = mash.progress}
          <article class="mash-card" class:disabled={!mash.enabled}>
            <div class="card-head">
              <div>
                <div class="title-row">
                  <h3>{mash.name}</h3>
                  <span
                    class="status-pill"
                    class:on={mash.enabled && mash.failCount === 0}
                    class:fail={mash.failCount > 0}
                  >
                    {statusLabel(mash)}
                  </span>
                  {#if mash.strictAddedOrder}
                    <span class="status-pill strict" title="Adds tracks one at a time so Spotify's Date added sort matches the merged order">Strict</span>
                  {/if}
                </div>
                <div class="target-line">
                  Target: <strong>{mash.targetPlaylistName}</strong> · {mash.trackCount} tracks
                  {#if mash.targetPlaylistId}
                    · <a
                      class="spotify-link"
                      href="https://open.spotify.com/playlist/{mash.targetPlaylistId}"
                      target="_blank"
                      rel="noreferrer"
                    >Open in Spotify ↗</a>
                  {/if}
                </div>
              </div>
              <button
                type="button"
                class="btn small ghost"
                disabled={pending}
                onclick={() => toggleEnabled(mash)}
              >
                {mash.enabled ? 'Pause' : 'Resume'}
              </button>
            </div>

            <div class="sources-row">
              {#each mash.sources as src (src.sourcePlaylistId)}
                <span class="source-chip">
                  {src.sourcePlaylistName} <small>({src.trackCount})</small>
                </span>
              {/each}
            </div>

            {#if mash.state === 'running' && p}
              <div class="card-progress">
                <div class="progress-text">
                  <span>{p.phase}</span>
                  {#if p.total > 0}
                    <span>
                      {p.done} / {p.total}
                      {#if p.etaSec}· ~{fmtDuration(p.etaSec)} left{/if}
                    </span>
                  {/if}
                </div>
                {#if p.total > 0}
                  <div class="bar"><div class="fill" style="width: {Math.min(100, (p.done / p.total) * 100)}%"></div></div>
                {/if}
              </div>
            {:else if mash.state === 'queued'}
              <div class="card-progress">Waiting for other syncs to finish…</div>
            {/if}

            {#if mash.lastError}
              <!-- A last error with no failure count is a pause (rate limit or budget), not a failure. -->
              <div class="card-error" class:paused={mash.failCount === 0}>{mash.lastError}</div>
            {/if}

            <div class="meta-row">
              <span>Every {fmtInterval(mash.syncIntervalSec)}</span>
              <span title={fmtExact(mash.lastSyncedAt)} class="sync-status">
                Last sync: {fmtRelative(mash.lastSyncedAt)}
                {#if mash.lastSyncedAt}
                  {#if mash.lastError && mash.failCount > 0}
                    <span class="badge-fail" title={mash.lastError}>✕</span>
                  {:else if mash.lastError}
                    <span class="badge-pause" title={mash.lastError}>⏸</span>
                  {:else}
                    <span class="badge-ok" title="Last sync succeeded">✓</span>
                  {/if}
                {/if}
              </span>
              <span>Next: {fmtNextSync(mash)}</span>
              <span title="Spotify API calls made for this mash in the last 24 hours">API 24h: {mash.calls24h}</span>
              <span>Dedupe: {mash.dedupeMode}</span>
              {#if mash.sortOrder === 'newest_first'}
                <span>Order: Newest first</span>
              {/if}
              {#if mash.maxAgeDays > 0}
                <span>Max age: {mash.maxAgeDays}d</span>
              {/if}
            </div>

            <div class="card-actions">
              {#if busy}
                <button type="button" class="btn small danger-ghost" disabled={pending} onclick={() => cancelSync(mash)}>
                  Cancel {mash.state === 'queued' ? 'queued sync' : 'sync'}
                </button>
              {:else}
                <button type="button" class="btn small primary" disabled={pending} onclick={() => syncNow(mash, false)}>
                  Sync Now
                </button>
                <button
                  type="button"
                  class="btn small secondary"
                  disabled={pending}
                  title="See exactly what the next sync would change and what it costs"
                  onclick={() => (dryRun = { mash, rebuild: false })}
                >
                  Preview Changes
                </button>
                <button
                  type="button"
                  class="btn small secondary"
                  disabled={pending}
                  title="Re-create the playlist in merged order (shows the cost first)"
                  onclick={() => (dryRun = { mash, rebuild: true })}
                >
                  Rebuild Order
                </button>
              {/if}
              <button type="button" class="btn small ghost" onclick={() => (detailMashId = mash.id)}>
                Tracks &amp; Logs
              </button>
              <button type="button" class="btn small ghost" onclick={() => (editingMash = mash)}>
                Edit
              </button>
              <button type="button" class="btn small danger-ghost" disabled={pending} onclick={() => removeMash(mash)}>
                Delete
              </button>
            </div>
          </article>
        {/each}
      </div>
    {/if}
  </main>
</div>

{#if showCreateModal}
  <MashModal
    {playlists}
    {mashTargetIds}
    {usage}
    currentUserId={auth?.userId || ''}
    onRefreshPlaylists={() => loadPlaylists(true)}
    onClose={() => (showCreateModal = false)}
    onSaved={loadMashes}
  />
{/if}

{#if editingMash}
  <MashModal
    mash={editingMash}
    {playlists}
    {mashTargetIds}
    {usage}
    currentUserId={auth?.userId || ''}
    onRefreshPlaylists={() => loadPlaylists(true)}
    onClose={() => (editingMash = null)}
    onSaved={loadMashes}
  />
{/if}

{#if detailMash}
  <MashDetailDrawer mash={detailMash} onClose={() => (detailMashId = null)} />
{/if}

{#if dryRun}
  <DryRunModal
    mash={dryRun.mash}
    rebuild={dryRun.rebuild}
    {usage}
    onClose={() => (dryRun = null)}
    onConfirm={async () => {
      await api.syncMash(dryRun.mash.id, dryRun.rebuild);
      showToast(`${dryRun.mash.name}: ${dryRun.rebuild ? 'rebuild' : 'sync'} queued`);
      await loadMashes();
    }}
  />
{/if}

{#if showSettingsModal}
  <SettingsModal
    onClose={() => (showSettingsModal = false)}
    onImported={async () => {
      showSettingsModal = false;
      showToast('Database backup imported.');
      await refreshAll();
    }}
    onDisconnect={async () => {
      showSettingsModal = false;
      await disconnect();
    }}
  />
{/if}

<style>
  .app-shell {
    min-height: 100vh;
    display: flex;
    flex-direction: column;
  }

  .topbar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 16px;
    padding: 16px 28px;
    background: var(--bg-surface);
    border-bottom: 1px solid var(--border-subtle);
    flex-wrap: wrap;
  }

  .brand {
    display: flex;
    align-items: center;
    gap: 12px;
  }

  .logo-dot {
    width: 38px;
    height: 38px;
    border-radius: 10px;
    background: var(--accent);
    color: #041208;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    font-size: 20px;
    font-weight: 800;
  }

  .brand h1 {
    margin: 0;
    font-size: 17px;
    line-height: 1.2;
  }

  .tagline {
    font-size: 12px;
    color: var(--text-secondary);
  }

  .top-actions {
    display: flex;
    align-items: center;
    gap: 10px;
    flex-wrap: wrap;
  }

  .user-pill {
    font-size: 13px;
    color: var(--text-secondary);
    background: var(--bg-elevated);
    border: 1px solid var(--border-subtle);
    padding: 6px 12px;
    border-radius: var(--radius-pill);
  }

  .main-content {
    max-width: 1120px;
    width: 100%;
    margin: 0 auto;
    padding: 26px 24px 48px;
  }

  .mash-grid {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(440px, 1fr));
    gap: 16px;
  }

  @media (max-width: 520px) {
    .mash-grid {
      grid-template-columns: 1fr;
    }
  }

  .mash-card {
    background: var(--bg-surface);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-lg);
    padding: 18px;
    display: flex;
    flex-direction: column;
    gap: 12px;
    box-shadow: var(--shadow-card);
  }

  .mash-card.disabled {
    opacity: 0.72;
  }

  .card-head {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 12px;
  }

  .title-row {
    display: flex;
    align-items: center;
    gap: 10px;
  }

  .title-row h3 {
    margin: 0;
    font-size: 17px;
  }

  .status-pill {
    font-size: 11px;
    font-weight: 700;
    padding: 2px 8px;
    border-radius: var(--radius-pill);
    background: var(--bg-elevated);
    color: var(--text-muted);
  }

  .status-pill.on {
    background: var(--accent-dim);
    color: var(--accent);
  }

  .target-line {
    font-size: 13px;
    color: var(--text-secondary);
    margin-top: 2px;
  }

  .spotify-link {
    color: var(--accent);
    font-weight: 600;
  }

  .sync-status {
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  .badge-ok {
    color: var(--accent);
    font-weight: 700;
  }

  .badge-fail {
    color: #f87171;
    font-weight: 700;
  }

  .sources-row {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }

  .source-chip {
    background: var(--bg-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-pill);
    padding: 3px 10px;
    font-size: 12px;
  }

  .source-chip small {
    color: var(--text-muted);
  }

  .card-progress {
    background: var(--info-dim);
    border: 1px solid rgba(56, 189, 248, 0.35);
    color: #7dd3fc;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    font-size: 12px;
  }

  .card-error {
    background: var(--danger-dim);
    border: 1px solid rgba(239, 68, 68, 0.35);
    color: #fca5a5;
    padding: 8px 10px;
    border-radius: var(--radius-sm);
    font-size: 12px;
    word-break: break-word;
  }

  .meta-row {
    display: flex;
    gap: 14px;
    flex-wrap: wrap;
    font-size: 12px;
    color: var(--text-muted);
  }

  .card-actions {
    display: flex;
    flex-wrap: wrap;
    gap: 8px;
    padding-top: 6px;
    border-top: 1px solid var(--border-subtle);
  }

  .empty-card, .empty-state {
    background: var(--bg-surface);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-lg);
    padding: 40px 24px;
    text-align: center;
  }

  .empty-card h2 {
    margin: 0 0 8px;
  }

  .empty-card p {
    color: var(--text-secondary);
    max-width: 480px;
    margin: 0 auto 20px;
  }

  .btn {
    border: none;
    border-radius: var(--radius-pill);
    padding: 9px 16px;
    font-weight: 600;
    transition: background 0.15s ease, opacity 0.15s ease;
  }

  .btn.small {
    padding: 6px 12px;
    font-size: 12px;
  }

  .btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .btn.primary {
    background: var(--accent);
    color: #041208;
  }

  .btn.primary:hover:not(:disabled) {
    background: var(--accent-hover);
  }

  .btn.secondary {
    background: var(--bg-elevated);
    color: var(--text-primary);
    border: 1px solid var(--border-strong);
  }

  .btn.secondary:hover:not(:disabled) {
    background: var(--bg-hover);
  }

  .btn.ghost {
    background: transparent;
    color: var(--text-secondary);
  }

  .btn.ghost:hover:not(:disabled) {
    background: var(--bg-hover);
    color: var(--text-primary);
  }

  .btn.danger-ghost {
    background: transparent;
    color: #f87171;
  }

  .btn.danger-ghost:hover:not(:disabled) {
    background: var(--danger-dim);
  }

  .toast {
    background: var(--accent-dim);
    border: 1px solid rgba(29, 185, 84, 0.35);
    color: #86efac;
    padding: 10px 14px;
    border-radius: var(--radius-md);
    margin-bottom: 16px;
    font-size: 13px;
  }

  .alert.warn {
    background: var(--warning-dim);
    border: 1px solid rgba(245, 158, 11, 0.35);
    color: #fde68a;
    padding: 10px 14px;
    border-radius: var(--radius-md);
    margin-bottom: 16px;
    font-size: 13px;
  }

  .alert.error {
    background: var(--danger-dim);
    border: 1px solid rgba(239, 68, 68, 0.35);
    color: #fca5a5;
    padding: 10px 14px;
    border-radius: var(--radius-md);
    margin-bottom: 16px;
    font-size: 13px;
  }

  .card-error.paused {
    background: var(--warning-dim);
    border-color: rgba(245, 158, 11, 0.35);
    color: #fde68a;
  }

  .badge-pause {
    color: #fde68a;
    font-weight: 700;
  }

  .status-pill.fail {
    background: var(--danger-dim);
    color: #fca5a5;
  }

  .status-pill.strict {
    background: var(--info-dim);
    color: #7dd3fc;
  }

  .usage.high {
    color: #fde68a;
    border-color: rgba(245, 158, 11, 0.45);
  }

  .usage.full {
    color: #fca5a5;
    border-color: rgba(239, 68, 68, 0.45);
  }

  .progress-text {
    display: flex;
    justify-content: space-between;
    gap: 10px;
  }

  .bar {
    margin-top: 6px;
    height: 5px;
    border-radius: var(--radius-pill);
    background: rgba(56, 189, 248, 0.18);
    overflow: hidden;
  }

  .fill {
    height: 100%;
    background: var(--info);
    transition: width 0.4s ease;
  }
</style>
