<script>
  import { onMount } from 'svelte';
  import { api } from '../lib/api.js';

  let { onClose, onDisconnect, onImported } = $props();

  let ntfyUrl = $state('');
  let ntfyOnError = $state(true);
  let ntfyOnChanges = $state(false);
  let syncHoursEnabled = $state(false);
  let startHour = $state(8);
  let endHour = $state(23);
  let savingHours = $state(false);
  let dailyBudget = $state(1500);
  let defaultBudget = $state(1500);
  let savingBudget = $state(false);
  let importing = $state(false);
  let fileInput = $state(null);
  let loading = $state(true);
  let saving = $state(false);
  let testing = $state(false);
  let error = $state('');
  let notice = $state('');

  const hours = Array.from({ length: 24 }, (_, i) => ({
    value: i,
    label: `${String(i).padStart(2, '0')}:00`,
  }));

  onMount(async () => {
    try {
      const [cfg, hrs, budget] = await Promise.all([
        api.getNtfy(),
        api.getSyncHours(),
        api.getBudget(),
      ]);
      dailyBudget = budget.dailyBudget;
      defaultBudget = budget.defaultBudget;
      ntfyUrl = cfg.ntfyUrl || '';
      ntfyOnError = cfg.ntfyOnError ?? true;
      ntfyOnChanges = cfg.ntfyOnChanges ?? false;
      syncHoursEnabled = hrs.enabled ?? false;
      startHour = hrs.startHour ?? 8;
      endHour = hrs.endHour ?? 23;
    } catch (err) {
      error = err.message;
    } finally {
      loading = false;
    }
  });

  async function saveHours(e) {
    e.preventDefault();
    error = '';
    notice = '';
    savingHours = true;
    try {
      await api.saveSyncHours({
        enabled: syncHoursEnabled,
        startHour: Number(startHour),
        endHour: Number(endHour),
      });
      notice = 'Active sync hours saved.';
    } catch (err) {
      error = err.message;
    } finally {
      savingHours = false;
    }
  }

  async function saveBudget(e) {
    e.preventDefault();
    error = '';
    notice = '';
    savingBudget = true;
    try {
      await api.saveBudget({ dailyBudget: Number(dailyBudget) || 0 });
      notice = 'API budget saved.';
    } catch (err) {
      error = err.message;
    } finally {
      savingBudget = false;
    }
  }

  async function save(e) {
    e.preventDefault();
    error = '';
    notice = '';
    saving = true;
    try {
      await api.saveNtfy({ ntfyUrl, ntfyOnError, ntfyOnChanges });
      notice = 'Notification settings saved.';
    } catch (err) {
      error = err.message;
    } finally {
      saving = false;
    }
  }

  async function sendTest() {
    error = '';
    notice = '';
    testing = true;
    try {
      await api.testNtfy(ntfyUrl);
      notice = 'Test notification sent!';
    } catch (err) {
      error = err.message;
    } finally {
      testing = false;
    }
  }

  async function handleFileSelected(e) {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    if (
      !confirm(
        `Import "${file.name}"? This will replace all current mashes, settings, and Spotify credentials.`
      )
    ) {
      return;
    }
    error = '';
    notice = '';
    importing = true;
    try {
      await api.importBackup(file);
      if (onImported) {
        await onImported();
      }
    } catch (err) {
      error = err.message;
    } finally {
      importing = false;
    }
  }
</script>

<svelte:window onkeydown={(e) => e.key === 'Escape' && onClose()} />

<div class="backdrop">
  <button type="button" class="backdrop-close" aria-label="Close settings" onclick={onClose}></button>
  <div class="modal" role="dialog" aria-modal="true">
    <div class="modal-header">
      <h2>Settings &amp; Backups</h2>
      <button class="icon-btn" type="button" onclick={onClose} aria-label="Close">✕</button>
    </div>

    <div class="modal-body">
      {#if error}
        <div class="alert error">{error}</div>
      {/if}
      {#if notice}
        <div class="alert success">{notice}</div>
      {/if}

      <form class="section" onsubmit={saveHours}>
        <h3>Active Sync Hours (Local Time)</h3>
        <p class="hint">
          Limit scheduled background syncs to specific hours to conserve Spotify API quota. Manual syncs always run immediately.
        </p>

        <label class="check-row">
          <input type="checkbox" bind:checked={syncHoursEnabled} disabled={loading} />
          <span>Only run scheduled syncs during active hours</span>
        </label>

        {#if syncHoursEnabled}
          <div class="hours-row">
            <label class="field">
              <span>From</span>
              <select bind:value={startHour} disabled={loading}>
                {#each hours as h (h.value)}
                  <option value={h.value}>{h.label}</option>
                {/each}
              </select>
            </label>
            <label class="field">
              <span>Until</span>
              <select bind:value={endHour} disabled={loading}>
                {#each hours as h (h.value)}
                  <option value={h.value}>{h.label}</option>
                {/each}
              </select>
            </label>
          </div>
        {/if}

        <button class="btn primary" type="submit" disabled={savingHours || loading}>
          {savingHours ? 'Saving...' : 'Save Sync Hours'}
        </button>
      </form>

      <form class="section" onsubmit={saveBudget}>
        <h3>Daily Spotify API Budget</h3>
        <p class="hint">
          Caps Spotify API calls per rolling 24 hours. When the cap is reached, syncs pause and resume
          on their own as old calls age out. Strict rebuilds keep their progress and continue later.
          Default {defaultBudget}; 0 means no cap.
        </p>
        <label class="field">
          <span>Calls per 24 hours</span>
          <input type="number" min="0" step="50" bind:value={dailyBudget} disabled={loading} />
        </label>
        <button class="btn primary" type="submit" disabled={savingBudget || loading}>
          {savingBudget ? 'Saving...' : 'Save Budget'}
        </button>
      </form>

      <form class="section" onsubmit={save}>
        <h3>ntfy Webhook Alerts</h3>
        <p class="hint">
          Receive push alerts via <a href="https://ntfy.sh" target="_blank" rel="noreferrer">ntfy</a> (or your self-hosted ntfy server) when a sync fails or changes occur.
        </p>

        <label class="field">
          <span>ntfy Topic URL</span>
          <input
            type="url"
            bind:value={ntfyUrl}
            placeholder="https://ntfy.sh/my-spotify-mash or http://192.168.1.50:8090/mash"
            disabled={loading}
          />
        </label>

        <label class="check-row">
          <input type="checkbox" bind:checked={ntfyOnError} />
          <span>Alert on sync errors (once per failure streak, plus when it recovers)</span>
        </label>

        <label class="check-row">
          <input type="checkbox" bind:checked={ntfyOnChanges} />
          <span>Alert when tracks are added or removed</span>
        </label>

        <div class="btn-row">
          <button class="btn primary" type="submit" disabled={saving || loading}>
            {saving ? 'Saving...' : 'Save ntfy Settings'}
          </button>
          <button class="btn secondary" type="button" disabled={!ntfyUrl.trim() || testing} onclick={sendTest}>
            {testing ? 'Sending...' : 'Test ntfy'}
          </button>
        </div>
      </form>

      <div class="section">
        <h3>Database Backup</h3>
        <p class="hint">
          Download or restore a SQLite snapshot (<code>mash.db</code>). It contains your Spotify refresh token and client secret, so store it like a password.
        </p>
        <div class="btn-row">
          <a class="btn secondary" href="/api/backup" download>Download DB Backup</a>
          <button
            class="btn secondary"
            type="button"
            disabled={importing}
            onclick={() => fileInput?.click()}
          >
            {importing ? 'Importing...' : 'Import DB Backup'}
          </button>
          <input
            bind:this={fileInput}
            type="file"
            accept=".db,.sqlite,.sqlite3"
            class="hidden-file"
            onchange={handleFileSelected}
          />
        </div>
      </div>

      <div class="section danger-zone">
        <h3>Spotify Account</h3>
        <p class="hint">
          Disconnect your Spotify account and clear saved OAuth tokens from this server.
        </p>
        <button class="btn danger" type="button" onclick={onDisconnect}>Disconnect Spotify</button>
      </div>
    </div>
  </div>
</div>

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    background: rgba(0, 0, 0, 0.72);
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 20px;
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

  .modal {
    position: relative;
    z-index: 1;
    width: 100%;
    max-width: 560px;
    max-height: 90vh;
    background: var(--bg-surface);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-lg);
    box-shadow: var(--shadow-card);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }

  .modal-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 16px 20px;
    border-bottom: 1px solid var(--border-subtle);
  }

  .modal-header h2 {
    margin: 0;
    font-size: 18px;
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

  .modal-body {
    padding: 18px 20px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .section {
    background: var(--bg-elevated);
    border: 1px solid var(--border-subtle);
    border-radius: var(--radius-md);
    padding: 16px;
    display: flex;
    flex-direction: column;
    gap: 10px;
  }

  .section h3 {
    margin: 0;
    font-size: 15px;
  }

  .hint {
    margin: 0;
    font-size: 13px;
    color: var(--text-secondary);
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 5px;
  }

  .field span {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-secondary);
  }

  .field input,
  .field select {
    background: var(--bg-base);
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    padding: 8px 10px;
    outline: none;
  }

  .field input:focus,
  .field select:focus {
    border-color: var(--accent);
  }

  .hours-row {
    display: grid;
    grid-template-columns: 1fr 1fr;
    gap: 12px;
  }

  .check-row {
    display: flex;
    align-items: center;
    gap: 8px;
    font-size: 13px;
    color: var(--text-secondary);
    cursor: pointer;
  }

  .btn-row {
    display: flex;
    gap: 10px;
    flex-wrap: wrap;
  }

  .btn {
    border: none;
    border-radius: var(--radius-pill);
    padding: 8px 16px;
    font-weight: 600;
    display: inline-flex;
    align-items: center;
    align-self: flex-start;
    text-decoration: none;
  }

  .btn:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .btn.primary {
    background: var(--accent);
    color: #05130a;
  }

  .btn.secondary {
    background: var(--bg-hover);
    color: var(--text-primary);
    border: 1px solid var(--border-strong);
  }

  .btn.danger {
    background: var(--danger-dim);
    color: #fca5a5;
    border: 1px solid rgba(239, 68, 68, 0.35);
  }

  .alert {
    padding: 10px 12px;
    border-radius: var(--radius-sm);
    font-size: 13px;
  }

  .alert.error {
    background: var(--danger-dim);
    color: #fca5a5;
  }

  .alert.success {
    background: var(--accent-dim);
    color: #86efac;
  }

  .hidden-file {
    display: none;
  }
</style>
