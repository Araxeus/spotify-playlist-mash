<script>
  import { api } from '../lib/api.js';

  let { mash, onClose } = $props();

  let tab = $state('tracks');
  let tracks = $state([]);
  let logs = $state([]);
  let query = $state('');
  let loading = $state(true);
  let error = $state('');

  const filteredTracks = $derived.by(() => {
    const q = query.trim().toLowerCase();
    if (!q) return tracks;
    return tracks.filter(
      t =>
        (t.trackName || '').toLowerCase().includes(q) ||
        (t.artistName || '').toLowerCase().includes(q) ||
        sourceNameFor(t.sourcePlaylistId).toLowerCase().includes(q)
    );
  });

  const filteredLogs = $derived.by(() => {
    const q = query.trim().toLowerCase();
    if (!q) return logs;
    return logs.filter(
      l =>
        (l.action || '').toLowerCase().includes(q) ||
        (l.message || '').toLowerCase().includes(q)
    );
  });

  // Keyed on the ID so live updates to the mash object don't refetch.
  const mashId = $derived(mash?.id);

  $effect(() => {
    if (mashId) {
      loadDetails(mashId);
    }
  });

  async function loadDetails(id) {
    loading = true;
    error = '';
    try {
      const [tRes, lRes] = await Promise.all([
        api.listMashTracks(id),
        api.listSyncLogs(id),
      ]);
      tracks = tRes.tracks || [];
      logs = lRes.logs || [];
    } catch (err) {
      error = err.message;
    } finally {
      loading = false;
    }
  }

  function sourceNameFor(id) {
    return mash?.sources?.find((s) => s.sourcePlaylistId === id)?.sourcePlaylistName || id;
  }

  function fmtDate(iso) {
    if (!iso) return '-';
    return new Date(iso).toLocaleString();
  }
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && onClose()} />

<div class="backdrop">
  <button type="button" class="backdrop-close" aria-label="Close drawer" onclick={onClose}></button>
  <div class="drawer" role="dialog" aria-modal="true">
    <div class="drawer-header">
      <div>
        <h2>{mash.name}</h2>
        <p class="sub">Target: {mash.targetPlaylistName} · {tracks.length} tracks</p>
      </div>
      <button class="icon-btn" type="button" onclick={onClose} aria-label="Close">✕</button>
    </div>

    <div class="tabs">
      <button type="button" class="tab" class:active={tab === 'tracks'} onclick={() => (tab = 'tracks')}>
        Chronological Tracks ({tracks.length})
      </button>
      <button type="button" class="tab" class:active={tab === 'logs'} onclick={() => (tab = 'logs')}>
        Sync Logs ({logs.length})
      </button>
    </div>

    <div class="drawer-search">
      <input
        type="search"
        bind:value={query}
        placeholder={tab === 'tracks' ? 'Search tracks, artists, or sources...' : 'Filter sync logs...'}
      />
    </div>

    {#if error}
      <div class="alert error">{error}</div>
    {/if}

    <div class="drawer-body">
      {#if loading}
        <p class="muted">Loading...</p>
      {:else if tab === 'tracks'}
        {#if filteredTracks.length === 0}
          <p class="muted">{tracks.length === 0 ? 'No synced tracks recorded yet. Run a sync to populate this list.' : 'No tracks match your search.'}</p>
        {:else}
          <table class="data-table">
            <thead>
              <tr>
                <th>#</th>
                <th>Track</th>
                <th>Source</th>
                <th>Original Added</th>
              </tr>
            </thead>
            <tbody>
              {#each filteredTracks as t, i}
                <tr>
                  <td class="mono muted">{t.position != null ? t.position + 1 : i + 1}</td>
                  <td>
                    <div class="track-title">{t.trackName || t.trackUri}</div>
                    <div class="track-artist">{t.artistName}</div>
                  </td>
                  <td><span class="chip">{sourceNameFor(t.sourcePlaylistId)}</span></td>
                  <td class="mono muted">{fmtDate(t.originalAddedAt)}</td>
                </tr>
              {/each}
            </tbody>
          </table>
        {/if}
      {:else}
        {#if filteredLogs.length === 0}
          <p class="muted">{logs.length === 0 ? 'No sync logs yet.' : 'No logs match your search.'}</p>
        {:else}
          <div class="log-list">
            {#each filteredLogs as log}
              <div class="log-item" class:err={log.status === 'error'}>
                <div class="log-top">
                  <span class="badge {log.status}">{log.action}</span>
                  <span class="mono muted">{fmtDate(log.createdAt)}</span>
                </div>
                <div class="log-msg">{log.message}</div>
              </div>
            {/each}
          </div>
        {/if}
      {/if}
    </div>
  </div>
</div>

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    background: rgba(0, 0, 0, 0.65);
    display: flex;
    justify-content: flex-end;
    z-index: 50;
  }

  .backdrop-close {
    position: absolute;
    inset: 0;
    background: transparent;
    border: none;
    padding: 0;
    cursor: default;
  }

  .drawer {
    position: relative;
    z-index: 1;
    width: 100%;
    max-width: 680px;
    height: 100vh;
    background: var(--bg-surface);
    border-left: 1px solid var(--border-strong);
    display: flex;
    flex-direction: column;
  }

  .drawer-header {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    padding: 18px 20px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .drawer-header h2 {
    margin: 0 0 2px;
    font-size: 18px;
  }

  .sub {
    margin: 0;
    color: var(--text-secondary);
    font-size: 13px;
  }

  .icon-btn {
    background: transparent;
    border: none;
    color: var(--text-secondary);
    font-size: 16px;
    padding: 4px 8px;
    border-radius: var(--radius-sm);
  }

  .icon-btn:hover {
    background: var(--bg-hover);
    color: var(--text-primary);
  }

  .tabs {
    display: flex;
    gap: 6px;
    padding: 10px 20px 0;
    border-bottom: 1px solid var(--border-subtle);
  }

  .tab {
    background: transparent;
    border: none;
    padding: 8px 12px;
    color: var(--text-secondary);
    font-weight: 600;
    border-bottom: 2px solid transparent;
  }

  .tab.active {
    color: var(--accent);
    border-bottom-color: var(--accent);
  }

  .drawer-search {
    padding: 10px 20px 0;
  }

  .drawer-search input {
    width: 100%;
    background: var(--bg-base);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    outline: none;
  }

  .drawer-search input:focus {
    border-color: var(--accent);
  }

  .drawer-body {
    flex: 1;
    overflow-y: auto;
    padding: 16px 20px;
  }

  .data-table {
    width: 100%;
    border-collapse: collapse;
    font-size: 13px;
  }

  .data-table th {
    text-align: left;
    color: var(--text-muted);
    font-size: 11px;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    padding: 6px 8px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .data-table td {
    padding: 8px;
    border-bottom: 1px solid var(--border-subtle);
    vertical-align: top;
  }

  .track-title {
    font-weight: 600;
  }

  .track-artist {
    font-size: 12px;
    color: var(--text-secondary);
  }

  .chip {
    display: inline-block;
    background: var(--bg-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-pill);
    padding: 2px 8px;
    font-size: 11px;
    color: var(--text-secondary);
  }

  .mono {
    font-family: var(--font-mono);
    font-size: 11px;
  }

  .muted {
    color: var(--text-muted);
  }

  .log-list {
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .log-item {
    background: var(--bg-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-md);
    padding: 10px 12px;
  }

  .log-item.err {
    border-color: rgba(239, 68, 68, 0.4);
  }

  .log-top {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-bottom: 4px;
  }

  .badge {
    font-size: 11px;
    font-weight: 700;
    text-transform: uppercase;
    padding: 2px 8px;
    border-radius: var(--radius-pill);
    background: var(--accent-dim);
    color: var(--accent);
  }

  .badge.error {
    background: var(--danger-dim);
    color: #fca5a5;
  }

  .badge.partial {
    background: var(--info-dim);
    color: #7dd3fc;
  }

  .badge.paused,
  .badge.cancelled {
    background: var(--warning-dim);
    color: #fde68a;
  }

  .log-msg {
    font-size: 13px;
    color: var(--text-secondary);
    word-break: break-word;
  }

  .alert.error {
    margin: 12px 20px 0;
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    background: var(--danger-dim);
    color: #fca5a5;
  }
</style>
